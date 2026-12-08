// wa-sched: scheduled WhatsApp messages sent from a server with its own linked-device session.
// It never logs message text or phone numbers.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

const (
	graceSecs   = 900 // do not send messages more than 15 minutes late
	maxPending  = 500
	maxTextLen  = 4000
	pinTries    = 5
	pinLifetime = 10 * time.Minute
)

var (
	dataDir = flag.String("data", "/var/lib/wa-sched", "directory for the session and the queue")
	rateH   = flag.Int("rate", 30, "máximo de programaciones por token y hora")
	notify  = flag.String("notify", "", "programa opcional que recibe cada alerta como único argumento (sin textos ni números)")
	listen  = flag.String("listen", "127.0.0.1:8742", "HTTP listen address (put a TLS reverse proxy in front)")
)

type app struct {
	db      *sql.DB
	cont    *sqlstore.Container
	cli     *whatsmeow.Client
	state   atomic.Value // string: connected, disconnected, loggedout, unpaired
	qrSeen  chan struct{}
	paired  chan struct{}
	sendMu  sync.Mutex
	started time.Time
}

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		log.Fatal("sin aleatoriedad")
	}
	return hex.EncodeToString(b)
}

func today() string { return time.Now().Format("2006-01-02") }

// alert logs a line starting with ALERTA and runs the optional notify program. It never carries texts or numbers.
func alert(msg string) {
	log.Print("ALERTA: " + msg)
	if *notify == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		exec.CommandContext(ctx, *notify, "wa-sched: "+msg).Run()
	}()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if x := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); net.ParseIP(x) != nil {
			return x
		}
	}
	return host
}

func (a *app) bump(tok, col string) {
	a.db.Exec(`INSERT INTO usage(tok,day,`+col+`) VALUES(?,?,1) ON CONFLICT(tok,day) DO UPDATE SET `+col+`=`+col+`+1`, tok, today())
}

func openApp() (*app, error) {
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return nil, err
	}
	a := &app{started: time.Now(), qrSeen: make(chan struct{}, 4), paired: make(chan struct{}, 2)}
	a.state.Store("disconnected")
	db, err := sql.Open("sqlite", "file:"+filepath.Join(*dataDir, "cola.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS sched(id INTEGER PRIMARY KEY AUTOINCREMENT, chat TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', text TEXT NOT NULL, at INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'pending', err TEXT NOT NULL DEFAULT '', tries INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL, done INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS tokens(hash TEXT PRIMARY KEY, device TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS usage(tok TEXT NOT NULL, day TEXT NOT NULL, sched INTEGER NOT NULL DEFAULT 0, sent INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(tok,day))`,
		`CREATE TABLE IF NOT EXISTS pin(id INTEGER PRIMARY KEY CHECK(id=1), hash TEXT NOT NULL, exp INTEGER NOT NULL, tries INTEGER NOT NULL DEFAULT 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			return nil, err
		}
	}
	a.db = db
	for _, q := range []string{
		`ALTER TABLE tokens ADD COLUMN last_used INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE tokens ADD COLUMN last_ip TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tokens ADD COLUMN created_ip TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tokens ADD COLUMN revoked INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sched ADD COLUMN tok TEXT NOT NULL DEFAULT ''`,
	} {
		db.Exec(q) // fails harmlessly when the column already exists
	}
	cont, err := sqlstore.New(context.Background(), "sqlite", "file:"+filepath.Join(*dataDir, "sesion.db")+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", waLog.Noop)
	if err != nil {
		return nil, err
	}
	a.cont = cont
	dev, err := cont.GetFirstDevice(context.Background())
	if err != nil {
		return nil, err
	}
	a.cli = whatsmeow.NewClient(dev, waLog.Noop)
	a.cli.AddEventHandler(a.onEvent)
	if dev.ID == nil {
		a.state.Store("unpaired")
	}
	return a, nil
}

func (a *app) onEvent(evt interface{}) {
	switch evt.(type) {
	case *events.QR:
		select {
		case a.qrSeen <- struct{}{}:
		default:
		}
	case *events.PairSuccess:
		log.Print("vinculado")
		select {
		case a.paired <- struct{}{}:
		default:
		}
	case *events.Connected:
		a.state.Store("connected")
		log.Print("conectado")
	case *events.Disconnected:
		if a.state.Load() != "loggedout" {
			a.state.Store("disconnected")
		}
		log.Print("desconectado")
	case *events.LoggedOut:
		a.state.Store("loggedout")
		alert("SESIÓN CERRADA desde el móvil: hay que volver a vincular con 'wa-sched pair'")
	}
}

func main() {
	flag.Parse()
	cmd := "serve"
	if flag.NArg() > 0 {
		cmd = flag.Arg(0)
	}
	a, err := openApp()
	if err != nil {
		log.Fatal(err)
	}
	switch cmd {
	case "serve":
		a.serve()
	case "pair":
		a.pair()
	case "enroll":
		a.enroll()
	case "tokens":
		a.listTokens()
	case "revoke":
		a.revoke(flag.Arg(1))
	case "revoke-all":
		res, _ := a.db.Exec(`UPDATE tokens SET revoked=1 WHERE revoked=0`)
		n, _ := res.RowsAffected()
		fmt.Println("Tokens revocados:", n)
		alert(fmt.Sprintf("revocados todos los tokens (%d)", n))
	case "status":
		fmt.Println("sesion:", a.state.Load(), "vinculado:", a.cli.Store.ID != nil)
		var n int
		a.db.QueryRow(`SELECT COUNT(*) FROM sched WHERE state='pending'`).Scan(&n)
		fmt.Println("pendientes:", n)
	default:
		fmt.Fprintln(os.Stderr, "uso: wa-sched [serve|pair|enroll|tokens|revoke ID|revoke-all|status]")
		os.Exit(2)
	}
}

// pair links this server as a new device using the phone-number code. The number is read from the
// environment (WA_PHONE) or from the terminal, kept in memory only and never printed or logged.
func (a *app) pair() {
	if a.cli.Store.ID != nil {
		fmt.Println("Ya está vinculado.")
		return
	}
	phone := strings.TrimSpace(os.Getenv("WA_PHONE"))
	os.Unsetenv("WA_PHONE")
	if phone == "" {
		fmt.Print("Número de teléfono con prefijo de país, solo dígitos: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		phone = strings.TrimSpace(line)
	}
	var d strings.Builder
	for _, r := range phone {
		if r >= '0' && r <= '9' {
			d.WriteRune(r)
		}
	}
	phone = d.String()
	if len(phone) < 8 {
		log.Fatal("número no válido")
	}
	if err := a.cli.Connect(); err != nil {
		log.Fatal("no se pudo conectar: ", err)
	}
	select {
	case <-a.qrSeen:
	case <-time.After(20 * time.Second):
		log.Fatal("WhatsApp no responde")
	}
	code, err := a.cli.PairPhone(context.Background(), phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err != nil {
		log.Fatal("no se pudo pedir el código: ", err)
	}
	fmt.Println()
	fmt.Println("CÓDIGO DE VINCULACIÓN (válido unos minutos):", code)
	fmt.Println("En el móvil: WhatsApp > Dispositivos vinculados > Vincular un dispositivo > Vincular con el número de teléfono.")
	select {
	case <-a.paired:
		time.Sleep(8 * time.Second)
		fmt.Println("Vinculado correctamente. Ya puedes arrancar el servicio.")
	case <-time.After(3 * time.Minute):
		log.Fatal("tiempo agotado sin vincular")
	}
	a.cli.Disconnect()
}

// enroll prints a one-time PIN (10 minutes, 5 tries) that the client exchanges for its token.
func (a *app) enroll() {
	n, _ := rand.Int(rand.Reader, big.NewInt(100000000))
	pin := fmt.Sprintf("%08d", n.Int64())
	_, err := a.db.Exec(`INSERT INTO pin(id,hash,exp,tries) VALUES(1,?,?,0) ON CONFLICT(id) DO UPDATE SET hash=excluded.hash, exp=excluded.exp, tries=0`, sha(pin), time.Now().Add(pinLifetime).Unix())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("PIN de un solo uso (10 minutos, 5 intentos):", pin)
	fmt.Println("Se introduce en el cliente: Programados > Conectar con el servidor.")
}

func (a *app) listTokens() {
	type tk struct {
		h, dev, cip, lip string
		cr, lu           int64
		rv               int
	}
	rs, err := a.db.Query(`SELECT hash,device,created,created_ip,last_used,last_ip,revoked FROM tokens ORDER BY created`)
	if err != nil {
		log.Fatal(err)
	}
	var all []tk
	for rs.Next() {
		var x tk
		rs.Scan(&x.h, &x.dev, &x.cr, &x.cip, &x.lu, &x.lip, &x.rv)
		all = append(all, x)
	}
	rs.Close()
	if len(all) == 0 {
		fmt.Println("No hay tokens.")
	}
	for _, x := range all {
		state := "activo"
		if x.rv == 1 {
			state = "REVOCADO"
		}
		last := "nunca"
		if x.lu > 0 {
			last = time.Unix(x.lu, 0).Format("2006-01-02 15:04")
		}
		fmt.Printf("%s  %s  dispositivo=%q  alta=%s desde %s  último uso=%s desde %s\n", x.h[:8], state, x.dev, time.Unix(x.cr, 0).Format("2006-01-02 15:04"), x.cip, last, x.lip)
		us, err := a.db.Query(`SELECT day,sched,sent FROM usage WHERE tok=? ORDER BY day DESC LIMIT 7`, x.h[:8])
		if err != nil {
			continue
		}
		for us.Next() {
			var d string
			var sc, se int
			us.Scan(&d, &sc, &se)
			fmt.Printf("    %s  programados=%d  enviados=%d\n", d, sc, se)
		}
		us.Close()
	}
}

func (a *app) revoke(id string) {
	id = strings.ToLower(strings.TrimSpace(id))
	if len(id) < 4 {
		log.Fatal("uso: wa-sched revoke ID (mínimo 4 caracteres, mira 'wa-sched tokens')")
	}
	var hs []string
	rs, _ := a.db.Query(`SELECT hash FROM tokens WHERE revoked=0 AND hash LIKE ?`, id+"%")
	for rs.Next() {
		var h string
		rs.Scan(&h)
		hs = append(hs, h)
	}
	rs.Close()
	if len(hs) != 1 {
		log.Fatalf("el id coincide con %d tokens activos; usa más caracteres", len(hs))
	}
	a.db.Exec(`UPDATE tokens SET revoked=1 WHERE hash=?`, hs[0])
	fmt.Println("Revocado:", hs[0][:8])
	alert("token revocado " + hs[0][:8])
}

func (a *app) serve() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if a.cli.Store.ID != nil {
		if err := a.cli.Connect(); err != nil {
			log.Print("no se pudo conectar: ", err)
		}
	} else {
		log.Print("sin vincular: ejecuta 'wa-sched pair'")
	}
	go a.sender(ctx)
	go func() {
		for {
			cut := time.Now().Add(-30 * 24 * time.Hour).Unix()
			a.db.Exec(`DELETE FROM sched WHERE state<>'pending' AND done>0 AND done<?`, cut)
			a.db.Exec(`DELETE FROM usage WHERE day<?`, time.Now().Add(-90*24*time.Hour).Format("2006-01-02"))
			select {
			case <-ctx.Done():
				return
			case <-time.After(6 * time.Hour):
			}
		}
	}()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/enroll", a.hEnroll)
	mux.HandleFunc("/v1/status", a.auth(a.hStatus))
	mux.HandleFunc("/v1/sched", a.auth(a.hSched))
	mux.HandleFunc("/v1/sched/", a.auth(a.hSchedID))
	srv := &http.Server{Addr: *listen, Handler: mux, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		srv.Shutdown(sc)
	}()
	log.Print("escuchando en ", *listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	a.cli.Disconnect()
}

func (a *app) sender(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.tick(ctx)
		}
	}
}

type row struct {
	ID    int64  `json:"id"`
	Chat  string `json:"chat"`
	Name  string `json:"name"`
	Text  string `json:"text,omitempty"`
	At    int64  `json:"at"`
	State string `json:"state"`
	Err   string `json:"err,omitempty"`
}

func (a *app) tick(ctx context.Context) {
	now := time.Now().Unix()
	rs, err := a.db.Query(`SELECT id,chat,text,at,tries FROM sched WHERE state='pending' AND at<=? ORDER BY at LIMIT 20`, now)
	if err != nil {
		return
	}
	type d struct {
		id         int64
		chat, text string
		at         int64
		tries      int
	}
	var due []d
	for rs.Next() {
		var x d
		rs.Scan(&x.id, &x.chat, &x.text, &x.at, &x.tries)
		due = append(due, x)
	}
	rs.Close()
	for _, x := range due {
		if now-x.at > graceSecs {
			a.db.Exec(`UPDATE sched SET state='expired', text='', err='no se envió a tiempo (servidor sin conexión)', done=? WHERE id=?`, now, x.id)
			log.Printf("programado %d caducado", x.id)
			continue
		}
		if a.cli.Store.ID == nil || !a.cli.IsConnected() {
			continue
		}
		j, err := types.ParseJID(x.chat)
		if err != nil {
			a.db.Exec(`UPDATE sched SET state='failed', text='', err='chat no válido', done=? WHERE id=?`, now, x.id)
			continue
		}
		sc, cancel := context.WithTimeout(ctx, 45*time.Second)
		_, err = a.cli.SendMessage(sc, j, &waE2E.Message{Conversation: proto.String(x.text)})
		cancel()
		if err != nil {
			tr := x.tries + 1
			if tr >= 3 {
				a.db.Exec(`UPDATE sched SET state='failed', text='', err=?, tries=?, done=? WHERE id=?`, "WhatsApp no aceptó el envío", tr, now, x.id)
			} else {
				a.db.Exec(`UPDATE sched SET tries=? WHERE id=?`, tr, x.id)
			}
			log.Printf("programado %d: fallo de envío (intento %d)", x.id, tr)
			continue
		}
		a.db.Exec(`UPDATE sched SET state='sent', text='', done=? WHERE id=?`, time.Now().Unix(), x.id)
		var tk string
		a.db.QueryRow(`SELECT tok FROM sched WHERE id=?`, x.id).Scan(&tk)
		if tk != "" {
			a.bump(tk, "sent")
		}
		log.Printf("programado %d enviado", x.id)
		time.Sleep(2*time.Second + time.Duration(time.Now().UnixNano()%2000)*time.Millisecond)
	}
}

func jsonOut(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

type tokKey struct{}

func (a *app) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if h == "" || h == r.Header.Get("Authorization") {
			jsonOut(w, 401, map[string]string{"error": "sin token"})
			return
		}
		hh := sha(h)
		var got string
		var rv int
		if a.db.QueryRow(`SELECT hash,revoked FROM tokens WHERE hash=?`, hh).Scan(&got, &rv) != nil || subtle.ConstantTimeCompare([]byte(got), []byte(hh)) != 1 || rv == 1 {
			time.Sleep(500 * time.Millisecond)
			ip := clientIP(r)
			if rv == 1 {
				alert("uso de un token revocado " + got[:8] + " desde " + ip)
			}
			jsonOut(w, 401, map[string]string{"error": "token no válido"})
			return
		}
		ip := clientIP(r)
		var prevIP string
		var prevUsed int64
		a.db.QueryRow(`SELECT last_ip,last_used FROM tokens WHERE hash=?`, hh).Scan(&prevIP, &prevUsed)
		if prevIP != "" && prevIP != ip && prevUsed > time.Now().Add(-24*time.Hour).Unix() {
			alert(fmt.Sprintf("token %s usado desde una IP nueva (%s, antes %s)", hh[:8], ip, prevIP))
		}
		a.db.Exec(`UPDATE tokens SET last_used=?, last_ip=? WHERE hash=?`, time.Now().Unix(), ip, hh)
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		r = r.WithContext(context.WithValue(r.Context(), tokKey{}, hh[:8]))
		next(w, r)
	}
}

func (a *app) hEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jsonOut(w, 405, nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var in struct{ Pin, Device string }
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		jsonOut(w, 400, map[string]string{"error": "petición no válida"})
		return
	}
	var hash string
	var exp int64
	var tries int
	err := a.db.QueryRow(`SELECT hash,exp,tries FROM pin WHERE id=1`).Scan(&hash, &exp, &tries)
	if err != nil || time.Now().Unix() > exp || tries >= pinTries {
		time.Sleep(time.Second)
		jsonOut(w, 403, map[string]string{"error": "no hay PIN activo; pide uno nuevo en el servidor"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(sha(strings.TrimSpace(in.Pin)))) != 1 {
		a.db.Exec(`UPDATE pin SET tries=tries+1 WHERE id=1`)
		if tries+1 >= pinTries {
			alert("PIN de alta agotado por intentos fallidos; último intento desde " + clientIP(r))
		}
		time.Sleep(time.Second)
		jsonOut(w, 403, map[string]string{"error": "PIN incorrecto"})
		return
	}
	a.db.Exec(`DELETE FROM pin WHERE id=1`)
	tok := randHex(32)
	dev := in.Device
	if len(dev) > 40 {
		dev = dev[:40]
	}
	a.db.Exec(`INSERT INTO tokens(hash,device,created,created_ip) VALUES(?,?,?,?)`, sha(tok), dev, time.Now().Unix(), clientIP(r))
	alert(fmt.Sprintf("NUEVO cliente enlazado: token %s, desde %s", sha(tok)[:8], clientIP(r)))
	jsonOut(w, 200, map[string]string{"token": tok})
}

func (a *app) hStatus(w http.ResponseWriter, r *http.Request) {
	var n int
	a.db.QueryRow(`SELECT COUNT(*) FROM sched WHERE state='pending'`).Scan(&n)
	st, _ := a.state.Load().(string)
	jsonOut(w, 200, map[string]any{"session": st, "pending": n, "now": time.Now().Unix()})
}

func (a *app) hSched(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "POST":
		var in row
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			jsonOut(w, 400, map[string]string{"error": "petición no válida"})
			return
		}
		j, err := types.ParseJID(in.Chat)
		if err != nil || (j.Server != types.DefaultUserServer && j.Server != types.GroupServer && j.Server != types.HiddenUserServer) {
			jsonOut(w, 400, map[string]string{"error": "chat no válido"})
			return
		}
		if strings.TrimSpace(in.Text) == "" || len(in.Text) > maxTextLen {
			jsonOut(w, 400, map[string]string{"error": "texto vacío o demasiado largo"})
			return
		}
		now := time.Now().Unix()
		if in.At < now-60 || in.At > now+366*86400 {
			jsonOut(w, 400, map[string]string{"error": "hora fuera de rango"})
			return
		}
		tk, _ := r.Context().Value(tokKey{}).(string)
		var hourly int
		a.db.QueryRow(`SELECT COUNT(*) FROM sched WHERE tok=? AND created>?`, tk, now-3600).Scan(&hourly)
		if hourly >= *rateH {
			alert(fmt.Sprintf("LÍMITE superado: token %s, %d programaciones en la última hora", tk, hourly))
			jsonOut(w, 429, map[string]string{"error": "demasiadas programaciones en una hora"})
			return
		}
		if hourly+1 == *rateH/2 {
			alert(fmt.Sprintf("pico de uso: token %s ya lleva %d programaciones en una hora", tk, hourly+1))
		}
		var n int
		a.db.QueryRow(`SELECT COUNT(*) FROM sched WHERE state='pending'`).Scan(&n)
		if n >= maxPending {
			jsonOut(w, 429, map[string]string{"error": "cola llena"})
			return
		}
		if len(in.Name) > 100 {
			in.Name = in.Name[:100]
		}
		res, err := a.db.Exec(`INSERT INTO sched(chat,name,text,at,created,tok) VALUES(?,?,?,?,?,?)`, j.String(), in.Name, in.Text, in.At, now, tk)
		if err != nil {
			jsonOut(w, 500, map[string]string{"error": "no se pudo guardar"})
			return
		}
		id, _ := res.LastInsertId()
		a.bump(tk, "sched")
		jsonOut(w, 200, map[string]any{"id": id})
	case "GET":
		rs, err := a.db.Query(`SELECT id,chat,name,at,state,err FROM sched WHERE state='pending' OR done>? ORDER BY at`, time.Now().Add(-7*24*time.Hour).Unix())
		if err != nil {
			jsonOut(w, 500, nil)
			return
		}
		defer rs.Close()
		out := []row{}
		for rs.Next() {
			var x row
			rs.Scan(&x.ID, &x.Chat, &x.Name, &x.At, &x.State, &x.Err)
			out = append(out, x)
		}
		jsonOut(w, 200, out)
	default:
		jsonOut(w, 405, nil)
	}
}

func (a *app) hSchedID(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/v1/sched/"), 10, 64)
	if err != nil || r.Method != "DELETE" {
		jsonOut(w, 400, nil)
		return
	}
	res, _ := a.db.Exec(`UPDATE sched SET state='cancelled', text='', done=? WHERE id=? AND state='pending'`, time.Now().Unix(), id)
	if n, _ := res.RowsAffected(); n == 0 {
		jsonOut(w, 409, map[string]string{"error": "ya no está pendiente"})
		return
	}
	jsonOut(w, 200, map[string]any{"ok": true})
}
