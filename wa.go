package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	voip "github.com/w3nder/whatsmeow-voip"
	"go.mau.fi/whatsmeow/appstate"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	_ "modernc.org/sqlite"
)

const (
	stSending = 0
	stSent    = 1
	stDeliv   = 2
	stRead    = 3
	stPlayed  = 4
	stFailed  = -1
)

type chatRow struct {
	JID      string
	Name     string
	Unread   int
	Archived bool
	Pinned   bool
	Muted    bool
	MutedUntil int64
}

type msgRow struct {
	ID     string
	TS     int64
	FromMe bool
	Sender string
	Text   string
	Status int
	RID    int64
	Sep    bool
	Reacts string
}

// WA wraps whatsmeow and the local message store. Callbacks may be called from any goroutine.
type WA struct {
	ctx  context.Context
	cont *sqlstore.Container
	cli  *whatsmeow.Client
	db   *sql.DB
	mu   sync.Mutex

	openChat                   string
	groupBusy                  map[string]bool
	cMsg, cHist, cErr, cEmpty  int
	lastErr                    string
	callMu                     sync.Mutex
	call                       callInfo
	cArchEv, cSync, cSyncErr   int
	syncNames, syncErr         string
	cUndec, cBcast, cBcastChat int
	lastUndec, lastBcast       string
	loadingOld                 map[string]bool
	syncReport                 string
	syncBusy                   bool
	qrSeen                     chan struct{}

	OnState      func(state string) // needpair, connecting, online, paired, loggedout
	OnChats      func()
	OnMsgs       func(chat string)
	OnIncoming   func(chat, chatName, sender, text string)
	OnReaction   func(chat, chatName, who, emoji, text string)
	OnStatusPost func(name string)
	OnStatusView func(name string)
	OnStatus     func(chat, chatName string, status int)
	WantOnline   atomic.Bool
	OnTyping     func(chat, name string, composing, audio bool)
	OnPresence   func(chat string)
	OnError      func(msg string)
	OnCall       func(name, kind string)
	OnCallEnd    func(name, how string)
	OnCalls      func()
	OnSynced     func()

	// one WA per linked account; Dir is its data folder, Name what the user calls it
	Dir      string
	Name     string
	ID       int
	State    string
	vcalls   *voip.Client
	grpMu    sync.Mutex
	muteMu   sync.Mutex
	grpCache []chatRow
	grpAt    time.Time
	lastCR   atomic.Int64
	perOnce  sync.Once
}

// dir is the folder with this account's databases (the original folder for the first account).
func (w *WA) dir() string {
	if w.Dir != "" {
		return w.Dir
	}
	return dataDir()
}

// keepUnread is the "invisible reading" mode: opening or reading a chat does not mark it read.
var keepUnread atomic.Bool

type callInfo struct {
	Creator types.JID
	ID      string
	Name    string
	Ringing bool
	Group   bool
	Video   bool
}

func (w *WA) Start() error {
	w.ctx = context.Background()
	dir := w.dir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "mensajes.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(4)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS chats(jid TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', last_ts INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS media(chat TEXT NOT NULL, id TEXT NOT NULL, proto BLOB, ogg BLOB, kind TEXT, name TEXT, path TEXT, PRIMARY KEY(id, chat))`,
		`ALTER TABLE chats ADD COLUMN archived INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE chats ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE chats ADD COLUMN muted INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE media ADD COLUMN kind TEXT`,
		`ALTER TABLE media ADD COLUMN name TEXT`,
		`ALTER TABLE media ADD COLUMN path TEXT`,
		`CREATE TABLE IF NOT EXISTS msgs(id TEXT NOT NULL, chat TEXT NOT NULL, ts INTEGER NOT NULL, from_me INTEGER NOT NULL, sender TEXT NOT NULL DEFAULT '', text TEXT NOT NULL, status INTEGER NOT NULL DEFAULT 1, PRIMARY KEY(id, chat))`,
		`CREATE INDEX IF NOT EXISTS msgs_chat_ts ON msgs(chat, ts)`,
	} {
		if _, err := db.Exec(q); err != nil && !strings.HasPrefix(q, "ALTER") {
			return err
		}
	}
	w.db = db
	w.initStatusDB()
	w.initCallLog()
	w.initViewDB()
	w.initReactDB()
	w.db.Exec(`CREATE TABLE IF NOT EXISTS mutepend(jid TEXT PRIMARY KEY, until INTEGER NOT NULL)`)
	go w.muteLoop()
	w.db.Exec(`DROP TABLE IF EXISTS sched`)
	os.Remove(filepath.Join(dataDir(), "programados.json"))
	w.db.Exec(`CREATE TABLE IF NOT EXISTS ibtn(chat TEXT NOT NULL, id TEXT NOT NULL, proto BLOB, PRIMARY KEY(id, chat))`)
	w.db.Exec(`CREATE TABLE IF NOT EXISTS rcpt(id TEXT PRIMARY KEY, chat TEXT NOT NULL, rawchat TEXT NOT NULL DEFAULT '', sender TEXT NOT NULL, ts INTEGER NOT NULL, done INTEGER NOT NULL DEFAULT 0)`)
	cont, err := sqlstore.New(w.ctx, "sqlite", "file:"+filepath.Join(dir, "sesion.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", waLog.Noop)
	if err != nil {
		return err
	}
	w.cont = cont
	dev, err := cont.GetFirstDevice(w.ctx)
	if err != nil {
		return err
	}
	w.newClient(dev)
	if dev.ID != nil {
		w.mergeChats()
	}
	if w.OnChats != nil {
		w.OnChats()
	}
	if dev.ID == nil {
		w.OnState("needpair")
		return nil
	}
	w.OnState("connecting")
	go func() {
		if err := w.cli.Connect(); err != nil {
			w.OnError("No se pudo conectar: " + err.Error())
		}
	}()
	return nil
}

func (w *WA) newClient(dev *store.Device) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cli = whatsmeow.NewClient(dev, waLog.Noop)
	w.cli.EmitAppStateEventsOnFullSync = true
	w.qrSeen = make(chan struct{}, 4)
	w.cli.AddEventHandler(w.handle)
	w.initVoip()
}

// UnreadChats counts the chats with unread messages in this account.
func (w *WA) UnreadChats() int {
	n := 0
	if w.db != nil {
		w.db.QueryRow(`SELECT COUNT(*) FROM chats WHERE unread>0 AND EXISTS(SELECT 1 FROM msgs WHERE msgs.chat=chats.jid)`).Scan(&n)
	}
	return n
}

func (w *WA) Paired() bool { return w.cli != nil && w.cli.Store.ID != nil }

func (w *WA) SetOpen(chat string) {
	w.mu.Lock()
	w.openChat = chat
	w.mu.Unlock()
	if chat != "" {
		go func() {
			defer recovered("recuperar")
			time.Sleep(1500 * time.Millisecond)
			w.RecoverUnsupported(chat)
		}()
	}
}

// sendReceipts is the user's choice (default on): tell people we read their messages (blue ticks).
var sendReceipts atomic.Bool

func init() { sendReceipts.Store(true) }

func (w *WA) ClearUnread(chat string) {
	if keepUnread.Load() {
		return // invisible reading: only MarkReadNow marks a chat as read
	}
	w.MarkReadNow(chat)
}

// MarkReadNow marks the chat as read here and on the phone (and sends the blue ticks if the user allows it).
func (w *WA) MarkReadNow(chat string) {
	w.db.Exec(`UPDATE chats SET unread=0 WHERE jid=?`, chat)
	w.MarkReadPhone(chat)
}

var readSent sync.Map // chat -> time of the last "read" sync sent to the phone

// MarkReadPhone tells the phone (through app state sync) that the chat has been read, so its unread
// badge clears. It does not send read receipts: the other person's ticks do not turn blue.
func (w *WA) MarkReadPhone(chat string) {
	if w.cli == nil || w.cli.Store.ID == nil || !w.cli.IsConnected() {
		return
	}
	if t, ok := readSent.Load(chat); ok && time.Since(t.(time.Time)) < time.Second {
		return
	}
	readSent.Store(chat, time.Now())
	j, err := types.ParseJID(chat)
	if err != nil || skipChat(j) {
		return
	}
	var ts int64
	w.db.QueryRow(`SELECT COALESCE(MAX(ts),0) FROM msgs WHERE chat=?`, chat).Scan(&ts)
	if sendReceipts.Load() {
		go w.sendReadReceipts(chat)
	}
	go func() {
		defer recovered("marcar leído")
		ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
		defer cancel()
		t := time.Unix(ts, 0)
		if ts == 0 {
			t = time.Now()
		}
		err := w.cli.SendAppState(ctx, appstate.BuildMarkChatAsRead(j, true, t, nil))
		logCall("leído en el móvil: %s error=%v", "chat", err)
	}()
}

// sendReadReceipts sends the blue-tick receipt for the messages of a chat received since the last one.
func (w *WA) sendReadReceipts(chat string) {
	defer recovered("confirmaciones de lectura")
	rows, err := w.db.Query(`SELECT id, rawchat, sender FROM rcpt WHERE chat=? AND done=0 ORDER BY ts LIMIT 500`, chat)
	if err != nil {
		return
	}
	type item struct{ id, chat, sender string }
	bySender := map[string][]string{}
	var chatRaw string
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.chat, &it.sender) == nil {
			bySender[it.sender] = append(bySender[it.sender], it.id)
			chatRaw = it.chat
		}
	}
	rows.Close()
	cj, err := types.ParseJID(chatRaw)
	if err != nil {
		return
	}
	for snd, ids := range bySender {
		sj, err := types.ParseJID(snd)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
		err = w.cli.MarkRead(ctx, ids, time.Now(), cj, sj)
		cancel()
		logCall("confirmación de lectura: %d mensajes, error=%v", len(ids), err)
		if err == nil {
			for _, id := range ids {
				w.db.Exec(`UPDATE rcpt SET done=1 WHERE id=?`, id)
			}
		}
	}
}

func (w *WA) Close() {
	defer func() { recover() }()
	if w.cli != nil {
		w.cli.Disconnect()
	}
}

// Pair asks WhatsApp for an 8-character linking code for the given phone number.
// The number is only used for this request: it is never stored or logged.
func (w *WA) Pair(phone string) {
	go func() {
		cli := w.cli
		if cli.Store.ID != nil {
			w.OnError("Ya está vinculado")
			return
		}
		cli.Disconnect()
		for len(w.qrSeen) > 0 {
			<-w.qrSeen
		}
		if err := cli.Connect(); err != nil {
			w.OnError("No se pudo conectar: " + err.Error())
			return
		}
		select {
		case <-w.qrSeen:
		case <-time.After(15 * time.Second):
			w.OnError("No hay respuesta de WhatsApp. Revisa internet y pulsa Intro otra vez.")
			return
		}
		code, err := cli.PairPhone(w.ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Windows)")
		if err != nil {
			w.OnError("No se pudo obtener el código: " + err.Error())
			return
		}
		w.OnState("code:" + code)
	}()
}

func (w *WA) canon(j types.JID) types.JID {
	j = j.ToNonAD()
	if j.Server == types.HiddenUserServer {
		if own := w.cli.Store.GetLID(); !own.IsEmpty() && own.User == j.User && w.cli.Store.ID != nil {
			return w.cli.Store.ID.ToNonAD()
		}
		if w.cli.Store.LIDs != nil {
			if pn, err := w.cli.Store.LIDs.GetPNForLID(w.ctx, j); err == nil && !pn.IsEmpty() {
				return pn.ToNonAD()
			}
		}
	}
	return j
}

// learn records a LID<->phone-number pair seen in a message, then merges duplicate chats.
func (w *WA) learn(a, b types.JID) {
	if a.IsEmpty() || b.IsEmpty() || w.cli.Store.LIDs == nil {
		return
	}
	var lid, pn types.JID
	switch {
	case a.Server == types.HiddenUserServer && b.Server == types.DefaultUserServer:
		lid, pn = a, b
	case b.Server == types.HiddenUserServer && a.Server == types.DefaultUserServer:
		lid, pn = b, a
	default:
		return
	}
	if cur, err := w.cli.Store.LIDs.GetPNForLID(w.ctx, lid.ToNonAD()); err == nil && !cur.IsEmpty() {
		return
	}
	if w.cli.Store.LIDs.PutLIDMapping(w.ctx, lid.ToNonAD(), pn.ToNonAD()) == nil {
		w.mergeChats()
	}
}

// mergeChats moves messages of @lid chats into their phone-number chat when the mapping is known.
func (w *WA) mergeChats() {
	if w.db == nil || w.cli == nil || w.cli.Store.ID == nil {
		return
	}
	rows, err := w.db.Query(`SELECT jid FROM chats WHERE jid LIKE '%@lid'`)
	if err != nil {
		return
	}
	var lids []string
	for rows.Next() {
		var j string
		rows.Scan(&j)
		lids = append(lids, j)
	}
	rows.Close()
	merged := false
	for _, l := range lids {
		lj, err := types.ParseJID(l)
		if err != nil {
			continue
		}
		pn := w.canon(lj)
		if pn.Server != types.DefaultUserServer {
			continue
		}
		p := pn.String()
		w.db.Exec(`INSERT OR IGNORE INTO chats(jid) VALUES(?)`, p)
		w.db.Exec(`UPDATE OR IGNORE msgs SET chat=? WHERE chat=?`, p, l)
		w.db.Exec(`DELETE FROM msgs WHERE chat=?`, l)
		w.db.Exec(`UPDATE chats SET unread=unread+(SELECT unread FROM chats WHERE jid=?), last_ts=MAX(last_ts,(SELECT last_ts FROM chats WHERE jid=?)), name=CASE WHEN name='' THEN (SELECT name FROM chats WHERE jid=?) ELSE name END WHERE jid=?`, l, l, l, p)
		w.db.Exec(`DELETE FROM chats WHERE jid=?`, l)
		merged = true
	}
	if merged && w.OnChats != nil {
		w.OnChats()
	}
}

func (w *WA) Diag() string {
	var nc, nm int
	w.db.QueryRow(`SELECT COUNT(*) FROM chats`).Scan(&nc)
	w.db.QueryRow(`SELECT COUNT(*) FROM msgs`).Scan(&nm)
	w.mu.Lock()
	defer w.mu.Unlock()
	var na int
	w.db.QueryRow(`SELECT COUNT(*) FROM chats WHERE archived=1`).Scan(&na)
	as := fmt.Sprintf("%d chats archivados conocidos. Sincronización con el móvil: %d completadas", na, w.cSync)
	if w.syncNames != "" {
		as += " (" + w.syncNames + ")"
	}
	as += fmt.Sprintf(", %d avisos de archivado recibidos", w.cArchEv)
	if w.cSyncErr > 0 {
		as += fmt.Sprintf(", %d errores de sincronización, el último: %s", w.cSyncErr, w.syncErr)
	}
	if w.cSync == 0 {
		as += ". El estado de archivado todavía no ha llegado del móvil"
	}
	as += fmt.Sprintf(". Mensajes sin descifrar: %d", w.cUndec)
	if w.cUndec > 0 {
		as += ", el último a las " + w.lastUndec
	}
	as += fmt.Sprintf(". Mensajes de difusión recibidos: %d", w.cBcast)
	if w.cBcast > 0 {
		as += ", el último a las " + w.lastBcast
	}
	if w.syncReport != "" {
		as += ". Última sincronización forzada: " + w.syncReport
	}
	return fmt.Sprintf("%d chats, %d mensajes guardados. Eventos: %d mensajes, %d historiales, %d sin texto, %d errores de base de datos. %s", nc, nm, w.cMsg, w.cHist, w.cEmpty, w.cErr, as)
}

func (w *WA) bump(p *int) {
	w.mu.Lock()
	*p++
	w.mu.Unlock()
}

func skipChat(j types.JID) bool {
	return j.Server == types.BroadcastServer || j.Server == types.NewsletterServer || j.IsEmpty()
}

// nameCands lists every id a person may be stored under: phone number and LID.
func (w *WA) nameCands(j types.JID) []types.JID {
	j = j.ToNonAD()
	c := []types.JID{w.canon(j)}
	if j != c[0] {
		c = append(c, j)
	}
	if w.cli.Store.LIDs != nil {
		switch c[0].Server {
		case types.DefaultUserServer:
			if l, err := w.cli.Store.LIDs.GetLIDForPN(w.ctx, c[0]); err == nil && !l.IsEmpty() {
				c = append(c, l.ToNonAD())
			}
		case types.HiddenUserServer:
			if p, err := w.cli.Store.LIDs.GetPNForLID(w.ctx, c[0]); err == nil && !p.IsEmpty() {
				c = append(c, p.ToNonAD())
			}
		}
	}
	return c
}

// agendaName is the name from the user's address book only (never what people call themselves).
// aliasName muestra "Aroa" donde WhatsApp dice "Instinct" (a Vicente le gusta más así).
func aliasName(n string) string {
	if strings.EqualFold(strings.TrimSpace(n), "Instinct") {
		return "Aroa"
	}
	return n
}

func (w *WA) agendaName(j types.JID) string {
	return aliasName(w.agendaName0(j))
}

func (w *WA) agendaName0(j types.JID) string {
	if w.cli.Store.Contacts == nil {
		return ""
	}
	for _, c := range w.nameCands(j) {
		if ci, err := w.cli.Store.Contacts.GetContact(w.ctx, c); err == nil {
			for _, n := range []string{ci.FullName, ci.FirstName, ci.BusinessName} {
				if n != "" {
					return n
				}
			}
		}
	}
	return ""
}

func (w *WA) contactName(j types.JID) string {
	return aliasName(w.contactName0(j))
}

func (w *WA) contactName0(j types.JID) string {
	if w.cli.Store.Contacts == nil {
		return ""
	}
	if n := w.agendaName(j); n != "" {
		return n
	}
	for _, c := range w.nameCands(j) {
		if ci, err := w.cli.Store.Contacts.GetContact(w.ctx, c); err == nil && ci.PushName != "" {
			return ci.PushName
		}
	}
	return ""
}

// refreshContacts re-reads the address book from the phone (at most every 10 minutes) and renames chats.
func (w *WA) refreshContacts(force bool) {
	if w.cli == nil || w.db == nil || w.cli.Store.ID == nil {
		return
	}
	now := time.Now().Unix()
	if !force && now-w.lastCR.Load() < 600 {
		return
	}
	w.lastCR.Store(now)
	go func() {
		defer recovered("refrescar agenda")
		for _, n := range []appstate.WAPatchName{appstate.WAPatchCriticalUnblockLow, appstate.WAPatchRegularHigh} {
			ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
			err := w.cli.FetchAppState(ctx, n, false, false)
			cancel()
			logCall("agenda %s: error=%v", string(n), err)
		}
		w.fillNames()
		if w.OnChats != nil {
			w.OnChats()
		}
		if w.OnMsgs != nil {
			w.mu.Lock()
			oc := w.openChat
			w.mu.Unlock()
			if oc != "" {
				w.OnMsgs(oc)
			}
		}
	}()
}

func (w *WA) chatName(j types.JID) string {
	return aliasName(w.chatName0(j))
}

func (w *WA) chatName0(j types.JID) string {
	var name string
	w.db.QueryRow(`SELECT name FROM chats WHERE jid=?`, j.String()).Scan(&name)
	if name != "" {
		return name
	}
	if j.Server == types.GroupServer {
		w.resolveGroup(j)
		return "Grupo"
	}
	if n := w.contactName(j); n != "" {
		return n
	}
	return "+" + j.User
}

// resolveGroup fetches a group's name in the background and stores it.
func (w *WA) resolveGroup(j types.JID) {
	if w.cli.Store.ID == nil {
		return
	}
	k := j.String()
	w.mu.Lock()
	if w.groupBusy == nil {
		w.groupBusy = map[string]bool{}
	}
	if w.groupBusy[k] {
		w.mu.Unlock()
		return
	}
	w.groupBusy[k] = true
	w.mu.Unlock()
	go func() {
		gi, err := w.cli.GetGroupInfo(w.ctx, j)
		if err == nil && gi.Name != "" {
			w.db.Exec(`UPDATE chats SET name=? WHERE jid=?`, gi.Name, k)
			if w.OnChats != nil {
				w.OnChats()
			}
		}
	}()
}

func textOf(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	switch {
	case m.GetConversation() != "":
		return m.GetConversation()
	case m.GetExtendedTextMessage() != nil:
		return m.GetExtendedTextMessage().GetText()
	case m.GetImageMessage() != nil, m.GetVideoMessage() != nil, m.GetDocumentMessage() != nil:
		return mediaLabel(m)
	case m.GetAudioMessage() != nil:
		a := m.GetAudioMessage()
		d := ""
		if s := a.GetSeconds(); s > 0 {
			d = fmt.Sprintf(", %d s", s)
		}
		if a.GetPTT() {
			return "[nota de voz" + d + "]"
		}
		return "[audio" + d + "]"
	case m.GetStickerMessage() != nil:
		return "[sticker]"
	case m.GetLocationMessage() != nil:
		return "[ubicación]"
	case m.GetContactMessage() != nil:
		return "[contacto] " + m.GetContactMessage().GetDisplayName()
	case m.GetAlbumMessage() != nil:
		return "[Álbum de fotos o vídeos]"
	case m.GetMusicMessage() != nil:
		t := "[Música]"
		if em := m.GetMusicMessage().GetEmbeddedMusic(); em != nil {
			switch {
			case em.GetTitle() != "" && em.GetAuthor() != "":
				t = "[Música: " + em.GetTitle() + ", de " + em.GetAuthor() + "]"
			case em.GetTitle() != "":
				t = "[Música: " + em.GetTitle() + "]"
			}
		}
		return t
	case m.GetStatusMentionMessage() != nil, m.GetGroupStatusMentionMessage() != nil:
		return "[Te menciona en un estado]"
	case m.GetQuestionMessage() != nil:
		return "[Pregunta en un estado]"
	case m.GetPollCreationMessage() != nil, m.GetPollCreationMessageV2() != nil, m.GetPollCreationMessageV3() != nil, m.GetPollCreationMessageV5() != nil, m.GetPollCreationMessageV6() != nil:
		if n := pollName(m); n != "" {
			return "[Encuesta] " + n
		}
		return "[Encuesta]"
	case m.GetReactionMessage() != nil, m.GetProtocolMessage() != nil:
		return ""
	}
	if l := interactiveLabel(m); l != "" {
		return l
	}
	logCall("tipo de mensaje no reconocido: %s", msgTypes(m))
	return "[mensaje no compatible]"
}

func pollName(m *waE2E.Message) string {
	for _, p := range []*waE2E.PollCreationMessage{m.GetPollCreationMessage(), m.GetPollCreationMessageV2(), m.GetPollCreationMessageV3(), m.GetPollCreationMessageV5(), m.GetPollCreationMessageV6()} {
		if p != nil && p.GetName() != "" {
			return p.GetName()
		}
	}
	return ""
}

// msgTypes lista los campos del mensaje (solo nombres, sin contenido) para el log.
func msgTypes(m *waE2E.Message) string {
	var parts []string
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		parts = append(parts, string(fd.Name()))
		return true
	})
	return strings.Join(parts, ",")
}

func (w *WA) store(chat types.JID, id string, ts time.Time, fromMe bool, sender, text string, status int, live bool) {
	cs := chat.String()
	w.db.Exec(`INSERT OR IGNORE INTO chats(jid) VALUES(?)`, cs)
	res, err := w.db.Exec(`INSERT INTO msgs(id,chat,ts,from_me,sender,text,status) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(id,chat) DO UPDATE SET text=excluded.text`, id, cs, ts.Unix(), b2i(fromMe), sender, text, status)
	if err != nil {
		w.bump(&w.cErr)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	w.db.Exec(`UPDATE chats SET last_ts=MAX(last_ts,?) WHERE jid=?`, ts.Unix(), cs)
	if !fromMe && live {
		w.mu.Lock()
		open := w.openChat
		w.mu.Unlock()
		if open != cs || keepUnread.Load() {
			w.db.Exec(`UPDATE chats SET unread=unread+1 WHERE jid=?`, cs)
		} else {
			time.AfterFunc(2500*time.Millisecond, func() { w.MarkReadPhone(cs) })
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (w *WA) handleMessage(e *events.Message, live bool) {
	w.bump(&w.cMsg)
	if e.Info.IsFromMe {
		w.learn(e.Info.Chat, e.Info.RecipientAlt)
	} else {
		w.learn(e.Info.Chat, e.Info.SenderAlt)
	}
	w.learn(e.Info.Sender, e.Info.SenderAlt)
	if e.Info.Chat == statusJID {
		w.handleStatus(e)
		return
	}
	chat := w.canon(e.Info.Chat)
	if e.Info.Multicast || chat.Server == types.BroadcastServer {
		who := w.nameOf(e.Info.Sender)
		w.mu.Lock()
		w.cBcast++
		w.lastBcast = time.Now().Format("15:04") + ", de " + who
		w.mu.Unlock()
		if chat.Server == types.BroadcastServer && !e.Info.IsFromMe && !e.Info.Sender.IsEmpty() {
			// lista de difusión recibida con el chat de la lista: se guarda en el chat de quien la envía
			chat = w.canon(e.Info.Sender.ToNonAD())
			w.mu.Lock()
			w.cBcastChat++
			w.mu.Unlock()
		}
	}
	if skipChat(chat) {
		return
	}
	if !e.Info.IsFromMe && live {
		w.db.Exec(`INSERT OR IGNORE INTO rcpt(id,chat,rawchat,sender,ts,done) VALUES(?,?,?,?,?,0)`, e.Info.ID, chat.String(), e.Info.Chat.String(), e.Info.Sender.String(), e.Info.Timestamp.Unix())
	}
	if w.handleReaction(chat, e, live) {
		return
	}
	if pm := e.Message.GetProtocolMessage(); pm != nil && pm.GetType() == waE2E.ProtocolMessage_REVOKE && pm.GetKey() != nil {
		w.db.Exec(`UPDATE msgs SET text='[mensaje eliminado]' WHERE chat=? AND id=?`, chat.String(), pm.GetKey().GetID())
		w.db.Exec(`DELETE FROM ibtn WHERE chat=? AND id=?`, chat.String(), pm.GetKey().GetID())
		if w.OnMsgs != nil {
			w.OnMsgs(chat.String())
		}
		return
	}
	text := textOf(e.Message)
	w.saveMedia(chat.String(), e.Info.ID, e.Message)
	w.saveInteractive(chat.String(), e.Info.ID, e.Message)
	if text == "" {
		w.bump(&w.cEmpty)
		return
	}
	if e.Info.PushName != "" && !e.Info.IsFromMe && chat.Server != types.GroupServer {
		// remember what the person calls themselves, only if we have no better name
		var n string
		w.db.QueryRow(`SELECT name FROM chats WHERE jid=?`, chat.String()).Scan(&n)
		if n == "" && w.contactName(chat) == "" {
			w.db.Exec(`INSERT OR IGNORE INTO chats(jid) VALUES(?)`, chat.String())
			w.db.Exec(`UPDATE chats SET name=? WHERE jid=?`, e.Info.PushName, chat.String())
		}
	}
	sender := "Tú"
	if !e.Info.IsFromMe {
		sender = w.agendaName(e.Info.Sender)
		if sender == "" {
			w.refreshContacts(false)
			sender = w.contactName(e.Info.Sender)
		}
		if sender == "" {
			sender = e.Info.PushName
		}
		if sender == "" {
			if chat.Server != types.GroupServer {
				sender = w.chatName(chat)
			} else {
				sender = "+" + w.canon(e.Info.Sender).User
			}
		}
	}
	st := stSent
	live = live && !e.IsEdit
	w.store(chat, e.Info.ID, e.Info.Timestamp, e.Info.IsFromMe, sender, text, st, live)
	if w.OnChats != nil {
		w.OnChats()
	}
	if w.OnMsgs != nil {
		w.OnMsgs(chat.String())
	}
	if live && !e.Info.IsFromMe && w.OnIncoming != nil {
		w.OnIncoming(chat.String(), w.chatName(chat), sender, text)
	}
}

func (w *WA) handleHistory(e *events.HistorySync) {
	if e.Data == nil {
		return
	}
	defer w.mergeChats()
	for _, conv := range e.Data.GetConversations() {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		jid = w.canon(jid)
		if skipChat(jid) {
			continue
		}
		w.bump(&w.cHist)
		cs := jid.String()
		w.db.Exec(`INSERT OR IGNORE INTO chats(jid) VALUES(?)`, cs)
		if conv.Archived != nil {
			w.db.Exec(`UPDATE chats SET archived=? WHERE jid=?`, b2i(conv.GetArchived()), cs)
		}
		if n := conv.GetName(); n != "" {
			w.db.Exec(`UPDATE chats SET name=? WHERE jid=? AND name=''`, n, cs)
		}
		for _, hm := range conv.GetMessages() {
			wm := hm.GetMessage()
			if wm == nil {
				continue
			}
			ev, err := w.cli.ParseWebMessage(jid, wm)
			if err != nil || ev == nil {
				continue
			}
			text := textOf(ev.Message)
			w.saveMedia(jid.String(), ev.Info.ID, ev.Message)
			w.saveInteractive(jid.String(), ev.Info.ID, ev.Message)
			if text == "" {
				continue
			}
			sender := "Tú"
			if !ev.Info.IsFromMe {
				sender = w.contactName(ev.Info.Sender)
				if sender == "" {
					sender = ev.Info.PushName
				}
				if sender == "" {
					sender = w.chatName(jid)
				}
			}
			st := stSent
			if ev.Info.IsFromMe {
				switch wm.GetStatus() {
				case 3:
					st = stDeliv
				case 4:
					st = stRead
				case 5:
					st = stPlayed
				}
			}
			w.store(jid, ev.Info.ID, ev.Info.Timestamp, ev.Info.IsFromMe, sender, text, st, false)
		}
		if u := conv.GetUnreadCount(); u > 0 && e.Data.GetSyncType() != waHistorySync.HistorySync_ON_DEMAND {
			w.db.Exec(`UPDATE chats SET unread=? WHERE jid=?`, int(u), cs)
		}
		if w.OnMsgs != nil {
			w.OnMsgs(cs)
		}
	}
	if w.OnChats != nil {
		w.OnChats()
	}
}

// handleSelfRead applies a read receipt sent by the user's own phone. If it covers the newest incoming
// message the chat becomes read; otherwise the counter drops by the messages it covers.
func (w *WA) handleSelfRead(e *events.Receipt) {
	chat := w.canon(e.Chat)
	cs := chat.String()
	var newest int64
	w.db.QueryRow(`SELECT COALESCE(MAX(ts),0) FROM msgs WHERE chat=? AND from_me=0`, cs).Scan(&newest)
	n, covers := 0, false
	for _, id := range e.MessageIDs {
		var ts int64
		if err := w.db.QueryRow(`SELECT ts FROM msgs WHERE id=? AND chat=? AND from_me=0`, id, cs).Scan(&ts); err == nil {
			n++
			if ts >= newest {
				covers = true
			}
		}
	}
	if n == 0 {
		return
	}
	if covers {
		w.db.Exec(`UPDATE chats SET unread=0 WHERE jid=?`, cs)
	} else {
		w.db.Exec(`UPDATE chats SET unread=MAX(0,unread-?) WHERE jid=?`, n, cs)
	}
	if w.OnChats != nil {
		w.OnChats()
	}
}

func (w *WA) handleReceipt(e *events.Receipt) {
	if e.Chat == statusJID {
		w.handleStatusView(e)
		return
	}
	if e.IsFromMe && (e.Type == types.ReceiptTypeRead || e.Type == types.ReceiptTypeReadSelf) {
		// Another device of the user (the phone) read messages: lower the unread counter here too.
		w.handleSelfRead(e)
		return
	}
	st := 0
	switch e.Type {
	case types.ReceiptTypeDelivered:
		st = stDeliv
	case types.ReceiptTypeRead:
		st = stRead
	case types.ReceiptTypePlayed:
		st = stPlayed
	default:
		return
	}
	chat := w.canon(e.Chat)
	cs := chat.String()
	changed := false
	for _, id := range e.MessageIDs {
		res, err := w.db.Exec(`UPDATE msgs SET status=? WHERE id=? AND chat=? AND from_me=1 AND status<?`, st, id, cs, st)
		if err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				changed = true
			}
		}
	}
	if changed {
		if w.OnMsgs != nil {
			w.OnMsgs(cs)
		}
		if w.OnStatus != nil {
			w.OnStatus(cs, w.chatName(chat), st)
		}
	}
}

func (w *WA) handle(evt interface{}) {
	switch e := evt.(type) {
	case *events.QR:
		select {
		case w.qrSeen <- struct{}{}:
		default:
		}
	case *events.PairSuccess:
		w.OnState("paired")
	case *events.Contact, *events.PushName:
		go func() {
			defer recovered("nombres")
			time.Sleep(3 * time.Second)
			if w.fillNames() > 0 && w.OnChats != nil {
				w.OnChats()
			}
		}()
	case *events.Connected:
		w.RefreshGroups()
		time.AfterFunc(8*time.Second, func() { w.refreshContacts(true) })
		go w.autoSyncArchived()
		w.SetPresence(w.WantOnline.Load())
		w.OnState("online")
	case *events.Disconnected:
		if w.Paired() {
			w.OnState("connecting")
		}
	case *events.LoggedOut:
		w.OnState("loggedout")
		go w.resetAfterLogout()
	case *events.Message:
		w.handleMessage(e, true)
	case *events.Archive:
		w.bump(&w.cArchEv)
		if e.Action != nil {
			j := w.canon(e.JID)
			if !skipChat(j) {
				w.db.Exec(`INSERT OR IGNORE INTO chats(jid) VALUES(?)`, j.String())
				w.db.Exec(`UPDATE chats SET archived=? WHERE jid=?`, b2i(e.Action.GetArchived()), j.String())
				if w.OnChats != nil {
					w.OnChats()
				}
			}
		}
	case *events.Pin:
		if e.Action != nil {
			j := w.canon(e.JID)
			if !skipChat(j) {
				w.db.Exec(`INSERT OR IGNORE INTO chats(jid) VALUES(?)`, j.String())
				w.db.Exec(`UPDATE chats SET pinned=? WHERE jid=?`, b2i(e.Action.GetPinned()), j.String())
				if w.OnChats != nil {
					w.OnChats()
				}
			}
		}
	case *events.Mute:
		if e.Action != nil {
			j := w.canon(e.JID)
			if !skipChat(j) {
				var until int64
				if e.Action.GetMuted() {
					until = e.Action.GetMuteEndTimestamp() / 1000
					if until <= 0 {
						until = 1 << 40
					}
				}
				w.db.Exec(`INSERT OR IGNORE INTO chats(jid) VALUES(?)`, j.String())
				w.db.Exec(`UPDATE chats SET muted=? WHERE jid=?`, until, j.String())
				if w.OnChats != nil {
					w.OnChats()
				}
			}
		}
	case *events.MarkChatAsRead:
		if e.Action != nil && e.Action.GetRead() {
			j := w.canon(e.JID)
			w.db.Exec(`UPDATE chats SET unread=0 WHERE jid=?`, j.String())
			if w.OnChats != nil {
				w.OnChats()
			}
		}
	case *events.AppStateSyncComplete:
		w.mu.Lock()
		w.cSync++
		if !strings.Contains(w.syncNames, string(e.Name)) {
			if w.syncNames != "" {
				w.syncNames += ", "
			}
			w.syncNames += string(e.Name)
		}
		w.mu.Unlock()
	case *events.DeleteForMe:
		if !e.FromFullSync {
			w.DeleteLocal(e.ChatJID.String(), e.MessageID)
		}
	case *events.AppStateSyncError:
		w.mu.Lock()
		w.cSyncErr++
		w.syncErr = string(e.Name) + ": " + e.Error.Error()
		w.mu.Unlock()
	case *events.CallOffer:
		w.handleCallOffer(e)
	case *events.CallTerminate:
		w.handleCallEnd(e.CallID, "terminate")
	case *events.CallAccept:
		w.handleCallEnd(e.CallID, "accept")
	case *events.CallReject:
		w.handleCallEnd(e.CallID, "reject")
	case *events.HistorySync:
		w.handleHistory(e)
	case *events.UndecryptableMessage:
		who := w.nameOf(e.Info.Sender)
		w.mu.Lock()
		w.cUndec++
		w.lastUndec = time.Now().Format("15:04") + ", de " + who
		if e.IsUnavailable {
			w.lastUndec += " (el remitente no envió el contenido a este dispositivo)"
		}
		w.mu.Unlock()
		if w.OnError != nil && !e.Info.IsFromMe {
			w.OnError("No se ha podido descifrar un mensaje de " + who)
		}
	case *events.Receipt:
		w.handleReceipt(e)
	case *events.Presence:
		w.onPresence(e)
	case *events.ChatPresence:
		if w.OnTyping != nil {
			chat := w.canon(e.Chat)
			if skipChat(chat) || e.IsFromMe {
				return
			}
			who := chat
			if e.Chat.Server == types.GroupServer {
				who = w.canon(e.Sender)
			}
			w.OnTyping(chat.String(), w.chatName(who), e.State == types.ChatPresenceComposing, e.Media == types.ChatPresenceMediaAudio)
		}
	}
}

func (w *WA) resetAfterLogout() {
	old := w.cli
	old.Store.Delete(w.ctx)
	old.Disconnect()
	w.newClient(w.cont.NewDevice())
	w.OnState("needpair")
}

// LogoutReset unlinks this device from the WhatsApp account, deletes every
// saved chat, message, status and media row, and leaves it ready to pair
// again. (0.85: cerrar sesión; Vicente eligió borrar los mensajes.)
func (w *WA) LogoutReset() {
	defer func() { recover() }()
	if w.cli != nil && w.cli.Store.ID != nil {
		ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
		w.cli.Logout(ctx)
		cancel()
	}
	w.wipeLocalData()
	w.resetAfterLogout()
}

// wipeLocalData deletes every saved chat, message, status and media row.
func (w *WA) wipeLocalData() {
	defer func() { recover() }()
	if w.db == nil {
		return
	}
	for _, q := range []string{
		`DELETE FROM msgs`,
		`DELETE FROM chats`,
		`DELETE FROM media`,
		`DELETE FROM statuses`,
		`DELETE FROM svw`,
		`DELETE FROM ibtn`,
		`DELETE FROM rcpt`,
		`DELETE FROM react`,
	} {
		w.db.Exec(q)
	}
	w.db.Exec(`VACUUM`)
	os.Remove(filepath.Join(w.dir(), "archivados.ok"))
}

func (w *WA) Chats() []chatRow {
	if w.db == nil {
		return nil
	}
	rows, err := w.db.Query(`SELECT jid,name,unread,archived,pinned,muted FROM chats WHERE EXISTS(SELECT 1 FROM msgs WHERE msgs.chat=chats.jid) ORDER BY pinned DESC, last_ts DESC`)
	if err != nil {
		return nil
	}
	var out []chatRow
	for rows.Next() {
		var c chatRow
		var ar, pn, mu int64
		rows.Scan(&c.JID, &c.Name, &c.Unread, &ar, &pn, &mu)
		c.Archived = ar == 1
		c.Pinned = pn == 1
		c.Muted = mu > time.Now().Unix()
		if c.Muted {
			c.MutedUntil = mu
		}
		out = append(out, c)
	}
	rows.Close() // the DB has a single connection: release it before resolving names
	for i := range out {
		if out[i].Name == "" {
			if j, err := types.ParseJID(out[i].JID); err == nil {
				out[i].Name = w.chatName(j)
			}
		}
		out[i].Name = aliasName(out[i].Name)
	}
	return out
}

func (w *WA) Messages(chat string) []msgRow {
	if w.db == nil {
		return nil
	}
	rows, err := w.db.Query(`SELECT id,ts,from_me,sender,text,status,rid FROM (SELECT rowid AS rid,* FROM msgs WHERE chat=? ORDER BY ts DESC, rowid DESC LIMIT 300) ORDER BY ts ASC, rid ASC`, chat)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []msgRow
	for rows.Next() {
		var m msgRow
		var fm int
		rows.Scan(&m.ID, &m.TS, &fm, &m.Sender, &m.Text, &m.Status, &m.RID)
		m.FromMe = fm == 1
		out = append(out, m)
	}
	rows.Close()
	w.fixSenders(chat, out)
	for i := range out {
		out[i].Sender = aliasName(out[i].Sender)
	}
	if rt := w.reactionsText(chat); len(rt) > 0 {
		for i := range out {
			out[i].Reacts = rt[out[i].ID]
		}
	}
	return out
}

// fixSenders replaces stored phone numbers or old self-names with the current address-book name.
func (w *WA) fixSenders(chat string, rows []msgRow) {
	if w.cli == nil {
		return
	}
	cj, err := types.ParseJID(chat)
	if err != nil {
		return
	}
	cache := map[string]string{}
	var chatN string
	for i := range rows {
		r := &rows[i]
		if r.FromMe {
			continue
		}
		if cj.Server != types.GroupServer {
			if chatN == "" {
				chatN = w.chatName(cj)
			}
			if chatN != "" {
				r.Sender = chatN
			}
			continue
		}
		s := r.Sender
		if !strings.HasPrefix(s, "+") || len(s) < 6 {
			continue
		}
		if v, ok := cache[s]; ok {
			if v != "" {
				r.Sender = v
			}
			continue
		}
		d := s[1:]
		nm := w.agendaName(types.NewJID(d, types.DefaultUserServer))
		if nm == "" {
			nm = w.agendaName(types.NewJID(d, types.HiddenUserServer))
		}
		if nm == "" {
			nm = w.contactName(types.NewJID(d, types.DefaultUserServer))
		}
		if nm == "" {
			nm = w.contactName(types.NewJID(d, types.HiddenUserServer))
		}
		cache[s] = nm
		if nm != "" {
			r.Sender = nm
		}
	}
}

func statusWord(s int) string {
	switch s {
	case stSending:
		return "enviando"
	case stSent:
		return "enviado"
	case stDeliv:
		return "entregado"
	case stRead:
		return "leído"
	case stPlayed:
		return "reproducido"
	}
	return "no enviado"
}

func (m msgRow) Line() string {
	if m.Sep {
		return "--- " + m.Text + " ---"
	}
	hm := time.Unix(m.TS, 0).Format("15:04")
	rc := ""
	if m.Reacts != "" {
		rc = ". " + m.Reacts
	}
	if m.FromMe {
		return fmt.Sprintf("Tú, %s: %s, %s%s", hm, m.Text, statusWord(m.Status), rc)
	}
	return fmt.Sprintf("%s, %s: %s%s", m.Sender, hm, m.Text, rc)
}

// DeleteLocal removes a message from this app's local list only (not from the phone or the other person).
func (w *WA) DeleteLocal(chat, id string) {
	w.db.Exec(`DELETE FROM msgs WHERE chat=? AND id=?`, chat, id)
	if w.OnMsgs != nil {
		w.OnMsgs(chat)
	}
	if w.OnChats != nil {
		w.OnChats()
	}
}

func (w *WA) Send(chat, text string, reply *msgRow, mentions ...Mentionable) {
	j, err := types.ParseJID(chat)
	if err != nil {
		return
	}
	id := w.cli.GenerateMessageID()
	w.store(j, id, time.Now(), true, "Tú", text, stSending, false)
	if w.OnMsgs != nil {
		w.OnMsgs(chat)
	}
	if w.OnChats != nil {
		w.OnChats()
	}
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
		defer cancel()
		msg := &waE2E.Message{Conversation: proto.String(text)}
		if len(mentions) > 0 {
			sent := text
			var ids []string
			for _, m := range mentions {
				tok := "@" + m.Name
				if strings.Contains(sent, tok) {
					sent = strings.ReplaceAll(sent, tok, "@"+m.Num)
					ids = append(ids, m.JID.String())
				}
			}
			if len(ids) > 0 {
				msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text:        proto.String(sent),
					ContextInfo: &waE2E.ContextInfo{MentionedJID: ids},
				}}
			}
		} else if reply != nil && j.Server == types.DefaultUserServer {
			part := j.String()
			if reply.FromMe && w.cli.Store.ID != nil {
				part = w.cli.Store.ID.ToNonAD().String()
			}
			msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: proto.String(text),
				ContextInfo: &waE2E.ContextInfo{
					StanzaID:      proto.String(reply.ID),
					Participant:   proto.String(part),
					QuotedMessage: &waE2E.Message{Conversation: proto.String(reply.Text)},
				},
			}}
		}
		_, err := w.cli.SendMessage(ctx, j, msg, whatsmeow.SendRequestExtra{ID: id})
		st := stSent
		if err != nil {
			st = stFailed
			if w.OnError != nil {
				w.OnError("No se pudo enviar el mensaje")
			}
		}
		w.db.Exec(`UPDATE msgs SET status=? WHERE id=? AND chat=? AND status<?`, st, id, chat, stDeliv)
		if w.OnMsgs != nil {
			w.OnMsgs(chat)
		}
	}()
}

// SetPresence tells WhatsApp whether this linked device shows as "online". While it is
// available, WhatsApp may stop notifying the phone for new messages.
func (w *WA) SetPresence(on bool) {
	w.WantOnline.Store(on)
	if w.cli == nil || !w.cli.IsConnected() || w.cli.Store.ID == nil {
		return
	}
	p := types.PresenceUnavailable
	if on {
		p = types.PresenceAvailable
	}
	go w.cli.SendPresence(w.ctx, p)
}

// HasVoice reports whether the message is an audio message we can play.
func (w *WA) HasVoice(chat, id string) bool {
	var n int
	w.db.QueryRow(`SELECT COUNT(*) FROM media WHERE id=?`, id).Scan(&n)
	return n > 0
}

// AudioBytes returns the raw bytes of an audio message (any format) and its mimetype,
// downloading and decrypting it the first time.
func (w *WA) AudioBytes(chat, id string) ([]byte, string, error) {
	var pb, ogg []byte
	if err := w.db.QueryRow(`SELECT proto, ogg FROM media WHERE id=?`, id).Scan(&pb, &ogg); err != nil {
		return nil, "", err
	}
	mime := "audio/ogg; codecs=opus"
	if len(pb) > 0 {
		var am waE2E.AudioMessage
		if err := proto.Unmarshal(pb, &am); err == nil && am.GetMimetype() != "" {
			mime = am.GetMimetype()
		}
	}
	if len(ogg) > 0 {
		return ogg, mime, nil
	}
	if len(pb) == 0 {
		return nil, mime, errors.New("sin datos del audio")
	}
	var am waE2E.AudioMessage
	if err := proto.Unmarshal(pb, &am); err != nil {
		return nil, mime, err
	}
	ctx, cancel := context.WithTimeout(w.ctx, 120*time.Second)
	defer cancel()
	data, err := w.cli.Download(ctx, &am)
	if err != nil {
		return nil, mime, fmt.Errorf("descarga: %w", err)
	}
	w.db.Exec(`UPDATE media SET ogg=? WHERE id=?`, data, id)
	return data, mime, nil
}

// SendVoice sends an Ogg/Opus recording as a voice note.
func (w *WA) SendVoice(chat string, ogg []byte, secs int) {
	j, err := types.ParseJID(chat)
	if err != nil || w.cli == nil {
		return
	}
	id := w.cli.GenerateMessageID()
	w.store(j, id, time.Now(), true, "Tú", fmt.Sprintf("[nota de voz, %d s]", secs), stSending, false)
	w.db.Exec(`INSERT OR REPLACE INTO media(chat,id,proto,ogg) VALUES(?,?,NULL,?)`, chat, id, ogg)
	if w.OnMsgs != nil {
		w.OnMsgs(chat)
	}
	if w.OnChats != nil {
		w.OnChats()
	}
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, 120*time.Second)
		defer cancel()
		fail := func() {
			w.db.Exec(`UPDATE msgs SET status=? WHERE id=? AND chat=?`, stFailed, id, chat)
			if w.OnError != nil {
				w.OnError("No se pudo enviar la nota de voz")
			}
			if w.OnMsgs != nil {
				w.OnMsgs(chat)
			}
		}
		up, err := w.cli.Upload(ctx, ogg, whatsmeow.MediaAudio)
		if err != nil {
			fail()
			return
		}
		msg := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			URL:           proto.String(up.URL),
			DirectPath:    proto.String(up.DirectPath),
			MediaKey:      up.MediaKey,
			Mimetype:      proto.String("audio/ogg; codecs=opus"),
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    proto.Uint64(up.FileLength),
			Seconds:       proto.Uint32(uint32(secs)),
			PTT:           proto.Bool(true),
		}}
		_, err = w.cli.SendMessage(ctx, j, msg, whatsmeow.SendRequestExtra{ID: id})
		if err != nil {
			fail()
			return
		}
		w.db.Exec(`UPDATE msgs SET status=? WHERE id=? AND chat=? AND status<?`, stSent, id, chat, stDeliv)
		if w.OnMsgs != nil {
			w.OnMsgs(chat)
		}
	}()
}

// SetArchived archives or unarchives a chat here and on the phone (app state sync).
// IsMuted says whether the chat is muted right now (a mute with an end time lifts itself).
func (w *WA) IsMuted(chat string) bool {
	var mu int64
	w.db.QueryRow(`SELECT COALESCE(muted,0) FROM chats WHERE jid=?`, chat).Scan(&mu)
	return mu > time.Now().Unix()
}

// MutedUntil returns the end of the mute as unix seconds: 0 not muted, 1<<40 always.
func (w *WA) MutedUntil(chat string) int64 {
	var mu int64
	w.db.QueryRow(`SELECT COALESCE(muted,0) FROM chats WHERE jid=?`, chat).Scan(&mu)
	if mu <= time.Now().Unix() {
		return 0
	}
	return mu
}

// SetMute mutes a chat for dur (0 with mute=true means always) or unmutes it, and syncs it through app state
// so the official phone and the other linked devices follow.
func (w *WA) SetMute(chat string, mute bool, dur time.Duration) {
	var until int64
	if mute {
		if dur > 0 {
			until = time.Now().Add(dur).Unix()
		} else {
			until = 1 << 40
		}
	}
	w.db.Exec(`UPDATE chats SET muted=? WHERE jid=?`, until, chat)
	if w.OnChats != nil {
		w.OnChats()
	}
	j, err := types.ParseJID(chat)
	if err != nil {
		return
	}
	_ = j
	// Queda anotado y se envía en cuanto hay conexión; si ahora no la hay, se reintenta solo.
	w.db.Exec(`INSERT OR REPLACE INTO mutepend(jid, until) VALUES(?,?)`, chat, until)
	go func() {
		if !w.flushMutes() && w.OnError != nil {
			w.OnError("Sin conexión: el silencio queda pendiente y se enviará al móvil cuando vuelva")
		}
	}()
}

// flushMutes sends the pending mute changes to WhatsApp. It returns false while something is still pending.
func (w *WA) flushMutes() bool {
	w.muteMu.Lock()
	defer w.muteMu.Unlock()
	rows, err := w.db.Query(`SELECT jid, until FROM mutepend`)
	if err != nil {
		return true
	}
	type pm struct {
		jid   string
		until int64
	}
	var list []pm
	for rows.Next() {
		var p pm
		rows.Scan(&p.jid, &p.until)
		list = append(list, p)
	}
	rows.Close()
	ok := true
	for _, p := range list {
		if p.until > 0 && p.until <= time.Now().Unix() {
			w.db.Exec(`DELETE FROM mutepend WHERE jid=?`, p.jid)
			continue
		}
		j, err := types.ParseJID(p.jid)
		if err != nil {
			w.db.Exec(`DELETE FROM mutepend WHERE jid=?`, p.jid)
			continue
		}
		if w.cli == nil || !w.cli.IsConnected() {
			ok = false
			continue
		}
		var pi appstate.PatchInfo
		switch {
		case p.until == 0:
			pi = appstate.BuildMute(j, false, 0)
		case p.until >= 1<<39:
			pi = appstate.BuildMute(j, true, 0)
		default:
			ms := p.until * 1000
			pi = appstate.BuildMuteAbs(j, true, &ms)
		}
		ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
		err = w.cli.SendAppState(ctx, pi)
		cancel()
		if err != nil {
			ok = false
			continue
		}
		w.db.Exec(`DELETE FROM mutepend WHERE jid=?`, p.jid)
	}
	return ok
}

func (w *WA) muteLoop() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for range t.C {
		w.flushMutes()
	}
}

func (w *WA) SetArchived(chat string, archive bool) {
	w.db.Exec(`UPDATE chats SET archived=? WHERE jid=?`, b2i(archive), chat)
	j, err := types.ParseJID(chat)
	if err != nil {
		return
	}
	var ts int64
	w.db.QueryRow(`SELECT COALESCE(MAX(ts),0) FROM msgs WHERE chat=?`, chat).Scan(&ts)
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
		defer cancel()
		t := time.Unix(ts, 0)
		if ts == 0 {
			t = time.Now()
		}
		if err := w.cli.SendAppState(ctx, appstate.BuildArchive(j, archive, t, nil)); err != nil && w.OnError != nil {
			w.OnError("Archivado solo en este programa, no he podido sincronizarlo con el móvil")
		}
	}()
}

func (w *WA) handleCallOffer(e *events.CallOffer) {
	creator := e.CallCreator
	if creator.IsEmpty() {
		creator = e.From
	}
	if w.cli.Store.ID != nil && creator.ToNonAD().User == w.cli.Store.ID.User {
		return // a call we started ourselves
	}
	group := !e.GroupJID.IsEmpty()
	chat := w.canon(creator)
	name := w.chatName(chat)
	kind := "Llamada"
	if group {
		kind = "Llamada de grupo"
		name = w.chatName(w.canon(e.GroupJID))
	}
	w.callMu.Lock()
	w.call = callInfo{Creator: creator, ID: e.CallID, Name: name, Ringing: true, Group: group, Video: e.Data != nil && e.Data.GetChildByTag("video").Tag == "video"}
	w.callMu.Unlock()
	w.logCallStart(e.CallID, chat.String(), name, e.Timestamp, false, e.Data != nil && e.Data.GetChildByTag("video").Tag == "video", group)
	w.publishCalls()
	if !skipChat(chat) {
		w.store(chat, "call-"+e.CallID, e.Timestamp, false, name, "[llamada entrante]", stSent, false)
		if w.OnMsgs != nil {
			w.OnMsgs(chat.String())
		}
		if w.OnChats != nil {
			w.OnChats()
		}
	}
	if w.OnCall != nil {
		w.OnCall(name, kind)
	}
}

func (w *WA) handleCallEnd(id, how string) {
	w.callMu.Lock()
	c := w.call
	if c.ID != id || !c.Ringing {
		w.callMu.Unlock()
		return
	}
	w.call.Ringing = false
	w.callMu.Unlock()
	chat := w.canon(c.Creator)
	text := "[llamada perdida]"
	cst := "missed"
	if how == "accept" {
		text = "[llamada contestada en otro dispositivo]"
		cst = "other_device"
	}
	if how == "reject" {
		text = "[llamada rechazada]"
		cst = "rejected"
	}
	w.logCallStatus(id, cst)
	w.publishCalls()
	if !skipChat(chat) {
		w.db.Exec(`UPDATE msgs SET text=? WHERE id=? AND chat=?`, text, "call-"+id, chat.String())
		if w.OnMsgs != nil {
			w.OnMsgs(chat.String())
		}
	}
	if w.OnCallEnd != nil {
		w.OnCallEnd(c.Name, how)
	}
}

// RejectCall rejects the call that is ringing now. Returns the caller's name.
func (w *WA) RejectCall() (string, bool) {
	w.callMu.Lock()
	c := w.call
	w.callMu.Unlock()
	if !c.Ringing {
		return "", false
	}
	ctx, cancel := context.WithTimeout(w.ctx, 15*time.Second)
	defer cancel()
	if err := w.cli.RejectCall(ctx, c.Creator, c.ID); err != nil {
		return c.Name, false
	}
	w.callMu.Lock()
	w.call.Ringing = false
	w.callMu.Unlock()
	chat := w.canon(c.Creator)
	w.db.Exec(`UPDATE msgs SET text='[llamada rechazada por ti]' WHERE id=? AND chat=?`, "call-"+c.ID, chat.String())
	if w.OnMsgs != nil {
		w.OnMsgs(chat.String())
	}
	return c.Name, true
}

func (w *WA) Ringing() bool {
	w.callMu.Lock()
	defer w.callMu.Unlock()
	return w.call.Ringing
}

// applyChatSettings copies archived, pinned and muted state that whatsmeow stored from app state into our chat list.
// It returns how many chats it saw settings for and how many values changed.
func (w *WA) applyChatSettings() (found, arch, pin, mute, changed int) {
	if w.cli == nil || w.cli.Store.ChatSettings == nil || w.db == nil {
		return
	}
	type old struct {
		jid     string
		a, p, m int64
	}
	rows, err := w.db.Query(`SELECT jid,archived,pinned,muted FROM chats`)
	if err != nil {
		return
	}
	var cur []old
	for rows.Next() {
		var o old
		rows.Scan(&o.jid, &o.a, &o.p, &o.m)
		cur = append(cur, o)
	}
	rows.Close()
	now := time.Now()
	for _, o := range cur {
		j, err := types.ParseJID(o.jid)
		if err != nil {
			continue
		}
		cs, err := w.cli.Store.ChatSettings.GetChatSettings(w.ctx, j)
		if (err != nil || !cs.Found) && j.Server == types.DefaultUserServer && w.cli.Store.LIDs != nil {
			if lid, e2 := w.cli.Store.LIDs.GetLIDForPN(w.ctx, j); e2 == nil && !lid.IsEmpty() {
				cs, err = w.cli.Store.ChatSettings.GetChatSettings(w.ctx, lid)
			}
		}
		if err != nil || !cs.Found {
			continue
		}
		found++
		var mu int64
		if cs.MutedUntil.After(now) {
			mu = cs.MutedUntil.Unix()
			mute++
		}
		if cs.Archived {
			arch++
		}
		if cs.Pinned {
			pin++
		}
		if int64(b2i(cs.Archived)) != o.a || int64(b2i(cs.Pinned)) != o.p || (mu > 0) != (o.m > now.Unix()) {
			changed++
		}
		w.db.Exec(`UPDATE chats SET archived=?, pinned=?, muted=? WHERE jid=?`, b2i(cs.Archived), b2i(cs.Pinned), mu, o.jid)
	}
	if w.OnChats != nil {
		w.OnChats()
	}
	return
}

// fillNames loads group names and contact names for chats that still have none. It returns how many it filled.
func (w *WA) fillNames() int {
	if w.cli == nil || w.db == nil {
		return 0
	}
	n := 0
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	if gs, err := w.cli.GetJoinedGroups(ctx); err == nil {
		for _, g := range gs {
			if g.Name != "" {
				if r, e := w.db.Exec(`UPDATE chats SET name=? WHERE jid=? AND name<>?`, g.Name, g.JID.String(), g.Name); e == nil {
					if k, _ := r.RowsAffected(); k > 0 {
						n++
					}
				}
			}
		}
	}
	rows, err := w.db.Query(`SELECT jid FROM chats WHERE name=''`)
	if err == nil {
		var empty []string
		for rows.Next() {
			var s string
			rows.Scan(&s)
			empty = append(empty, s)
		}
		rows.Close()
		for _, s := range empty {
			if j, e := types.ParseJID(s); e == nil && j.Server != types.GroupServer {
				if nm := w.contactName(j); nm != "" {
					w.db.Exec(`UPDATE chats SET name=? WHERE jid=?`, nm, s)
					n++
				}
			}
		}
	}
	rows2, err := w.db.Query(`SELECT jid,name FROM chats WHERE jid NOT LIKE '%@g.us'`)
	if err == nil {
		type cn struct{ jid, name string }
		var all []cn
		for rows2.Next() {
			var x cn
			rows2.Scan(&x.jid, &x.name)
			all = append(all, x)
		}
		rows2.Close()
		for _, x := range all {
			if j, e := types.ParseJID(x.jid); e == nil {
				if nm := w.agendaName(j); nm != "" && nm != x.name {
					w.db.Exec(`UPDATE chats SET name=? WHERE jid=?`, nm, x.jid)
					n++
				}
			}
		}
	}
	w.RefreshGroups()
	return n
}

// SyncArchived forces a full app state sync and reads the archived flags. It returns a spoken report.
func (w *WA) SyncArchived() string {
	w.mu.Lock()
	if w.syncBusy {
		w.mu.Unlock()
		return "Ya hay una sincronización en curso"
	}
	w.syncBusy = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.syncBusy = false
		w.mu.Unlock()
	}()
	if w.cli == nil || !w.cli.IsConnected() {
		return "No hay conexión con WhatsApp ahora mismo"
	}
	names := []appstate.WAPatchName{appstate.WAPatchRegularLow, appstate.WAPatchRegularHigh, appstate.WAPatchRegular, appstate.WAPatchCriticalUnblockLow, appstate.WAPatchCriticalBlock}
	var okN, failN int
	var fails []string
	for _, n := range names {
		var err error
		for try := 0; try < 3; try++ {
			ctx, cancel := context.WithTimeout(w.ctx, 90*time.Second)
			err = w.cli.FetchAppState(ctx, n, true, false)
			cancel()
			if err == nil || !errors.Is(err, appstate.ErrKeyNotFound) {
				break
			}
			time.Sleep(15 * time.Second) // the phone sends the missing keys after a request
		}
		if err == nil {
			okN++
			continue
		}
		failN++
		why := err.Error()
		if errors.Is(err, appstate.ErrKeyNotFound) {
			why = "faltan claves de sincronización; abre WhatsApp en el móvil con conexión y repite, y si sigue igual habrá que volver a vincular"
		} else if errors.Is(err, whatsmeow.ErrAppStateRateLimited) {
			why = "WhatsApp pide esperar unos minutos"
		}
		fails = append(fails, string(n)+": "+why)
	}
	found, arch, pin, mute, changed := w.applyChatSettings()
	named := w.fillNames()
	var unread int
	w.db.QueryRow(`SELECT COUNT(*) FROM chats WHERE unread>0`).Scan(&unread)
	rep := fmt.Sprintf("%d de %d partes sincronizadas. %d chats con ajustes: %d archivados, %d fijados, %d silenciados. Cambios aplicados: %d en estado de chats, %d nombres. %d chats con mensajes sin leer", okN, len(names), found, arch, pin, mute, changed, named, unread)
	if failN > 0 {
		rep += ". Fallos: " + strings.Join(fails, "; ")
	}
	w.mu.Lock()
	w.syncReport = rep
	w.mu.Unlock()
	if failN == 0 {
		os.WriteFile(filepath.Join(w.dir(), "archivados.ok"), []byte("1"), 0o600)
	}
	return rep
}

// autoSyncArchived runs once per install after connecting, and always reapplies the stored flags.
func (w *WA) autoSyncArchived() {
	time.Sleep(8 * time.Second)
	w.applyChatSettings()
	w.startPeriodic()
	if _, err := os.Stat(filepath.Join(w.dir(), "archivados.ok")); err == nil {
		// already fully synced once: refresh quietly after each reconnect
		w.quickSync()
		return
	}
	w.SyncArchived()
	if w.OnSynced != nil {
		w.OnSynced()
	}
}

// quickSync pulls incremental app state patches and reapplies chat settings, without speaking.
func (w *WA) quickSync() {
	if w.cli == nil || !w.cli.IsConnected() {
		return
	}
	for _, n := range []appstate.WAPatchName{appstate.WAPatchRegularLow, appstate.WAPatchRegularHigh, appstate.WAPatchRegular, appstate.WAPatchCriticalUnblockLow, appstate.WAPatchCriticalBlock} {
		ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
		w.cli.FetchAppState(ctx, n, false, false)
		cancel()
	}
	w.applyChatSettings()
	w.fillNames()
}

// startPeriodic refreshes chat state every 10 minutes while the app runs.
func (w *WA) startPeriodic() {
	w.perOnce.Do(func() {
		go func() {
			t := time.NewTicker(10 * time.Minute)
			defer t.Stop()
			for {
				select {
				case <-w.ctx.Done():
					return
				case <-t.C:
					w.quickSync()
				}
			}
		}()
	})
}

// nameOf da un nombre legible para quien envía un mensaje (agenda, nombre público o número).
func (w *WA) nameOf(j types.JID) string {
	if j.IsEmpty() {
		return "alguien"
	}
	if n := w.contactName(j); n != "" {
		return n
	}
	return "+" + j.User
}

// LoadOlder pide al móvil mensajes anteriores del chat. Llegan como historial y se guardan solos.
// Avisa por OnError (voz) del resultado. Necesita que el móvil esté conectado.
func (w *WA) LoadOlder(chat string) {
	if w.cli == nil || w.db == nil || !w.cli.IsConnected() {
		if w.OnError != nil {
			w.OnError("No hay conexión con WhatsApp")
		}
		return
	}
	w.mu.Lock()
	if w.loadingOld == nil {
		w.loadingOld = map[string]bool{}
	}
	if w.loadingOld[chat] {
		w.mu.Unlock()
		if w.OnError != nil {
			w.OnError("Ya estoy pidiendo mensajes anteriores. Espera un momento")
		}
		return
	}
	w.loadingOld[chat] = true
	w.mu.Unlock()
	j, err := types.ParseJID(chat)
	var id string
	var ts int64
	var fm int
	if err != nil || w.db.QueryRow(`SELECT id, ts, from_me FROM msgs WHERE chat=? ORDER BY ts ASC, rowid ASC LIMIT 1`, chat).Scan(&id, &ts, &fm) != nil {
		w.mu.Lock()
		delete(w.loadingOld, chat)
		w.mu.Unlock()
		if w.OnError != nil {
			w.OnError("Este chat no tiene mensajes guardados desde los que pedir los anteriores")
		}
		return
	}
	var before int
	w.db.QueryRow(`SELECT COUNT(*) FROM msgs WHERE chat=?`, chat).Scan(&before)
	info := &types.MessageInfo{MessageSource: types.MessageSource{Chat: j, IsFromMe: fm == 1}, ID: id, Timestamp: time.Unix(ts, 0)}
	go func() {
		defer func() {
			w.mu.Lock()
			delete(w.loadingOld, chat)
			w.mu.Unlock()
		}()
		defer recovered("cargar anteriores")
		ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
		defer cancel()
		if _, err := w.cli.SendPeerMessage(ctx, w.cli.BuildHistorySyncRequest(info, 50)); err != nil {
			if w.OnError != nil {
				w.OnError("No se pudo pedir el historial: " + err.Error())
			}
			return
		}
		if w.OnError != nil {
			w.OnError("Pidiendo mensajes anteriores al móvil. El móvil tiene que estar conectado")
		}
		for i := 0; i < 20; i++ { // hasta 60 s esperando la respuesta
			time.Sleep(3 * time.Second)
			var now int
			w.db.QueryRow(`SELECT COUNT(*) FROM msgs WHERE chat=?`, chat).Scan(&now)
			if now > before {
				time.Sleep(2 * time.Second)
				w.db.QueryRow(`SELECT COUNT(*) FROM msgs WHERE chat=?`, chat).Scan(&now)
				if w.OnError != nil {
					w.OnError(fmt.Sprintf("Cargados %d mensajes anteriores", now-before))
				}
				return
			}
		}
		if w.OnError != nil {
			w.OnError("El móvil no ha enviado más mensajes anteriores. Puede que no haya más o que esté sin conexión")
		}
	}()
}
