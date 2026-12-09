package main

import (
	"context"
	"fmt"
	"image"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"go.mau.fi/whatsmeow/types"
	"sync"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

const appVersion = "0.98"

type viewKind int

const (
	vPair viewKind = iota
	vList
	vChat
)

type chatModel struct {
	walk.ListModelBase
	rows []chatRow
}

func (m *chatModel) ItemCount() int { return len(m.rows) }
func (m *chatModel) Value(i int) interface{} {
	c := m.rows[i]
	n := c.Name
	if c.Archived {
		n += ", archivado"
	}
	if c.Pinned {
		n += ", fijado"
	}
	if c.Muted {
		if c.MutedUntil > 0 && c.MutedUntil < 1<<39 {
			n += ", silenciado hasta las " + time.Unix(c.MutedUntil, 0).Format("15:04")
		} else {
			n += ", silenciado"
		}
	}
	if c.Unread > 0 {
		return fmt.Sprintf("%s, %d sin leer", n, c.Unread)
	}
	return n
}

type msgModel struct {
	walk.ListModelBase
	lines []string
}

func (m *msgModel) ItemCount() int          { return len(m.lines) }
func (m *msgModel) Value(i int) interface{} { return m.lines[i] }

func spell(code string) string {
	var p []string
	for _, r := range code {
		if r == '-' {
			p = append(p, "guion")
		} else {
			p = append(p, string(r))
		}
	}
	return strings.Join(p, ", ")
}

func main() {
	updatedTo := ""
	startHidden := false
	for _, a := range os.Args[1:] {
		if a == "--fondo" {
			startHidden = true
		}
		if strings.HasPrefix(a, "--actualizado=") {
			updatedTo = strings.TrimPrefix(a, "--actualizado=")
		}
	}
	initSpeech()
	setupCrash()
	if lastCrash != "" {
		speak("La última vez se cerró por un error. Mira crash.log")
	}
	if !acquireSingleInstance(updatedTo != "") {
		if !signalExisting() {
			speak("WhatsApp accesible ya está abierto")
		}
		return
	}
	cfg := loadSettings()
	micWanted, outWanted = cfg.MicName, cfg.OutName
	camWanted, camFlipWanted = cfg.CamName, cfg.CamFlip
	sendReceipts.Store(cfg.SendReceipts)
	quitting, hidden := false, startHidden
	hotkeyNames := []string{}
	var ni *walk.NotifyIcon
	accts := loadAccounts()
	var was []*WA
	var wa *WA
	for _, a := range accts.Accounts {
		w := &WA{Dir: a.Dir, Name: a.Name, ID: a.ID}
		was = append(was, w)
		if a.ID == accts.Active {
			wa = w
		}
	}
	activeWA.Store(wa)
	keepUnread.Store(cfg.ReadInvisible)
	acctOf := func(w *WA) *Account {
		for i := range accts.Accounts {
			if accts.Accounts[i].ID == w.ID {
				return &accts.Accounts[i]
			}
		}
		return &accts.Accounts[0]
	}
	baseTitle := func() string {
		if len(was) > 1 {
			return "WhatsApp accesible " + appVersion + ", " + acctOf(wa).Name
		}
		return "WhatsApp accesible " + appVersion
	}

	var mw *walk.MainWindow
	var chatLB, msgLB *walk.ListBox
	var phoneEdit, codeEdit *walk.LineEdit
	var input *walk.TextEdit
	var status, chatsLbl, msgsLbl, inLbl, pairLbl, phoneLbl, codeLbl *walk.Label
	var callBtn *walk.PushButton
	var tabBtn0, tabBtn1, tabBtn2, vcallBtn *walk.PushButton
	tab := 0 // 0 chats, 1 estados, 2 llamadas
	chatIdx := func() int {
		if tab != 0 || chatLB == nil {
			return -1
		}
		return chatLB.CurrentIndex()
	}
	var tabEnter func()
	stFilter := 0 // 0 no vistos, 1 vistos
	var statFiltBtn *walk.PushButton
	var refreshTabFwd func(bool)
	lastTabN := 0
	var myStatuses func()
	var tabDelete func()
	var setTab func(int)
	var reactBtn *walk.PushButton
	var showReact func()
	var muteBtn *walk.PushButton
	var menChatBtn, sendBtn, pairBtn, attBtn, updBtn, newBtn, memBtn, arcBtn, syncBtn, statBtn, rcptBtn, keepBtn, filtBtn *walk.PushButton
	cm := &chatModel{}
	var muteIdx func(jid, name string, pick int)
	var muteItems []MenuItem
	for k, t := range []string{"30 minutos", "1 hora", "8 horas", "24 horas", "Siempre", "Quitar el silencio"} {
		k := k
		muteItems = append(muteItems, Action{Text: t, OnTriggered: func() {
			if i := chatIdx(); i >= 0 && i < len(cm.rows) {
				muteIdx(cm.rows[i].JID, cm.rows[i].Name, k)
			}
		}})
	}
	mm := &msgModel{}
	var clear *time.Timer
	pendingUpdate, pendingVersion := "", ""
	autoOnOpen := false
	var curRows []msgRow
	var replyTo *msgRow
	var sepRid int64
	var quitFn func()
	var applyFont func()
	var installNow func()
	var syncArch func()
	var pickMic func()
	var pickCam func()
	var showStatuses func()
	var showButtons func(msgRow)
	var toggleReceipts func()
	var showAccounts, markRead, toggleKeep func()
	keepText := func() string {
		if cfg.ReadInvisible {
			return "Lectura invisible: activada"
		}
		return "Lectura invisible: desactivada"
	}
	rcptText := func() string {
		if cfg.SendReceipts {
			return "Confirmaciones de lectura: activadas"
		}
		return "Confirmaciones de lectura: desactivadas"
	}
	var pickOut func()
	var muteChat func(jid, name string)
	var toggleArchivedView func()
	var archiveChat func(jid, name string, archive bool)
	archivedView := false
	chatFilter := 0 // 0 todos, 1 no leídos, 2 grupos
	var newChat func()
	var showMembers func()
	var mentionChat func()
	var chatMentions []Mentionable
	var pickAttach func(title, filter string)
	var attachMenu func()
	var updatePresence func()
	recState := 0 // 0 none, 1 recording, 2 recorded (waiting for send/discard)
	var recWav, recOgg []byte
	var prevWav []byte // al reanudar: la grabación anterior, a la que se une el tramo nuevo
	recSecs := 0
	attPath := ""
	playing := false
	var voiceSrc []byte
	var voiceT0 time.Time
	var voiceOff float64
	voiceGen := 0
	speedPct := func() int {
		if cfg.PlaySpeed < 100 {
			return 100
		}
		return cfg.PlaySpeed
	}
	speedText := func(p int) string {
		switch p {
		case 150:
			return "Velocidad rápida, una vez y media"
		case 200:
			return "Velocidad muy rápida, el doble"
		}
		return "Velocidad normal"
	}
	var speedBtn *walk.PushButton
	var toggleSpeed func()
	fileAudio := false
	pending := false
	sepLabel := ""
	openUnread := 0
	bgCount := 0
	var bgWho []string
	bgReset := func() { bgCount = 0; bgWho = nil }
	view := vList
	curChat, curName := "", ""
	online := false
	var lastCode string

	ui := func(f func()) { mw.Synchronize(f) }
	say := func(s string) {
		status.SetText(s)
		if clear != nil {
			clear.Stop()
		}
		clear = time.AfterFunc(4*time.Second, func() { ui(func() { status.SetText("") }) })
	}
	sayVoice := func(s string) { say(s); speak(s) }

	tryApplyHook := func() {}
	setView := func(v viewKind) {
		view = v
		pair := v == vPair
		list := v == vList
		ch := v == vChat
		pairLbl.SetVisible(pair)
		phoneLbl.SetVisible(pair)
		phoneEdit.SetVisible(pair)
		pairBtn.SetVisible(pair)
		codeLbl.SetVisible(pair && lastCode != "")
		codeEdit.SetVisible(pair && lastCode != "")
		chatsLbl.SetVisible(list)
		tabBtn0.SetVisible(list)
		statFiltBtn.SetVisible(list && tab == 1)
		tabBtn1.SetVisible(list)
		tabBtn2.SetVisible(list)
		chatLB.SetVisible(list)
		filtBtn.SetVisible(list && tab == 0)
		newBtn.SetVisible(list && tab == 0)
		arcBtn.SetVisible(list && tab == 0)
		muteBtn.SetVisible(list && tab == 0)
		syncBtn.SetVisible(list && tab == 0)
		statBtn.SetVisible(list && tab == 0)
		rcptBtn.SetVisible(list && tab == 0)
		keepBtn.SetVisible(list && tab == 0)
		updBtn.SetVisible(list && tab == 0 && pendingUpdate != "")
		msgsLbl.SetVisible(ch)
		msgLB.SetVisible(ch)
		inLbl.SetVisible(ch)
		input.SetVisible(ch)
		sendBtn.SetVisible(ch)
		attBtn.SetVisible(ch)
		reactBtn.SetVisible(ch)
		speedBtn.SetVisible(ch)
		speedBtn.SetText(map[int]string{100: "Velocidad normal", 150: "Velocidad rápida", 200: "Velocidad muy rápida"}[speedPct()])
		callBtn.SetVisible(ch && !strings.HasSuffix(curChat, "@g.us"))
		vcallBtn.SetVisible(ch && !strings.HasSuffix(curChat, "@g.us"))
		memBtn.SetVisible(ch && strings.HasSuffix(curChat, "@g.us"))
		menChatBtn.SetVisible(ch && strings.HasSuffix(curChat, "@g.us"))
	}
	var refreshChatsFn func()
	var muteTimer *time.Timer
	refreshChats := func() {
		sel := ""
		if i := chatIdx(); i >= 0 && i < len(cm.rows) {
			sel = cm.rows[i].JID
		}
		cm.rows = nil
		for _, r := range wa.Chats() {
			if r.Archived != archivedView {
				continue
			}
			if chatFilter == 1 && r.Unread <= 0 {
				continue
			}
			if chatFilter == 2 && !strings.HasSuffix(r.JID, "@g.us") {
				continue
			}
			cm.rows = append(cm.rows, r)
		}
		cm.PublishItemsReset()
		idx := 0
		for i, r := range cm.rows {
			if r.JID == sel {
				idx = i
			}
		}
		if len(cm.rows) > 0 {
			if tab == 0 {
				chatLB.SetCurrentIndex(idx)
			}
		}
		// al caducar un silencio, la lista se repinta sola
		next := int64(0)
		for _, r := range cm.rows {
			if r.MutedUntil > time.Now().Unix() && r.MutedUntil < 1<<39 && (next == 0 || r.MutedUntil < next) {
				next = r.MutedUntil
			}
		}
		if muteTimer != nil {
			muteTimer.Stop()
		}
		if next > 0 {
			d := time.Until(time.Unix(next, 0)) + time.Second
			if d > 6*time.Hour {
				d = 6 * time.Hour
			}
			muteTimer = time.AfterFunc(d, func() { ui(func() { refreshChatsFn() }) })
		}
	}
	refreshChatsFn = refreshChats
	sepIndex := func() int {
		for i, r := range curRows {
			if r.Sep {
				return i
			}
		}
		return -1
	}
	refreshMsgs := func(first bool) {
		if curChat == "" {
			return
		}
		rows := wa.Messages(curChat)
		if first {
			sepRid, sepLabel = 0, ""
			pending = false
			if openUnread > 0 {
				cnt := 0
				for i := len(rows) - 1; i >= 0; i-- {
					if !rows[i].FromMe {
						cnt++
						sepRid = rows[i].RID
						if cnt == openUnread {
							break
						}
					}
				}
				pending = sepRid != 0
				if pending {
					sepLabel = fmt.Sprintf("%d mensajes no leídos", cnt)
					if cnt == 1 {
						sepLabel = "1 mensaje no leído"
					}
				}
			}
		}
		out := make([]msgRow, 0, len(rows)+1)
		if sepRid != 0 {
			done := false
			for _, r := range rows {
				if !done && r.RID >= sepRid {
					out = append(out, msgRow{Sep: true, Text: sepLabel})
					done = true
				}
				out = append(out, r)
			}
		} else {
			out = rows
		}
		newLines := make([]string, len(out))
		for i, r := range out {
			newLines[i] = r.Line()
		}
		oldLines := mm.lines
		oldRows := curRows
		cur := msgLB.CurrentIndex()
		curRows = out
		if !first && len(oldLines) > 0 && len(newLines) >= len(oldLines) {
			// Same list with items added at the end and/or lines changed in place:
			// touch only those items so the selection and scroll stay exactly where they are.
			same := true
			for i := range oldRows {
				if oldRows[i].ID != out[i].ID || oldRows[i].Sep != out[i].Sep {
					same = false
					break
				}
			}
			if same {
				mm.lines = newLines
				for i := range oldLines {
					if oldLines[i] != newLines[i] {
						mm.PublishItemChanged(i)
					}
				}
				if len(newLines) > len(oldLines) {
					mm.PublishItemsInserted(len(oldLines), len(newLines)-1)
				}
				if cur >= 0 && msgLB.CurrentIndex() != cur {
					msgLB.SetCurrentIndex(cur)
				}
				return
			}
		}
		mm.lines = newLines
		mm.PublishItemsReset()
		n := len(newLines)
		if n == 0 {
			return
		}
		if first {
			if si := sepIndex(); si >= 0 {
				msgLB.SetCurrentIndex(si)
			} else {
				msgLB.SetCurrentIndex(n - 1)
			}
			return
		}
		// Rebuilt (a message was removed): put the selection back on the same message.
		idx := n - 1
		if cur >= 0 && cur < len(oldRows) {
			for i, r := range out {
				if r.ID != "" && r.ID == oldRows[cur].ID {
					idx = i
					break
				}
			}
			if oldRows[cur].Sep {
				if si := sepIndex(); si >= 0 {
					idx = si
				}
			}
		}
		msgLB.SetCurrentIndex(idx)
	}
	stopAudio := func() {
		if playing {
			if fileAudio {
				mciStopFile()
				fileAudio = false
			} else {
				stopVoice()
			}
			playing = false
		}
	}
	discardRec := func() {
		if recState == 1 {
			recCancel()
		}
		recState, recWav, recOgg, recSecs = 0, nil, nil, 0
		prevWav = nil
		attPath = ""
	}
	startRec := func() {
		stopAudio()
		recState = 1
		// Record at once: no spoken prompt (NVDA speech would be recorded and was the 1.7 s wait).
		if err := recStart(); err != nil {
			recState = 0
			sayVoice("No he podido usar el micrófono. " + err.Error())
			say(err.Error())
			return
		}
		play(recStartWAV)
		say("Grabando. Ctrl R o Intro para parar, Escape para cancelar")
	}
	stopRec := func() {
		// si falla algo al reanudar, se conserva la grabación anterior
		fail := func(msg string) {
			if prevWav != nil {
				prevWav = nil
				recState = 2
				sayVoice(msg + ". Se conserva lo grabado antes. Intro envía, Espacio escucha, Control R reanuda, Control P programa, Escape descarta")
				return
			}
			recState = 0
			sayVoice(msg)
		}
		w, err := recStop()
		if err != nil {
			fail("No se ha grabado nada")
			return
		}
		if wavPeak(w) < 40 {
			if prevWav != nil {
				fail("El tramo nuevo está en silencio")
				return
			}
			recState = 0
			sayVoice("La grabación está en silencio. Revisa que el micrófono por defecto sea el correcto y en Configuración de Windows, Privacidad, Micrófono, que las aplicaciones de escritorio tengan permiso")
			return
		}
		if prevWav != nil {
			j, jerr := wavConcat(prevWav, w)
			if jerr != nil {
				fail("No he podido unir los tramos")
				return
			}
			w = j
			prevWav = nil
		}
		o, secs, err := wavToOgg(w)
		if err != nil {
			recState = 0
			sayVoice("No se ha grabado nada, o es demasiado corto")
			return
		}
		recWav, recOgg, recSecs = w, o, secs
		recState = 2
		sayVoice(fmt.Sprintf("Grabado, %d segundos. Intro envía, Espacio escucha, Control R reanuda, Control P programa, Escape descarta", secs))
	}
	resumeRec := func() {
		if recState != 2 {
			return
		}
		prevWav = recWav
		stopAudio()
		recState = 1
		if err := recStart(); err != nil {
			recState = 2
			prevWav = nil
			sayVoice("No he podido usar el micrófono. " + err.Error())
			return
		}
		play(recStartWAV)
		say("Grabando de nuevo. Ctrl R o Intro para parar, Escape para volver a lo grabado antes")
	}
	// Programar: la nota se sube al servidor y él la envía a la hora elegida, con el PC apagado.
	schedKey := func() string {
		if cfg.ServerKey != "" {
			return cfg.ServerKey
		}
		var dlg *walk.Dialog
		var ke *walk.LineEdit
		var okBtn, cancelBtn *walk.PushButton
		ok := false
		typed := ""
		_, _ = Dialog{
			AssignTo: &dlg, Title: "Clave del servidor", DefaultButton: &okBtn, CancelButton: &cancelBtn, MinSize: Size{Width: 420, Height: 160},
			Layout: VBox{},
			Children: []Widget{
				Label{Text: "Para programar notas hace falta la clave de tu servidor. En la app del móvil: Ajustes, Copiar clave para el PC. Pégala aquí con Control V."},
				LineEdit{AssignTo: &ke, PasswordMode: true, Accessibility: Accessibility{Name: "Clave del servidor, pega con Control V"}},
				PushButton{AssignTo: &okBtn, Text: "Guardar", Accessibility: Accessibility{Name: "Guardar"}, OnClicked: func() {
					// el texto se lee aquí: al cerrarse el diálogo el cuadro ya no existe y devolvería vacío
					typed = strings.Join(strings.Fields(ke.Text()), "")
					ok = true
					dlg.Accept()
				}},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		k := ""
		if ok {
			k = typed
		}
		if k == "" {
			return ""
		}
		cfg.ServerKey = k
		cfg.save()
		sayVoice("Clave guardada")
		return k
	}
	// pickWhen pide día y hora. Devuelve false si se cancela.
	pickWhen := func(title string) (time.Time, bool) {
		now := time.Now()
		def := now.Add(time.Hour).Truncate(time.Hour)
		dayDef := "hoy"
		if def.Day() != now.Day() {
			dayDef = "mañana"
		}
		var dlg *walk.Dialog
		var de, he *walk.LineEdit
		var okBtn, cancelBtn *walk.PushButton
		var when time.Time
		ok := false
		_, _ = Dialog{
			AssignTo: &dlg, Title: title, DefaultButton: &okBtn, CancelButton: &cancelBtn, MinSize: Size{Width: 420, Height: 220},
			Layout: VBox{},
			Children: []Widget{
				Label{Text: "Día: hoy, mañana, o día y mes como 15/12. Hora en formato de 24 horas, como 18:30."},
				Label{Text: "Día"},
				LineEdit{AssignTo: &de, Text: dayDef, Accessibility: Accessibility{Name: "Día. Hoy, mañana, o día y mes como 15/12"}},
				Label{Text: "Hora"},
				LineEdit{AssignTo: &he, Text: fmt.Sprintf("%02d:%02d", def.Hour(), def.Minute()), Accessibility: Accessibility{Name: "Hora, formato de 24 horas, por ejemplo 18:30"}},
				PushButton{AssignTo: &okBtn, Text: "Programar", Accessibility: Accessibility{Name: "Programar"}, OnClicked: func() {
					t, err := parseWhen(de.Text(), he.Text(), time.Now())
					if err != nil {
						sayVoice(err.Error())
						de.SetFocus()
						return
					}
					when = t
					ok = true
					dlg.Accept()
				}},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		input.SetFocus()
		return when, ok
	}
	schedAcct := func(key string) string {
		acc := schedAccount(key)
		if acc == "" {
			acc = "la cuenta activa del servidor"
		}
		return acc
	}
	schedDialog := func() {
		if recState != 2 || recOgg == nil {
			return
		}
		key := schedKey()
		if key == "" {
			sayVoice("Sin la clave del servidor no se puede programar. Intro envía, Control P programa, Escape descarta")
			return
		}
		when, ok := pickWhen("Programar nota de voz")
		if !ok {
			sayVoice("Sin programar. Intro envía, Control P programa, Escape descarta")
			return
		}
		ogg, secs, chat, name := recOgg, recSecs, curChat, curName
		if walk.MsgBox(mw, "Programar nota de voz", "Se enviará a "+name+" el "+whenES(when)+", con la cuenta "+schedAcct(key)+", aunque este programa esté cerrado. ¿Programar?", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != walk.DlgCmdYes {
			sayVoice("Sin programar. Intro envía, Control P programa, Escape descarta")
			return
		}
		sayVoice("Subiendo la nota al servidor")
		go func() {
			defer recovered("programar nota")
			err := schedPost(key, chat, name, secs, when, ogg)
			ui(func() {
				if err != nil {
					sayVoice("No se ha podido programar. " + err.Error() + ". La grabación sigue aquí")
					return
				}
				discardRec()
				sayVoice("Nota programada para " + name + " el " + whenES(when))
			})
		}()
	}
	// Programar el mensaje de texto que hay escrito en el cuadro de mensaje.
	schedTextMsg := func() {
		if view != vChat || recState != 0 {
			return
		}
		txt := strings.TrimSpace(strings.ReplaceAll(input.Text(), "\r\n", "\n"))
		if txt == "" {
			sayVoice("Escribe primero el mensaje en el cuadro y luego pulsa Control P para programarlo")
			input.SetFocus()
			return
		}
		key := schedKey()
		if key == "" {
			sayVoice("Sin la clave del servidor no se puede programar")
			input.SetFocus()
			return
		}
		when, ok := pickWhen("Programar mensaje")
		if !ok {
			sayVoice("Sin programar. El mensaje sigue escrito")
			return
		}
		chat, name := curChat, curName
		if walk.MsgBox(mw, "Programar mensaje", "El mensaje se enviará a "+name+" el "+whenES(when)+", con la cuenta "+schedAcct(key)+", aunque este programa esté cerrado. ¿Programar?", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != walk.DlgCmdYes {
			sayVoice("Sin programar. El mensaje sigue escrito")
			input.SetFocus()
			return
		}
		sayVoice("Subiendo el mensaje al servidor")
		go func() {
			defer recovered("programar mensaje")
			err := schedPostText(key, chat, name, txt, when)
			ui(func() {
				if err != nil {
					sayVoice("No se ha podido programar. " + err.Error() + ". El mensaje sigue escrito")
					return
				}
				if curChat == chat {
					input.SetText("")
				}
				sayVoice("Mensaje programado para " + name + " el " + whenES(when))
			})
		}()
	}
	schedListDlg := func() {
		key := schedKey()
		if key == "" {
			return
		}
		sayVoice("Buscando las notas programadas")
		go func() {
			defer recovered("lista de programadas")
			l, err := schedList(key)
			ui(func() {
				if err != nil {
					sayVoice("No he podido consultar el servidor. " + err.Error())
					return
				}
				if len(l) == 0 {
					sayVoice("No hay nada programado")
					return
				}
				rows := make([]string, len(l))
				for i, it := range l {
					if it.Kind == "text" {
						tx := it.Text
						if r := []rune(tx); len(r) > 120 {
							tx = string(r[:120]) + "..."
						}
						rows[i] = fmt.Sprintf("Mensaje para %s, %s: %s", it.Name, whenES(time.Unix(it.At, 0)), tx)
					} else {
						rows[i] = fmt.Sprintf("Nota de voz para %s, %s, %d segundos", it.Name, whenES(time.Unix(it.At, 0)), it.Secs)
					}
				}
				var dlg *walk.Dialog
				var lb *walk.ListBox
				var delBtn, closeBtn *walk.PushButton
				del := func() {
					i := lb.CurrentIndex()
					if i < 0 || i >= len(l) {
						return
					}
					if walk.MsgBox(mw, "Cancelar envío", "¿Cancelar el envío de: "+rows[i]+"?", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != walk.DlgCmdYes {
						lb.SetFocus()
						return
					}
					if err := schedCancel(key, l[i].ID); err != nil {
						sayVoice("No se ha podido cancelar. " + err.Error())
						lb.SetFocus()
						return
					}
					sayVoice("Envío cancelado")
					dlg.Accept()
				}
				_, _ = Dialog{
					AssignTo: &dlg, Title: "Notas y mensajes programados", CancelButton: &closeBtn, MinSize: Size{Width: 460, Height: 260},
					Layout: VBox{},
					Children: []Widget{
						ListBox{AssignTo: &lb, Model: rows, CurrentIndex: 0, Accessibility: Accessibility{Name: fmt.Sprintf("%d notas programadas. Intro o Supr cancelan el envío de la elegida", len(l))},
							OnItemActivated: func() { del() },
							OnKeyDown: func(k walk.Key) {
								if k == walk.KeyDelete {
									del()
								}
							}},
						PushButton{AssignTo: &delBtn, Text: "Cancelar el envío", Accessibility: Accessibility{Name: "Cancelar el envío de la nota elegida"}, OnClicked: func() { del() }},
						PushButton{AssignTo: &closeBtn, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { dlg.Cancel() }},
					},
				}.Run(mw)
				input.SetFocus()
			})
		}()
	}
	// enterAction handles Intro/Espacio while a recording is in progress or waiting. It reports whether it used the key.
	enterAction := func(space bool) bool {
		switch recState {
		case 3:
			if space {
				return true
			}
			cap := strings.TrimSpace(strings.ReplaceAll(input.Text(), "\r\n", "\n"))
			wa.SendFile(curChat, attPath, cap)
			input.SetText("")
			discardRec()
			sayVoice("Enviando archivo")
			return true
		case 1:
			if !space {
				stopRec()
			}
			return true
		case 2:
			if space {
				if !playVoice(recWav) {
					sayVoice("Windows no ha podido reproducir el audio")
				}
				return true
			}
			wa.SendVoice(curChat, recOgg, recSecs)
			discardRec()
			if cfg.Sounds {
				play(voiceSentWAV)
			}
			say("Nota de voz enviada")
			return true
		}
		return false
	}
	allFilter := "Todos los archivos (*.*)|*.*|Imágenes (*.jpg;*.png;*.gif;*.webp)|*.jpg;*.jpeg;*.png;*.gif;*.webp|Audio (*.mp3;*.m4a;*.ogg;*.wav)|*.mp3;*.m4a;*.ogg;*.wav;*.aac|Documentos (*.pdf;*.doc*;*.xls*;*.txt)|*.pdf;*.doc;*.docx;*.xls;*.xlsx;*.txt"
	pickAttach = func(title, filter string) {
		dlg := new(walk.FileDialog)
		dlg.Title = title
		dlg.Filter = filter
		if ok, err := dlg.ShowOpen(mw); err != nil || !ok {
			sayVoice("Cancelado")
			input.SetFocus()
			return
		}
		st, err := os.Stat(dlg.FilePath)
		if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > 100<<20 {
			sayVoice("Ese archivo no se puede enviar: vacío o de más de 100 megas")
			input.SetFocus()
			return
		}
		attPath = dlg.FilePath
		recState = 3
		cap := strings.TrimSpace(strings.ReplaceAll(input.Text(), "\r\n", "\n"))
		extra := "Sin subtítulo. Si quieres uno, escríbelo en el cuadro de mensaje."
		if cap != "" {
			extra = "Subtítulo: " + cap + "."
		}
		sayVoice(filepath.Base(attPath) + ", " + sizeStr(uint64(st.Size())) + ". " + extra + " Intro envía, Escape cancela")
		input.SetFocus()
	}
	// pasteAttach: Ctrl+V with an image or file on the clipboard attaches it (text pastes as usual).
	pasteFn := func(kind string, paths []string) bool {
		if view != vChat {
			return false
		}
		if recState == 1 || recState == 2 {
			sayVoice("Termina o descarta la nota de voz antes de pegar")
			return true
		}
		if len(paths) == 0 {
			if kind == "img" {
				sayVoice("No he podido leer la imagen del portapapeles")
				return true
			}
			return false
		}
		if len(paths) > 1 {
			sayVoice("Hay varios archivos copiados. Solo se puede enviar uno cada vez: pego el primero")
		}
		pth := paths[0]
		st, err := os.Stat(pth)
		if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > 100<<20 {
			sayVoice("Eso no se puede enviar: es una carpeta, está vacío o pesa más de 100 megas")
			return true
		}
		attPath = pth
		recState = 3
		cap := strings.TrimSpace(strings.ReplaceAll(input.Text(), "\r\n", "\n"))
		extra := "Sin subtítulo. Si quieres uno, escríbelo en el cuadro de mensaje."
		if cap != "" {
			extra = "Subtítulo: " + cap + "."
		}
		what := filepath.Base(pth)
		if kind == "img" {
			what = "Imagen pegada"
		}
		sayVoice(what + ", " + sizeStr(uint64(st.Size())) + ". " + extra + " Intro envía, Escape cancela")
		return true
	}
	attachMenu = func() {
		if view != vChat {
			return
		}
		if recState != 0 {
			discardRec()
		}
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		choice := -1
		items := []string{"Documento", "Foto o vídeo", "Audio", "Grabar nota de voz", "Elegir micrófono", "Elegir salida de audio", "Elegir cámara", "Notas y mensajes programados", "Programar el mensaje escrito"}
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &cancelBtn, Title: "Adjuntar", MinSize: Size{Width: 300, Height: 220},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: items, Accessibility: Accessibility{Name: "Adjuntar"},
					OnItemActivated: func() { choice = lb.CurrentIndex(); dlg.Accept() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		switch choice {
		case 0:
			pickAttach("Elegir documento", "Todos los archivos (*.*)|*.*|Documentos (*.pdf;*.doc*;*.xls*;*.txt)|*.pdf;*.doc;*.docx;*.xls;*.xlsx;*.txt")
		case 1:
			pickAttach("Elegir foto o vídeo", "Fotos y vídeos|*.jpg;*.jpeg;*.png;*.gif;*.webp;*.mp4;*.mov;*.3gp;*.mkv|Todos los archivos (*.*)|*.*")
		case 2:
			pickAttach("Elegir audio", "Audio|*.mp3;*.m4a;*.ogg;*.opus;*.wav;*.aac;*.wma|Todos los archivos (*.*)|*.*")
		case 3:
			startRec()
		case 4:
			pickMic()
			input.SetFocus()
		case 5:
			pickOut()
			input.SetFocus()
		case 6:
			pickCam()
			input.SetFocus()
		case 7:
			schedListDlg()
		case 8:
			schedTextMsg()
		default:
			sayVoice("Cancelado")
			input.SetFocus()
		}
	}
	// enlaces: "Abrir enlace" y "Copiar enlace". Si hay varios, se elige en una lista.
	linkAct := func(text string, copyIt bool) {
		urls := findLinks(text)
		if len(urls) == 0 {
			sayVoice("Este mensaje no tiene enlaces")
			return
		}
		do := func(u string) {
			if copyIt {
				if err := walk.Clipboard().SetText(u); err != nil {
					sayVoice("No he podido copiar el enlace")
					return
				}
				sayVoice("Enlace copiado")
				return
			}
			sayVoice("Abriendo " + linkHost(u))
			if err := openFile(u); err != nil {
				sayVoice("No he podido abrir el enlace. " + err.Error())
			}
		}
		if len(urls) == 1 {
			do(urls[0])
			return
		}
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		choice := -1
		title := "Abrir enlace"
		if copyIt {
			title = "Copiar enlace"
		}
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &cancelBtn, Title: title, MinSize: Size{Width: 400, Height: 220},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: urls, Accessibility: Accessibility{Name: title}, CurrentIndex: 0,
					OnItemActivated: func() { choice = lb.CurrentIndex(); dlg.Accept() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		if choice >= 0 && choice < len(urls) {
			do(urls[choice])
		}
	}
	playRow := func() {
		i := msgLB.CurrentIndex()
		if i < 0 || i >= len(curRows) || curRows[i].Sep {
			return
		}
		r := curRows[i]
		if wa.HasInteractive(curChat, r.ID) {
			showButtons(r)
			return
		}
		kind := wa.MediaKind(r.ID)
		if kind == "" && len(findLinks(r.Text)) > 0 {
			linkAct(r.Text, false)
			return
		}
		if kind == "" {
			if strings.HasPrefix(r.Text, "[nota de voz") || strings.HasPrefix(r.Text, "[audio") {
				sayVoice("No se puede reproducir: este audio llegó antes de que la aplicación guardara los audios, y WhatsApp ya no permite descargarlo desde aquí. Los audios nuevos sí se reproducen")
			} else if strings.HasPrefix(r.Text, "[") {
				sayVoice("Este archivo llegó antes de poder guardarse y no se puede abrir")
			} else {
				sayVoice("Este mensaje es solo texto, no tiene audio ni archivo")
			}
			return
		}
		if kind != "audio" {
			chat := curChat
			sayVoice("Descargando")
			go func() {
				data, mt, name, err := wa.MediaBytes(r.ID)
				var path string
				if err == nil {
					path, err = saveReceived(data, mt, name, kind, r.ID)
				}
				ui(func() {
					if err != nil {
						sayVoice("No he podido abrir el archivo. " + err.Error())
						say(err.Error())
						return
					}
					if curChat != chat {
						return
					}
					sayVoice("Guardado en " + filepath.Dir(path) + ". Abriendo " + filepath.Base(path))
					if oerr := openFile(path); oerr != nil {
						sayVoice("Windows no ha podido abrirlo: " + oerr.Error())
					}
				})
			}()
			return
		}
		if playing {
			stopAudio()
			say("Detenido")
			return
		}
		chat := curChat
		sayVoice("Cargando nota de voz")
		go func() {
			data, mime, _, err := wa.MediaBytes(r.ID)
			var wv []byte
			secs := 0
			isOgg := len(data) > 4 && string(data[:4]) == "OggS"
			isWav := len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WAVE"
			var wvPlay []byte
			if err == nil && isOgg {
				wv, secs, err = oggToWAV(data)
				if err == nil {
					wvPlay = stretchWAV(wv, float64(speedPct())/100, 0)
					secs = secs * 100 / speedPct()
				}
				if err != nil {
					err = fmt.Errorf("Ogg no compatible, solo se admite Opus (%s): %v", mime, err)
				}
			}
			ext := ""
			if err == nil && !isOgg && !isWav {
				ext = audioExt(data, mime)
			}
			ui(func() {
				if err != nil {
					sayVoice("No he podido reproducir el audio. " + err.Error())
					say(err.Error())
					return
				}
				if curChat != chat {
					return
				}
				if isOgg || isWav {
					buf := data
					voiceSrc = nil
					if isOgg {
						buf = wvPlay
						voiceSrc = wv
					}
					if !playVoice(buf) {
						sayVoice("Windows no ha podido reproducir el audio. Revisa la salida de sonido")
						return
					}
					playing = true
					voiceGen++
					gen := voiceGen
					voiceT0, voiceOff = time.Now(), 0
					if isWav {
						secs = len(data) / 32000
					}
					time.AfterFunc(time.Duration(secs+1)*time.Second, func() {
						ui(func() {
							if gen == voiceGen {
								playing = false
							}
						})
					})
					return
				}
				path := filepath.Join(dataDir(), "audio"+ext)
				if werr := os.WriteFile(path, data, 0o600); werr != nil {
					sayVoice("No he podido guardar el audio: " + werr.Error())
					return
				}
				if perr := mciPlayFile(path); perr != nil {
					sayVoice("Windows no puede reproducir este formato, " + mime + ". " + perr.Error())
					say(perr.Error())
					return
				}
				playing = true
				fileAudio = true
				go func() {
					for i := 0; i < 7200; i++ {
						time.Sleep(700 * time.Millisecond)
						if mciFileMode() != "playing" {
							break
						}
					}
					ui(func() {
						playing = false
						fileAudio = false
						mciStopFile()
						os.Remove(path)
					})
				}()
			})
		}()
	}
	var openChatRow func(c chatRow)
	lastPres := ""
	var applyPresFn func(bool)
	openChat := func() {
		i := chatIdx()
		if i < 0 || i >= len(cm.rows) {
			return
		}
		openChatRow(cm.rows[i])
	}
	openChatRow = func(c chatRow) {
		curChat, curName = c.JID, c.Name
		replyTo = nil
		openUnread = c.Unread
		bgReset()
		wa.SetOpen(curChat)
		name := "Escribir mensaje a " + c.Name
		input.Accessibility().SetName(name)
		inLbl.SetText(name)
		inLbl.Accessibility().SetName(name)
		msgsLbl.SetText("Mensajes de " + c.Name)
		msgsLbl.Accessibility().SetName("Mensajes de " + c.Name)
		mw.SetTitle("Chat con " + c.Name)
		lastPres = ""
		wa.WatchPresence(curChat)
		if applyPresFn != nil {
			applyPresFn(true)
			time.AfterFunc(3*time.Second, func() {
				ui(func() {
					if curChat == c.JID {
						applyPresFn(true)
					}
				})
			})
		}
		input.SetText("")
		setView(vChat)
		refreshMsgs(true)
		if !pending {
			wa.ClearUnread(curChat)
		}
		refreshChats()
		if pending {
			msgLB.SetFocus()
		} else {
			input.SetFocus()
		}
	}
	newChat = func() {
		if view != vList {
			return
		}
		var dlg *walk.Dialog
		var qe *walk.LineEdit
		var lb *walk.ListBox
		var okBtn, cancelBtn *walk.PushButton
		rm := &chatModel{}
		var chosen *chatRow
		update := func() {
			q := qe.Text()
			res := wa.Search(q)
			if d := digitsOnly(q); len(d) >= 8 {
				res = append([]chatRow{{JID: "num:" + d, Name: "Escribir al número +" + d}}, res...)
			}
			rm.rows = res
			rm.PublishItemsReset()
			if len(res) > 0 {
				lb.SetCurrentIndex(0)
			}
		}
		choose := func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(rm.rows) {
				speak("Sin resultados")
				return
			}
			c := rm.rows[i]
			if strings.HasPrefix(c.JID, "num:") {
				sayVoice("Comprobando el número")
				r, err := wa.ResolveNumber(strings.TrimPrefix(c.JID, "num:"))
				if err != nil {
					sayVoice(err.Error())
					qe.SetFocus()
					return
				}
				c = r
			}
			chosen = &c
			dlg.Accept()
		}
		err := Dialog{
			AssignTo: &dlg, Title: "Nuevo chat o buscar", MinSize: Size{Width: 420, Height: 320},
			DefaultButton: &okBtn, CancelButton: &cancelBtn,
			Layout: VBox{},
			Children: []Widget{
				Label{Text: "Escribe un nombre para buscar, o un número con prefijo de país"},
				LineEdit{AssignTo: &qe, Accessibility: Accessibility{Name: "Buscar por nombre, o escribir un número con prefijo de país"},
					OnTextChanged: func() { update() }},
				PushButton{Text: "Limpiar búsqueda", Accessibility: Accessibility{Name: "Limpiar búsqueda. Borra todo el texto del buscador"}, OnClicked: func() {
					if qe.Text() == "" {
						sayVoice("El buscador ya está vacío")
						qe.SetFocus()
						return
					}
					qe.SetText("")
					qe.SetFocus()
					sayVoice(fmt.Sprintf("Búsqueda limpiada, %d resultados", len(rm.rows)))
				}},
				ListBox{AssignTo: &lb, Model: rm, Accessibility: Accessibility{Name: "Resultados"}, OnItemActivated: func() { choose() }},
				PushButton{AssignTo: &okBtn, Text: "Abrir chat", Accessibility: Accessibility{Name: "Abrir chat"}, OnClicked: func() { choose() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Create(mw)
		if err != nil {
			sayVoice("No he podido abrir la búsqueda")
			return
		}
		muteEnter(qe.Handle())
		qe.KeyDown().Attach(func(k walk.Key) {
			if k == walk.KeyReturn {
				if len(rm.rows) == 1 {
					choose()
				} else if len(rm.rows) > 1 {
					lb.SetFocus()
					speak(fmt.Sprintf("%d resultados", len(rm.rows)))
				} else {
					speak("Sin resultados")
				}
			}
		})
		update()
		qe.SetFocus()
		dlg.Run()
		if chosen == nil {
			chatLB.SetFocus()
			return
		}
		c := *chosen
		for _, r := range cm.rows {
			if r.JID == c.JID {
				c = r
			}
		}
		openChatRow(c)
	}
	showMembers = func() {
		if view != vChat || !strings.HasSuffix(curChat, "@g.us") {
			return
		}
		sayVoice("Cargando miembros")
		chat := curChat
		go func() {
			name, mem, err := wa.GroupMembers(chat)
			ui(func() {
				if err != nil {
					sayVoice(err.Error())
					return
				}
				var dlg *walk.Dialog
				var cancelBtn *walk.PushButton
				sayVoice(fmt.Sprintf("%d miembros", len(mem)))
				_, _ = Dialog{
					AssignTo: &dlg, Title: "Miembros de " + name, MinSize: Size{Width: 360, Height: 320},
					CancelButton: &cancelBtn, Layout: VBox{},
					Children: []Widget{
						ListBox{Model: mem, Accessibility: Accessibility{Name: "Miembros de " + name}},
						PushButton{AssignTo: &cancelBtn, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { dlg.Cancel() }},
					},
				}.Run(mw)
				msgLB.SetFocus()
			})
		}()
	}
	syncArch = func() {
		sayVoice("Sincronizando chats con el móvil. Puede tardar un minuto")
		go func() {
			rep := wa.SyncArchived()
			ui(func() {
				refreshChats()
				sayVoice(rep)
			})
		}()
	}
	toggleArchivedView = func() {
		if view != vList {
			return
		}
		archivedView = !archivedView
		refreshChats()
		if archivedView {
			chatsLbl.SetText("Chats archivados")
			arcBtn.SetText("Volver a los chats")
			arcBtn.Accessibility().SetName("Volver a los chats")
			sayVoice(fmt.Sprintf("Chats archivados, %d", len(cm.rows)))
		} else {
			chatsLbl.SetText("Chats")
			arcBtn.SetText("Chats archivados")
			arcBtn.Accessibility().SetName("Chats archivados")
			sayVoice("Chats")
		}
		chatLB.SetFocus()
	}
	filterText := func() string {
		switch chatFilter {
		case 1:
			return "Filtro: no leídos"
		case 2:
			return "Filtro: grupos"
		}
		return "Filtro: todos"
	}
	cycleFilter := func() {
		if view != vList {
			return
		}
		chatFilter = (chatFilter + 1) % 3
		refreshChats()
		filtBtn.SetText(filterText())
		filtBtn.Accessibility().SetName(filterText())
		sayVoice(fmt.Sprintf("%s, %d chats", filterText(), len(cm.rows)))
	}
	archiveChat = func(jid, name string, archive bool) {
		wa.SetArchived(jid, archive)
		refreshChats()
		if archive {
			sayVoice(name + " archivado")
		} else {
			sayVoice(name + " desarchivado")
		}
	}
	muteIdx = func(jid, name string, pick int) {
		durs := []time.Duration{30 * time.Minute, time.Hour, 8 * time.Hour, 24 * time.Hour, 0, 0}
		opts := []string{"30 minutos", "1 hora", "8 horas", "24 horas", "siempre", ""}
		if pick < 0 || pick > 5 {
			return
		}
		if pick == 5 {
			wa.SetMute(jid, false, 0)
			sayVoice(name + ": silencio quitado")
		} else {
			wa.SetMute(jid, true, durs[pick])
			sayVoice(name + " silenciado " + opts[pick])
		}
		refreshChats()
	}
	muteChat = func(jid, name string) {
		opts := []string{"Silenciar 30 minutos", "Silenciar 1 hora", "Silenciar 8 horas", "Silenciar 24 horas", "Silenciar siempre", "Quitar el silencio"}
		cur := "no está silenciado"
		if u := wa.MutedUntil(jid); u > 0 {
			if u >= 1<<39 {
				cur = "está silenciado siempre"
			} else {
				cur = "está silenciado hasta las " + time.Unix(u, 0).Format("15:04")
			}
		}
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		pick := -1
		_, _ = Dialog{
			AssignTo: &dlg, Title: "Silenciar " + name, CancelButton: &cancelBtn, MinSize: Size{Width: 380, Height: 300},
			Layout: VBox{},
			Children: []Widget{
				Label{Text: name + " " + cur + ". Elige con las flechas y pulsa Intro. Escape cancela."},
				ListBox{AssignTo: &lb, Model: opts, Accessibility: Accessibility{Name: "Duración del silencio. " + name + " " + cur},
					OnItemActivated: func() { pick = lb.CurrentIndex(); dlg.Accept() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		if pick < 0 || pick >= len(opts) {
			return
		}
		muteIdx(jid, name, pick)
	}
	var callDlg *walk.Dialog
	onCallSay = func(s string) { ui(func() { sayVoice(s) }) }
	var showCallWindow func(string)
	var callPlacing, callPlaceDone atomic.Bool
	var placeCall func()
	closeCallWindow := func() {
		if callDlg != nil {
			d := callDlg
			callDlg = nil
			d.Accept()
		}
	}
	showCallWindow = func(name string) {
		if callDlg != nil || !wa.InCall() {
			return
		}
		defer func() {
			if msg := recovered("ventana de llamada"); msg != "" {
				callDlg = nil
				sayVoice(msg)
			}
		}()
		var dlg *walk.Dialog
		var info *walk.TextEdit
		var muteBtn, hangBtn, upBtn, downBtn, micUpBtn, micDownBtn, camBtn, vidBtn *walk.PushButton
		var vidView *walk.ImageView
		var vidOn bool
		var start time.Time
		label := func() string {
			if t, act := wa.CallPhaseText(name); !act {
				return t
			}
			if start.IsZero() {
				start = time.Now()
				sayVoice(name + " ha contestado")
			}
			s := int(time.Since(start).Seconds())
			return fmt.Sprintf("En llamada con %s, %02d:%02d", name, s/60, s%60)
		}
		stopTick := make(chan struct{})
		defer close(stopTick)
		go func() {
			defer recovered("reloj de llamada")
			time.Sleep(150 * time.Millisecond)
			ui(func() {
				if dlg != nil && callDlg == nil {
					callDlg = dlg
				}
			})
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-stopTick:
					return
				case <-t.C:
					ui(func() {
						if dlg != nil && !wa.InCall() {
							callDlg = nil
							dlg.Accept()
							return
						}
						if callDlg == nil || info == nil {
							return
						}
						info.SetText(label())
						callDlg.SetTitle(label())
					})
				}
			}
		}()
		onVideoImage = func(img *image.RGBA) {
			ui(func() {
				if !vidOn || vidView == nil || callDlg == nil {
					return
				}
				if bmp, err := walk.NewBitmapFromImageForDPI(img, 96); err == nil {
					old := vidView.Image()
					vidView.SetImage(bmp)
					if old != nil {
						old.Dispose()
					}
				}
			})
		}
		wa.ensureVideoSink()
		defer func() {
			onVideoImage = nil
			wa.setVideoShow(false)
		}()
		_, _ = Dialog{
			AssignTo: &dlg, Title: label(), MinSize: Size{Width: 380, Height: 260},
			Layout: VBox{},
			Children: []Widget{
				TextEdit{AssignTo: &info, ReadOnly: true, Text: label(), Accessibility: Accessibility{Name: "Estado de la llamada"}},
				ImageView{AssignTo: &vidView, Visible: false, Mode: ImageViewModeZoom, MinSize: Size{Width: 320, Height: 240}, Accessibility: Accessibility{Name: "Vídeo recibido"}},
				PushButton{AssignTo: &muteBtn, Text: "Silenciar micrófono", Accessibility: Accessibility{Name: "Silenciar micrófono"}, OnClicked: func() {
					go func() {
						defer recovered("silenciar")
						mu, ok := wa.ToggleMute()
						ui(func() {
							if !ok {
								return
							}
							t := "Silenciar micrófono"
							say := "Micrófono activado"
							if mu {
								t, say = "Activar micrófono", "Micrófono silenciado"
							}
							muteBtn.SetText(t)
							muteBtn.Accessibility().SetName(t)
							sayVoice(say)
						})
					}()
				}},
				PushButton{AssignTo: &camBtn, Text: "Activar cámara", Accessibility: Accessibility{Name: "Activar cámara"}, OnClicked: func() {
					go func() {
						defer recovered("cámara")
						on, err := wa.ToggleCamera()
						ui(func() {
							if err != nil {
								sayVoice("No he podido cambiar la cámara. " + err.Error())
								return
							}
							t, say := "Activar cámara", "Cámara desactivada"
							if on {
								t, say = "Desactivar cámara", "Cámara activada"
							}
							camBtn.SetText(t)
							camBtn.Accessibility().SetName(t)
							sayVoice(say)
						})
					}()
				}},
				PushButton{AssignTo: &vidBtn, Text: "Mostrar vídeo", Accessibility: Accessibility{Name: "Mostrar vídeo"}, OnClicked: func() {
					vidOn = !vidOn
					t, say := "Mostrar vídeo", "Vídeo oculto"
					if vidOn {
						t, say = "Ocultar vídeo", "Vídeo visible. Aparece cuando la otra persona lo envía"
					}
					wa.setVideoShow(vidOn)
					vidView.SetVisible(vidOn)
					if vidOn {
						dlg.SetSize(walk.Size{Width: 520, Height: 620})
					} else {
						dlg.SetSize(walk.Size{Width: 380, Height: 380})
					}
					vidBtn.SetText(t)
					vidBtn.Accessibility().SetName(t)
					sayVoice(say)
				}},
				PushButton{AssignTo: &upBtn, Text: "Subir volumen", Accessibility: Accessibility{Name: "Subir volumen"}, OnClicked: func() {
					sayVoice(fmt.Sprintf("Volumen al %d por ciento", callVolume(25)))
				}},
				PushButton{AssignTo: &downBtn, Text: "Bajar volumen", Accessibility: Accessibility{Name: "Bajar volumen"}, OnClicked: func() {
					sayVoice(fmt.Sprintf("Volumen al %d por ciento", callVolume(-25)))
				}},
				PushButton{AssignTo: &micUpBtn, Text: "Micrófono más alto", Accessibility: Accessibility{Name: "Micrófono más alto"}, OnClicked: func() {
					sayVoice(fmt.Sprintf("Micrófono al %d por ciento", micVolume(25)))
				}},
				PushButton{AssignTo: &micDownBtn, Text: "Micrófono más bajo", Accessibility: Accessibility{Name: "Micrófono más bajo"}, OnClicked: func() {
					sayVoice(fmt.Sprintf("Micrófono al %d por ciento", micVolume(-25)))
				}},
				PushButton{AssignTo: &hangBtn, Text: "Colgar", Accessibility: Accessibility{Name: "Colgar"}, OnClicked: func() {
					go func() { defer recovered("colgar"); wa.HangUp() }()
				}},
			},
		}.Run(mw)
		callDlg = nil
		if info != nil {
			chatLB.SetFocus()
		}
	}
	var placeCallTo func(chat, name string, video bool)
	placeCall = func() {
		if view != vChat || curChat == "" {
			sayVoice("Abre primero el chat de la persona a la que quieres llamar")
			return
		}
		placeCallTo(curChat, curName, false)
	}
	placeCallTo = func(chat, name string, video bool) {
		callPlaceDone.Store(false)
		callPlacing.Store(true)
		if video {
			sayVoice("Videollamando a " + name)
		} else {
			sayVoice("Llamando a " + name)
		}
		go func() {
			defer func() {
				if msg := recovered("Llamar"); msg != "" {
					ui(func() { sayVoice(msg) })
				}
			}()
			err := wa.PlaceCallV(chat, name, video, func(n string) {
				callPlacing.Store(false)
				ui(func() {
					closeCallWindow()
					sayVoice("Llamada con " + n + " terminada")
				})
			})
			callPlaceDone.Store(true)
			if err != nil {
				callPlacing.Store(false)
			}
			ui(func() {
				if err != nil {
					sayVoice("No he podido llamar. " + err.Error())
					return
				}
				showCallWindow(name)
			})
		}()
	}
	// Pestañas: Chats, Estados, Llamadas. Comparten la lista principal; Control 1, 2 y 3 cambian de pestaña.
	var callRows []CallRow
	tabLabels := func() []string {
		var out []string
		switch tab {
		case 1:
			mine := wa.MyStatuses()
			views := 0
			for _, r := range mine {
				views += wa.StatusViewCount(r.ID)
			}
			switch {
			case len(mine) == 0:
				out = append(out, "Mis estados, no tienes estados activos")
			case views == 0:
				out = append(out, fmt.Sprintf("Mis estados, %d activos, nadie los ha visto aún. Intro: quién los ha visto y borrarlos", len(mine)))
			default:
				out = append(out, fmt.Sprintf("Mis estados, %d activos, %d visualizaciones. Intro: quién los ha visto y borrarlos", len(mine), views))
			}
			// por persona: sigue en "no vistos" hasta que ha visto TODOS sus estados
			type pp struct {
				name          string
				total, unseen int
				ts            int64
			}
			var order []string
			ppl := map[string]*pp{}
			for _, r := range wa.StatusList() {
				if r.Mine {
					continue
				}
				p := ppl[r.Sender]
				if p == nil {
					p = &pp{name: r.Name}
					ppl[r.Sender] = p
					order = append(order, r.Sender)
				}
				p.total++
				if !r.Seen {
					p.unseen++
				}
				if r.TS > p.ts {
					p.ts = r.TS
				}
			}
			for _, k := range order {
				p := ppl[k]
				if (stFilter == 0) != (p.unseen > 0) {
					continue
				}
				hm := time.Unix(p.ts, 0).Format("15:04")
				if time.Unix(p.ts, 0).YearDay() != time.Now().YearDay() {
					hm = "ayer " + hm
				}
				l := p.name
				if p.unseen > 0 {
					if p.unseen == 1 {
						l += fmt.Sprintf(", 1 estado nuevo de %d", p.total)
					} else {
						l += fmt.Sprintf(", %d estados nuevos de %d", p.unseen, p.total)
					}
				} else if p.total == 1 {
					l += ", 1 estado, todo visto"
				} else {
					l += fmt.Sprintf(", %d estados, todo visto", p.total)
				}
				out = append(out, l+", último "+hm)
			}
			lastTabN = len(out) - 1
			if lastTabN == 0 {
				if stFilter == 0 {
					out = append(out, "No hay estados sin ver de tus contactos")
				} else {
					out = append(out, "No hay estados vistos en las últimas 24 horas")
				}
			}
		case 2:
			callRows = wa.CallLog(200)
			for _, r := range callRows {
				out = append(out, r.Label)
			}
			if len(out) == 0 {
				out = []string{"No hay llamadas en el registro. Se anotan desde esta versión; las anteriores no se pueden recuperar"}
			}
		}
		return out
	}
	refreshTab := func(keep bool) {
		if tab == 0 {
			return
		}
		i := chatLB.CurrentIndex()
		items := tabLabels()
		chatLB.SetModel(items)
		if keep && i >= 0 && i < len(items) {
			chatLB.SetCurrentIndex(i)
		} else if len(items) > 0 {
			chatLB.SetCurrentIndex(0)
		}
	}
	refreshTabFwd = refreshTab
	setTab = func(t int) {
		if view != vList || t < 0 || t > 2 {
			return
		}
		if t == tab {
			sayVoice([]string{"Chats", "Estados", "Llamadas"}[t] + ", ya estás en esta pestaña")
			return
		}
		tab = t
		names := []string{"Chats", "Estados", "Llamadas"}
		btns := []*walk.PushButton{tabBtn0, tabBtn1, tabBtn2}
		for i, b := range btns {
			txt := fmt.Sprintf("%s, pestaña %d de 3", names[i], i+1)
			if i == tab {
				txt += ", activa"
			}
			b.SetText(txt)
		}
		if tab == 0 {
			chatsLbl.SetText("Chats")
			if archivedView {
				chatsLbl.SetText("Chats archivados")
			}
			chatLB.SetModel(cm)
			refreshChats()
			setView(vList)
			chatLB.SetFocus()
			sayVoice(fmt.Sprintf("Chats, pestaña 1 de 3, %d", len(cm.rows)))
			return
		}
		chatsLbl.SetText(names[tab])
		setView(vList)
		items := tabLabels()
		chatLB.SetModel(items)
		if len(items) > 0 {
			chatLB.SetCurrentIndex(0)
		}
		chatLB.SetFocus()
		n := len(items)
		if tab == 1 {
			sayVoice(fmt.Sprintf("Estados, pestaña 2 de 3. %d elementos. El primero es Mis estados", n))
		} else if len(callRows) == 0 {
			sayVoice("Llamadas, pestaña 3 de 3. No hay llamadas en el registro todavía")
		} else {
			sayVoice(fmt.Sprintf("Llamadas, pestaña 3 de 3. %d. Intro: llamar de nuevo, videollamada, abrir chat o borrar. Suprimir borra", len(callRows)))
		}
	}
	tabDelete = func() {
		i := chatLB.CurrentIndex()
		if tab != 2 || i < 0 || i >= len(callRows) {
			return
		}
		wa.DeleteCallLog(callRows[i].ID)
		refreshTab(true)
		sayVoice("Llamada borrada del registro")
	}
	tabEnter = func() {
		if tab == 1 {
			if chatLB.CurrentIndex() == 0 {
				if myStatuses != nil {
					myStatuses()
					refreshTab(true)
				}
				return
			}
			if showStatuses != nil {
				showStatuses()
				refreshTab(true)
			}
			return
		}
		i := chatLB.CurrentIndex()
		if tab != 2 || i < 0 || i >= len(callRows) {
			return
		}
		r := callRows[i]
		var dlg *walk.Dialog
		var closeBtn *walk.PushButton
		btns := []Widget{}
		if !r.Group {
			btns = append(btns,
				PushButton{Text: "Llamar de nuevo", Accessibility: Accessibility{Name: "Llamar de nuevo a " + r.Name}, OnClicked: func() { dlg.Accept(); setTab(0); placeCallTo(r.Chat, r.Name, false) }},
				PushButton{Text: "Videollamada", Accessibility: Accessibility{Name: "Videollamada a " + r.Name}, OnClicked: func() { dlg.Accept(); setTab(0); placeCallTo(r.Chat, r.Name, true) }},
			)
		}
		btns = append(btns,
			PushButton{Text: "Abrir chat", Accessibility: Accessibility{Name: "Abrir el chat con " + r.Name}, OnClicked: func() {
				dlg.Accept()
				setTab(0)
				for _, c := range wa.Chats() {
					if c.JID == r.Chat {
						openChatRow(c)
						return
					}
				}
				sayVoice("No encuentro ese chat")
			}},
			PushButton{Text: "Borrar del registro", Accessibility: Accessibility{Name: "Borrar esta llamada del registro"}, OnClicked: func() {
				dlg.Accept()
				wa.DeleteCallLog(r.ID)
				refreshTab(true)
				sayVoice("Llamada borrada del registro")
			}},
			PushButton{AssignTo: &closeBtn, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { dlg.Cancel() }},
		)
		_, _ = Dialog{AssignTo: &dlg, CancelButton: &closeBtn, Title: r.Label, MinSize: Size{Width: 420, Height: 240}, Layout: VBox{}, Children: btns}.Run(mw)
	}
	var statusOwner walk.Form
	ownerOf := func(f walk.Form) walk.Form {
		if f != nil {
			return f
		}
		return mw
	}
	var publishStatusDlg func()
	// pickContacts shows a searchable list of contacts. Espacio marks, Intro accepts, Escape cancels.
	pickContacts := func(owner walk.Form, title, hint string, contacts []Contact, marked map[string]bool) bool {
		var dlg *walk.Dialog
		var search *walk.LineEdit
		var lb *walk.ListBox
		var okBtn, cancelBtn *walk.PushButton
		var shown []int
		accepted := false
		build := func() []string {
			q := fold(strings.TrimSpace(search.Text()))
			shown = shown[:0]
			var out []string
			for i, c := range contacts {
				if q != "" && !strings.Contains(fold(c.Name), q) {
					continue
				}
				shown = append(shown, i)
				if marked[c.JID.String()] {
					out = append(out, "Marcado: "+c.Name)
				} else {
					out = append(out, c.Name)
				}
			}
			if len(out) == 0 {
				out = []string{"Ningún contacto coincide"}
			}
			return out
		}
		reload := func(keep int) {
			lb.SetModel(build())
			if keep >= len(shown) {
				keep = len(shown) - 1
			}
			if keep >= 0 {
				lb.SetCurrentIndex(keep)
			}
		}
		count := func() int {
			n := 0
			for _, v := range marked {
				if v {
					n++
				}
			}
			return n
		}
		toggle := func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(shown) {
				return
			}
			k := contacts[shown[i]].JID.String()
			marked[k] = !marked[k]
			if !marked[k] {
				delete(marked, k)
				sayVoice("No marcado")
			} else {
				sayVoice("Marcado")
			}
			reload(i)
		}
		accept := func() {
			if count() == 0 {
				i := lb.CurrentIndex()
				if i >= 0 && i < len(shown) {
					marked[contacts[shown[i]].JID.String()] = true
				}
			}
			accepted = true
			dlg.Accept()
		}
		sayVoice(hint)
		initial := make([]string, len(contacts))
		for i, c := range contacts {
			shown = append(shown, i)
			initial[i] = c.Name
			if marked[c.JID.String()] {
				initial[i] = "Marcado: " + c.Name
			}
		}
		_, _ = Dialog{
			AssignTo: &dlg, DefaultButton: &okBtn, CancelButton: &cancelBtn, Title: title, MinSize: Size{Width: 440, Height: 400},
			Layout: VBox{},
			Children: []Widget{
				LineEdit{AssignTo: &search, Accessibility: Accessibility{Name: "Buscar contacto"}, OnTextChanged: func() {
					if lb != nil {
						reload(0)
					}
				}},
				ListBox{AssignTo: &lb, Model: initial, Accessibility: Accessibility{Name: "Contactos. Espacio marca, Intro acepta"},
					OnItemActivated: accept,
					OnKeyDown: func(k walk.Key) {
						if k == walk.KeySpace {
							toggle()
						}
					}},
				PushButton{AssignTo: &okBtn, Text: "Aceptar", Accessibility: Accessibility{Name: "Aceptar"}, OnClicked: accept},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
			OnBoundsChanged: nil,
		}.Run(owner)
		return accepted
	}
	mentionChat = func() {
		defer recovered("Mencionar")
		chat := curChat
		if !strings.HasSuffix(chat, "@g.us") {
			sayVoice("Solo se puede mencionar en grupos")
			return
		}
		sayVoice("Buscando miembros")
		go func() {
			defer recovered("miembros para mencionar")
			ms, err := wa.GroupMentionables(chat)
			ui(func() {
				if err != nil {
					sayVoice(err.Error())
					return
				}
				if len(ms) == 0 {
					sayVoice("No hay a quién mencionar")
					return
				}
				cs := make([]Contact, len(ms))
				byJ := map[string]Mentionable{}
				for i, m := range ms {
					cs[i] = m.Contact
					byJ[m.JID.String()] = m
				}
				mk := map[string]bool{}
				if !pickContacts(mw, "Mencionar", "Marca con Espacio a quién mencionar. Intro acepta", cs, mk) {
					input.SetFocus()
					return
				}
				add := ""
				for _, c := range cs {
					if mk[c.JID.String()] {
						chatMentions = append(chatMentions, byJ[c.JID.String()])
						add += "@" + c.Name + " "
					}
				}
				cur := input.Text()
				if strings.TrimSpace(cur) != "" && !strings.HasSuffix(cur, " ") {
					cur += " "
				}
				input.SetText(cur + add)
				input.SetFocus()
				input.SetTextSelection(len(input.Text()), len(input.Text()))
				sayVoice("Mencionado: " + strings.TrimSpace(add))
			})
		}()
	}
	publishStatusDlg = func() {
		var dlg *walk.Dialog
		var te *walk.TextEdit
		var cb *walk.ComboBox
		var okBtn, fileBtn, cancelBtn, whoBtn, menBtn *walk.PushButton
		contacts := wa.StatusContacts()
		byJID := map[string]Contact{}
		for _, c := range contacts {
			byJID[c.JID.String()] = c
		}
		marked := map[string]bool{}
		for _, j := range cfg.StatusList {
			if _, ok := byJID[j]; ok {
				marked[j] = true
			}
		}
		var mentions []Contact
		modeNames := []string{"Como en el móvil", "Mis contactos excepto...", "Solo con..."}
		// audience returns the recipients for this status (nil = phone setting) and a spoken summary.
		audience := func() ([]types.JID, string) {
			switch cfg.StatusPriv {
			case 1:
				var out []types.JID
				ex := 0
				for _, c := range contacts {
					if marked[c.JID.String()] {
						ex++
						continue
					}
					out = append(out, c.JID)
				}
				return out, fmt.Sprintf("Se publicará para %d contactos, todos menos %d", len(out), ex)
			case 2:
				var out []types.JID
				for _, c := range contacts {
					if marked[c.JID.String()] {
						out = append(out, c.JID)
					}
				}
				return out, fmt.Sprintf("Se publicará solo para %d contactos", len(out))
			}
			return nil, "Se publicará con el ajuste de privacidad del móvil"
		}
		saveMarks := func() {
			cfg.StatusList = cfg.StatusList[:0]
			for k := range marked {
				cfg.StatusList = append(cfg.StatusList, k)
			}
			cfg.save()
		}
		publish := func(path string) {
			txt := ""
			if te != nil {
				txt = te.Text()
			}
			aud, summary := audience()
			if cfg.StatusPriv == 2 && len(aud) == 0 {
				sayVoice("Has elegido solo con..., pero no hay nadie marcado. Pulsa Elegir contactos")
				return
			}
			var ms []Contact
			for _, m := range mentions {
				if strings.Contains(txt, "@"+m.Name) {
					ms = append(ms, m)
				}
			}
			opt := PubOpts{Audience: aud, Mentions: ms}
			dlg.Accept()
			sayVoice(summary + ". Publicando")
			var finish func(error, PubOpts)
			finish = func(err error, o PubOpts) {
				ui(func() {
					if err == nil {
						sayVoice("Estado publicado")
						return
					}
					if o.Audience == nil {
						sayVoice("No he podido publicar el estado. " + err.Error())
						return
					}
					// WhatsApp refused the chosen audience. Never widen it without asking.
					var d4 *walk.Dialog
					var yes, no *walk.PushButton
					ok := false
					sayVoice("WhatsApp no ha aceptado esa audiencia. ¿Publicar con el ajuste de privacidad del móvil? Cancelar es lo predeterminado")
					_, _ = Dialog{
						AssignTo: &d4, DefaultButton: &no, CancelButton: &no, Title: "Audiencia no aceptada", MinSize: Size{Width: 400, Height: 200},
						Layout: VBox{},
						Children: []Widget{
							TextEdit{ReadOnly: true, Text: "WhatsApp no ha aceptado la audiencia elegida: " + err.Error() + ". ¿Publicar con el ajuste de privacidad del móvil? Lo verá quien el móvil tenga permitido.", Accessibility: Accessibility{Name: "Aviso"}},
							PushButton{AssignTo: &yes, Text: "Publicar con el ajuste del móvil", Accessibility: Accessibility{Name: "Publicar con el ajuste del móvil"}, OnClicked: func() { ok = true; d4.Accept() }},
							PushButton{AssignTo: &no, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { d4.Cancel() }},
						},
					}.Run(mw)
					if !ok {
						sayVoice("No publicado")
						return
					}
					o.Audience = nil
					sayVoice("Publicando con el ajuste del móvil")
					wa.PublishStatus(txt, path, strings.TrimSpace(txt), o, func(e2 error) { finish(e2, o) })
				})
			}
			wa.PublishStatus(txt, path, strings.TrimSpace(txt), opt, func(err error) { finish(err, opt) })
		}
		chooseWho := func() {
			if cfg.StatusPriv == 0 {
				sayVoice("Con la opción como en el móvil no hay lista que elegir")
				return
			}
			hint := "Marca con Espacio los contactos que NO lo verán. Intro acepta"
			if cfg.StatusPriv == 2 {
				hint = "Marca con Espacio los contactos que SÍ lo verán. Intro acepta"
			}
			if len(contacts) == 0 {
				sayVoice("No hay contactos sincronizados")
				return
			}
			if pickContacts(dlg, "Elegir contactos", hint, contacts, marked) {
				saveMarks()
				_, s := audience()
				sayVoice(s)
			}
		}
		pickMention := func() {
			if len(contacts) == 0 {
				sayVoice("No hay contactos sincronizados")
				return
			}
			mk := map[string]bool{}
			if pickContacts(dlg, "Mencionar", "Marca con Espacio a quién mencionar. Intro acepta", contacts, mk) {
				add := ""
				for _, c := range contacts {
					if mk[c.JID.String()] {
						mentions = append(mentions, c)
						add += "@" + c.Name + " "
					}
				}
				te.SetText(strings.TrimRight(te.Text(), " ") + func() string {
					if strings.TrimSpace(te.Text()) == "" {
						return add
					}
					return " " + add
				}())
				te.SetFocus()
				te.SetTextSelection(len(te.Text()), len(te.Text()))
				sayVoice("Mencionado: " + strings.TrimSpace(add))
			}
		}
		_, _ = Dialog{
			AssignTo: &dlg, DefaultButton: &okBtn, CancelButton: &cancelBtn, Title: "Publicar estado", MinSize: Size{Width: 440, Height: 340},
			Layout: VBox{},
			Children: []Widget{
				TextEdit{AssignTo: &te, Accessibility: Accessibility{Name: "Texto del estado"}},
				ComboBox{AssignTo: &cb, Model: modeNames, CurrentIndex: cfg.StatusPriv, Accessibility: Accessibility{Name: "Quién lo ve"},
					OnCurrentIndexChanged: func() {
						if cb == nil || cb.CurrentIndex() < 0 {
							return
						}
						cfg.StatusPriv = cb.CurrentIndex()
						cfg.save()
						whoBtn.SetEnabled(cfg.StatusPriv != 0)
					}},
				PushButton{AssignTo: &whoBtn, Text: "Elegir contactos", Enabled: cfg.StatusPriv != 0, Accessibility: Accessibility{Name: "Elegir contactos para la privacidad"}, OnClicked: chooseWho},
				PushButton{AssignTo: &menBtn, Text: "Mencionar", Accessibility: Accessibility{Name: "Mencionar a alguien"}, OnClicked: pickMention},
				PushButton{AssignTo: &okBtn, Text: "Publicar texto", Accessibility: Accessibility{Name: "Publicar texto"}, OnClicked: func() {
					if strings.TrimSpace(te.Text()) == "" {
						sayVoice("Escribe primero el texto del estado")
						return
					}
					publish("")
				}},
				PushButton{AssignTo: &fileBtn, Text: "Foto, vídeo o audio", Accessibility: Accessibility{Name: "Foto, vídeo o audio. El texto escrito será el pie"}, OnClicked: func() {
					fd := new(walk.FileDialog)
					fd.Title = "Elegir foto, vídeo o audio para el estado"
					fd.Filter = "Fotos, vídeos y audio|*.jpg;*.jpeg;*.png;*.webp;*.mp4;*.mov;*.3gp;*.mp3;*.m4a;*.ogg;*.opus;*.aac;*.wav"
					if ok, err := fd.ShowOpen(dlg); err != nil || !ok {
						sayVoice("Cancelado")
						return
					}
					publish(fd.FilePath)
				}},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(ownerOf(statusOwner))
	}
	myStatuses = func() {
		defer func() {
			if msg := recovered("Mis estados"); msg != "" {
				sayVoice(msg)
			}
		}()
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var closeBtn, notBtn *walk.PushButton
		rows := wa.MyStatuses()
		labels := func() []string {
			out := make([]string, len(rows))
			for i, r := range rows {
				hm := time.Unix(r.TS, 0).Format("15:04")
				if time.Unix(r.TS, 0).YearDay() != time.Now().YearDay() {
					hm = "ayer " + hm
				}
				s := hm
				switch r.Kind {
				case "image":
					s += ", foto"
				case "video":
					s += ", vídeo"
				case "audio":
					s += ", audio"
				}
				if t := strings.TrimSpace(r.Text); t != "" {
					s += ": " + short(t, 50)
				}
				n := wa.StatusViewCount(r.ID)
				switch n {
				case 0:
					s += ", sin vistas"
				case 1:
					s += ", 1 vista"
				default:
					s += fmt.Sprintf(", %d vistas", n)
				}
				out[i] = s
			}
			if len(out) == 0 {
				out = []string{"No tienes estados en las últimas 24 horas"}
			}
			return out
		}
		refresh := func(keep int) {
			rows = wa.MyStatuses()
			lb.SetModel(labels())
			if keep >= len(rows) {
				keep = len(rows) - 1
			}
			if keep >= 0 {
				lb.SetCurrentIndex(keep)
			}
		}
		viewers := func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(rows) {
				return
			}
			vs := wa.StatusViewers(rows[i].ID)
			if len(vs) == 0 {
				sayVoice("Nadie lo ha visto todavía, o no lo sabemos: solo cuentan los que tienen activadas las confirmaciones de lectura y se vieron con la aplicación conectada")
				return
			}
			names := make([]string, len(vs))
			for k, v := range vs {
				names[k] = v.Name + ", " + time.Unix(v.TS, 0).Format("15:04")
			}
			var d2 *walk.Dialog
			var c2 *walk.PushButton
			sayVoice(fmt.Sprintf("Visto por %d. Flechas para recorrer, Escape cierra", len(vs)))
			_, _ = Dialog{
				AssignTo: &d2, CancelButton: &c2, Title: "Quién ha visto el estado", MinSize: Size{Width: 400, Height: 300},
				Layout: VBox{},
				Children: []Widget{
					ListBox{Model: names, Accessibility: Accessibility{Name: "Han visto el estado"}},
					PushButton{AssignTo: &c2, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { d2.Cancel() }},
				},
			}.Run(dlg)
		}
		del := func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(rows) {
				return
			}
			r := rows[i]
			var d3 *walk.Dialog
			var yes, no *walk.PushButton
			ok := false
			sayVoice("¿Borrar este estado para todos? Cancelar es lo predeterminado")
			_, _ = Dialog{
				AssignTo: &d3, DefaultButton: &no, CancelButton: &no, Title: "Borrar estado", MinSize: Size{Width: 380, Height: 180},
				Layout: VBox{},
				Children: []Widget{
					TextEdit{ReadOnly: true, Text: "¿Borrar este estado para todos? " + short(r.Text, 120), Accessibility: Accessibility{Name: "Estado a borrar"}},
					PushButton{AssignTo: &yes, Text: "Borrar para todos", Accessibility: Accessibility{Name: "Borrar para todos"}, OnClicked: func() { ok = true; d3.Accept() }},
					PushButton{AssignTo: &no, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { d3.Cancel() }},
				},
			}.Run(dlg)
			lb.SetFocus()
			if !ok {
				sayVoice("Cancelado")
				return
			}
			sayVoice("Borrando")
			go func() {
				defer recovered("borrar estado")
				err := wa.DeleteStatus(r.ID)
				ui(func() {
					if err != nil {
						sayVoice("WhatsApp no ha aceptado el borrado: " + err.Error() + ". El estado sigue en tu lista")
						return
					}
					sayVoice("Estado borrado")
					refresh(i)
				})
			}()
		}
		toggleText := func() string {
			if cfg.ViewVoice {
				return "Avisar cuando vean mis estados: activado"
			}
			return "Avisar cuando vean mis estados: desactivado"
		}
		if len(rows) == 0 {
			sayVoice("No tienes estados en las últimas 24 horas")
		} else {
			sayVoice(fmt.Sprintf("%d estados tuyos. Intro dice quién lo ha visto, Suprimir lo borra, Escape cierra", len(rows)))
		}
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &closeBtn, Title: "Mis estados", MinSize: Size{Width: 520, Height: 340},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: labels(), Accessibility: Accessibility{Name: "Mis estados. Intro: quién lo ha visto. Suprimir: borrar"},
					OnItemActivated: viewers,
					OnKeyDown: func(k walk.Key) {
						if k == walk.KeyDelete {
							del()
						}
					}},
				PushButton{Text: "Quién lo ha visto", Accessibility: Accessibility{Name: "Quién ha visto el estado seleccionado"}, OnClicked: viewers},
				PushButton{Text: "Borrar estado", Accessibility: Accessibility{Name: "Borrar el estado seleccionado"}, OnClicked: del},
				PushButton{AssignTo: &notBtn, Text: toggleText(), Accessibility: Accessibility{Name: "Avisar cuando vean mis estados"}, OnClicked: func() {
					cfg.ViewVoice = !cfg.ViewVoice
					cfg.save()
					notBtn.SetText(toggleText())
					sayVoice(toggleText())
				}},
				PushButton{AssignTo: &closeBtn, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(ownerOf(statusOwner))
	}
	showStatuses = func() {
		defer func() {
			if msg := recovered("Estados"); msg != "" {
				sayVoice(msg)
			}
		}()
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var pubBtn, closeBtn *walk.PushButton
		statusOwner = nil
		defer func() { statusOwner = nil }()
		rows := wa.StatusList()
		labels := func() []string {
			out := make([]string, len(rows))
			for i, r := range rows {
				out[i] = r.Label()
			}
			if len(out) == 0 {
				out = []string{"No hay estados en las últimas 24 horas"}
			}
			return out
		}
		refresh := func(keep int) {
			rows = wa.StatusList()
			lb.SetModel(labels())
			if keep >= 0 && keep < len(rows) {
				lb.SetCurrentIndex(keep)
			}
		}
		var reactStatus, replyStatus func()
		openFull := func(r statusRow) {
			intro := r.Name
			if strings.TrimSpace(r.Text) != "" {
				intro += ". " + r.Text
			}
			sayVoice(intro + ". Descargando")
			go func() {
				defer recovered("abrir estado")
				data, mt, name, err := wa.MediaBytes(r.ID)
				var path string
				if err == nil {
					path, err = saveReceived(data, mt, name, r.Kind, r.ID)
				}
				ui(func() {
					if err != nil {
						sayVoice("No he podido abrir el estado. " + err.Error())
						return
					}
					sayVoice("Guardado en " + filepath.Dir(path) + ". Abriendo")
					if oerr := openFile(path); oerr != nil {
						sayVoice("Windows no ha podido abrirlo: " + oerr.Error())
					}
				})
			}()
		}
		open := func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(rows) {
				return
			}
			r := rows[i]
			wa.MarkStatusSeen(r.ID)
			if r.Kind == "text" {
				sayVoice(r.Name + " dice: " + r.Text)
				refresh(i)
				return
			}
			if r.Kind == "music" {
				if cfg.YTMusic {
					sayVoice("Buscando en YouTube: " + r.Text)
					if err := openFile("https://www.youtube.com/results?search_query=" + url.QueryEscape(r.Text)); err != nil {
						sayVoice("No he podido abrir el navegador. " + err.Error())
					}
				} else {
					sayVoice("Música: " + r.Text + ". La búsqueda en YouTube está desactivada; la activas con Control+Mayús+Y")
				}
				refresh(i)
				return
			}
			if r.Kind == "image" || r.Kind == "video" {
				if th, err := wa.ThumbBytes(r.ID); err == nil && len(th) > 0 {
					refresh(i)
					showStatusThumb(dlg, r, th, sayVoice, func() { openFull(r) }, func() { reactStatus() }, func() { replyStatus() })
					return
				}
			}
			openFull(r)
			refresh(i)
		}
		reactStatus = func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(rows) {
				sayVoice("Elige un estado en la lista")
				return
			}
			r := rows[i]
			if r.Mine {
				sayVoice("No puedes reaccionar a tu propio estado")
				return
			}
			items := make([]string, len(emojiList))
			for j, e := range emojiList {
				if e.Emoji == "" {
					items[j] = e.Name
				} else {
					items[j] = e.Name + " " + e.Emoji
				}
			}
			var rdlg *walk.Dialog
			var rlb *walk.ListBox
			var rcancel *walk.PushButton
			pick := func() {
				j := rlb.CurrentIndex()
				if j < 0 || j >= len(emojiList) {
					return
				}
				e := emojiList[j]
				rdlg.Accept()
				go func() {
					defer recovered("reaccionar a estado")
					err := wa.ReactStatus(r.ID, e.Emoji)
					ui(func() {
						switch {
						case err != nil:
							sayVoice("No he podido reaccionar. " + err.Error())
						case e.Emoji == "":
							sayVoice("Reacción quitada")
						default:
							sayVoice("Reacción enviada: " + e.Name)
						}
					})
				}()
			}
			sayVoice("Reaccionar al estado de " + r.Name + ". Flechas para elegir, Intro para enviar, Escape cancela")
			_, _ = Dialog{
				AssignTo: &rdlg, CancelButton: &rcancel, Title: "Reaccionar al estado de " + r.Name, MinSize: Size{Width: 360, Height: 360},
				Layout: VBox{},
				Children: []Widget{
					ListBox{AssignTo: &rlb, Model: items, Accessibility: Accessibility{Name: "Reacciones"}, OnItemActivated: pick},
					PushButton{AssignTo: &rcancel, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { rdlg.Cancel() }},
				},
			}.Run(dlg)
			lb.SetFocus()
		}
		replyStatus = func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(rows) {
				sayVoice("Elige un estado en la lista")
				return
			}
			r := rows[i]
			if r.Mine {
				sayVoice("No puedes responder a tu propio estado")
				return
			}
			var rdlg *walk.Dialog
			var te *walk.TextEdit
			var okBtn, cancelBtn *walk.PushButton
			_, _ = Dialog{
				AssignTo: &rdlg, DefaultButton: &okBtn, CancelButton: &cancelBtn, Title: "Responder al estado de " + r.Name, MinSize: Size{Width: 440, Height: 300},
				Layout: VBox{},
				Children: []Widget{
					TextEdit{AssignTo: &te, Accessibility: Accessibility{Name: "Respuesta al estado de " + r.Name}},
					PushButton{AssignTo: &okBtn, Text: "Enviar respuesta", Accessibility: Accessibility{Name: "Enviar respuesta"}, OnClicked: func() {
						t := strings.TrimSpace(te.Text())
						if t == "" {
							sayVoice("Escribe primero la respuesta")
							return
						}
						rdlg.Accept()
						if err := wa.ReplyStatus(r.ID, t); err != nil {
							sayVoice("No he podido enviar la respuesta. " + err.Error())
							return
						}
						sayVoice("Respuesta enviada al estado de " + r.Name)
					}},
					PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { rdlg.Cancel() }},
				},
			}.Run(dlg)
			lb.SetFocus()
		}
		nNew := 0
		for _, r := range rows {
			if !r.Seen {
				nNew++
			}
		}
		if len(rows) == 0 {
			sayVoice("No hay estados en las últimas 24 horas")
		} else {
			sayVoice(fmt.Sprintf("%d estados, %d nuevos. Intro abre el estado; con el tabulador llegas a Reaccionar y Responder", len(rows), nNew))
		}
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &closeBtn, Title: "Estados", MinSize: Size{Width: 520, Height: 360},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: labels(), Accessibility: Accessibility{Name: "Estados"}, OnItemActivated: open},
				PushButton{Text: "Reaccionar", Accessibility: Accessibility{Name: "Reaccionar al estado seleccionado"}, OnClicked: func() { reactStatus() }},
				PushButton{Text: "Responder", Accessibility: Accessibility{Name: "Responder al estado seleccionado"}, OnClicked: func() { replyStatus() }},
				PushButton{AssignTo: &pubBtn, Text: "Publicar estado", Accessibility: Accessibility{Name: "Publicar estado"}, OnClicked: func() { statusOwner = dlg; publishStatusDlg(); refresh(lb.CurrentIndex()); lb.SetFocus() }},
				PushButton{Text: "Mis estados", Accessibility: Accessibility{Name: "Mis estados. Ver quién los ha visto y borrarlos"}, OnClicked: func() { statusOwner = dlg; myStatuses(); refresh(lb.CurrentIndex()); lb.SetFocus() }},
				PushButton{AssignTo: &closeBtn, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		chatLB.SetFocus()
	}
	pickCam = func() {
		defer func() {
			if msg := recovered("Elegir cámara"); msg != "" {
				sayVoice(msg)
			}
		}()
		names, err := camList()
		if err != nil {
			sayVoice("No puedo listar las cámaras. " + err.Error())
			return
		}
		if len(names) == 0 {
			sayVoice("No hay ninguna cámara conectada")
			return
		}
		items := append([]string{"La primera cámara de Windows"}, names...)
		flipItem := "Imagen al derecho: pulsa para voltearla"
		if cfg.CamFlip {
			flipItem = "Imagen volteada: pulsa para ponerla al derecho"
		}
		items = append(items, flipItem)
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		choice := -1
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &cancelBtn, Title: "Elegir cámara", MinSize: Size{Width: 420, Height: 300},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: items, Accessibility: Accessibility{Name: "Cámara"},
					OnItemActivated: func() { choice = lb.CurrentIndex(); dlg.Accept() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		switch {
		case choice < 0:
			return
		case choice == len(items)-1:
			cfg.CamFlip = !cfg.CamFlip
			if cfg.CamFlip {
				sayVoice("Imagen de la cámara volteada")
			} else {
				sayVoice("Imagen de la cámara al derecho")
			}
		case choice == 0:
			cfg.CamName = ""
			sayVoice("Cámara: la primera de Windows")
		default:
			cfg.CamName = names[choice-1]
			sayVoice("Cámara: " + names[choice-1])
		}
		camWanted, camFlipWanted = cfg.CamName, cfg.CamFlip
		cfg.save()
	}
	pickMic = func() {
		devs := micList()
		items := append([]string{"Predeterminado de Windows"}, devs...)
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		choice := -1
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &cancelBtn, Title: "Elegir micrófono", MinSize: Size{Width: 420, Height: 300},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: items, Accessibility: Accessibility{Name: "Micrófono"},
					OnItemActivated: func() { choice = lb.CurrentIndex(); dlg.Accept() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		if choice < 0 {
			return
		}
		if choice == 0 {
			cfg.MicName, micWanted = "", ""
			sayVoice("Micrófono: el predeterminado de Windows")
		} else {
			cfg.MicName, micWanted = devs[choice-1], devs[choice-1]
			sayVoice("Micrófono: " + devs[choice-1] + ". Pulsa Ctrl R para probar la grabación")
		}
		cfg.save()
	}
	pickOut = func() {
		devs := outList()
		items := append([]string{"Predeterminado de Windows"}, devs...)
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		choice := -1
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &cancelBtn, Title: "Elegir salida de audio", MinSize: Size{Width: 420, Height: 300},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: items, Accessibility: Accessibility{Name: "Salida de audio"},
					OnItemActivated: func() { choice = lb.CurrentIndex(); dlg.Accept() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		if choice < 0 {
			return
		}
		if choice == 0 {
			cfg.OutName, outWanted = "", ""
			sayVoice("Salida de audio: la predeterminada de Windows")
		} else {
			cfg.OutName, outWanted = devs[choice-1], devs[choice-1]
			sayVoice("Salida de audio: " + devs[choice-1] + ". Se usa para las notas de voz")
		}
		cfg.save()
	}
	toggleSpeed = func() {
		old := speedPct()
		next := 100
		switch old {
		case 100:
			next = 150
		case 150:
			next = 200
		}
		cfg.PlaySpeed = next
		cfg.save()
		if speedBtn != nil {
			speedBtn.SetText(map[int]string{100: "Velocidad normal", 150: "Velocidad rápida", 200: "Velocidad muy rápida"}[next])
			speedBtn.Accessibility().SetName("Velocidad de las notas de voz")
		}
		sayVoice(speedText(next))
		if !playing || fileAudio || voiceSrc == nil {
			return
		}
		off := voiceOff + time.Since(voiceT0).Seconds()*float64(old)/100
		src := voiceSrc
		go func() {
			defer recovered("velocidad")
			out := stretchWAV(src, float64(next)/100, off)
			ui(func() {
				if voiceSrc == nil {
					return
				}
				stopVoice()
				if !playVoice(out) {
					playing = false
					return
				}
				playing = true
				voiceGen++
				gen := voiceGen
				voiceT0, voiceOff = time.Now(), off
				dur := float64(len(out)-44) / 32000
				if len(out) > 28 {
					dur = float64(len(out)-44) / float64(int(out[24])|int(out[25])<<8|int(out[26])<<16|int(out[27])<<24) / 2
				}
				time.AfterFunc(time.Duration(dur+1)*time.Second, func() {
					ui(func() {
						if gen == voiceGen {
							playing = false
						}
					})
				})
			})
		}()
	}
	closeChat := func() {
		if view != vChat {
			return
		}
		stopAudio()
		discardRec()
		curChat, curName = "", ""
		replyTo = nil
		wa.SetOpen("")
		mm.lines = nil
		mm.PublishItemsReset()
		mw.SetTitle(baseTitle())
		setView(vList)
		refreshChats()
		chatLB.SetFocus()
		tryApplyHook()
	}
	installNow = func() {
		if pendingUpdate == "" {
			sayVoice("No hay actualizaciones pendientes")
			return
		}
		if recState != 0 {
			sayVoice("Termina primero la grabación o el archivo pendiente")
			return
		}
		sayVoice("Actualizando a la versión " + pendingVersion + ". Se reinicia ahora")
		if err := installUpdate(pendingUpdate, pendingVersion, hidden); err != nil {
			sayVoice("No he podido instalar la versión nueva. " + err.Error())
			return
		}
		time.Sleep(300 * time.Millisecond)
		os.Exit(0)
	}
	tryApply := func() {
		if pendingUpdate == "" || view != vList {
			return
		}
		if autoOnOpen {
			autoOnOpen = false
			installNow()
			return
		}
		sayVoice("Hay una actualización pendiente, versión " + pendingVersion + ". Pulsa Ctrl U o el botón Actualizar ahora")
	}
	send := func() {
		if enterAction(false) {
			return
		}
		t := strings.TrimSpace(strings.ReplaceAll(input.Text(), "\r\n", "\n"))
		if t == "" || curChat == "" {
			return
		}
		input.SetText("")
		wa.Send(curChat, t, replyTo, chatMentions...)
		chatMentions = nil
		if replyTo != nil {
			replyTo = nil
			input.Accessibility().SetName("Escribir mensaje a " + curName)
			inLbl.SetText("Escribir mensaje a " + curName)
		}
		if cfg.Sounds {
			play(sentWAV)
		}
		if cfg.ReadSent {
			speak("Enviado a " + curName + ": " + t)
		}
	}
	selRow := func() *msgRow {
		i := msgLB.CurrentIndex()
		if i < 0 || i >= len(curRows) || curRows[i].Sep {
			return nil
		}
		r := curRows[i]
		return &r
	}
	copyText := func(t, ok string) {
		if err := walk.Clipboard().SetText(t); err != nil {
			sayVoice("No he podido copiar")
			return
		}
		sayVoice(ok)
	}
	actCopyMsg := func() {
		if r := selRow(); r != nil {
			copyText(r.Line(), "Mensaje copiado")
		}
	}
	actCopyText := func() {
		if r := selRow(); r != nil {
			copyText(r.Text, "Texto copiado")
		}
	}
	actReply := func() {
		r := selRow()
		if r == nil {
			return
		}
		if strings.HasSuffix(curChat, "@g.us") {
			sayVoice("Responder citando solo funciona en chats individuales")
			return
		}
		replyTo = r
		name := "Escribir respuesta a " + curName
		input.Accessibility().SetName(name)
		inLbl.SetText(name)
		short := r.Text
		if len(short) > 80 {
			short = short[:80]
		}
		input.SetFocus()
		speak("Respondiendo a: " + short)
	}
	actDelete := func() {
		r := selRow()
		if r == nil {
			return
		}
		var dlg *walk.Dialog
		var allBtn, meBtn, cancelBtn *walk.PushButton
		short := r.Text
		if len([]rune(short)) > 120 {
			short = string([]rune(short)[:120]) + "…"
		}
		who := r.Sender
		if r.FromMe {
			who = "tu mensaje"
		}
		choice := 0
		chat := curChat
		sayVoice("Eliminar mensaje. Elige: para todos, para mí, o cancelar. Escape cancela")
		_, _ = Dialog{
			AssignTo: &dlg, DefaultButton: &cancelBtn, CancelButton: &cancelBtn, Title: "Eliminar mensaje", MinSize: Size{Width: 440, Height: 220},
			Layout: VBox{},
			Children: []Widget{
				TextEdit{ReadOnly: true, Text: "¿Eliminar " + who + "? " + short, Accessibility: Accessibility{Name: "Mensaje a eliminar"}},
				PushButton{AssignTo: &allBtn, Text: "Eliminar para todos", Enabled: r.FromMe, Accessibility: Accessibility{Name: "Eliminar para todos. Solo tus mensajes, y WhatsApp lo permite durante unos días"}, OnClicked: func() { choice = 1; dlg.Accept() }},
				PushButton{AssignTo: &meBtn, Text: "Eliminar para mí", Accessibility: Accessibility{Name: "Eliminar para mí. Se quita aquí y en tu móvil, los demás lo siguen viendo"}, OnClicked: func() { choice = 2; dlg.Accept() }},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		msgLB.SetFocus()
		rr := *r
		switch choice {
		case 1:
			sayVoice("Eliminando para todos")
			go func() {
				defer recovered("eliminar para todos")
				err := wa.DeleteForEveryone(chat, rr.ID)
				ui(func() {
					if err != nil {
						sayVoice("No he podido eliminarlo para todos. " + err.Error())
					} else {
						sayVoice("Mensaje eliminado para todos")
					}
				})
			}()
		case 2:
			go func() {
				defer recovered("eliminar para mí")
				err := wa.DeleteForMe(chat, rr.ID, rr.FromMe, rr.TS)
				ui(func() {
					if err != nil {
						sayVoice("Mensaje eliminado. Aviso: " + err.Error())
					} else {
						sayVoice("Mensaje eliminado para ti")
					}
				})
			}()
		default:
			sayVoice("Cancelado")
		}
	}
	showReact = func() {
		defer func() {
			if msg := recovered("reaccionar"); msg != "" {
				sayVoice(msg)
			}
		}()
		r := selRow()
		if r == nil {
			sayVoice("Selecciona un mensaje en la lista para reaccionar")
			return
		}
		chat := curChat
		rr := *r
		items := make([]string, len(emojiList))
		for i, e := range emojiList {
			if e.Emoji == "" {
				items[i] = e.Name
			} else {
				items[i] = e.Name + " " + e.Emoji
			}
		}
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		pick := func() {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(emojiList) {
				return
			}
			e := emojiList[i]
			dlg.Accept()
			go func() {
				defer recovered("enviar reacción")
				err := wa.React(chat, rr.ID, rr.FromMe, e.Emoji)
				ui(func() {
					switch {
					case err != nil:
						sayVoice("No he podido reaccionar. " + err.Error())
					case e.Emoji == "":
						sayVoice("Reacción quitada")
					default:
						sayVoice("Reacción enviada: " + e.Name)
					}
				})
			}()
		}
		cur := wa.MyReaction(chat, rr.ID)
		sayVoice("Reaccionar. Flechas para elegir, Intro para enviar, Escape cancela")
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &cancelBtn, Title: "Reaccionar", MinSize: Size{Width: 360, Height: 360},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: items, Accessibility: Accessibility{Name: "Reacciones"}, OnItemActivated: pick},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
			OnBoundsChanged: nil,
		}.Run(mw)
		_ = cur
		msgLB.SetFocus()
	}
	showButtons = func(r msgRow) {
		defer func() {
			if msg := recovered("botones"); msg != "" {
				sayVoice(msg)
			}
		}()
		chat := curChat
		body, opts, _ := wa.Interactive(chat, r.ID)
		if len(opts) == 0 {
			sayVoice("Este mensaje no tiene botones")
			return
		}
		items := make([]string, len(opts))
		for i, o := range opts {
			items[i] = o.Speak()
		}
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var closeBtn, textBtn *walk.PushButton
		act := func(asText bool) {
			i := lb.CurrentIndex()
			if i < 0 || i >= len(opts) {
				return
			}
			o := opts[i]
			switch o.Kind {
			case "url":
				if !strings.HasPrefix(strings.ToLower(o.Extra), "http") {
					sayVoice("Enlace no válido")
					return
				}
				copyText(o.Extra, "Enlace copiado")
				sayVoice("Abriendo " + o.Extra)
				if err := openFile(o.Extra); err != nil {
					sayVoice("Windows no ha podido abrirlo, pero el enlace está copiado")
				}
			case "call":
				copyText(o.Extra, "Número copiado")
				sayVoice("Número " + o.Extra + ", copiado. Desde aquí no se puede llamar a números normales")
			case "copy":
				copyText(o.Extra, "Código copiado")
			case "other":
				sayVoice("Esta opción no es compatible con esta aplicación")
			default:
				dlg.Accept()
				sayVoice("Enviando: " + o.Label)
				go func() {
					defer recovered("responder botón")
					err := wa.AnswerInteractive(chat, r.ID, o, asText)
					ui(func() {
						if err != nil {
							sayVoice("No he podido enviar la respuesta. " + err.Error())
						} else {
							sayVoice("Respuesta enviada")
						}
					})
				}()
			}
		}
		sayVoice(body + ". " + fmt.Sprintf("%d opciones. Flechas para elegir, Intro para pulsar, Escape para cerrar", len(opts)))
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &closeBtn, Title: "Botones del mensaje", MinSize: Size{Width: 480, Height: 340},
			Layout: VBox{},
			Children: []Widget{
				TextEdit{ReadOnly: true, Text: body, Accessibility: Accessibility{Name: "Mensaje"}},
				ListBox{AssignTo: &lb, Model: items, Accessibility: Accessibility{Name: "Opciones"}, OnItemActivated: func() { act(false) }},
				PushButton{AssignTo: &textBtn, Text: "Enviar la opción como texto", Accessibility: Accessibility{Name: "Enviar la opción elegida como mensaje de texto"}, OnClicked: func() { act(true) }},
				PushButton{AssignTo: &closeBtn, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		msgLB.SetFocus()
	}
	actRemove := func() {
		r := selRow()
		if r == nil {
			return
		}
		if walk.MsgBox(mw, "Quitar mensaje", "Se quita solo de esta lista, en este programa. No se borra en tu móvil ni para la otra persona. ¿Quitarlo?", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) == walk.DlgCmdYes {
			wa.DeleteLocal(curChat, r.ID)
			sayVoice("Mensaje quitado de esta lista")
		}
	}
	doPair := func() {
		ph := strings.TrimSpace(phoneEdit.Text())
		if len(ph) < 8 {
			sayVoice("Escribe el número completo con prefijo de país, sin el signo más")
			return
		}
		sayVoice("Pidiendo el código, un momento")
		lastCode = ""
		codeEdit.SetText("")
		setView(vPair)
		wa.Pair(ph)
		phoneEdit.SetText("")
	}
	toggleReceipts = func() {
		cfg.SendReceipts = !cfg.SendReceipts
		sendReceipts.Store(cfg.SendReceipts)
		cfg.save()
		if rcptBtn != nil {
			rcptBtn.SetText(rcptText())
			rcptBtn.Accessibility().SetName(rcptText())
		}
		if cfg.SendReceipts {
			sayVoice("Confirmaciones de lectura activadas. Los demás verán los ticks azules cuando leas sus mensajes y estados")
		} else {
			sayVoice("Confirmaciones de lectura desactivadas. No verán que has leído sus mensajes ni estados")
		}
	}
	toggle := func(v *bool, name string) {
		*v = !*v
		cfg.save()
		if *v {
			sayVoice(name + " activado")
		} else {
			sayVoice(name + " desactivado")
		}
	}
	hotkeys := func(k walk.Key) {
		switch k {
		case walk.KeyF1:
			if view != vPair && pickMic != nil {
				if walk.ModifiersDown()&walk.ModShift != 0 {
					pickOut()
				} else {
					pickMic()
				}
			}
		case walk.KeyF2:
			toggle(&cfg.ReadSent, "Leer lo que envío")
		case walk.KeyF4:
			toggle(&cfg.Sounds, "Sonidos")
		case walk.KeyF5:
			toggle(&cfg.StatusVoice, "Avisar del estado de envío")
		case walk.KeyOEMPlus, walk.KeyAdd, walk.KeyOEMMinus, walk.KeySubtract:
			if walk.ModifiersDown()&walk.ModControl != 0 && applyFont != nil {
				d := 1
				if k == walk.KeyOEMMinus || k == walk.KeySubtract {
					d = -1
				}
				n := cfg.FontSize + d
				if n < 9 || n > 28 {
					sayVoice("Tamaño de letra límite")
					return
				}
				cfg.FontSize = n
				cfg.save()
				applyFont()
				sayVoice(fmt.Sprintf("Tamaño de letra %d", n))
			}
		case walk.KeyO:
			if walk.ModifiersDown()&walk.ModControl != 0 && view == vChat && recState == 0 {
				pickAttach("Elegir archivo para enviar", allFilter)
			}
		case walk.KeyR:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				go func() {
					name, ok := wa.RejectCall()
					ui(func() {
						switch {
						case name == "":
							sayVoice("No hay ninguna llamada sonando")
						case ok:
							sayVoice("Llamada de " + name + " rechazada")
						default:
							sayVoice("No he podido rechazar la llamada")
						}
					})
				}()
				return
			}
			if walk.ModifiersDown()&walk.ModControl != 0 && view == vChat {
				switch recState {
				case 0:
					startRec()
				case 1:
					stopRec()
				case 2:
					resumeRec()
				case 3:
					discardRec()
					startRec()
				}
			}
		case walk.KeyC:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				sayVoice("Contestando")
				go func() {
					defer func() {
						if msg := recovered("Ctrl+Mayús+C"); msg != "" {
							ui(func() { sayVoice(msg) })
						}
					}()
					name, err := wa.AnswerCall(func(n string) {
						ui(func() {
							closeCallWindow()
							sayVoice("Llamada con " + n + " terminada")
						})
					})
					ui(func() {
						if err != nil {
							sayVoice("No he podido contestar. " + err.Error())
							return
						}
						sayVoice("Llamada con " + name + " en curso")
						showCallWindow(name)
					})
				}()
			}
		case walk.KeyX:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				go func() {
					ok := wa.HangUp()
					ui(func() {
						if !ok {
							sayVoice("No hay ninguna llamada en curso")
						}
					})
				}()
			}
		case walk.KeyM:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				go func() {
					m, ok := wa.ToggleMute()
					ui(func() {
						switch {
						case !ok:
							sayVoice("No hay ninguna llamada en curso")
						case m:
							sayVoice("Micrófono silenciado")
						default:
							sayVoice("Micrófono activado")
						}
					})
				}()
			}
		case walk.KeyH:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && view == vChat && showReact != nil {
				showReact()
			}
		case walk.KeyT:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && showAccounts != nil {
				showAccounts()
			}
		case walk.KeyW:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && markRead != nil {
				markRead()
			}
		case walk.KeyZ:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && toggleKeep != nil {
				toggleKeep()
			}
		case walk.KeyB:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && toggleReceipts != nil {
				toggleReceipts()
			}
		case walk.KeyS:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && view == vList && showStatuses != nil {
				showStatuses()
			}
		case walk.KeyK:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				go func() {
					defer recovered("Ctrl+Mayús+K")
					on, err := wa.ToggleCamera()
					ui(func() {
						switch {
						case err != nil:
							sayVoice("No he podido cambiar la cámara. " + err.Error())
						case on:
							sayVoice("Cámara activada")
						default:
							sayVoice("Cámara desactivada")
						}
					})
				}()
			}
		case walk.KeyI:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && view == vChat && mentionChat != nil {
				mentionChat()
			}
		case walk.KeyJ:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && pickCam != nil {
				pickCam()
			}
		case walk.KeyU:
			if walk.ModifiersDown()&walk.ModControl != 0 && installNow != nil {
				installNow()
			}
		case walk.Key1, walk.Key2, walk.Key3:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift == 0 && view == vList && setTab != nil {
				setTab(int(k - walk.Key1))
			}
		case walk.KeyN:
			if walk.ModifiersDown()&walk.ModControl != 0 && newChat != nil {
				newChat()
			}
		case walk.KeyP:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift == 0 && view == vChat && recState == 2 {
				schedDialog()
			} else if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift == 0 && view == vChat && recState == 0 {
				schedTextMsg()
			}
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				exe, err := os.Executable()
				if err != nil {
					sayVoice("No he podido obtener la ruta del programa")
				} else if cerr := walk.Clipboard().SetText(exe); cerr != nil {
					sayVoice("No he podido copiar la ruta. La ruta es " + exe)
				} else {
					sayVoice("Ruta del programa copiada. Pégala con Control V en la excepción del antivirus. " + exe)
				}
			}
		case walk.KeyV:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && toggleSpeed != nil {
				toggleSpeed()
			}
		case walk.KeyL:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && placeCall != nil {
				placeCall()
			}
		case walk.KeyG:
			if walk.ModifiersDown()&walk.ModControl != 0 && showMembers != nil {
				showMembers()
			}
		case walk.KeyA:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 && view == vList && syncArch != nil {
				syncArch()
			}
		case walk.KeyE:
			if walk.ModifiersDown()&walk.ModControl != 0 && toggleArchivedView != nil {
				toggleArchivedView()
			}
		case walk.KeyD:
			if walk.ModifiersDown()&walk.ModControl != 0 && archiveChat != nil {
				if view == vList {
					if i := chatIdx(); i >= 0 && i < len(cm.rows) {
						archiveChat(cm.rows[i].JID, cm.rows[i].Name, !cm.rows[i].Archived)
					}
				} else if view == vChat {
					j, n := curChat, curName
					arch := false
					for _, r := range wa.Chats() {
						if r.JID == j {
							arch = r.Archived
						}
					}
					closeChat()
					archiveChat(j, n, !arch)
				}
			}
		case walk.KeyQ:
			if walk.ModifiersDown()&walk.ModControl != 0 && quitFn != nil {
				quitFn()
			}
		case walk.KeyF11:
			toggle(&cfg.Balloon, "Globo de aviso en segundo plano")
		case walk.KeyY:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				toggle(&cfg.YTMusic, "Buscar la música de los estados en YouTube")
			}
		case walk.KeyF:
			if walk.ModifiersDown()&walk.ModControl != 0 && walk.ModifiersDown()&walk.ModShift != 0 {
				toggle(&cfg.VerbalBG, "Verbalizar avisos en segundo plano")
			}
		case walk.KeyF10:
			if walk.ModifiersDown()&walk.ModControl != 0 && muteChat != nil {
				if view == vList {
					if i := chatIdx(); i >= 0 && i < len(cm.rows) {
						muteChat(cm.rows[i].JID, cm.rows[i].Name)
					}
				} else if view == vChat {
					muteChat(curChat, curName)
				}
			}
		case walk.KeyF12:
			cfg.NotifyV = (cfg.notifyMode()+1)%3 + 1
			cfg.save()
			sayVoice([]string{"Avisos de mensajes: solo la cantidad", "Avisos de mensajes: cantidad y de quién", "Avisos de mensajes: cantidad, de quién y parte del mensaje"}[cfg.notifyMode()])
		case walk.KeyF9:
			a := acctOf(wa)
			switch {
			case a.Stealth: // sigilo -> ventana
				a.Stealth, a.Always = false, false
			case a.Always: // siempre -> sigilo
				a.Stealth, a.Always = true, false
			default: // ventana -> siempre
				a.Always = true
			}
			accts.save()
			if updatePresence != nil {
				updatePresence()
			}
			who := ""
			if len(was) > 1 {
				who = " en " + a.Name
			}
			switch {
			case a.Stealth:
				sayVoice("Modo sigilo" + who + ": no apareces en línea")
			case a.Always:
				sayVoice("En línea siempre" + who + ", también en segundo plano")
			default:
				sayVoice("En línea solo con la ventana abierta" + who)
			}
		case walk.KeyF3:
			toggle(&cfg.Typing, "Aviso de está escribiendo")
		case walk.KeyF7:
			if view != vChat {
				return
			}
			if si := sepIndex(); si >= 0 && pending {
				msgLB.SetCurrentIndex(si)
				msgLB.SetFocus()
			} else {
				sayVoice("No hay mensajes sin leer")
			}
		case walk.KeyF8:
			hk := "Ninguna tecla global para volver desde segundo plano está libre"
			if len(hotkeyNames) > 0 {
				hk = "Teclas para volver desde segundo plano, activas: " + strings.Join(hotkeyNames, ", ")
			}
			mic := "Micrófono: el predeterminado de Windows"
			if cfg.MicName != "" {
				mic = "Micrófono elegido: " + cfg.MicName
			}
			out := "Salida: la predeterminada de Windows"
			if cfg.OutName != "" {
				out = "Salida elegida: " + cfg.OutName
			}
			rc := "Confirmaciones de lectura desactivadas"
			if cfg.SendReceipts {
				rc = "Confirmaciones de lectura activadas"
			}
			hk += ". " + mic + ". " + out + ". " + rc + ". " + voipStatus()
			if lastCrash != "" {
				hk += ". Último cierre por error: " + lastCrash
			}
			sayVoice(wa.Diag() + ". " + hk + ". " + recDevices())
		case walk.KeyF6:
			if view == vPair && lastCode != "" {
				speak("Tu código es " + spell(lastCode))
			}
		}
	}

	wa.OnState = func(s string) {
		ui(func() {
			switch {
			case s == "needpair":
				online = false
				setView(vPair)
				phoneEdit.SetFocus()
				speak("Vincular WhatsApp. Escribe tu número de teléfono con prefijo de país, sin el signo más, y pulsa Intro.")
			case strings.HasPrefix(s, "code:"):
				lastCode = strings.TrimPrefix(s, "code:")
				codeEdit.SetText(lastCode)
				setView(vPair)
				codeEdit.SetFocus()
				speak("Tu código es " + spell(lastCode) + ". En el móvil: WhatsApp, Dispositivos vinculados, Vincular un dispositivo, Vincular con número de teléfono, y escribe el código. F6 repite el código.")
			case s == "paired":
				sayVoice("Vinculado. Conectando")
			case s == "connecting":
				online = false
				say("Conectando")
			case s == "online":
				first := view == vPair
				online = true
				lastCode = ""
				if first {
					setView(vList)
					chatLB.SetFocus()
					sayVoice("Conectado. Los chats antiguos irán llegando en unos minutos")
				} else {
					say("Conectado")
				}
				refreshChats()
			case s == "loggedout":
				sayVoice("Se cerró la sesión desde el teléfono")
			}
		})
	}
	wa.OnError = func(m string) { ui(func() { sayVoice(m) }) }
	var pendMu sync.Mutex
	chatsPending, msgsPending := false, false
	wa.OnCalls = func() { ui(func() { if tab == 2 { refreshTab(true) } }) }
	wa.OnChats = func() {
		pendMu.Lock()
		if chatsPending {
			pendMu.Unlock()
			return
		}
		chatsPending = true
		pendMu.Unlock()
		time.AfterFunc(300*time.Millisecond, func() {
			pendMu.Lock()
			chatsPending = false
			pendMu.Unlock()
			ui(refreshChats)
		})
	}
	wa.OnMsgs = func(chat string) {
		ui(func() {
			if chat != curChat {
				return
			}
			pendMu.Lock()
			if msgsPending {
				pendMu.Unlock()
				return
			}
			msgsPending = true
			pendMu.Unlock()
			time.AfterFunc(200*time.Millisecond, func() {
				pendMu.Lock()
				msgsPending = false
				pendMu.Unlock()
				ui(func() { refreshMsgs(false) })
			})
		})
	}
	wa.OnReaction = func(chat, chatName, who, emoji, text string) {
		ui(func() {
			if len([]rune(text)) > 40 {
				text = string([]rune(text)[:40]) + "…"
			}
			if chat == curChat && view == vChat {
				speak(who + " reacciona " + emoji + " a: " + text)
			}
		})
	}
	wa.OnStatusView = func(name string) {
		ui(func() {
			if cfg.ViewVoice {
				speak(name + " ha visto tu estado")
			}
		})
	}
	wa.OnIncoming = func(chat, chatName, sender, text string) {
		ui(func() {
			muted := wa.IsMuted(chat)
			if cfg.Sounds && !muted {
				play(recvWAV)
			}
			if muted && !(chat == curChat && view == vChat) {
				return
			}
			if chat == curChat && view == vChat {
				if sender != chatName && sender != "" {
					speak(sender + ": " + text)
				} else {
					speak(chatName + ": " + text)
				}
			} else {
				who := chatName
				if sender != "" && sender != chatName {
					who = chatName + ", " + sender
				}
				bgCount++
				found := false
				for _, n := range bgWho {
					if n == chatName {
						found = true
					}
				}
				if !found {
					bgWho = append(bgWho, chatName)
				}
				mode := cfg.notifyMode()
				cnt := "1 mensaje nuevo"
				if bgCount > 1 {
					cnt = fmt.Sprintf("%d mensajes nuevos", bgCount)
				}
				msg := cnt
				if mode >= 1 {
					msg += ", de " + strings.Join(bgWho, ", ")
				}
				if mode >= 2 {
					t := text
					if r := []rune(t); len(r) > 120 {
						t = string(r[:120]) + "..."
					}
					msg += ". Último de " + who + ": " + t
				}
				if cfg.VerbalBG {
					speak(msg)
				}
				if hidden && cfg.Balloon && ni != nil {
					title := cnt
					body := ""
					if mode >= 1 {
						body = "De " + strings.Join(bgWho, ", ")
					}
					if mode >= 2 {
						t := text
						if r := []rune(t); len(r) > 120 {
							t = string(r[:120]) + "..."
						}
						body = who + ": " + t
					}
					if body == "" {
						body = "Abre WhatsApp accesible para leerlos"
					}
					ni.ShowInfo(title, body)
				}
			}
		})
	}
	var typingOn, typingAudio bool
	var typingTimer *time.Timer
	wa.OnSynced = func() {
		ui(func() {
			refreshChats()
			speak("Sincronización de chats terminada")
		})
	}
	var callTimer *time.Timer
	// call ring loops: incoming while it rings, outgoing until they answer or the call ends
	go func() {
		defer recovered("sonido de llamada")
		t := time.NewTicker(400 * time.Millisecond)
		for range t.C {
			want := 0
			if cfg.Sounds {
				if wa.Ringing() {
					want = 1
				} else if callPlacing.Load() {
					switch {
					case !callPlaceDone.Load():
						want = 2
					case wa.InCall():
						if _, act := wa.CallPhaseText(""); !act {
							want = 2
						} else {
							callPlacing.Store(false)
						}
					default:
						callPlacing.Store(false)
					}
				}
			}
			ringSet(want)
		}
	}()
	wa.OnCall = func(name, kind string) {
		ui(func() {
			msg := kind + " de " + name + ". Ctrl+Mayús+C para contestar, Ctrl+Mayús+R para rechazarla"
			speak(msg)
			say(msg)
			if hidden && ni != nil {
				ni.ShowInfo(kind+" de "+name, "Ctrl+Mayús+C para contestar, Ctrl+Mayús+R para rechazarla")
			}
			if callTimer != nil {
				callTimer.Stop()
			}
			rep := 0
			var again func()
			again = func() {
				rep++
				callTimer = nil
				if !wa.Ringing() || rep > 6 {
					return
				}
				ui(func() { speak(kind + " de " + name + ". Ctrl+Mayús+C para contestar, Ctrl+Mayús+R para rechazarla") })
				callTimer = time.AfterFunc(5*time.Second, again)
			}
			callTimer = time.AfterFunc(5*time.Second, again)
		})
	}
	wa.OnCallEnd = func(name, how string) {
		ui(func() {
			switch how {
			case "accept":
				speak("Llamada de " + name + " contestada en otro dispositivo")
			case "reject":
				speak("Llamada de " + name + " rechazada")
			default:
				speak("Llamada perdida de " + name)
				if hidden && ni != nil {
					ni.ShowInfo("Llamada perdida", name)
				}
			}
		})
	}
	wa.OnTyping = func(chat, name string, composing, audio bool) {
		ui(func() {
			if chat != curChat || view != vChat || !cfg.Typing {
				return
			}
			if !composing {
				typingOn = false
				if typingTimer != nil {
					typingTimer.Stop()
				}
				return
			}
			if typingTimer != nil {
				typingTimer.Stop()
			}
			typingTimer = time.AfterFunc(12*time.Second, func() { ui(func() { typingOn = false }) })
			// Announce again when it switches between writing and recording.
			if typingOn && typingAudio == audio {
				return
			}
			typingOn, typingAudio = true, audio
			if audio {
				say(name + " está grabando audio")
				speak(name + " está grabando audio")
			} else {
				say(name + " está escribiendo")
				speak(name + " está escribiendo")
			}
		})
	}
	// applyPres writes the contact's presence in the fixed label above the messages (what NVDA reads when
	// you move to it) and in the window title; it announces it when it changes.
	applyPres := func(announce bool) {
		if view != vChat || curChat == "" || !strings.HasSuffix(curChat, "@s.whatsapp.net") {
			return
		}
		txt := wa.PresenceText(curChat)
		head := "Mensajes de " + curName
		if txt != "" {
			head += ", " + txt
		}
		msgsLbl.SetText(head)
		msgsLbl.Accessibility().SetName(head)
		mw.SetTitle("Chat con " + curName + func() string {
			if txt == "" {
				return ""
			}
			return ", " + txt
		}())
		if announce && txt != "" && txt != lastPres {
			lastPres = txt
			say(curName + ", " + txt)
			speak(curName + ", " + txt)
		}
	}
	applyPresFn = applyPres
	wa.OnPresence = func(chat string) {
		ui(func() {
			if chat != wa.canon(mustJID(curChat)).String() {
				return
			}
			applyPres(true)
		})
	}
	go func() {
		for range time.Tick(40 * time.Second) {
			ui(func() {
				if view == vChat && strings.HasSuffix(curChat, "@s.whatsapp.net") {
					wa.WatchPresence(curChat)
					applyPres(false)
				}
			})
		}
	}()
	wa.OnStatus = func(chat, chatName string, st int) {
		ui(func() {
			if cfg.StatusVoice && (st == stDeliv || st == stRead || st == stPlayed) {
				speak(chatName + ", " + statusWord(st))
			}
		})
	}

	// ---- several accounts at once: every account stays connected, the screen shows one ----
	oState, oError, oChats, oMsgs := wa.OnState, wa.OnError, wa.OnChats, wa.OnMsgs
	oReaction, oStatusView, oIncoming, oSynced := wa.OnReaction, wa.OnStatusView, wa.OnIncoming, wa.OnSynced
	oCall, oCallEnd, oTyping, oStatus := wa.OnCall, wa.OnCallEnd, wa.OnTyping, wa.OnStatus
	oPresence := wa.OnPresence
	acctName := func(w *WA) string { return acctOf(w).Name }
	wire := func(w *WA) {
		act := func() bool { return activeWA.Load() == w }
		w.OnState = func(s string) {
			w.State = s
			if act() {
				oState(s)
				return
			}
			ui(func() {
				switch {
				case s == "needpair":
					speak("La cuenta " + acctName(w) + " necesita vincularse. Control Mayúsculas T para cambiar a ella")
				case s == "loggedout":
					speak("En la cuenta " + acctName(w) + " se cerró la sesión desde el teléfono")
				}
			})
		}
		w.OnError = func(m string) {
			if act() {
				oError(m)
			} else {
				ui(func() { sayVoice("Cuenta " + acctName(w) + ": " + m) })
			}
		}
		w.OnChats = func() {
			if act() {
				oChats()
			}
		}
		w.OnMsgs = func(chat string) {
			if act() {
				oMsgs(chat)
			}
		}
		w.OnReaction = func(chat, chatName, who, emoji, text string) {
			if act() {
				oReaction(chat, chatName, who, emoji, text)
			}
		}
		w.OnStatusView = func(name string) {
			if act() {
				oStatusView(name)
			}
		}
		w.OnSynced = func() {
			if act() {
				oSynced()
			}
		}
		w.OnTyping = func(chat, name string, composing, audio bool) {
			if act() {
				oTyping(chat, name, composing, audio)
			}
		}
		w.OnPresence = func(chat string) {
			if act() {
				oPresence(chat)
			}
		}
		w.OnStatus = func(chat, chatName string, st int) {
			if act() {
				oStatus(chat, chatName, st)
			}
		}
		w.OnCallEnd = func(name, how string) {
			if act() {
				oCallEnd(name, how)
			}
		}
		w.OnCall = func(name, kind string) {
			if act() {
				oCall(name, kind)
				return
			}
			ui(func() {
				speak("Cuenta " + acctName(w) + ": " + kind + " de " + name + ". Cambia a esa cuenta con Control Mayúsculas T para contestar")
			})
		}
		w.OnIncoming = func(chat, chatName, sender, text string) {
			if act() {
				oIncoming(chat, chatName, sender, text)
				return
			}
			if w.IsMuted(chat) {
				return
			}
			ui(func() {
				if cfg.Sounds {
					play(recvWAV)
				}
				who := chatName
				if sender != "" && sender != chatName {
					who = chatName + ", " + sender
				}
				mode := cfg.notifyMode()
				msg := "Cuenta " + acctName(w) + ": mensaje nuevo"
				if mode >= 1 {
					msg += " de " + who
				}
				if mode >= 2 {
					t := text
					if r := []rune(t); len(r) > 120 {
						t = string(r[:120]) + "..."
					}
					msg += ": " + t
				}
				if cfg.VerbalBG {
					speak(msg)
				}
				if hidden && cfg.Balloon && ni != nil {
					body := "Abre WhatsApp accesible para leerlo"
					if mode >= 1 {
						body = "De " + who
					}
					ni.ShowInfo("Cuenta "+acctName(w)+": mensaje nuevo", body)
				}
			})
		}
	}
	for _, w := range was {
		wire(w)
	}
	acctState := func(w *WA) string {
		switch {
		case w.State == "online":
			return "conectada"
		case w.State == "needpair" || strings.HasPrefix(w.State, "code:"):
			return "sin vincular"
		case w.State == "loggedout":
			return "sesión cerrada"
		}
		return "conectando"
	}
	switchTo := func(w *WA) {
		if w == wa {
			return
		}
		if wa.InCall() || callPlacing.Load() {
			sayVoice("Termina la llamada antes de cambiar de cuenta")
			return
		}
		if recState != 0 {
			discardRec()
		}
		if view == vChat {
			closeChat()
		}
		wa.SetOpen("")
		wa = w
		w.Activate()
		accts.Active = w.ID
		accts.save()
		curChat, curName = "", ""
		replyTo, chatMentions, pending = nil, nil, false
		archivedView = false
		lastCode = ""
		bgReset()
		mw.SetTitle(baseTitle())
		st := w.State
		if st == "needpair" || strings.HasPrefix(st, "code:") {
			oState(st)
			return
		}
		online = st == "online"
		setView(vList)
		refreshChats()
		chatLB.SetFocus()
		n := w.UnreadChats()
		msg := "Cuenta " + w.Name + ", " + acctState(w)
		if n == 1 {
			msg += ", 1 chat sin leer"
		} else if n > 1 {
			msg += fmt.Sprintf(", %d chats sin leer", n)
		}
		if acctOf(w).Stealth {
			msg += ", modo sigilo"
		}
		sayVoice(msg)
	}
	askText := func(title, name, def string) (string, bool) {
		var dlg *walk.Dialog
		var le *walk.LineEdit
		var okBtn, cancelBtn *walk.PushButton
		res, done := "", false
		_, _ = Dialog{
			AssignTo: &dlg, DefaultButton: &okBtn, CancelButton: &cancelBtn, Title: title, MinSize: Size{Width: 420, Height: 140},
			Layout: VBox{},
			Children: []Widget{
				LineEdit{AssignTo: &le, Text: def, Accessibility: Accessibility{Name: name}},
				PushButton{AssignTo: &okBtn, Text: "Aceptar", Accessibility: Accessibility{Name: "Aceptar"}, OnClicked: func() {
					res = strings.TrimSpace(le.Text())
					done = res != ""
					dlg.Accept()
				}},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		return res, done
	}
	addAccount := func() {
		if len(was) >= 5 {
			sayVoice("Ya hay cinco cuentas, que es el máximo")
			return
		}
		id := accts.nextID()
		def := fmt.Sprintf("Cuenta %d", id)
		name, ok := askText("Nueva cuenta", "Nombre de la cuenta nueva", def)
		if !ok {
			return
		}
		a := Account{ID: id, Name: name, Dir: accountDir(id)}
		accts.Accounts = append(accts.Accounts, a)
		accts.save()
		w := &WA{Dir: a.Dir, Name: name, ID: id}
		w.WantOnline.Store(accts.Accounts[len(accts.Accounts)-1].wantOnline(hidden))
		was = append(was, w)
		wire(w)
		switchTo(w)
		go func() {
			if err := w.Start(); err != nil {
				ui(func() { sayVoice("Error al iniciar la cuenta " + w.Name + ": " + err.Error()) })
			}
		}()
	}
	renameAccount := func(w *WA) {
		name, ok := askText("Renombrar cuenta", "Nombre de la cuenta", acctOf(w).Name)
		if !ok {
			return
		}
		acctOf(w).Name = name
		w.Name = name
		accts.save()
		mw.SetTitle(baseTitle())
		sayVoice("Cuenta renombrada: " + name)
	}
	removeAccount := func(w *WA) {
		if w.ID == 1 {
			sayVoice("La cuenta original no se puede quitar, pero puedes renombrarla")
			return
		}
		if w == wa {
			sayVoice("Cambia primero a otra cuenta para poder quitar esta")
			return
		}
		if walk.MsgBox(mw, "Quitar cuenta", "Se desvincula la cuenta "+w.Name+" de WhatsApp y se borran sus mensajes de este programa. ¿Quitarla?", walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) != walk.DlgCmdYes {
			return
		}
		if w.cli != nil && w.cli.Store.ID != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			w.cli.Logout(ctx)
			cancel()
		}
		w.Close()
		for i, x := range was {
			if x == w {
				was = append(was[:i], was[i+1:]...)
				break
			}
		}
		for i, a := range accts.Accounts {
			if a.ID == w.ID {
				accts.Accounts = append(accts.Accounts[:i], accts.Accounts[i+1:]...)
				break
			}
		}
		accts.save()
		time.AfterFunc(2*time.Second, func() { os.RemoveAll(w.Dir) })
		mw.SetTitle(baseTitle())
		sayVoice("Cuenta quitada")
	}
	logoutAccount := func(w *WA) {
		if w != wa {
			sayVoice("Cambia primero a esa cuenta para cerrar su sesión")
			return
		}
		if w.cli == nil || w.cli.Store.ID == nil {
			sayVoice("Esa cuenta no está vinculada")
			return
		}
		if walk.MsgBox(mw, "Cerrar sesión", "Se desvinculará este dispositivo de tu WhatsApp y se borrarán todos los mensajes guardados de la cuenta "+w.Name+" en este programa. En tu WhatsApp oficial la cuenta sigue; solo desaparece este dispositivo vinculado. Para volver a entrar tendrás que vincular otra vez con un código. ¿Cerrar sesión?", walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) != walk.DlgCmdYes {
			return
		}
		sayVoice("Cerrando la sesión")
		go w.LogoutReset()
	}
	showAccounts = func() {
		if recState != 0 {
			return
		}
		labels := func() []string {
			var out []string
			for _, w := range was {
				l := w.Name + ", " + acctState(w)
				if w == wa {
					l += ", activa"
				}
				if n := w.UnreadChats(); n == 1 {
					l += ", 1 chat sin leer"
				} else if n > 1 {
					l += fmt.Sprintf(", %d chats sin leer", n)
				}
				if acctOf(w).Stealth {
					l += ", modo sigilo"
				}
				out = append(out, l)
			}
			return append(out, "Añadir cuenta")
		}
		var dlg *walk.Dialog
		var lb *walk.ListBox
		var cancelBtn *walk.PushButton
		action, idx := "", -1
		pick := func(a string) {
			if i := lb.CurrentIndex(); i >= 0 {
				action, idx = a, i
				dlg.Accept()
			}
		}
		_, _ = Dialog{
			AssignTo: &dlg, CancelButton: &cancelBtn, Title: "Cuentas de WhatsApp", MinSize: Size{Width: 460, Height: 300},
			Layout: VBox{},
			Children: []Widget{
				ListBox{AssignTo: &lb, Model: labels(), Accessibility: Accessibility{Name: "Cuentas. Intro: cambiar a la cuenta. F2: renombrar. Suprimir: quitar. F3: cerrar sesión"},
					OnItemActivated: func() { pick("cambiar") },
					OnKeyDown: func(k walk.Key) {
						switch k {
						case walk.KeyF2:
							pick("renombrar")
						case walk.KeyDelete:
							pick("quitar")
						case walk.KeyF3:
							pick("salir")
						}
					}},
				PushButton{AssignTo: &cancelBtn, Text: "Cancelar", Accessibility: Accessibility{Name: "Cancelar"}, OnClicked: func() { dlg.Cancel() }},
			},
		}.Run(mw)
		if action == "" {
			return
		}
		if idx >= len(was) { // "Añadir cuenta"
			if action == "cambiar" {
				addAccount()
			}
			return
		}
		switch action {
		case "cambiar":
			if was[idx] == wa {
				sayVoice("Ya estás en la cuenta " + wa.Name)
			} else {
				switchTo(was[idx])
			}
		case "renombrar":
			renameAccount(was[idx])
		case "quitar":
			removeAccount(was[idx])
		case "salir":
			logoutAccount(was[idx])
		}
	}
	toggleKeep = func() {
		cfg.ReadInvisible = !cfg.ReadInvisible
		keepUnread.Store(cfg.ReadInvisible)
		cfg.save()
		if keepBtn != nil {
			keepBtn.SetText(keepText())
			keepBtn.Accessibility().SetName(keepText())
		}
		if cfg.ReadInvisible {
			sayVoice("Lectura invisible activada. Al leer un chat no se marca como leído ni aquí ni en el móvil. Control Mayúsculas W lo marca como leído")
		} else {
			sayVoice("Lectura invisible desactivada. Los chats se marcan como leídos al abrirlos")
		}
	}
	markRead = func() {
		chat := ""
		switch view {
		case vChat:
			chat = curChat
		case vList:
			if i := chatIdx(); i >= 0 && i < len(cm.rows) {
				chat = cm.rows[i].JID
			}
		}
		if chat == "" {
			return
		}
		wa.MarkReadNow(chat)
		pending = false
		refreshChats()
		sayVoice("Chat marcado como leído")
	}

	err := MainWindow{
		AssignTo: &mw,
		Title:    baseTitle(),
		MinSize:  Size{Width: 600, Height: 420},
		Layout:   VBox{},
		Children: []Widget{
			Label{AssignTo: &pairLbl, Visible: false, Text: "Vincular WhatsApp. Escribe tu número con prefijo de país, sin el signo más ni espacios, y pulsa Intro. Recibirás un código de 8 caracteres. En el móvil: WhatsApp, Dispositivos vinculados, Vincular un dispositivo, Vincular con número de teléfono, y escribe el código."},
			Label{AssignTo: &phoneLbl, Visible: false, Text: "Tu número de teléfono con prefijo de país"},
			LineEdit{AssignTo: &phoneEdit, Visible: false, Accessibility: Accessibility{Name: "Tu número de teléfono con prefijo de país, sin el signo más"}},
			PushButton{AssignTo: &pairBtn, Visible: false, Text: "Obtener código", Accessibility: Accessibility{Name: "Obtener código"}, OnClicked: func() { doPair() }},
			Label{AssignTo: &codeLbl, Visible: false, Text: "Código de vinculación"},
			LineEdit{AssignTo: &codeEdit, Visible: false, ReadOnly: true, Accessibility: Accessibility{Name: "Código de vinculación"}},
			Composite{Layout: HBox{MarginsZero: true}, Children: []Widget{
				PushButton{AssignTo: &tabBtn0, Text: "Chats, pestaña 1 de 3, activa", Visible: false, OnClicked: func() { setTab(0) }},
				PushButton{AssignTo: &tabBtn1, Text: "Estados, pestaña 2 de 3", Visible: false, OnClicked: func() { setTab(1) }},
				PushButton{AssignTo: &tabBtn2, Text: "Llamadas, pestaña 3 de 3", Visible: false, OnClicked: func() { setTab(2) }},
			}},
			Label{AssignTo: &chatsLbl, Text: "Chats", Accessibility: Accessibility{Name: "Chats"}},
			ListBox{AssignTo: &chatLB, Model: cm, StretchFactor: 3,
				Accessibility: Accessibility{Name: "Lista de chats"},
				ContextMenuItems: []MenuItem{
					Menu{Text: "Silenciar", Items: muteItems},
					Action{Text: "Archivar o desarchivar chat", OnTriggered: func() {
						if i := chatIdx(); i >= 0 && i < len(cm.rows) {
							archiveChat(cm.rows[i].JID, cm.rows[i].Name, !cm.rows[i].Archived)
						}
					}},
				},
				OnKeyDown: func(k walk.Key) {
					if k == walk.KeyDelete && tab == 2 && tabDelete != nil {
						tabDelete()
					}
				},
				OnItemActivated: func() {
					if tab != 0 {
						if tabEnter != nil {
							tabEnter()
						}
						return
					}
					openChat()
				}},
			PushButton{AssignTo: &newBtn, Text: "Nuevo chat o buscar", Visible: false, Accessibility: Accessibility{Name: "Nuevo chat o buscar"}, OnClicked: func() { newChat() }},
			PushButton{AssignTo: &muteBtn, Text: "Silenciar chat", Visible: false, Accessibility: Accessibility{Name: "Silenciar chat. Elige cuánto tiempo, o quita el silencio. También con Control F10"}, OnClicked: func() {
				if i := chatIdx(); i >= 0 && i < len(cm.rows) {
					muteChat(cm.rows[i].JID, cm.rows[i].Name)
				} else {
					sayVoice("Elige primero un chat en la lista")
				}
			}},
			PushButton{AssignTo: &arcBtn, Text: "Chats archivados", Visible: false, Accessibility: Accessibility{Name: "Chats archivados"}, OnClicked: func() { toggleArchivedView() }},
			PushButton{AssignTo: &filtBtn, Text: "Filtro: todos", Visible: false, Accessibility: Accessibility{Name: "Filtro: todos. Cambia entre todos, no leídos y grupos"}, OnClicked: func() { cycleFilter() }},
			PushButton{AssignTo: &rcptBtn, Text: rcptText(), Visible: false, Accessibility: Accessibility{Name: rcptText()}, OnClicked: func() { toggleReceipts() }},
			PushButton{AssignTo: &keepBtn, Text: keepText(), Visible: false, Accessibility: Accessibility{Name: keepText()}, OnClicked: func() { toggleKeep() }},
			PushButton{AssignTo: &statFiltBtn, Text: "Filtro: no vistos", Visible: false, Accessibility: Accessibility{Name: "Filtro de estados: no vistos. Cambia entre no vistos y vistos"}, OnClicked: func() {
				stFilter = 1 - stFilter
				n := []string{"no vistos", "vistos"}[stFilter]
				statFiltBtn.SetText("Filtro: " + n)
				statFiltBtn.Accessibility().SetName("Filtro de estados: " + n + ". Cambia entre no vistos y vistos")
				if refreshTabFwd != nil {
					refreshTabFwd(false)
				}
				sayVoice(fmt.Sprintf("Filtro: %s, %d personas", n, lastTabN))
			}},
			PushButton{AssignTo: &statBtn, Text: "Estados", Visible: false, Accessibility: Accessibility{Name: "Estados"}, OnClicked: func() { showStatuses() }},
			PushButton{AssignTo: &syncBtn, Text: "Sincronizar chats", Visible: false, Accessibility: Accessibility{Name: "Sincronizar chats"}, OnClicked: func() { syncArch() }},
			PushButton{AssignTo: &updBtn, Text: "Actualizar ahora", Visible: false, Accessibility: Accessibility{Name: "Actualizar ahora"}, OnClicked: func() { installNow() }},
			Label{AssignTo: &msgsLbl, Text: "Mensajes", Visible: false},
			ListBox{AssignTo: &msgLB, Model: mm, StretchFactor: 3, Visible: false,
				OnItemActivated: func() {
					if !enterAction(false) {
						playRow()
					}
				},
				ContextMenuItems: []MenuItem{
					Action{Text: "Copiar mensaje", OnTriggered: func() { actCopyMsg() }},
					Action{Text: "Copiar solo el texto", OnTriggered: func() { actCopyText() }},
					Action{Text: "Abrir enlace", OnTriggered: func() {
						if r := selRow(); r != nil {
							linkAct(r.Text, false)
						}
					}},
					Action{Text: "Copiar enlace", OnTriggered: func() {
						if r := selRow(); r != nil {
							linkAct(r.Text, true)
						}
					}},
					Action{Text: "Cargar mensajes anteriores", OnTriggered: func() { wa.LoadOlder(curChat) }},
					Action{Text: "Responder", OnTriggered: func() { actReply() }},
					Action{Text: "Reaccionar", OnTriggered: func() { showReact() }},
					Action{Text: "Botones del mensaje", OnTriggered: func() {
						if r := selRow(); r != nil {
							showButtons(*r)
						}
					}},
					Action{Text: "Eliminar mensaje", OnTriggered: func() { actDelete() }},
					Action{Text: "Quitar de esta lista", OnTriggered: func() { actRemove() }},
				},
				Accessibility: Accessibility{Name: "Lista de mensajes"}},
			Label{AssignTo: &inLbl, Text: "Escribir mensaje", Visible: false},
			TextEdit{AssignTo: &input, CompactHeight: true, VScroll: true, Visible: false, Accessibility: Accessibility{Name: "Escribir mensaje"}},
			PushButton{AssignTo: &sendBtn, Text: "Enviar", Visible: false, Accessibility: Accessibility{Name: "Enviar"}, OnClicked: send},
			PushButton{AssignTo: &callBtn, Text: "Llamar", Visible: false, Accessibility: Accessibility{Name: "Llamar"}, OnClicked: func() { placeCall() }},
			PushButton{AssignTo: &vcallBtn, Text: "Videollamada", Visible: false, Accessibility: Accessibility{Name: "Videollamada. Llama a esta persona con vídeo"}, OnClicked: func() {
				if view == vChat && curChat != "" {
					placeCallTo(curChat, curName, true)
				}
			}},
			PushButton{AssignTo: &speedBtn, Text: "Velocidad normal", Visible: false, Accessibility: Accessibility{Name: "Velocidad de las notas de voz"}, OnClicked: func() { toggleSpeed() }},
			PushButton{AssignTo: &reactBtn, Text: "Reaccionar", Visible: false, Accessibility: Accessibility{Name: "Reaccionar al mensaje seleccionado"}, OnClicked: func() { showReact() }},
			PushButton{AssignTo: &attBtn, Text: "Adjuntar", Visible: false, Accessibility: Accessibility{Name: "Adjuntar"}, OnClicked: func() { attachMenu() }},
			PushButton{AssignTo: &menChatBtn, Text: "Mencionar", Visible: false, Accessibility: Accessibility{Name: "Mencionar a alguien del grupo. Control Mayúsculas I"}, OnClicked: func() { mentionChat() }},
			PushButton{AssignTo: &memBtn, Text: "Miembros del grupo", Visible: false, Accessibility: Accessibility{Name: "Miembros del grupo"}, OnClicked: func() { showMembers() }},
			Label{AssignTo: &status, Text: "", Accessibility: Accessibility{Name: "Estado"}},
		},
	}.Create()
	if err != nil {
		panic(err)
	}
	msgLB.CurrentIndexChanged().Attach(func() {
		if pending && view == vChat {
			if si := sepIndex(); si >= 0 && msgLB.CurrentIndex() > si {
				pending = false
				wa.ClearUnread(curChat)
				refreshChats()
			}
		}
	})
	applyFont = func() {
		f, err := walk.NewFont("Segoe UI", cfg.FontSize, 0)
		if err != nil {
			return
		}
		mw.SetFont(f)
		for _, w := range []walk.Window{chatLB, msgLB, input, phoneEdit, codeEdit, chatsLbl, msgsLbl, inLbl, pairLbl, phoneLbl, codeLbl, status, sendBtn, attBtn, reactBtn, speedBtn, callBtn, vcallBtn, tabBtn0, tabBtn1, tabBtn2, updBtn, newBtn, memBtn, menChatBtn, arcBtn, muteBtn, syncBtn, statBtn, rcptBtn, keepBtn, filtBtn, pairBtn} {
			w.SetFont(f)
		}
	}
	updatePresence = func() {
		for _, w := range was {
			w.SetPresence(acctOf(w).wantOnline(hidden))
		}
	}
	for _, w := range was {
		w.WantOnline.Store(acctOf(w).wantOnline(startHidden))
	}
	applyFont()
	showWin := func() {
		win.ShowWindow(mw.Handle(), win.SW_SHOW)
		win.ShowWindow(mw.Handle(), win.SW_RESTORE)
		win.SetForegroundWindow(mw.Handle())
		hidden = false
		bgReset()
		updatePresence()
		if view == vList {
			chatLB.SetFocus()
			speak("WhatsApp accesible, lista de chats")
		}
	}
	hideWin := func() {
		hidden = true
		if view == vChat {
			closeChat()
		}
		win.ShowWindow(mw.Handle(), win.SW_HIDE)
		hidden = true
		updatePresence()
		speak("En segundo plano")
	}
	quitApp := func() {
		if quitting {
			return
		}
		quitting = true
		speak("Cerrando")
		for _, w := range was {
			w.Close()
		}
		if ni != nil {
			ni.Dispose()
		}
		time.AfterFunc(1200*time.Millisecond, func() { os.Exit(0) })
		mw.Close()
	}
	quitFn = quitApp
	mw.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if quitting {
			return
		}
		*canceled = true
		hideWin()
	})
	if n, err := walk.NewNotifyIcon(mw); err == nil {
		ni = n
		ni.SetIcon(walk.IconApplication())
		ni.SetToolTip("WhatsApp accesible")
		open := walk.NewAction()
		open.SetText("Abrir WhatsApp")
		open.Triggered().Attach(func() { showWin() })
		exit := walk.NewAction()
		exit.SetText("Salir")
		exit.Triggered().Attach(func() { quitApp() })
		ni.ContextMenu().Actions().Add(open)
		ni.ContextMenu().Actions().Add(exit)
		ni.MouseDown().Attach(func(x, y int, b walk.MouseButton) {
			if b == walk.LeftButton {
				showWin()
			}
		})
		ni.SetVisible(true)
	}
	watchShowEvent(func() { ui(showWin) })
	hotkeyNames = watchHotkey(func() { ui(showWin) })
	msgLB.KeyDown().Attach(func(k walk.Key) {
		if k == walk.KeyDelete && view == vChat {
			actDelete()
			return
		}
		if k == walk.KeySpace && view == vChat {
			if !enterAction(true) {
				playRow()
			}
		}
	})
	chatLB.KeyDown().Attach(func(k walk.Key) {
		if k != walk.KeySpace || view != vList || tab != 0 {
			return
		}
		i := chatIdx()
		if i < 0 || i >= len(cm.rows) {
			return
		}
		c := cm.rows[i]
		rows := wa.Messages(c.JID)
		var pick []msgRow
		if c.Unread > 0 {
			for j := len(rows) - 1; j >= 0 && len(pick) < c.Unread && len(pick) < 10; j-- {
				if !rows[j].FromMe {
					pick = append([]msgRow{rows[j]}, pick...)
				}
			}
		}
		if len(pick) == 0 {
			from := len(rows) - 3
			if from < 0 {
				from = 0
			}
			pick = rows[from:]
		}
		if len(pick) == 0 {
			sayVoice("No hay mensajes guardados de este chat. Ábrelo con Intro")
			return
		}
		if c.Unread > 0 && len(rows) > 0 && len(pick) > 0 && pick[len(pick)-1].ID != rows[len(rows)-1].ID && !rows[len(rows)-1].FromMe {
			pick = append(pick, rows[len(rows)-1])
		}
		var parts []string
		for _, r := range pick {
			parts = append(parts, r.Line())
		}
		txt := strings.Join(parts, ". ")
		time.AfterFunc(250*time.Millisecond, func() { speak(txt) })
	})
	muteSpace(chatLB.Handle())
	muteCtrlChar(chatLB.Handle())
	muteCtrlChar(msgLB.Handle())
	muteEnterKeepShift(input.Handle())
	hookPaste(input.Handle(), pasteFn)
	muteEnter(phoneEdit.Handle())
	input.KeyDown().Attach(func(k walk.Key) {
		if k == walk.KeyReturn && walk.ModifiersDown()&walk.ModShift == 0 {
			send()
		}
	})
	phoneEdit.KeyDown().Attach(func(k walk.Key) {
		if k == walk.KeyReturn {
			doPair()
		}
	})
	for _, w := range []walk.Widget{chatLB, msgLB, input, phoneEdit, codeEdit} {
		w.KeyDown().Attach(hotkeys)
	}
	mw.KeyDown().Attach(hotkeys)
	altRHandler = func() bool {
		if view != vChat || inMenuMode() || win.GetActiveWindow() != mw.Handle() || walk.ModifiersDown()&walk.ModControl != 0 {
			return false
		}
		if selRow() == nil {
			sayVoice("Selecciona un mensaje en la lista para responderle")
			return true
		}
		actReply()
		return true
	}
	installEscapeHook(func() bool {
		if recState == 1 && prevWav != nil && view == vChat && !inMenuMode() && win.GetActiveWindow() == mw.Handle() {
			recCancel()
			prevWav = nil
			recState = 2
			sayVoice("Tramo cancelado. Se conserva lo grabado antes. Intro envía, Espacio escucha, Control R reanuda, Control P programa, Escape descarta")
			return true
		}
		if recState != 0 && view == vChat && !inMenuMode() && win.GetActiveWindow() == mw.Handle() {
			discardRec()
			sayVoice("Descartado")
			return true
		}
		if (view != vChat && view != vList) || inMenuMode() || win.GetActiveWindow() != mw.Handle() {
			return false
		}
		if view == vList {
			if archivedView {
				toggleArchivedView()
				return true
			}
			hideWin()
			return true
		}
		closeChat()
		return true
	})
	tryApplyHook = func() { tryApply() }
	setView(vList)
	refreshChats()
	if !startHidden {
		win.ShowWindow(mw.Handle(), win.SW_SHOW)
		chatLB.SetFocus()
	}
	if updatedTo != "" {
		time.AfterFunc(1500*time.Millisecond, func() {
			ui(func() { sayVoice("Actualizado a la versión " + updatedTo) })
			cleanupOld()
		})
	} else {
		cleanupOld()
	}
	go func() {
		first := true
		have := ""
		for {
			d := time.Minute
			if first {
				d = 3 * time.Second
			}
			time.Sleep(d)
			wasFirst := first
			first = false
			p, v, err := checkForUpdate(appVersion, updateDir(), have)
			if err != nil || v == "" || !versionGreater(v, appVersion) {
				continue
			}
			if p == "" {
				continue // already downloaded and announced
			}
			have = v
			ui(func() {
				pendingUpdate, pendingVersion = p, v
				if wasFirst {
					autoOnOpen = true
				}
				if view == vList {
					updBtn.SetVisible(true)
				}
				if wasFirst && view == vList {
					tryApply()
					return
				}
				sayVoice("Hay una actualización, versión " + v + ". Ctrl U para actualizar ahora")
			})
		}
	}()
	for _, w := range was {
		w := w
		go func() {
			if err := w.Start(); err != nil {
				ui(func() { sayVoice("Error al iniciar la cuenta " + w.Name + ": " + err.Error()) })
			}
		}()
	}
	_ = online
	mw.Run()
	os.Exit(0)
}

func mustJID(s string) types.JID {
	j, _ := types.ParseJID(s)
	return j
}
