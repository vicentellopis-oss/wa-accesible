package main

import (
	"time"

	voip "github.com/w3nder/whatsmeow-voip"
	"go.mau.fi/whatsmeow/types"
)

// Registro de llamadas propio: WhatsApp no sincroniza el del móvil con un dispositivo vinculado,
// así que solo hay llamadas desde que existe esta tabla.

type CallRow struct {
	ID       string `json:"id"`
	Chat     string `json:"chat"`
	Name     string `json:"name"`
	TS       int64  `json:"ts"`
	Outgoing bool   `json:"outgoing"`
	Video    bool   `json:"video"`
	Group    bool   `json:"group"`
	Status   string `json:"status"` // missed, answered, rejected, other_device, unanswered, ringing
	Dur      int    `json:"dur"`    // seconds
	Label    string `json:"label"`
}

func (w *WA) initCallLog() {
	w.db.Exec(`CREATE TABLE IF NOT EXISTS calllog(id TEXT PRIMARY KEY, chat TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', ts INTEGER NOT NULL, outgoing INTEGER NOT NULL DEFAULT 0, video INTEGER NOT NULL DEFAULT 0, grp INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'ringing', dur INTEGER NOT NULL DEFAULT 0)`)
	// llamadas que se quedaron "sonando" por un reinicio: perdidas
	w.db.Exec(`UPDATE calllog SET status='missed' WHERE status='ringing' AND outgoing=0`)
	w.db.Exec(`UPDATE calllog SET status='unanswered' WHERE status='ringing' AND outgoing=1`)
}

func (w *WA) logCallStart(id, chat, name string, ts time.Time, out, video, group bool) {
	if id == "" {
		return
	}
	st := "ringing"
	w.db.Exec(`INSERT OR IGNORE INTO calllog(id,chat,name,ts,outgoing,video,grp,status) VALUES(?,?,?,?,?,?,?,?)`,
		id, chat, name, ts.Unix(), b2i(out), b2i(video), b2i(group), st)
}

func (w *WA) logCallStatus(id, status string) {
	if id == "" {
		return
	}
	w.db.Exec(`UPDATE calllog SET status=? WHERE id=?`, status, id)
}

func (w *WA) logCallDur(id string, d time.Duration) {
	if id == "" {
		return
	}
	w.db.Exec(`UPDATE calllog SET dur=? WHERE id=?`, int(d.Seconds()), id)
}

// trackCall vigila una llamada con handle: anota cuándo conecta el audio y la duración al terminar.
func (w *WA) trackCall(h *voip.CallHandle, out bool) {
	id := h.CallID()
	go func() {
		defer recovered("registro de llamada")
		var connAt time.Time
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-h.Ended():
				if !connAt.IsZero() {
					w.logCallStatus(id, "answered")
					w.logCallDur(id, time.Since(connAt))
				} else if out {
					w.logCallStatus(id, "unanswered")
				} else {
					w.logCallStatus(id, "answered")
				}
				w.publishCalls()
				return
			case <-tick.C:
				if connAt.IsZero() && h.MediaConnected() {
					connAt = time.Now()
					w.logCallStatus(id, "answered")
				}
			}
		}
	}()
}

func (w *WA) publishCalls() {
	if w.OnCalls != nil {
		w.OnCalls()
	}
}


func callLabel(r CallRow) string {
	dir := "Llamada entrante"
	if r.Outgoing {
		dir = "Llamada saliente"
	}
	if r.Group {
		dir = "Llamada de grupo"
	}
	kind := "audio"
	if r.Video {
		kind = "vídeo"
	}
	res := ""
	switch r.Status {
	case "missed":
		res = "perdida"
	case "answered":
		res = "contestada"
		if r.Dur > 0 {
			res += ", " + durText(r.Dur)
		}
	case "rejected":
		res = "rechazada"
	case "other_device":
		res = "contestada en otro dispositivo"
	case "unanswered":
		res = "sin respuesta"
	default:
		res = "en curso"
	}
	if r.Outgoing && r.Status == "answered" && r.Dur > 0 {
		res = durText(r.Dur)
	}
	return r.Name + ", " + dir + ", " + kind + ", " + res + ", " + whenText(time.Unix(r.TS, 0))
}

func durText(s int) string {
	m, sec := s/60, s%60
	if m == 0 {
		return plural(sec, "segundo", "segundos")
	}
	if sec == 0 {
		return plural(m, "minuto", "minutos")
	}
	return plural(m, "minuto", "minutos") + " " + plural(sec, "segundo", "segundos")
}

func plural(n int, a, b string) string {
	if n == 1 {
		return "1 " + a
	}
	return citoa(n) + " " + b
}

func citoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func whenText(t time.Time) string {
	now := time.Now()
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	n := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	days := int(n.Sub(d).Hours() / 24)
	hm := t.Format("15:04")
	switch {
	case days == 0:
		return "hoy " + hm
	case days == 1:
		return "ayer " + hm
	}
	return t.Format("02/01/2006") + " " + hm
}

// CallLog devuelve las llamadas más recientes primero.
func (w *WA) CallLog(limit int) []CallRow {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := w.db.Query(`SELECT id,chat,name,ts,outgoing,video,grp,status,dur FROM calllog ORDER BY ts DESC LIMIT ?`, limit)
	out := []CallRow{}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var r CallRow
		var o, v, g int
		if rows.Scan(&r.ID, &r.Chat, &r.Name, &r.TS, &o, &v, &g, &r.Status, &r.Dur) != nil {
			continue
		}
		r.Outgoing, r.Video, r.Group = o == 1, v == 1, g == 1
		if jj, err := types.ParseJID(r.Chat); err == nil {
			if n := w.chatName(jj); n != "" {
				r.Name = n
			}
		}
		r.Label = callLabel(r)
		out = append(out, r)
	}
	return out
}

func (w *WA) DeleteCallLog(id string) {
	if id == "" || id == "all" {
		w.db.Exec(`DELETE FROM calllog`)
	} else {
		w.db.Exec(`DELETE FROM calllog WHERE id=?`, id)
	}
}
