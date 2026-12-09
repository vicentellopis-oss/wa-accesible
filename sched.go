package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const schedBase = "https://conecta.vicentellopis.es/wa-api"

type schedItem struct {
	ID   string `json:"id"`
	Chat string `json:"chat"`
	Name string `json:"name"`
	At   int64  `json:"at"`
	Secs int    `json:"secs"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

func schedReq(key, method, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequest(method, schedBase+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "audio/ogg")
	}
	c := &http.Client{Timeout: 90 * time.Second}
	r, err := c.Do(req)
	if err != nil {
		return nil, errors.New("no hay conexión con tu servidor")
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if r.StatusCode == 401 {
		return nil, errors.New("la clave del servidor no es válida")
	}
	if r.StatusCode/100 != 2 {
		return nil, errors.New(strings.TrimSpace(string(b)))
	}
	return b, nil
}

func schedPost(key, chat, name string, secs int, at time.Time, ogg []byte) error {
	p := "/v1/sched?chat=" + url.QueryEscape(chat) + "&name=" + url.QueryEscape(name) + "&secs=" + strconv.Itoa(secs) + "&at=" + strconv.FormatInt(at.Unix(), 10)
	_, err := schedReq(key, "POST", p, ogg)
	return err
}

func schedList(key string) ([]schedItem, error) {
	b, err := schedReq(key, "GET", "/v1/sched", nil)
	if err != nil {
		return nil, err
	}
	var l []schedItem
	err = json.Unmarshal(b, &l)
	return l, err
}

func schedCancel(key, id string) error {
	_, err := schedReq(key, "POST", "/v1/sched/cancel?id="+url.QueryEscape(id), nil)
	return err
}

// schedAccount returns the name of the server's active WhatsApp account (the one that will send).
func schedAccount(key string) string {
	b, err := schedReq(key, "GET", "/v1/accounts", nil)
	if err != nil {
		return ""
	}
	var a []struct {
		Name   string `json:"name"`
		Active bool   `json:"active"`
	}
	json.Unmarshal(b, &a)
	for _, x := range a {
		if x.Active {
			return x.Name
		}
	}
	return ""
}

var diasES = []string{"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"}
var mesesES = []string{"", "enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"}

func whenES(t time.Time) string {
	return fmt.Sprintf("%s %d de %s a las %02d:%02d", diasES[t.Weekday()], t.Day(), mesesES[t.Month()], t.Hour(), t.Minute())
}

// parseWhen accepts date: hoy, mañana, dd/mm, dd/mm/aaaa (also - or .), time: HH:MM, HH.MM or HH.
func parseWhen(d, h string, now time.Time) (time.Time, error) {
	d = strings.ToLower(strings.TrimSpace(d))
	h = strings.TrimSpace(h)
	var day time.Time
	switch d {
	case "hoy":
		day = now
	case "mañana", "manana":
		day = now.AddDate(0, 0, 1)
	default:
		f := strings.FieldsFunc(d, func(r rune) bool { return r == '/' || r == '-' || r == '.' || r == ' ' })
		if len(f) < 2 || len(f) > 3 {
			return time.Time{}, errors.New("La fecha no se entiende. Escribe día y mes, por ejemplo 15/12, o hoy, o mañana")
		}
		dd, e1 := strconv.Atoi(f[0])
		mm, e2 := strconv.Atoi(f[1])
		yy := now.Year()
		if len(f) == 3 {
			y, e3 := strconv.Atoi(f[2])
			if e3 != nil {
				return time.Time{}, errors.New("El año no se entiende")
			}
			if y < 100 {
				y += 2000
			}
			yy = y
		}
		if e1 != nil || e2 != nil || mm < 1 || mm > 12 || dd < 1 || dd > 31 {
			return time.Time{}, errors.New("La fecha no se entiende. Escribe día y mes, por ejemplo 15/12")
		}
		day = time.Date(yy, time.Month(mm), dd, 0, 0, 0, 0, now.Location())
		if day.Day() != dd {
			return time.Time{}, errors.New("Ese día no existe en ese mes")
		}
		if len(f) == 2 && day.Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())) {
			day = day.AddDate(1, 0, 0)
		}
	}
	hf := strings.FieldsFunc(h, func(r rune) bool { return r == ':' || r == '.' || r == ' ' || r == 'h' })
	if len(hf) < 1 || len(hf) > 2 {
		return time.Time{}, errors.New("La hora no se entiende. Escribe por ejemplo 18:30")
	}
	hh, e1 := strconv.Atoi(hf[0])
	mi := 0
	var e2 error
	if len(hf) == 2 {
		mi, e2 = strconv.Atoi(hf[1])
	}
	if e1 != nil || e2 != nil || hh < 0 || hh > 23 || mi < 0 || mi > 59 {
		return time.Time{}, errors.New("La hora no se entiende. Escribe por ejemplo 18:30, en formato de 24 horas")
	}
	t := time.Date(day.Year(), day.Month(), day.Day(), hh, mi, 0, 0, now.Location())
	if t.Before(now.Add(30 * time.Second)) {
		return time.Time{}, errors.New("Esa hora ya ha pasado o es demasiado pronto")
	}
	return t, nil
}

// wavData returns the fmt chunk and PCM data of a WAV.
func wavParts(w []byte) (fmtc, data []byte, err error) {
	if len(w) < 12 || string(w[0:4]) != "RIFF" {
		return nil, nil, errors.New("wav no válido")
	}
	i := 12
	for i+8 <= len(w) {
		id := string(w[i : i+4])
		n := int(binary.LittleEndian.Uint32(w[i+4 : i+8]))
		i += 8
		if n < 0 || i+n > len(w) {
			n = len(w) - i
		}
		switch id {
		case "fmt ":
			fmtc = w[i : i+n]
		case "data":
			data = w[i : i+n]
		}
		i += n + n&1
	}
	if fmtc == nil || data == nil {
		return nil, nil, errors.New("wav incompleto")
	}
	return fmtc, data, nil
}

// wavConcat joins two WAV recordings of the same format into one.
func wavConcat(a, b []byte) ([]byte, error) {
	fa, da, err := wavParts(a)
	if err != nil {
		return nil, err
	}
	fb, db, err := wavParts(b)
	if err != nil {
		return nil, err
	}
	if len(fa) < 16 || len(fb) < 16 || !bytes.Equal(fa[:16], fb[:16]) {
		return nil, errors.New("las dos partes tienen distinto formato")
	}
	var o bytes.Buffer
	dl := uint32(len(da) + len(db))
	o.WriteString("RIFF")
	binary.Write(&o, binary.LittleEndian, 36+dl)
	o.WriteString("WAVEfmt ")
	binary.Write(&o, binary.LittleEndian, uint32(16))
	o.Write(fa[:16])
	o.WriteString("data")
	binary.Write(&o, binary.LittleEndian, dl)
	o.Write(da)
	o.Write(db)
	return o.Bytes(), nil
}

func schedPostText(key, chat, name, text string, at time.Time) error {
	p := "/v1/sched?kind=text&chat=" + url.QueryEscape(chat) + "&name=" + url.QueryEscape(name) + "&at=" + strconv.FormatInt(at.Unix(), 10)
	req, err := http.NewRequest("POST", schedBase+p, strings.NewReader(text))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	r, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return errors.New("no hay conexión con tu servidor")
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	if r.StatusCode == 401 {
		return errors.New("la clave del servidor no es válida")
	}
	if r.StatusCode/100 != 2 {
		return errors.New(strings.TrimSpace(string(b)))
	}
	return nil
}
