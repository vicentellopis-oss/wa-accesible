package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func sizeStr(n uint64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	case n > 0:
		return fmt.Sprintf("%d bytes", n)
	}
	return ""
}

func joinNonEmpty(sep string, parts ...string) string {
	var o []string
	for _, p := range parts {
		if p != "" {
			o = append(o, p)
		}
	}
	return strings.Join(o, sep)
}

func secStr(s uint32) string {
	if s == 0 {
		return ""
	}
	return fmt.Sprintf("%d s", s)
}

// mediaLabel gives the short description NVDA reads for a media message, or "" if it is not media.
func mediaLabel(m *waE2E.Message) string {
	switch {
	case m.GetImageMessage() != nil:
		i := m.GetImageMessage()
		return strings.TrimSpace("[imagen" + opt(sizeStr(i.GetFileLength())) + "] " + i.GetCaption())
	case m.GetVideoMessage() != nil:
		v := m.GetVideoMessage()
		return strings.TrimSpace("[vídeo" + opt(joinNonEmpty(", ", secStr(v.GetSeconds()), sizeStr(v.GetFileLength()))) + "] " + v.GetCaption())
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		n := d.GetFileName()
		if n == "" {
			n = d.GetTitle()
		}
		return strings.TrimSpace("[documento] " + joinNonEmpty(", ", n, sizeStr(d.GetFileLength())) + " " + d.GetCaption())
	}
	return ""
}

func opt(s string) string {
	if s == "" {
		return ""
	}
	return ", " + s
}

// saveMedia remembers what is needed to download an audio, image, video or document later.
func (w *WA) saveMedia(chat, id string, m *waE2E.Message) {
	var kind, name string
	var msg proto.Message
	switch {
	case m.GetAudioMessage() != nil:
		kind, msg = "audio", m.GetAudioMessage()
	case m.GetImageMessage() != nil:
		kind, msg = "image", m.GetImageMessage()
	case m.GetVideoMessage() != nil:
		kind, msg = "video", m.GetVideoMessage()
	case m.GetDocumentMessage() != nil:
		kind, msg = "document", m.GetDocumentMessage()
		name = m.GetDocumentMessage().GetFileName()
		if name == "" {
			name = m.GetDocumentMessage().GetTitle()
		}
	default:
		return
	}
	if b, err := proto.Marshal(msg); err == nil {
		w.db.Exec(`INSERT OR IGNORE INTO media(chat,id,proto,kind,name) VALUES(?,?,?,?,?)`, chat, id, b, kind, name)
	}
}

// MediaKind returns "audio", "image", "video", "document" or "" for a message.
func (w *WA) MediaKind(id string) string {
	var k sql.NullString
	w.db.QueryRow(`SELECT kind FROM media WHERE id=?`, id).Scan(&k)
	if k.Valid && k.String != "" {
		return k.String
	}
	var n int
	w.db.QueryRow(`SELECT COUNT(*) FROM media WHERE id=?`, id).Scan(&n)
	if n > 0 {
		return "audio" // rows saved before 0.24 were audio only
	}
	return ""
}

// MediaBytes returns the file of a media message with its mimetype and name,
// downloading and decrypting it the first time (or reading the local copy of one we sent).
func (w *WA) MediaBytes(id string) ([]byte, string, string, error) {
	var pb, cache []byte
	var kind, name, path sql.NullString
	if err := w.db.QueryRow(`SELECT proto, ogg, kind, name, path FROM media WHERE id=?`, id).Scan(&pb, &cache, &kind, &name, &path); err != nil {
		return nil, "", "", err
	}
	if path.Valid && path.String != "" {
		if b, err := os.ReadFile(path.String); err == nil {
			return b, mime.TypeByExtension(filepath.Ext(path.String)), name.String, nil
		}
	}
	if len(pb) == 0 && len(cache) == 0 {
		return nil, "", name.String, errors.New("sin datos del archivo")
	}
	var dm whatsmeow.DownloadableMessage
	var mt, fn string
	switch kind.String {
	case "image":
		var m waE2E.ImageMessage
		proto.Unmarshal(pb, &m)
		dm, mt = &m, m.GetMimetype()
	case "video":
		var m waE2E.VideoMessage
		proto.Unmarshal(pb, &m)
		dm, mt = &m, m.GetMimetype()
	case "document":
		var m waE2E.DocumentMessage
		proto.Unmarshal(pb, &m)
		dm, mt, fn = &m, m.GetMimetype(), m.GetFileName()
	default:
		var m waE2E.AudioMessage
		proto.Unmarshal(pb, &m)
		dm, mt = &m, m.GetMimetype()
		if mt == "" {
			mt = "audio/ogg; codecs=opus"
		}
	}
	if fn == "" {
		fn = name.String
	}
	if len(cache) > 0 {
		return cache, mt, fn, nil
	}
	ctx, cancel := context.WithTimeout(w.ctx, 180*time.Second)
	defer cancel()
	data, err := w.cli.Download(ctx, dm)
	if err != nil {
		return nil, mt, fn, fmt.Errorf("descarga: %w", err)
	}
	if len(data) < 8<<20 { // keep small files so they open again without downloading
		w.db.Exec(`UPDATE media SET ogg=? WHERE id=?`, data, id)
	}
	return data, mt, fn, nil
}

var mimeByExt = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp",
	".mp4": "video/mp4", ".mov": "video/quicktime", ".3gp": "video/3gpp", ".mkv": "video/x-matroska", ".avi": "video/x-msvideo",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav", ".ogg": "audio/ogg", ".opus": "audio/ogg; codecs=opus", ".amr": "audio/amr",
	".pdf": "application/pdf", ".txt": "text/plain", ".doc": "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls":  "application/vnd.ms-excel", ".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".ppt": "application/vnd.ms-powerpoint", ".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".zip": "application/zip", ".csv": "text/csv",
}

func mimeOf(path string, data []byte) string {
	if m, ok := mimeByExt[strings.ToLower(filepath.Ext(path))]; ok {
		return m
	}
	if m := mime.TypeByExtension(filepath.Ext(path)); m != "" {
		return m
	}
	return http.DetectContentType(data)
}

func thumbJPEG(data []byte) ([]byte, int, int) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return nil, 0, 0
	}
	tw, th := w, h
	if w >= h && w > 100 {
		tw, th = 100, h*100/w
	} else if h > w && h > 100 {
		tw, th = w*100/h, 100
	}
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			dst.Set(x, y, img.At(b.Min.X+x*w/tw, b.Min.Y+y*h/th))
		}
	}
	var out bytes.Buffer
	if jpeg.Encode(&out, dst, &jpeg.Options{Quality: 70}) != nil {
		return nil, w, h
	}
	return out.Bytes(), w, h
}

const maxSendBytes = 100 << 20

// SendFile sends a local file as image, video, audio or document, with an optional caption.
func (w *WA) SendFile(chat, path, caption string) {
	j, err := types.ParseJID(chat)
	if err != nil || w.cli == nil {
		return
	}
	fail := func(id, why string) {
		if id != "" {
			w.db.Exec(`UPDATE msgs SET status=? WHERE id=? AND chat=?`, stFailed, id, chat)
			if w.OnMsgs != nil {
				w.OnMsgs(chat)
			}
		}
		if w.OnError != nil {
			w.OnError("No se pudo enviar el archivo: " + why)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		fail("", err.Error())
		return
	}
	if len(data) == 0 || len(data) > maxSendBytes {
		fail("", "el archivo está vacío o pasa de 100 MB")
		return
	}
	name := filepath.Base(path)
	mt := mimeOf(path, data)
	kind, label, appInfo := "document", "[documento] "+joinNonEmpty(", ", name, sizeStr(uint64(len(data)))), whatsmeow.MediaDocument
	switch {
	case strings.HasPrefix(mt, "image/"):
		kind, label, appInfo = "image", "[imagen"+opt(sizeStr(uint64(len(data))))+"]", whatsmeow.MediaImage
	case strings.HasPrefix(mt, "video/"):
		kind, label, appInfo = "video", "[vídeo"+opt(sizeStr(uint64(len(data))))+"]", whatsmeow.MediaVideo
	case strings.HasPrefix(mt, "audio/"):
		kind, label, appInfo = "audio", "[audio"+opt(sizeStr(uint64(len(data))))+"]", whatsmeow.MediaAudio
	}
	if caption != "" && kind != "audio" {
		label += " " + caption
	}
	id := w.cli.GenerateMessageID()
	w.store(j, id, time.Now(), true, "Tú", strings.TrimSpace(label), stSending, false)
	w.db.Exec(`INSERT OR REPLACE INTO media(chat,id,kind,name,path) VALUES(?,?,?,?,?)`, chat, id, kind, name, path)
	if w.OnMsgs != nil {
		w.OnMsgs(chat)
	}
	if w.OnChats != nil {
		w.OnChats()
	}
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, 5*time.Minute)
		defer cancel()
		up, err := w.cli.Upload(ctx, data, appInfo)
		if err != nil {
			fail(id, "subida: "+err.Error())
			return
		}
		var msg *waE2E.Message
		switch kind {
		case "image":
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
		case "video":
			vm := &waE2E.VideoMessage{
				URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
				Mimetype: proto.String(mt), FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256,
				FileLength: proto.Uint64(up.FileLength),
			}
			if caption != "" {
				vm.Caption = proto.String(caption)
			}
			msg = &waE2E.Message{VideoMessage: vm}
		case "audio":
			msg = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
				URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
				Mimetype: proto.String(mt), FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256,
				FileLength: proto.Uint64(up.FileLength), PTT: proto.Bool(false),
			}}
		default:
			dm := &waE2E.DocumentMessage{
				URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
				Mimetype: proto.String(mt), FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256,
				FileLength: proto.Uint64(up.FileLength), FileName: proto.String(name), Title: proto.String(name),
			}
			if caption != "" {
				dm.Caption = proto.String(caption)
			}
			msg = &waE2E.Message{DocumentMessage: dm}
		}
		if _, err := w.cli.SendMessage(ctx, j, msg, whatsmeow.SendRequestExtra{ID: id}); err != nil {
			fail(id, err.Error())
			return
		}
		w.db.Exec(`UPDATE msgs SET status=? WHERE id=? AND chat=? AND status<?`, stSent, id, chat, stDeliv)
		if w.OnMsgs != nil {
			w.OnMsgs(chat)
		}
	}()
}
