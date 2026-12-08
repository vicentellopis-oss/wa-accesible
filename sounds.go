package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"math"
	"syscall"
	"unsafe"
)

var (
	winmm        = syscall.NewLazyDLL("winmm.dll")
	pPlaySoundW  = winmm.NewProc("PlaySoundW")
	sentWAV      = makeWAV([]tone{{880, 70}})
	recStartWAV  = makeWAV([]tone{{1320, 35}})
	voiceSentWAV = makeWAV([]tone{{1175, 45}, {784, 80}})
	recvWAV      = makeWAV([]tone{{660, 60}, {990, 80}})
)

type tone struct {
	hz float64
	ms int
}

// makeWAV synthesizes a small 16-bit mono 22.05 kHz WAV, low volume, with fade in/out to avoid clicks.
func makeWAV(tones []tone) []byte {
	const rate = 22050
	var pcm []int16
	for _, t := range tones {
		n := rate * t.ms / 1000
		for i := 0; i < n; i++ {
			env := 1.0
			edge := n / 8
			if i < edge {
				env = float64(i) / float64(edge)
			} else if i > n-edge {
				env = float64(n-i) / float64(edge)
			}
			v := math.Sin(2*math.Pi*t.hz*float64(i)/rate) * 0.22 * env
			pcm = append(pcm, int16(v*32767))
		}
	}
	var b bytes.Buffer
	dl := uint32(len(pcm) * 2)
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, 36+dl)
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint32(rate))
	binary.Write(&b, binary.LittleEndian, uint32(rate*2))
	binary.Write(&b, binary.LittleEndian, uint16(2))
	binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, dl)
	binary.Write(&b, binary.LittleEndian, pcm)
	return b.Bytes()
}

func play(w []byte) {
	// SND_MEMORY|SND_ASYNC|SND_NODEFAULT; the buffers are package-level, so they stay alive.
	pPlaySoundW.Call(uintptr(unsafe.Pointer(&w[0])), 0, 0x4|0x1|0x2|0x10) // SND_NOSTOP: a beep never cuts a voice note
}

// ---- call ring loops ----

//go:embed assets/llamada-entrante.wav
var ringInWAV []byte

//go:embed assets/llamada-saliente.wav
var ringOutWAV []byte

var ringKind int // 0 silent, 1 incoming, 2 outgoing; only touched from ringSet's caller goroutine

// ringSet starts, switches or stops the call loop. It never cuts a sound that is already
// playing (a voice note): if Windows refuses to start, the next call tries again.
func ringSet(want int) {
	if want == ringKind {
		return
	}
	if ringKind != 0 {
		pPlaySoundW.Call(0, 0, 0)
		ringKind = 0
	}
	var b []byte
	switch want {
	case 1:
		b = ringInWAV
	case 2:
		b = ringOutWAV
	default:
		return
	}
	// SND_MEMORY|SND_ASYNC|SND_NODEFAULT|SND_LOOP|SND_NOSTOP
	if r, _, _ := pPlaySoundW.Call(uintptr(unsafe.Pointer(&b[0])), 0, 0x4|0x1|0x2|0x8|0x10); r != 0 {
		ringKind = want
	}
}
