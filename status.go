package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

var statusJID = types.StatusBroadcastJID

type statusRow struct {
	ID, Sender, Name, Kind, Text string
	TS                           int64
	Seen, Mine                   bool
}

func (w *WA) initStatusDB() {
	defer w.db.Exec(`DELETE FROM statuses WHERE text='[mensaje no compatible]'`)
	defer w.db.Exec(`ALTER TABLE statuses ADD COLUMN raw TEXT NOT NULL DEFAULT ''`)
	w.db.Exec(`CREATE TABLE IF NOT EXISTS statuses(id TEXT PRIMARY KEY, sender TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', ts INTEGER NOT NULL, kind TEXT NOT NULL, text TEXT NOT NULL DEFAULT '', seen INTEGER NOT NULL DEFAULT 0, mine INTEGER NOT NULL DEFAULT 0)`)
}

// handleStatus stores a status posted by a contact (or by us on the phone).
func (w *WA) handleStatus(e *events.Message) {
	defer recovered("estado")
	if pm := e.Message.GetProtocolMessage(); pm != nil {
		if pm.GetType() == waE2E.ProtocolMessage_REVOKE && pm.GetKey() != nil {
			w.db.Exec(`DELETE FROM statuses WHERE id=?`, pm.GetKey().GetID())
			w.db.Exec(`DELETE FROM media WHERE id=? AND chat=?`, pm.GetKey().GetID(), statusJID.String())
		}
		return
	}
	m := e.Message
	// envoltorios que whatsmeow no abre: el contenido real va dentro
	for i := 0; i < 4; i++ {
		if d := m.GetDocumentWithCaptionMessage().GetMessage(); d != nil {
			m = d
		} else if d := m.GetAssociatedChildMessage().GetMessage(); d != nil {
			m = d
		} else {
			break
		}
	}
	var kind, text string
	switch {
	case m.GetImageMessage() != nil:
		kind, text = "image", m.GetImageMessage().GetCaption()
	case m.GetVideoMessage() != nil:
		kind, text = "video", m.GetVideoMessage().GetCaption()
	case m.GetAudioMessage() != nil:
		kind = "audio"
	case m.GetMusicMessage() != nil:
		kind = "music"
		if em := m.GetMusicMessage().GetEmbeddedMusic(); em != nil {
			text = em.GetTitle()
			if em.GetAuthor() != "" {
				if text != "" {
					text += ", de " + em.GetAuthor()
				} else {
					text = em.GetAuthor()
				}
			}
		}
		if text == "" {
			text = "Música"
		}
	default:
		kind, text = "text", textOf(m)
		if text == "" {
			return
		}
		if text == "[mensaje no compatible]" {
			// no es un estado que podamos mostrar (claves de grupo, plantillas, anuncios...): no se guarda
			logCall("estado ignorado, tipo no reconocido: %s", msgTypes(m))
			return
		}
	}
	sender := w.canon(e.Info.Sender)
	name := "Tú"
	if !e.Info.IsFromMe {
		name = w.contactName(sender)
		if name == "" {
			name = aliasName(e.Info.PushName)
		}
		if name == "" {
			name = "+" + sender.User
		}
	}
	if kind != "text" {
		w.saveMedia(statusJID.String(), e.Info.ID, m)
	}
	w.db.Exec(`INSERT OR IGNORE INTO statuses(id,sender,name,ts,kind,text,seen,mine,raw) VALUES(?,?,?,?,?,?,?,?,?)`,
		e.Info.ID, sender.String(), name, e.Info.Timestamp.Unix(), kind, text, b2i(e.Info.IsFromMe), b2i(e.Info.IsFromMe), e.Info.Sender.String())
	if w.OnStatusPost != nil && !e.Info.IsFromMe {
		w.OnStatusPost(name)
	}
}

// StatusList returns the statuses of the last 24 hours: people with unseen ones first,
// and inside a person, unseen first and oldest first.
func (w *WA) StatusList() []statusRow {
	cut := time.Now().Add(-24 * time.Hour).Unix()
	w.db.Exec(`DELETE FROM statuses WHERE ts<?`, cut)
	rows, err := w.db.Query(`SELECT id,sender,name,ts,kind,text,seen,mine FROM statuses WHERE ts>=?`, cut)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var all []statusRow
	for rows.Next() {
		var r statusRow
		var seen, mine int
		if rows.Scan(&r.ID, &r.Sender, &r.Name, &r.TS, &r.Kind, &r.Text, &seen, &mine) == nil {
			r.Seen, r.Mine = seen == 1, mine == 1
			all = append(all, r)
		}
	}
	unseen := map[string]int{}
	newest := map[string]int64{}
	for _, r := range all {
		if !r.Seen {
			unseen[r.Sender]++
		}
		if r.TS > newest[r.Sender] {
			newest[r.Sender] = r.TS
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.Sender != b.Sender {
			ua, ub := unseen[a.Sender] > 0, unseen[b.Sender] > 0
			if ua != ub {
				return ua
			}
			return newest[a.Sender] > newest[b.Sender]
		}
		if a.Seen != b.Seen {
			return !a.Seen
		}
		return a.TS < b.TS
	})
	return all
}

func (w *WA) StatusUnseen() int {
	var n int
	w.db.QueryRow(`SELECT COUNT(*) FROM statuses WHERE seen=0 AND ts>=?`, time.Now().Add(-24*time.Hour).Unix()).Scan(&n)
	return n
}

// MarkStatusSeen marks a status as seen here and, if the user wants read receipts (default), tells the poster.
func (w *WA) MarkStatusSeen(id string) {
	var raw string
	var mine, seen int
	w.db.QueryRow(`SELECT raw, mine, seen FROM statuses WHERE id=?`, id).Scan(&raw, &mine, &seen)
	w.db.Exec(`UPDATE statuses SET seen=1 WHERE id=?`, id)
	if seen == 1 || mine == 1 || raw == "" || !sendReceipts.Load() || w.cli == nil || !w.cli.IsConnected() {
		return
	}
	go func() {
		defer recovered("visto de estado")
		sj, err := types.ParseJID(raw)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
		defer cancel()
		err = w.cli.MarkRead(ctx, []types.MessageID{id}, time.Now(), statusJID, sj)
		logCall("visto de estado enviado, error=%v", err)
	}()
}

func (r statusRow) Label() string {
	when := time.Unix(r.TS, 0)
	hm := when.Format("15:04")
	if when.YearDay() != time.Now().YearDay() {
		hm = "ayer " + hm
	}
	s := r.Name + ", " + hm
	if !r.Seen {
		s += ", nuevo"
	}
	switch r.Kind {
	case "image":
		s += ", foto"
	case "video":
		s += ", vídeo"
	case "audio":
		s += ", audio"
	case "music":
		s += ", música"
	}
	if t := strings.TrimSpace(r.Text); t != "" {
		if len([]rune(t)) > 70 {
			t = string([]rune(t)[:70]) + "…"
		}
		s += ": " + t
	}
	return s
}

// PublishStatus posts a status. With path empty it is a text status; otherwise a photo,
// video or audio with an optional caption. Who sees it follows the privacy setting of the account.
func (w *WA) PublishStatus(text, path, caption string, opt PubOpts, done func(error)) {
	go func() {
		defer func() {
			if m := recovered("publicar estado"); m != "" && done != nil {
				done(errors.New(m))
			}
		}()
		err := w.publishStatus(text, path, caption, opt)
		if done != nil {
			done(err)
		}
	}()
}

func (w *WA) publishStatus(text, path, caption string, opt PubOpts) error {
	if w.cli == nil || !w.cli.IsConnected() {
		return errors.New("no hay conexión con WhatsApp")
	}
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Minute)
	defer cancel()
	var msg *waE2E.Message
	if path == "" {
		text = strings.TrimSpace(text)
		if text == "" {
			return errors.New("el estado está vacío")
		}
		msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:           proto.String(text),
			BackgroundArgb: proto.Uint32(0xFF075E54),
			TextArgb:       proto.Uint32(0xFFFFFFFF),
			Font:           waE2E.ExtendedTextMessage_SYSTEM.Enum(),
		}}
	} else {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) == 0 || len(data) > 64<<20 {
			return errors.New("el archivo está vacío o pasa de 64 megas")
		}
		mt := mimeOf(path, data)
		var appInfo whatsmeow.MediaType
		switch {
		case strings.HasPrefix(mt, "image/"):
			appInfo = whatsmeow.MediaImage
		case strings.HasPrefix(mt, "video/"):
			appInfo = whatsmeow.MediaVideo
		case strings.HasPrefix(mt, "audio/"):
			appInfo = whatsmeow.MediaAudio
		default:
			return errors.New("un estado solo admite foto, vídeo o audio")
		}
		up, err := w.cli.Upload(ctx, data, appInfo)
		if err != nil {
			return errors.New("subida: " + err.Error())
		}
		switch appInfo {
		case whatsmeow.MediaImage:
			th, iw, ih := thumbJPEG(data)
			im := &waE2E.ImageMessage{
				URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
				Mimetype: proto.String(mt), FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256,
				FileLength: proto.Uint64(up.FileLength), JPEGThumbnail: th,
			}
			if iw > 0 {
				im.Width, im.Height = proto.Uint32(uint32(iw)), proto.Uint32(uint32(ih))
			}
			if caption != "" {
				im.Caption = proto.String(caption)
			}
			msg = &waE2E.Message{ImageMessage: im}
		case whatsmeow.MediaVideo:
			vm := &waE2E.VideoMessage{
				URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
				Mimetype: proto.String(mt), FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256,
				FileLength: proto.Uint64(up.FileLength),
			}
			if caption != "" {
				vm.Caption = proto.String(caption)
			}
			msg = &waE2E.Message{VideoMessage: vm}
		default:
			msg = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
				URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
				Mimetype: proto.String(mt), FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256,
				FileLength: proto.Uint64(up.FileLength), PTT: proto.Bool(false),
			}}
		}
	}
	shownText, shownCap := text, caption
	if len(opt.Mentions) > 0 {
		var ids []string
		rep := func(s string) string {
			for _, m := range opt.Mentions {
				pj := w.canon(m.JID)
				tok := "@" + m.Name
				if strings.Contains(s, tok) {
					s = strings.ReplaceAll(s, tok, "@"+pj.User)
					ids = append(ids, pj.String())
				}
			}
			return s
		}
		ci := &waE2E.ContextInfo{}
		switch {
		case msg.GetExtendedTextMessage() != nil:
			msg.ExtendedTextMessage.Text = proto.String(rep(msg.ExtendedTextMessage.GetText()))
			msg.ExtendedTextMessage.ContextInfo = ci
		case msg.GetImageMessage() != nil && caption != "":
			msg.ImageMessage.Caption = proto.String(rep(caption))
			msg.ImageMessage.ContextInfo = ci
		case msg.GetVideoMessage() != nil && caption != "":
			msg.VideoMessage.Caption = proto.String(rep(caption))
			msg.VideoMessage.ContextInfo = ci
		}
		ci.MentionedJID = ids
	}
	if opt.Audience != nil {
		pubMuGlobal.Lock()
		defer pubMuGlobal.Unlock()
		w.cli.SetStatusRecipients(opt.Audience)
		defer w.cli.SetStatusRecipients(nil)
	}
	id := w.cli.GenerateMessageID()
	if _, err := w.cli.SendMessage(ctx, statusJID, msg, whatsmeow.SendRequestExtra{ID: id}); err != nil {
		return errors.New("envío: " + err.Error())
	}
	text, caption = shownText, shownCap
	kind, t := "text", text
	switch {
	case msg.GetImageMessage() != nil:
		kind, t = "image", caption
	case msg.GetVideoMessage() != nil:
		kind, t = "video", caption
	case msg.GetAudioMessage() != nil:
		kind, t = "audio", ""
	}
	me := ""
	if w.cli.Store.ID != nil {
		me = w.cli.Store.ID.ToNonAD().String()
	}
	w.db.Exec(`INSERT OR IGNORE INTO statuses(id,sender,name,ts,kind,text,seen,mine) VALUES(?,?,?,?,?,?,1,1)`, id, me, "Tú", time.Now().Unix(), kind, t)
	if kind != "text" && path != "" {
		w.db.Exec(`INSERT OR REPLACE INTO media(chat,id,kind,name,path) VALUES(?,?,?,?,?)`, statusJID.String(), id, kind, filepath.Base(path), path)
	}
	return nil
}

// ---- own statuses: viewers and delete ----

func (w *WA) initViewDB() {
	w.db.Exec(`CREATE TABLE IF NOT EXISTS svw(id TEXT NOT NULL, viewer TEXT NOT NULL, ts INTEGER NOT NULL, PRIMARY KEY(id, viewer))`)
}

// handleStatusView stores who opened one of our statuses (read receipts that arrive while connected).
func (w *WA) handleStatusView(e *events.Receipt) {
	defer recovered("vista de estado")
	if e.Type != types.ReceiptTypeRead && e.Type != types.ReceiptTypePlayed {
		return
	}
	viewer := w.canon(e.Sender)
	if viewer.IsEmpty() {
		return
	}
	for _, id := range e.MessageIDs {
		var mine int
		if w.db.QueryRow(`SELECT mine FROM statuses WHERE id=?`, id).Scan(&mine) != nil || mine != 1 {
			continue
		}
		res, err := w.db.Exec(`INSERT OR IGNORE INTO svw(id,viewer,ts) VALUES(?,?,?)`, id, viewer.String(), e.Timestamp.Unix())
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 && w.OnStatusView != nil {
			w.OnStatusView(w.viewerName(viewer.String()))
		}
	}
}

func (w *WA) viewerName(j string) string {
	pj, err := types.ParseJID(j)
	if err != nil {
		return j
	}
	if n := w.contactName(pj); n != "" {
		return n
	}
	return "+" + pj.User
}

type viewRow struct {
	Name string
	TS   int64
}

// StatusViewers lists who has seen one of our statuses, in order of viewing.
func (w *WA) StatusViewers(id string) []viewRow {
	rs, err := w.db.Query(`SELECT viewer,ts FROM svw WHERE id=? ORDER BY ts`, id)
	if err != nil {
		return nil
	}
	type v struct {
		j  string
		ts int64
	}
	var raw []v
	for rs.Next() {
		var x v
		rs.Scan(&x.j, &x.ts)
		raw = append(raw, x)
	}
	rs.Close()
	out := make([]viewRow, 0, len(raw))
	for _, x := range raw {
		out = append(out, viewRow{Name: w.viewerName(x.j), TS: x.ts})
	}
	return out
}

func (w *WA) StatusViewCount(id string) int {
	var n int
	w.db.QueryRow(`SELECT COUNT(*) FROM svw WHERE id=?`, id).Scan(&n)
	return n
}

// MyStatuses returns our statuses of the last 24 hours, newest first.
func (w *WA) MyStatuses() []statusRow {
	var out []statusRow
	for _, r := range w.StatusList() {
		if r.Mine {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS > out[j].TS })
	return out
}

// DeleteStatus revokes one of our statuses for everyone. If WhatsApp refuses, the error is returned
// and the status is kept, so the list never claims it is gone when it is not.
func (w *WA) DeleteStatus(id string) error {
	if w.cli == nil || !w.cli.IsConnected() {
		return errors.New("no hay conexión con WhatsApp")
	}
	ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
	defer cancel()
	if _, err := w.cli.SendMessage(ctx, statusJID, w.cli.BuildRevoke(statusJID, types.EmptyJID, id)); err != nil {
		return err
	}
	w.db.Exec(`DELETE FROM statuses WHERE id=?`, id)
	w.db.Exec(`DELETE FROM svw WHERE id=?`, id)
	w.db.Exec(`DELETE FROM media WHERE id=? AND chat=?`, id, statusJID.String())
	return nil
}

// LocalRemoveStatus removes a status from this list only.
func (w *WA) LocalRemoveStatus(id string) {
	w.db.Exec(`DELETE FROM statuses WHERE id=?`, id)
	w.db.Exec(`DELETE FROM svw WHERE id=?`, id)
}

func short(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// PubOpts are the optional audience and mentions of one status.
type PubOpts struct {
	Audience []types.JID // nil = the account's own status privacy setting
	Mentions []Contact
}

type Contact struct {
	JID  types.JID
	Name string
}

var pubMuGlobal sync.Mutex

// StatusContacts lists the address-book contacts that statuses are sent to, sorted by name.
func (w *WA) StatusContacts() []Contact {
	if w.cli == nil || w.cli.Store.Contacts == nil {
		return nil
	}
	all, err := w.cli.Store.Contacts.GetAllContacts(w.ctx)
	if err != nil {
		return nil
	}
	own := types.EmptyJID
	if w.cli.Store.ID != nil {
		own = w.cli.Store.ID.ToNonAD()
	}
	var out []Contact
	for j, c := range all {
		if c.FullName == "" || j.User == own.User || j.Server == types.GroupServer {
			continue
		}
		out = append(out, Contact{JID: j, Name: c.FullName})
	}
	sort.Slice(out, func(a, b int) bool { return fold(out[a].Name) < fold(out[b].Name) })
	return out
}
