package main

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	voip "github.com/w3nder/whatsmeow-voip"
)

var callMuted atomic.Bool

// callGain is the call volume in percent, applied to the incoming audio.
var callGain atomic.Int32

// micGain is the microphone gain in percent, applied before encoding.
var micGain atomic.Int32

func micVolume(delta int32) int32 {
	g := micGain.Load() + delta
	if g < 50 {
		g = 50
	}
	if g > 400 {
		g = 400
	}
	micGain.Store(g)
	return g
}

func callVolume(delta int32) int32 {
	g := callGain.Load() + delta
	if g < 25 {
		g = 25
	}
	if g > 400 {
		g = 400
	}
	callGain.Store(g)
	return g
}

var (
	pTimeBeginPeriod = winmm.NewProc("timeBeginPeriod")
	pTimeEndPeriod   = winmm.NewProc("timeEndPeriod")
	pWaveOutPause    = winmm.NewProc("waveOutPause")
	pWaveOutRestart  = winmm.NewProc("waveOutRestart")
)

// primeFrames is the playback queue we build before starting and after each underrun (20 ms each).
const primeFrames = 8 // 20 ms each = 160 ms

type audioStats struct {
	mu                sync.Mutex
	frames, underruns int
	dropped, reprimes int
	maxGap            time.Duration
	last              time.Time
	sumDev, sumDev2   float64
	nDev              int
	maxQueue          int
}

var aStats audioStats

func (s *audioStats) reset() {
	s.mu.Lock()
	s.frames, s.underruns, s.dropped, s.reprimes = 0, 0, 0, 0
	s.maxGap, s.last = 0, time.Time{}
	s.sumDev, s.sumDev2, s.nDev, s.maxQueue = 0, 0, 0, 0
	s.mu.Unlock()
}

func (s *audioStats) arrival() {
	now := time.Now()
	s.mu.Lock()
	s.frames++
	if !s.last.IsZero() {
		g := now.Sub(s.last)
		if g > s.maxGap {
			s.maxGap = g
		}
		d := float64(g.Milliseconds()) - 20
		s.sumDev += math.Abs(d)
		s.sumDev2 += d * d
		s.nDev++
	}
	s.last = now
	s.mu.Unlock()
}

func (s *audioStats) summary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	jit := 0.0
	if s.nDev > 0 {
		jit = s.sumDev / float64(s.nDev)
	}
	return fmt.Sprintf("tramas de audio recibidas %d, huecos de reproducción %d, tramas descartadas por cola llena %d, mayor pausa entre tramas %d ms, variación media de llegada %.0f ms, cola máxima %d tramas", s.frames, s.underruns, s.dropped, s.maxGap.Milliseconds(), jit, s.maxQueue)
}

const callFrameBytes = voip.WAFrameSamples * 2

// startCallAudio streams the microphone to the call and the call to the speaker, 16 kHz mono,
// 60 ms frames, on the devices chosen by the user. The returned function stops both.
func startCallAudio(audio *voip.PCMAudio) (stopFn func(), err error) {
	defer func() {
		if m := recovered("audio de llamada"); m != "" {
			stopFn, err = nil, errString(m)
		}
	}()
	logCall("audio: abriendo micrófono %q y salida %q", micWanted, outWanted)
	f := waveFormat{Tag: 1, Channels: 1, SamplesPerSec: 16000, AvgBytesPerSec: 32000, BlockAlign: 2, BitsPerSample: 16}
	var hin, hout uintptr
	if rc, _, _ := pWaveInOpen.Call(uintptr(unsafe.Pointer(&hin)), micIndex(), uintptr(unsafe.Pointer(&f)), 0, 0, 0); rc != 0 {
		return nil, errString("micrófono: waveInOpen " + waveInErr(rc))
	}
	if rc, _, _ := pWaveOutOpen.Call(uintptr(unsafe.Pointer(&hout)), outIndex(), uintptr(unsafe.Pointer(&f)), 0, 0, 0); rc != 0 {
		pWaveInClose.Call(hin)
		return nil, errString("salida de audio: waveOutOpen " + waveInErr(rc))
	}
	const n = 8
	const no = 48
	inBufs := make([][]byte, n)
	inHdrs := make([]*waveHdr, n)
	for i := range inHdrs {
		inBufs[i] = make([]byte, callFrameBytes)
		inHdrs[i] = &waveHdr{Data: uintptr(unsafe.Pointer(&inBufs[i][0])), Length: callFrameBytes}
		pWaveInPrepare.Call(hin, uintptr(unsafe.Pointer(inHdrs[i])), unsafe.Sizeof(*inHdrs[i]))
		pWaveInAddBuffer.Call(hin, uintptr(unsafe.Pointer(inHdrs[i])), unsafe.Sizeof(*inHdrs[i]))
	}
	outBufs := make([][]byte, no)
	outHdrs := make([]*waveHdr, no)
	outBusy := make([]bool, no)
	for i := range outHdrs {
		outBufs[i] = make([]byte, voip.WADecodeMaxSamples*2)
		outHdrs[i] = &waveHdr{Data: uintptr(unsafe.Pointer(&outBufs[i][0])), Length: callFrameBytes}
		pWaveOutPrepare.Call(hout, uintptr(unsafe.Pointer(outHdrs[i])), unsafe.Sizeof(*outHdrs[i]))
	}
	logCall("audio: dispositivos abiertos, arrancando")
	pTimeBeginPeriod.Call(1)
	aStats.reset()
	callGain.Store(100)
	micGain.Store(100)
	pWaveOutPause.Call(hout)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 2)
	pWaveInStart.Call(hin)
	go func() { // microphone
		defer func() { done <- struct{}{} }()
		defer func() {
			if m := recovered("micrófono"); m != "" {
				logCall("micrófono detenido")
			}
		}()
		t := time.NewTicker(15 * time.Millisecond)
		defer t.Stop()
		next := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			for k := 0; k < n; k++ {
				h := inHdrs[next]
				if h.Flags&1 == 0 {
					break
				}
				if h.Recorded == callFrameBytes && !callMuted.Load() {
					fr := make([]int16, voip.WAFrameSamples)
					mg := int(micGain.Load())
					for j := range fr {
						s := int(int16(uint16(inBufs[next][2*j]) | uint16(inBufs[next][2*j+1])<<8))
						if mg != 100 {
							s = s * mg / 100
							if s > 32767 {
								s = 32767
							} else if s < -32768 {
								s = -32768
							}
						}
						fr[j] = int16(s)
					}
					c2, c := context.WithTimeout(ctx, 40*time.Millisecond)
					audio.WriteFrame(c2, fr)
					c()
				}
				h.Recorded = 0
				h.Flags &^= 1
				pWaveInAddBuffer.Call(hin, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
				next = (next + 1) % n
			}
		}
	}()
	go func() { // speaker, with a play-out queue so late packets do not leave gaps
		defer func() { done <- struct{}{} }()
		defer func() {
			if m := recovered("altavoz"); m != "" {
				logCall("altavoz detenido")
			}
		}()
		runtime.LockOSThread()
		th, _, _ := pGetCurrentThread.Call()
		pSetThreadPriority.Call(th, 2)
		next := 0
		queued := func() int {
			q := 0
			for i := range outHdrs {
				if outBusy[i] && outHdrs[i].Flags&1 == 0 {
					q++
				}
			}
			return q
		}
		playing := false
		need := primeFrames
		for {
			fr, err := audio.ReadFrame(ctx)
			if err != nil {
				return
			}
			aStats.arrival()
			q := queued()
			aStats.mu.Lock()
			if q > aStats.maxQueue {
				aStats.maxQueue = q
			}
			aStats.mu.Unlock()
			if playing && q == 0 {
				// the device ran dry: pause and build the queue again
				aStats.mu.Lock()
				aStats.underruns++
				aStats.mu.Unlock()
				pWaveOutPause.Call(hout)
				playing = false
				need = primeFrames
			}
			if q >= no-1 {
				aStats.mu.Lock()
				aStats.dropped++
				aStats.mu.Unlock()
				continue
			}
			if len(fr) == 0 || len(fr) > voip.WADecodeMaxSamples {
				continue
			}
			h := outHdrs[next]
			h.Length = uint32(len(fr) * 2)
			g := int(callGain.Load())
			for j, s := range fr {
				if g != 100 {
					v := int(s) * g / 100
					if v > 32767 {
						v = 32767
					} else if v < -32768 {
						v = -32768
					}
					s = int16(v)
				}
				outBufs[next][2*j] = byte(uint16(s))
				outBufs[next][2*j+1] = byte(uint16(s) >> 8)
			}
			h.Flags &^= 1
			pWaveOutWrite.Call(hout, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
			outBusy[next] = true
			next = (next + 1) % no
			if !playing {
				need--
				if need <= 0 {
					pWaveOutRestart.Call(hout)
					playing = true
				}
			}
		}
	}()
	logCall("audio: en marcha")
	return func() {
		logCall("audio: parando")
		cancel()
		<-done
		<-done
		pWaveInReset.Call(hin)
		for _, h := range inHdrs {
			pWaveInUnprepare.Call(hin, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
		}
		pWaveInClose.Call(hin)
		pWaveOutRestart.Call(hout)
		pWaveOutReset.Call(hout)
		pTimeEndPeriod.Call(1)
		for _, h := range outHdrs {
			pWaveOutUnprepare.Call(hout, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
		}
		pWaveOutClose.Call(hout)
	}, nil
}

type errString string

func (e errString) Error() string { return string(e) }

var (
	kern32             = syscall.NewLazyDLL("kernel32.dll")
	pSetThreadPriority = kern32.NewProc("SetThreadPriority")
	pGetCurrentThread  = kern32.NewProc("GetCurrentThread")
)
