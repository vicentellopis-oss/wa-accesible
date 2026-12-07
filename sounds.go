package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"syscall"
	"unsafe"
)

var (
	winmm       = syscall.NewLazyDLL("winmm.dll")
	pPlaySoundW = winmm.NewProc("PlaySoundW")
	sentWAV     = makeWAV([]tone{{880, 70}})
	recvWAV     = makeWAV([]tone{{660, 60}, {990, 80}})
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
