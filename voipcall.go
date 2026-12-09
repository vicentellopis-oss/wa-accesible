package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/w3nder/whatsmeow-voip/engine"
	"go.mau.fi/whatsmeow/types"
	"sync"
	"sync/atomic"
	"time"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type voipState struct {
	mu       sync.Mutex
	calls    *voip.Client
	initErr  string
	incoming *signaling.IncomingCall
	handle   *voip.CallHandle
	stopAud  func()
	name     string
}

var vs voipState

// initVoip must run before the whatsmeow client connects.
func (w *WA) initVoip() {
	defer func() {
		if r := recover(); r != nil {
			vs.mu.Lock()
			vs.initErr = "error interno al iniciar"
			vs.mu.Unlock()
		}
	}()
	c, err := voip.New(w.cli, voip.Options{})
	vs.mu.Lock()
	defer vs.mu.Unlock()
	if err != nil {
		if a := activeWA.Load(); a == nil || a == w {
			vs.initErr = err.Error()
		}
		return
	}
	w.vcalls = c
	if a := activeWA.Load(); a == nil || a == w {
		vs.calls = c
		vs.initErr = ""
	}
	c.OnIncomingOffer(w.cli, func(call *signaling.IncomingCall) {
		// only the account on screen can answer calls; the others just announce them
		if a := activeWA.Load(); a != nil && a != w {
			return
		}
		vs.mu.Lock()
		vs.incoming = call
		vs.mu.Unlock()
	})
}

// activeWA is the account shown on screen; calls and the call engine belong to it.
var activeWA atomic.Pointer[WA]

// Activate makes w the account that places and answers calls. It must not run during a call.
func (w *WA) Activate() {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	activeWA.Store(w)
	vs.calls = w.vcalls
	vs.incoming = nil
	if w.vcalls == nil {
		vs.initErr = "no se pudo preparar para esta cuenta"
	} else {
		vs.initErr = ""
	}
}

var callReport string

type engineStats = engine.MediaStats

func voipStatus() string {
	if callReport != "" && !inCallNow() {
		return "Última llamada: " + callReport
	}
	return voipStatus2()
}

func inCallNow() bool { vs.mu.Lock(); defer vs.mu.Unlock(); return vs.handle != nil }

func voipStatus2() string {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	if vs.calls == nil {
		if vs.initErr != "" {
			return "Llamadas: no disponibles, " + vs.initErr
		}
		return "Llamadas: no iniciadas"
	}
	if vs.handle != nil {
		return "Llamadas: en curso"
	}
	return "Llamadas: listas para contestar"
}

// AnswerCall answers the call that is ringing, voice only. It returns the caller's name.
func (w *WA) AnswerCall(onEnd func(reason string)) (name string, rerr error) {
	defer func() {
		if m := recovered("contestar"); m != "" {
			name, rerr = "", errors.New(m)
		}
	}()
	logCall("contestar: inicio")
	vs.mu.Lock()
	in := vs.incoming
	c := vs.calls
	busy := vs.handle != nil
	vs.mu.Unlock()
	w.callMu.Lock()
	ci := w.call
	w.callMu.Unlock()
	if c == nil {
		return "", errors.New("las llamadas no están disponibles en esta versión")
	}
	if busy {
		return "", errors.New("ya hay una llamada en curso")
	}
	if in == nil || !ci.Ringing {
		return "", errors.New("no hay ninguna llamada sonando")
	}
	logCall("contestar: abriendo audio")
	resetCamera()
	audio := voip.NewPCMAudio(8, 64)
	stop, err := startCallAudio(audio)
	if err != nil {
		return ci.Name, err
	}
	logCall("contestar: audio listo, aceptando")
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	co := voip.CallOptions{AudioSource: audio, AudioSink: audio}
	if ci.Video {
		w.ensureVideoSink()
		camState.mu.Lock()
		co.VideoSource, co.VideoSink = camState.src, camState.sink
		camState.mu.Unlock()
		logCall("contestar: videollamada, con vídeo")
	}
	h, err := c.Accept(ctx, in, voip.AcceptOptions{CallOptions: co})
	if err != nil && ci.Video {
		logCall("contestar: con vídeo falló (%v), pruebo solo audio", err)
		resetCamera()
		h, err = c.Accept(ctx, in, voip.AcceptOptions{CallOptions: voip.CallOptions{AudioSource: audio, AudioSink: audio}})
		ci.Video = false
	}
	if err == nil && ci.Video {
		camState.mu.Lock()
		camState.started = true
		camState.mu.Unlock()
	}
	if err != nil {
		stop()
		audio.Close()
		return ci.Name, err
	}
	logCall("contestar: aceptada")
	w.callMu.Lock()
	w.call.Ringing = false
	w.callMu.Unlock()
	w.trackCall(h, false)
	w.attachCall(h, stop, audio, ci.Name, onEnd)
	return ci.Name, nil
}

// attachCall wires a live call handle: state, call statistics and cleanup when it ends.
func (w *WA) attachCall(h *voip.CallHandle, stop func(), audio *voip.PCMAudio, name string, onEnd func(string)) {
	callMuted.Store(false)
	vs.mu.Lock()
	vs.handle, vs.stopAud, vs.name, vs.incoming = h, func() { stop(); audio.Close() }, name, nil
	vs.mu.Unlock()
	var lastStats atomic.Value
	statDone := make(chan struct{})
	if h.IsGroup() {
		go w.watchRoster(h, statDone)
	}
	go w.watchVideoEvents(h, statDone)
	go func() {
		defer recovered("estadísticas")
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-statDone:
				return
			case <-t.C:
				ms := h.MediaStats()
				lastStats.Store(ms)
				logCall("estado: recibidos %d decodificados %d ocultados %d tramas %d huecos %d", ms.RTPReceived, ms.AudioFramesDecoded, ms.AudioFramesConcealed, aStats.frames, aStats.underruns)
			}
		}
	}()
	go func() {
		defer recovered("fin de llamada")
		<-h.Ended()
		close(statDone)
		rep := aStats.summary()
		if ms, ok := lastStats.Load().(engineStats); ok {
			rep += fmt.Sprintf(". Paquetes recibidos %d, tramas decodificadas %d, ocultadas por pérdida %d, recortadas %d muestras, perdidas en tubería %d, perdidas en salida %d", ms.RTPReceived, ms.AudioFramesDecoded, ms.AudioFramesConcealed, ms.PlayoutTrimmedSamples, ms.InboundPipeDropped, ms.AudioSinkDropped)
		}
		callReport = rep
		logCall("fin: %s", rep)
		vs.mu.Lock()
		st := vs.stopAud
		vs.handle, vs.stopAud = nil, nil
		vs.mu.Unlock()
		if st != nil {
			st()
		}
		resetCamera()
		if onEnd != nil {
			onEnd(name)
		}
	}()
}

// PlaceCall starts a voice call to a person (not a group). It returns once the call is ringing.
func (w *WA) PlaceCall(chat, name string, onEnd func(string)) error {
	return w.PlaceCallV(chat, name, false, onEnd)
}

// PlaceCallV like PlaceCall; with video=true the offer is a video call (person chats only).
func (w *WA) PlaceCallV(chat, name string, video bool, onEnd func(string)) (rerr error) {
	defer func() {
		if m := recovered("llamar"); m != "" {
			rerr = errors.New(m)
		}
	}()
	logCall("llamar: inicio")
	vs.mu.Lock()
	c := vs.calls
	busy := vs.handle != nil
	vs.mu.Unlock()
	if c == nil {
		return errors.New("las llamadas no están disponibles en esta versión")
	}
	if busy {
		return errors.New("ya hay una llamada en curso")
	}
	j, err := types.ParseJID(chat)
	if err != nil || (j.Server != types.DefaultUserServer && j.Server != types.HiddenUserServer && j.Server != types.GroupServer) {
		return errors.New("no se puede llamar a este chat")
	}
	var targets []types.JID
	if j.Server == types.GroupServer {
		gctx, gc := context.WithTimeout(w.ctx, 15*time.Second)
		gi, gerr := w.cli.GetGroupInfo(gctx, j)
		gc()
		if gerr != nil {
			return errors.New("no he podido leer los miembros del grupo")
		}
		for _, p := range gi.Participants {
			targets = append(targets, p.JID)
		}
	}
	resetCamera()
	audio := voip.NewPCMAudio(8, 64)
	stop, err := startCallAudio(audio)
	if err != nil {
		return err
	}
	logCall("llamar: audio listo, llamando")
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	var h *voip.CallHandle
	opts := voip.CallOptions{AudioSource: audio, AudioSink: audio}
	if video && j.Server == types.GroupServer {
		stop()
		audio.Close()
		return errors.New("las videollamadas solo se pueden hacer a una persona")
	}
	if video {
		w.ensureVideoSink()
		camState.mu.Lock()
		opts.VideoSource, opts.VideoSink = camState.src, camState.sink
		camState.mu.Unlock()
	}
	if j.Server == types.GroupServer {
		h, err = c.GroupCall(ctx, targets, voip.GroupCallOptions{CallOptions: opts, GroupJID: &j, ExcludeLocalUser: true})
	} else {
		h, err = c.CallDirect(ctx, j, opts)
		if err != nil && video {
			logCall("llamar: con vídeo falló (%v), pruebo solo audio", err)
			resetCamera()
			video = false
			h, err = c.CallDirect(ctx, j, voip.CallOptions{AudioSource: audio, AudioSink: audio})
		}
	}
	if err == nil && video {
		camState.mu.Lock()
		camState.started = true
		camState.mu.Unlock()
	}
	if err != nil {
		stop()
		audio.Close()
		logCall("llamar: error %v", err)
		return err
	}
	logCall("llamar: sonando")
	w.logCallStart(h.CallID(), w.canon(j).String(), name, time.Now(), true, video, j.Server == types.GroupServer)
	w.trackCall(h, true)
	w.attachCall(h, stop, audio, name, onEnd)
	return nil
}

// CallPhaseText says what stage the call is in; active is true once the other person answered.
func (w *WA) CallPhaseText(name string) (text string, active bool) {
	vs.mu.Lock()
	h := vs.handle
	vs.mu.Unlock()
	if h == nil {
		return "", false
	}
	p, ok := h.Phase()
	if !ok {
		return "Llamando a " + name, false
	}
	switch p {
	case signaling.CallPhaseActive:
		return "", true
	case signaling.CallPhaseRinging:
		return "Sonando en el móvil de " + name, false
	case signaling.CallPhaseConnecting:
		return "Conectando con " + name, false
	}
	return "Llamando a " + name, false
}

// HangUp ends the call in progress.
func (w *WA) HangUp() bool {
	vs.mu.Lock()
	h := vs.handle
	vs.mu.Unlock()
	if h == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(w.ctx, 10*time.Second)
	defer cancel()
	h.Terminate(ctx)
	return true
}

func (w *WA) InCall() bool {
	vs.mu.Lock()
	defer vs.mu.Unlock()
	return vs.handle != nil
}

// ToggleMute returns the new muted state.
func (w *WA) ToggleMute() (bool, bool) {
	vs.mu.Lock()
	h := vs.handle
	vs.mu.Unlock()
	if h == nil {
		return false, false
	}
	m := !callMuted.Load()
	callMuted.Store(m)
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	defer cancel()
	h.SetMuted(ctx, m)
	return m, true
}

// onCallSay speaks a call event (set by the UI).
var onCallSay func(string)

// watchRoster announces who joins and leaves a group call.
func (w *WA) watchRoster(h *voip.CallHandle, done <-chan struct{}) {
	defer recovered("participantes")
	cur := map[string]string{}
	first := true
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		gs := h.GroupState()
		if gs == nil {
			continue
		}
		snap := gs.Snapshot()
		if snap == nil {
			continue
		}
		now := map[string]string{}
		for _, p := range snap.Participants {
			if !p.IsConnected() {
				continue
			}
			j := p.JID
			if p.PN != nil {
				j = *p.PN
			}
			if w.isMe(j) || w.isMe(p.JID) {
				continue
			}
			now[p.JID.ToNonAD().String()] = w.contactName(w.canon(j.ToNonAD()))
		}
		if !first && onCallSay != nil {
			for k, n := range now {
				if _, ok := cur[k]; !ok {
					onCallSay(nameOr(n) + " entra en la llamada")
				}
			}
			for k, n := range cur {
				if _, ok := now[k]; !ok {
					onCallSay(nameOr(n) + " sale de la llamada")
				}
			}
		}
		first = false
		cur = now
		logCall("participantes conectados: %d", len(now))
	}
}

func nameOr(n string) string {
	if n == "" {
		return "Un participante"
	}
	return n
}

func (w *WA) isMe(j types.JID) bool {
	id := w.cli.Store.ID
	if id != nil && j.User == id.User {
		return true
	}
	lid := w.cli.Store.GetLID()
	return !lid.IsEmpty() && j.User == lid.User
}

// watchVideoEvents reacts to the other side starting video and asking for full pictures.
func (w *WA) watchVideoEvents(h *voip.CallHandle, done <-chan struct{}) {
	defer recovered("eventos de vídeo")
	ev := h.TakeEvents()
	if ev == nil {
		return
	}
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	go func() { <-done; cancel() }()
	for {
		e, err := ev.Recv(ctx)
		if err != nil {
			return
		}
		switch x := e.(type) {
		case engine.VideoKeyframeNeededEvent:
			if enc := camEnc.Load(); enc != nil {
				enc.RequestKeyframe()
			}
		case engine.PeerVideoStateChangedEvent:
			logCall("vídeo: estado de la otra parte %v, petición %v", x.State, x.UpgradeToken != nil)
			if x.UpgradeToken != nil {
				w.ensureVideoSink()
				camState.mu.Lock()
				src, sink := camState.src, camState.sink
				camState.mu.Unlock()
				actx, ac := context.WithTimeout(ctx, 10*time.Second)
				err := h.AcceptVideo(actx, *x.UpgradeToken, src, sink)
				ac()
				if err != nil {
					logCall("vídeo: no pude aceptar %v", err)
					continue
				}
				camState.mu.Lock()
				camState.started = true
				camState.mu.Unlock()
				if onCallSay != nil {
					onCallSay("La otra persona ha pasado la llamada a vídeo")
				}
			}
		}
	}
}
