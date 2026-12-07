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
		vs.initErr = err.Error()
		return
	}
	vs.calls = c
	vs.initErr = ""
	c.OnIncomingOffer(w.cli, func(call *signaling.IncomingCall) {
		vs.mu.Lock()
		vs.incoming = call
		vs.mu.Unlock()
	})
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
	if in == nil || !ci.Ringing || ci.Group {
		return "", errors.New("no hay ninguna llamada de una persona sonando")
	}
	logCall("contestar: abriendo audio")
	audio := voip.NewPCMAudio(8, 64)
	stop, err := startCallAudio(audio)
	if err != nil {
		return ci.Name, err
	}
	logCall("contestar: audio listo, aceptando")
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	h, err := c.Accept(ctx, in, voip.AcceptOptions{CallOptions: voip.CallOptions{AudioSource: audio, AudioSink: audio}})
	if err != nil {
		stop()
		audio.Close()
		return ci.Name, err
	}
	logCall("contestar: aceptada")
	w.callMu.Lock()
	w.call.Ringing = false
	w.callMu.Unlock()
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
		if onEnd != nil {
			onEnd(name)
		}
	}()
}

// PlaceCall starts a voice call to a person (not a group). It returns once the call is ringing.
func (w *WA) PlaceCall(chat, name string, onEnd func(string)) (rerr error) {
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
	if err != nil || (j.Server != types.DefaultUserServer && j.Server != types.HiddenUserServer) {
		return errors.New("solo se puede llamar a una persona, no a un grupo")
	}
	audio := voip.NewPCMAudio(8, 64)
	stop, err := startCallAudio(audio)
	if err != nil {
		return err
	}
	logCall("llamar: audio listo, llamando")
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	h, err := c.CallDirect(ctx, j, voip.CallOptions{AudioSource: audio, AudioSink: audio})
	if err != nil {
		stop()
		audio.Close()
		logCall("llamar: error %v", err)
		return err
	}
	logCall("llamar: sonando")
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
