package main

// Reaccionar y responder a estados ajenos (0.43).
// La reacción usa la clave remoteJID=status@broadcast + participant=autor,
// enviada al chat individual del autor; la respuesta cita el estado igual
// pero con quotedMessage reconstruido (texto o pie, sin miniatura).

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// statusTarget localiza un estado ajeno vigente y devuelve autor y texto/pie.
func (w *WA) statusTarget(id string) (types.JID, string, error) {
	var sender, text string
	var mine int
	if err := w.db.QueryRow(`SELECT sender, text, mine FROM statuses WHERE id=?`, id).Scan(&sender, &text, &mine); err != nil {
		return types.EmptyJID, "", errors.New("ese estado ya no está disponible")
	}
	if mine == 1 {
		return types.EmptyJID, "", errors.New("no se puede reaccionar a un estado propio")
	}
	j, err := types.ParseJID(sender)
	if err != nil || j.Server != types.DefaultUserServer {
		return types.EmptyJID, "", errors.New("autor no válido")
	}
	return j, text, nil
}

// ReactStatus reacciona al estado id (emoji vacío quita la reacción). El autor recibe aviso.
func (w *WA) ReactStatus(id, emoji string) error {
	if w.cli == nil || !w.cli.IsConnected() {
		return errors.New("sin conexión")
	}
	author, _, err := w.statusTarget(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	_, err = w.cli.SendMessage(ctx, author, w.cli.BuildReaction(statusJID, author, id, emoji))
	return err
}

// ReplyStatus envía text como respuesta citada del estado id; llega al chat del autor
// y queda guardada en ese chat como un mensaje propio normal.
func (w *WA) ReplyStatus(id, text string) error {
	if w.cli == nil || !w.cli.IsConnected() {
		return errors.New("sin conexión")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("respuesta vacía")
	}
	author, stext, err := w.statusTarget(id)
	if err != nil {
		return err
	}
	go func() {
		defer recovered("responder estado")
		mid := w.cli.GenerateMessageID()
		w.store(author, mid, time.Now(), true, "Tú", text, stSending, false)
		if w.OnMsgs != nil {
			w.OnMsgs(author.String())
		}
		ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
		defer cancel()
		msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(text),
			ContextInfo: &waE2E.ContextInfo{
				StanzaID:      proto.String(id),
				Participant:   proto.String(author.ToNonAD().String()),
				RemoteJID:     proto.String(statusJID.String()),
				QuotedMessage: &waE2E.Message{Conversation: proto.String(stext)},
			},
		}}
		_, err := w.cli.SendMessage(ctx, author, msg, whatsmeow.SendRequestExtra{ID: mid})
		st := stSent
		if err != nil {
			st = stFailed
			if w.OnError != nil {
				w.OnError("No se pudo enviar la respuesta al estado")
			}
		}
		w.db.Exec(`UPDATE msgs SET status=? WHERE id=? AND chat=? AND status<?`, st, mid, author.String(), stDeliv)
		if w.OnMsgs != nil {
			w.OnMsgs(author.String())
		}
	}()
	return nil
}
