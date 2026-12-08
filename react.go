package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type emojiOpt struct{ Emoji, Name string }

var emojiList = []emojiOpt{
	{"👍", "Me gusta"}, {"❤️", "Me encanta"}, {"😂", "Risa"}, {"😮", "Sorpresa"}, {"😢", "Tristeza"},
	{"🙏", "Gracias"}, {"👏", "Aplauso"}, {"🎉", "Celebrar"}, {"🔥", "Fuego"}, {"👎", "No me gusta"},
	{"", "Quitar mi reacción"},
}

func (w *WA) initReactDB() {
	w.db.Exec(`CREATE TABLE IF NOT EXISTS react(chat TEXT NOT NULL, id TEXT NOT NULL, sender TEXT NOT NULL, emoji TEXT NOT NULL, PRIMARY KEY(chat,id,sender))`)
}

// handleReaction stores a received (or own, from the phone) reaction. It returns false if m is not a reaction.
func (w *WA) handleReaction(chat types.JID, e *events.Message, live bool) bool {
	rm := e.Message.GetReactionMessage()
	if rm == nil || rm.GetKey() == nil {
		return false
	}
	id := rm.GetKey().GetID()
	who := "me"
	if !e.Info.IsFromMe {
		who = w.canon(e.Info.Sender).String()
	}
	cs := chat.String()
	var old string
	w.db.QueryRow(`SELECT emoji FROM react WHERE chat=? AND id=? AND sender=?`, cs, id, who).Scan(&old)
	em := strings.TrimSpace(rm.GetText())
	if em == "" {
		w.db.Exec(`DELETE FROM react WHERE chat=? AND id=? AND sender=?`, cs, id, who)
	} else {
		w.db.Exec(`INSERT INTO react(chat,id,sender,emoji) VALUES(?,?,?,?) ON CONFLICT(chat,id,sender) DO UPDATE SET emoji=excluded.emoji`, cs, id, who, em)
	}
	if w.OnMsgs != nil {
		w.OnMsgs(cs)
	}
	if live && !e.Info.IsFromMe && em != "" && em != old && w.OnReaction != nil {
		var fm int
		var txt string
		w.db.QueryRow(`SELECT from_me, text FROM msgs WHERE chat=? AND id=?`, cs, id).Scan(&fm, &txt)
		if fm == 1 {
			name := w.agendaName(e.Info.Sender)
			if name == "" {
				name = w.contactName(e.Info.Sender)
			}
			if name == "" {
				name = aliasName(e.Info.PushName)
			}
			if name == "" {
				name = "Alguien"
			}
			w.OnReaction(cs, w.chatName(chat), name, em, txt)
		}
	}
	return true
}

// reactionsText builds "reacciones: 👍 Ana, ❤️ Luis" for each message id of a chat.
func (w *WA) reactionsText(chat string) map[string]string {
	rows, err := w.db.Query(`SELECT id, sender, emoji FROM react WHERE chat=? ORDER BY rowid`, chat)
	if err != nil {
		return nil
	}
	type rc struct{ id, sender, emoji string }
	var all []rc
	for rows.Next() {
		var x rc
		rows.Scan(&x.id, &x.sender, &x.emoji)
		all = append(all, x)
	}
	rows.Close()
	by := map[string][]rc{}
	for _, x := range all {
		by[x.id] = append(by[x.id], x)
	}
	out := map[string]string{}
	for id, l := range by {
		if len(l) <= 4 {
			var p []string
			for _, x := range l {
				nm := "tú"
				if x.sender != "me" {
					if j, err := types.ParseJID(x.sender); err == nil {
						nm = w.agendaName(j)
						if nm == "" {
							nm = w.contactName(j)
						}
						if nm == "" {
							nm = "+" + j.User
						}
					}
				}
				p = append(p, x.emoji+" "+nm)
			}
			out[id] = "reacciones: " + strings.Join(p, ", ")
		} else {
			cnt := map[string]int{}
			for _, x := range l {
				cnt[x.emoji]++
			}
			var ks []string
			for k := range cnt {
				ks = append(ks, k)
			}
			sort.Slice(ks, func(a, b int) bool { return cnt[ks[a]] > cnt[ks[b]] })
			var p []string
			for _, k := range ks {
				p = append(p, fmt.Sprintf("%s %d", k, cnt[k]))
			}
			out[id] = "reacciones: " + strings.Join(p, ", ")
		}
	}
	return out
}

// MyReaction returns the emoji we have put on a message, if any.
func (w *WA) MyReaction(chat, id string) string {
	var e string
	w.db.QueryRow(`SELECT emoji FROM react WHERE chat=? AND id=? AND sender='me'`, chat, id).Scan(&e)
	return e
}

// React sends a reaction (empty emoji removes ours).
func (w *WA) React(chat, id string, fromMe bool, emoji string) error {
	if w.cli == nil || !w.cli.IsConnected() {
		return errors.New("sin conexión")
	}
	cj, err := types.ParseJID(chat)
	if err != nil {
		return errors.New("chat no válido")
	}
	rawChat, sender := chat, ""
	w.db.QueryRow(`SELECT rawchat, sender FROM rcpt WHERE id=?`, id).Scan(&rawChat, &sender)
	if rj, e := types.ParseJID(rawChat); e == nil {
		cj = rj
	}
	sj := types.EmptyJID
	if !fromMe {
		sj = cj
		if sender != "" {
			if p, e := types.ParseJID(sender); e == nil {
				sj = p
			}
		} else if cj.Server == types.GroupServer {
			return errors.New("en este grupo no sé quién envió ese mensaje; solo se puede reaccionar a mensajes recibidos con la aplicación abierta")
		}
	}
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	if _, err := w.cli.SendMessage(ctx, cj, w.cli.BuildReaction(cj, sj, id, emoji)); err != nil {
		return err
	}
	if emoji == "" {
		w.db.Exec(`DELETE FROM react WHERE chat=? AND id=? AND sender='me'`, chat, id)
	} else {
		w.db.Exec(`INSERT INTO react(chat,id,sender,emoji) VALUES(?,?,'me',?) ON CONFLICT(chat,id,sender) DO UPDATE SET emoji=excluded.emoji`, chat, id, emoji)
	}
	if w.OnMsgs != nil {
		w.OnMsgs(chat)
	}
	return nil
}

var _ = waE2E.Message{}
