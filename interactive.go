package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// btnOpt is one thing a bot message lets you choose.
type btnOpt struct {
	Kind  string // breply, lreply, treply, ireply, ilist, url, call, copy, other
	Label string
	ID    string
	Extra string // url, phone number, copy code, list title
	Index int
}

func (o btnOpt) Speak() string {
	switch o.Kind {
	case "url":
		return o.Label + ", abrir enlace"
	case "call":
		return o.Label + ", llamar al " + o.Extra + " (se copia el número)"
	case "copy":
		return o.Label + ", copiar código"
	case "other":
		return o.Label + ", no compatible"
	}
	return o.Label
}

type nfParams struct {
	DisplayText string `json:"display_text"`
	ID          string `json:"id"`
	URL         string `json:"url"`
	MerchantURL string `json:"merchant_url"`
	Phone       string `json:"phone_number"`
	CopyCode    string `json:"copy_code"`
	Title       string `json:"title"`
	Sections    []struct {
		Title string `json:"title"`
		Rows  []struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"rows"`
	} `json:"sections"`
}

// buttonsOf extracts the text and the options of buttons, lists, templates and interactive messages.
func buttonsOf(m *waE2E.Message) (string, []btnOpt) {
	if m == nil {
		return "", nil
	}
	var body string
	var opts []btnOpt
	switch {
	case m.GetButtonsMessage() != nil:
		b := m.GetButtonsMessage()
		body = strings.TrimSpace(joinNonEmpty(". ", b.GetText(), b.GetContentText(), b.GetFooterText()))
		for i, x := range b.GetButtons() {
			opts = append(opts, btnOpt{Kind: "breply", Label: x.GetButtonText().GetDisplayText(), ID: x.GetButtonID(), Index: i})
		}
	case m.GetListMessage() != nil:
		l := m.GetListMessage()
		body = strings.TrimSpace(joinNonEmpty(". ", l.GetTitle(), l.GetDescription(), l.GetFooterText()))
		for _, s := range l.GetSections() {
			for _, r := range s.GetRows() {
				lb := r.GetTitle()
				if s.GetTitle() != "" {
					lb = s.GetTitle() + ": " + lb
				}
				if r.GetDescription() != "" {
					lb += ", " + r.GetDescription()
				}
				opts = append(opts, btnOpt{Kind: "lreply", Label: lb, ID: r.GetRowID(), Extra: r.GetTitle() + "\x00" + r.GetDescription()})
			}
		}
	case m.GetTemplateMessage() != nil:
		t := m.GetTemplateMessage()
		h := t.GetHydratedTemplate()
		if h == nil {
			h = t.GetHydratedFourRowTemplate()
		}
		body = strings.TrimSpace(joinNonEmpty(". ", h.GetHydratedTitleText(), h.GetHydratedContentText(), h.GetHydratedFooterText()))
		for i, b := range h.GetHydratedButtons() {
			switch {
			case b.GetQuickReplyButton() != nil:
				q := b.GetQuickReplyButton()
				opts = append(opts, btnOpt{Kind: "treply", Label: q.GetDisplayText(), ID: q.GetID(), Index: i})
			case b.GetUrlButton() != nil:
				u := b.GetUrlButton()
				opts = append(opts, btnOpt{Kind: "url", Label: u.GetDisplayText(), Extra: u.GetURL(), Index: i})
			case b.GetCallButton() != nil:
				c := b.GetCallButton()
				opts = append(opts, btnOpt{Kind: "call", Label: c.GetDisplayText(), Extra: c.GetPhoneNumber(), Index: i})
			}
		}
	case m.GetInteractiveMessage() != nil:
		im := m.GetInteractiveMessage()
		body = strings.TrimSpace(joinNonEmpty(". ", im.GetHeader().GetTitle(), im.GetBody().GetText(), im.GetFooter().GetText()))
		for i, b := range im.GetNativeFlowMessage().GetButtons() {
			var p nfParams
			json.Unmarshal([]byte(b.GetButtonParamsJSON()), &p)
			name := b.GetName()
			switch name {
			case "quick_reply":
				opts = append(opts, btnOpt{Kind: "ireply", Label: p.DisplayText, ID: p.ID, Index: i})
			case "cta_url":
				u := p.URL
				if u == "" {
					u = p.MerchantURL
				}
				opts = append(opts, btnOpt{Kind: "url", Label: p.DisplayText, Extra: u, Index: i})
			case "cta_call":
				opts = append(opts, btnOpt{Kind: "call", Label: p.DisplayText, Extra: p.Phone, Index: i})
			case "cta_copy":
				opts = append(opts, btnOpt{Kind: "copy", Label: p.DisplayText, Extra: p.CopyCode, Index: i})
			case "single_select":
				for _, s := range p.Sections {
					for _, r := range s.Rows {
						lb := r.Title
						if s.Title != "" {
							lb = s.Title + ": " + lb
						}
						if r.Description != "" {
							lb += ", " + r.Description
						}
						opts = append(opts, btnOpt{Kind: "ilist", Label: lb, ID: r.ID, Extra: r.Title + "\x00" + r.Description})
					}
				}
			default:
				lb := p.DisplayText
				if lb == "" {
					lb = name
				}
				opts = append(opts, btnOpt{Kind: "other", Label: lb, Index: i})
			}
		}
	}
	return body, opts
}

func interactiveLabel(m *waE2E.Message) string {
	body, opts := buttonsOf(m)
	if len(opts) == 0 {
		return ""
	}
	s := "[botones] " + body
	return strings.TrimSpace(s) + fmt.Sprintf(" (%d opciones, Intro para elegir)", len(opts))
}

func (w *WA) saveInteractive(chat, id string, m *waE2E.Message) {
	if _, opts := buttonsOf(m); len(opts) == 0 {
		return
	}
	if b, err := proto.Marshal(m); err == nil {
		w.db.Exec(`INSERT OR IGNORE INTO ibtn(chat,id,proto) VALUES(?,?,?)`, chat, id, b)
	}
}

// Interactive returns the body and options of a stored bot message, and the message itself.
func (w *WA) Interactive(chat, id string) (string, []btnOpt, *waE2E.Message) {
	var pb []byte
	if w.db.QueryRow(`SELECT proto FROM ibtn WHERE chat=? AND id=?`, chat, id).Scan(&pb) != nil {
		return "", nil, nil
	}
	var m waE2E.Message
	if proto.Unmarshal(pb, &m) != nil {
		return "", nil, nil
	}
	body, opts := buttonsOf(&m)
	return body, opts, &m
}

func (w *WA) HasInteractive(chat, id string) bool {
	var n int
	w.db.QueryRow(`SELECT COUNT(*) FROM ibtn WHERE chat=? AND id=?`, chat, id).Scan(&n)
	return n > 0
}

// AnswerInteractive sends the choice back. With asText it sends the option's text as a normal message instead.
func (w *WA) AnswerInteractive(chat, id string, opt btnOpt, asText bool) error {
	j, err := types.ParseJID(chat)
	if err != nil || w.cli == nil {
		return errors.New("chat no válido")
	}
	_, _, orig := w.Interactive(chat, id)
	if orig == nil {
		return errors.New("no tengo guardado el mensaje con los botones")
	}
	var msg *waE2E.Message
	if asText {
		txt := opt.Label
		if i := strings.IndexByte(opt.Extra, 0); i >= 0 && strings.HasPrefix(opt.Kind, "l") || opt.Kind == "ilist" {
			txt = strings.SplitN(opt.Extra, "\x00", 2)[0]
		}
		msg = &waE2E.Message{Conversation: proto.String(txt)}
	} else {
		part := j.String()
		var raw string
		if w.db.QueryRow(`SELECT sender FROM rcpt WHERE id=?`, id).Scan(&raw) == nil && raw != "" {
			part = raw
		}
		ci := &waE2E.ContextInfo{StanzaID: proto.String(id), Participant: proto.String(part), QuotedMessage: orig}
		switch opt.Kind {
		case "breply":
			msg = &waE2E.Message{ButtonsResponseMessage: &waE2E.ButtonsResponseMessage{
				SelectedButtonID: proto.String(opt.ID), Response: &waE2E.ButtonsResponseMessage_SelectedDisplayText{SelectedDisplayText: opt.Label},
				Type: waE2E.ButtonsResponseMessage_DISPLAY_TEXT.Enum(), ContextInfo: ci}}
		case "lreply":
			parts := strings.SplitN(opt.Extra, "\x00", 2)
			lr := &waE2E.ListResponseMessage{Title: proto.String(parts[0]), ListType: waE2E.ListResponseMessage_SINGLE_SELECT.Enum(),
				SingleSelectReply: &waE2E.ListResponseMessage_SingleSelectReply{SelectedRowID: proto.String(opt.ID)}, ContextInfo: ci}
			if len(parts) > 1 && parts[1] != "" {
				lr.Description = proto.String(parts[1])
			}
			msg = &waE2E.Message{ListResponseMessage: lr}
		case "treply":
			msg = &waE2E.Message{TemplateButtonReplyMessage: &waE2E.TemplateButtonReplyMessage{
				SelectedID: proto.String(opt.ID), SelectedDisplayText: proto.String(opt.Label), SelectedIndex: proto.Uint32(uint32(opt.Index)), ContextInfo: ci}}
		case "ireply", "ilist":
			name, params := "quick_reply", map[string]any{"display_text": opt.Label, "id": opt.ID}
			text := opt.Label
			if opt.Kind == "ilist" {
				name = "single_select"
				text = strings.SplitN(opt.Extra, "\x00", 2)[0]
				params = map[string]any{"id": opt.ID}
			}
			pj, _ := json.Marshal(params)
			msg = &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
				Body:                       &waE2E.InteractiveResponseMessage_Body{Text: proto.String(text), Format: waE2E.InteractiveResponseMessage_Body_EXTENSIONS_1.Enum()},
				InteractiveResponseMessage: nil,
				ContextInfo:                ci,
			}}
			msg.InteractiveResponseMessage.InteractiveResponseMessage = &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{Name: proto.String(name), ParamsJSON: proto.String(string(pj)), Version: proto.Int32(3)}}
		default:
			return errors.New("esta opción no se envía")
		}
	}
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	sid := w.cli.GenerateMessageID()
	if _, err := w.cli.SendMessage(ctx, j, msg, whatsmeow.SendRequestExtra{ID: sid}); err != nil {
		return err
	}
	label := opt.Label
	w.store(j, sid, time.Now(), true, "Tú", label, stSent, false)
	return nil
}

// DeleteForEveryone revokes one of our own messages and marks it as deleted here.
func (w *WA) DeleteForEveryone(chat, id string) error {
	j, err := types.ParseJID(chat)
	if err != nil || w.cli == nil {
		return errors.New("chat no válido")
	}
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	if _, err := w.cli.SendMessage(ctx, j, w.cli.BuildRevoke(j, types.EmptyJID, id)); err != nil {
		return err
	}
	w.db.Exec(`UPDATE msgs SET text='[mensaje eliminado para todos]' WHERE chat=? AND id=?`, chat, id)
	w.db.Exec(`DELETE FROM ibtn WHERE chat=? AND id=?`, chat, id)
	if w.OnMsgs != nil {
		w.OnMsgs(chat)
	}
	return nil
}

// DeleteForMe removes a message here and asks the phone to remove it too (app state sync).
func (w *WA) DeleteForMe(chat, id string, fromMe bool, ts int64) error {
	j, err := types.ParseJID(chat)
	if err != nil || w.cli == nil {
		return errors.New("chat no válido")
	}
	part := "0"
	if j.Server == types.GroupServer && !fromMe {
		var raw string
		if w.db.QueryRow(`SELECT sender FROM rcpt WHERE id=?`, id).Scan(&raw) != nil || raw == "" {
			w.DeleteLocal(chat, id)
			return errors.New("solo se ha quitado en este equipo: en grupos no tengo guardado quién envió ese mensaje")
		}
		part = raw
	}
	fm := "0"
	if fromMe {
		fm = "1"
	}
	patch := appstate.PatchInfo{
		Type: appstate.WAPatchRegularHigh,
		Mutations: []appstate.MutationInfo{{
			Index:   []string{appstate.IndexDeleteMessageForMe, chat, id, fm, part},
			Version: 3,
			Value: &waSyncAction.SyncActionValue{
				DeleteMessageForMeAction: &waSyncAction.DeleteMessageForMeAction{DeleteMedia: proto.Bool(false), MessageTimestamp: proto.Int64(ts)},
			},
		}},
	}
	w.DeleteLocal(chat, id)
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	err = w.cli.SendAppState(ctx, patch)
	logCall("borrar para mí: error=%v", err)
	return err
}

var resentIDs sync.Map

// RecoverUnsupported asks the phone to send again recent messages this app stored as "no compatible"
// (bots with buttons received before 0.50). The copies arrive as normal messages and replace the text.
func (w *WA) RecoverUnsupported(chat string) int {
	if w.cli == nil || !w.cli.IsConnected() {
		return 0
	}
	rows, err := w.db.Query(`SELECT id, from_me FROM msgs WHERE chat=? AND text=? ORDER BY ts DESC LIMIT 12`, chat, "[mensaje no compatible]")
	if err != nil {
		return 0
	}
	type it struct {
		id string
		fm bool
	}
	var list []it
	for rows.Next() {
		var x it
		var fm int
		if rows.Scan(&x.id, &fm) == nil {
			x.fm = fm == 1
			list = append(list, x)
		}
	}
	rows.Close()
	n := 0
	for _, x := range list {
		if _, done := resentIDs.LoadOrStore(chat+"|"+x.id, true); done {
			continue
		}
		rawChat, sender := chat, ""
		w.db.QueryRow(`SELECT rawchat, sender FROM rcpt WHERE id=?`, x.id).Scan(&rawChat, &sender)
		cj, err := types.ParseJID(rawChat)
		if err != nil {
			continue
		}
		sj := cj
		if sender != "" {
			if p, err := types.ParseJID(sender); err == nil {
				sj = p
			}
		} else if cj.Server == types.GroupServer {
			continue // sender unknown in groups
		}
		if x.fm {
			sj = types.EmptyJID
			if w.cli.Store.ID != nil {
				sj = w.cli.Store.ID.ToNonAD()
			}
		}
		ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
		_, err = w.cli.SendPeerMessage(ctx, w.cli.BuildUnavailableMessageRequest(cj, sj, x.id))
		cancel()
		logCall("recuperar mensaje: error=%v", err)
		if err == nil {
			n++
		}
	}
	return n
}
