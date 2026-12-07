package main

import (
	"bytes"
	"encoding/binary"
	"math"
)

// stretchWAV returns a mono 16-bit WAV that starts startSec seconds in and plays speed times faster
// with the pitch kept (WSOLA). Other formats come back unchanged.
func stretchWAV(w []byte, speed, startSec float64) []byte {
	if len(w) < 46 || string(w[:4]) != "RIFF" || binary.LittleEndian.Uint16(w[22:]) != 1 || binary.LittleEndian.Uint16(w[34:]) != 16 {
		return w
	}
	rate := int(binary.LittleEndian.Uint32(w[24:]))
	raw := w[44:]
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	st := int(startSec * float64(rate))
	if st < 0 {
		st = 0
	}
	if st >= len(pcm) {
		st = len(pcm) - 1
	}
	x := pcm[st:]
	if speed > 1.01 && len(x) > rate/2 {
		x = wsola(x, rate, speed)
	}
	return pcmToWAV(x, rate)
}

func pcmToWAV(x []int16, rate int) []byte {
	var b bytes.Buffer
	dl := uint32(len(x) * 2)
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
	for _, s := range x {
		binary.Write(&b, binary.LittleEndian, s)
	}
	return b.Bytes()
}

func wsola(x []int16, rate int, speed float64) []int16 {
	n := rate * 30 / 1000 // window
	n -= n % 2
	hs := n / 2               // synthesis hop
	ha := float64(hs) * speed // analysis hop
	tol := rate * 8 / 1000
	win := make([]float64, n)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n))
	}
	outLen := int(float64(len(x))/speed) + 2*n
	y := make([]float64, outLen)
	at := func(i int) float64 {
		if i < 0 || i >= len(x) {
			return 0
		}
		return float64(x[i])
	}
	prev := 0
	for k := 0; ; k++ {
		pos := int(float64(k) * ha)
		if pos >= len(x) || k*hs+n > outLen {
			break
		}
		best := pos
		if k > 0 {
			bc := math.Inf(-1)
			for d := -tol; d <= tol; d += 2 {
				p := pos + d
				if p < 0 || p >= len(x) {
					continue
				}
				c := 0.0
				for i := 0; i < hs; i += 2 {
					c += at(p+i) * at(prev+hs+i)
				}
				if c > bc {
					bc, best = c, p
				}
			}
		}
		for i := 0; i < n; i++ {
			y[k*hs+i] += at(best+i) * win[i]
		}
		prev = best
	}
	last := int(float64(len(x)) / speed)
	if last > len(y) {
		last = len(y)
	}
	out := make([]int16, last)
	for i := range out {
		v := y[i]
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		out[i] = int16(v)
	}
	return out
}
