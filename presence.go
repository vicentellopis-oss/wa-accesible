package main

import (
	"fmt"
	"sync"
	"time"
	_ "time/tzdata"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type presInfo struct {
	online bool
	last   time.Time
	at     time.Time
}

var (
	presMu  sync.Mutex
	presMap = map[string]presInfo{}
)

func (w *WA) onPresence(e *events.Presence) {
	k := w.canon(e.From).String()
	presMu.Lock()
	presMap[k] = presInfo{online: !e.Unavailable, last: e.LastSeen, at: time.Now()}
	presMu.Unlock()
	if w.OnPresence != nil {
		w.OnPresence(k)
	}
}

// WatchPresence pide a WhatsApp la presencia de un contacto 1:1.
func (w *WA) WatchPresence(chat string) {
	j, err := types.ParseJID(chat)
	if err != nil || j.Server != types.DefaultUserServer || w.cli == nil || !w.cli.IsConnected() {
		return
	}
	go w.cli.SubscribePresence(w.ctx, j)
}

// PresenceText devuelve "en línea", "última vez ..." o "" si el contacto no lo muestra.
func (w *WA) PresenceText(chat string) string {
	j, err := types.ParseJID(chat)
	if err != nil {
		return ""
	}
	presMu.Lock()
	p, ok := presMap[w.canon(j).String()]
	presMu.Unlock()
	if !ok || time.Since(p.at) > 10*time.Minute && p.online {
		return ""
	}
	if p.online {
		return "en línea"
	}
	if p.last.IsZero() || p.last.Unix() <= 0 {
		return ""
	}
	loc, e := time.LoadLocation("Europe/Madrid")
	if e != nil {
		loc = time.Local
	}
	l := p.last.In(loc)
	now := time.Now().In(loc)

	switch {
	case l.YearDay() == now.YearDay() && l.Year() == now.Year():
		return fmt.Sprintf("última vez hoy a las %02d:%02d", l.Hour(), l.Minute())
	case now.Sub(l) < 48*time.Hour && l.YearDay() == now.AddDate(0, 0, -1).YearDay():
		return fmt.Sprintf("última vez ayer a las %02d:%02d", l.Hour(), l.Minute())
	}
	return fmt.Sprintf("última vez el %02d/%02d a las %02d:%02d", l.Day(), int(l.Month()), l.Hour(), l.Minute())
}
