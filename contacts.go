package main

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow/types"
)

var (
	grpMu    sync.Mutex
	grpCache []chatRow
	grpAt    time.Time
)

func fold(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch r {
		case 'á', 'à', 'ä', 'â':
			r = 'a'
		case 'é', 'è', 'ë', 'ê':
			r = 'e'
		case 'í', 'ì', 'ï', 'î':
			r = 'i'
		case 'ó', 'ò', 'ö', 'ô':
			r = 'o'
		case 'ú', 'ù', 'ü', 'û':
			r = 'u'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// digitsOnly returns the phone number typed in s (digits, with optional +, spaces, dashes), or "".
func digitsOnly(s string) string {
	var d strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsDigit(r):
			d.WriteRune(r)
		case r == '+' || r == ' ' || r == '-' || r == '(' || r == ')' || r == '.':
		default:
			return ""
		}
	}
	return d.String()
}

// RefreshGroups loads the joined groups in the background so searches can find them.
func (w *WA) RefreshGroups() {
	if w.cli == nil || w.cli.Store.ID == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
		defer cancel()
		gs, err := w.cli.GetJoinedGroups(ctx)
		if err != nil {
			return
		}
		var out []chatRow
		for _, g := range gs {
			if g.Name != "" {
				out = append(out, chatRow{JID: g.JID.String(), Name: g.Name})
				w.db.Exec(`UPDATE chats SET name=? WHERE jid=? AND name=''`, g.Name, g.JID.String())
			}
		}
		grpMu.Lock()
		grpCache, grpAt = out, time.Now()
		grpMu.Unlock()
	}()
}

// Search finds chats, contacts and groups whose name contains q. An empty q lists everything.
func (w *WA) Search(q string) []chatRow {
	if w.db == nil || w.cli == nil {
		return nil
	}
	q = fold(strings.TrimSpace(q))
	seen := map[string]bool{}
	var out []chatRow
	add := func(jid, name string) {
		if name == "" || seen[jid] {
			return
		}
		if q != "" && !strings.Contains(fold(name), q) && !strings.Contains(jid, q) {
			return
		}
		seen[jid] = true
		out = append(out, chatRow{JID: jid, Name: name})
	}
	for _, c := range w.Chats() {
		if c.Archived {
			add(c.JID, c.Name+", archivado")
		} else {
			add(c.JID, c.Name)
		}
	}
	grpMu.Lock()
	for _, g := range grpCache {
		add(g.JID, g.Name)
	}
	stale := time.Since(grpAt) > 5*time.Minute
	grpMu.Unlock()
	if stale {
		w.RefreshGroups()
	}
	if w.cli.Store.Contacts != nil {
		if all, err := w.cli.Store.Contacts.GetAllContacts(w.ctx); err == nil {
			var extra []chatRow
			for j, ci := range all {
				if j.Server != types.DefaultUserServer && j.Server != types.HiddenUserServer {
					continue
				}
				name := ""
				for _, n := range []string{ci.FullName, ci.FirstName, ci.PushName, ci.BusinessName} {
					if n != "" {
						name = n
						break
					}
				}
				if name == "" {
					continue
				}
				cj := w.canon(j)
				if cj.Server == types.HiddenUserServer {
					continue // cannot start a chat with an unresolved hidden id
				}
				extra = append(extra, chatRow{JID: cj.String(), Name: name})
			}
			sort.Slice(extra, func(a, b int) bool { return fold(extra[a].Name) < fold(extra[b].Name) })
			for _, e := range extra {
				add(e.JID, e.Name)
			}
		}
	}
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

// ResolveNumber checks that a typed phone number is on WhatsApp and returns the chat to open.
func (w *WA) ResolveNumber(digits string) (chatRow, error) {
	if len(digits) < 8 || len(digits) > 15 {
		return chatRow{}, errors.New("El número debe llevar el prefijo del país, por ejemplo 34 y después el número")
	}
	ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
	defer cancel()
	res, err := w.cli.IsOnWhatsApp(ctx, []string{"+" + digits})
	if err != nil {
		return chatRow{}, errors.New("No he podido comprobar el número, revisa la conexión")
	}
	if len(res) == 0 || !res[0].IsIn {
		return chatRow{}, errors.New("Ese número no está en WhatsApp")
	}
	j := w.canon(res[0].JID)
	return chatRow{JID: j.String(), Name: w.chatName(j)}, nil
}

// GroupMembers lists the people in a group, administrators marked.
func (w *WA) GroupMembers(chat string) (string, []string, error) {
	j, err := types.ParseJID(chat)
	if err != nil || j.Server != types.GroupServer {
		return "", nil, errors.New("Esto no es un grupo")
	}
	ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
	defer cancel()
	gi, err := w.cli.GetGroupInfo(ctx, j)
	if err != nil {
		return "", nil, errors.New("No he podido obtener los miembros del grupo")
	}
	var out []string
	for _, p := range gi.Participants {
		name := ""
		if w.cli.Store.ID != nil && (p.JID.User == w.cli.Store.ID.User || p.PhoneNumber.User == w.cli.Store.ID.User || (!w.cli.Store.GetLID().IsEmpty() && p.JID.User == w.cli.Store.GetLID().User)) {
			name = "Tú"
		}
		for _, cand := range []types.JID{p.PhoneNumber, p.JID, p.LID} {
			if name == "" && !cand.IsEmpty() {
				name = w.contactName(cand)
			}
		}
		if name == "" {
			name = p.DisplayName
		}
		if name == "" && !p.PhoneNumber.IsEmpty() {
			name = "+" + p.PhoneNumber.User
		}
		if name == "" {
			name = "Participante sin nombre"
		}
		if p.IsSuperAdmin {
			name += ", creador"
		} else if p.IsAdmin {
			name += ", administrador"
		}
		out = append(out, name)
	}
	sort.Slice(out, func(a, b int) bool { return fold(out[a]) < fold(out[b]) })
	return gi.Name, out, nil
}

// GroupMentionables lists the other members of a group for @mentions. Contact carries the JID
// to mention; Name is what appears after the @ in the compose box. Num is the number or id
// that replaces the name in the text actually sent.
type Mentionable struct {
	Contact
	Num string
}

func (w *WA) GroupMentionables(chat string) ([]Mentionable, error) {
	j, err := types.ParseJID(chat)
	if err != nil || j.Server != types.GroupServer {
		return nil, errors.New("Esto no es un grupo")
	}
	ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
	defer cancel()
	gi, err := w.cli.GetGroupInfo(ctx, j)
	if err != nil {
		return nil, errors.New("No he podido obtener los miembros del grupo")
	}
	var out []Mentionable
	for _, p := range gi.Participants {
		if w.cli.Store.ID != nil && (p.JID.User == w.cli.Store.ID.User || p.PhoneNumber.User == w.cli.Store.ID.User || (!w.cli.Store.GetLID().IsEmpty() && p.JID.User == w.cli.Store.GetLID().User)) {
			continue
		}
		name := ""
		for _, cand := range []types.JID{p.PhoneNumber, p.JID, p.LID} {
			if name == "" && !cand.IsEmpty() {
				name = w.contactName(cand)
			}
		}
		if name == "" {
			name = p.DisplayName
		}
		if name == "" && !p.PhoneNumber.IsEmpty() {
			name = "+" + p.PhoneNumber.User
		}
		if name == "" {
			continue
		}
		num := p.JID.User
		if !p.PhoneNumber.IsEmpty() {
			num = p.PhoneNumber.User
		}
		out = append(out, Mentionable{Contact: Contact{JID: p.JID.ToNonAD(), Name: name}, Num: num})
	}
	sort.Slice(out, func(a, b int) bool { return fold(out[a].Name) < fold(out[b].Name) })
	return out, nil
}
