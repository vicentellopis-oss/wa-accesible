package main

import (
	"encoding/binary"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	pWaveOutGetNumDevs = winmm.NewProc("waveOutGetNumDevs")
	pWaveOutGetDevCaps = winmm.NewProc("waveOutGetDevCapsW")
	pWaveOutOpen       = winmm.NewProc("waveOutOpen")
	pWaveOutClose      = winmm.NewProc("waveOutClose")
	pWaveOutPrepare    = winmm.NewProc("waveOutPrepareHeader")
	pWaveOutUnprepare  = winmm.NewProc("waveOutUnprepareHeader")
	pWaveOutWrite      = winmm.NewProc("waveOutWrite")
	pWaveOutReset      = winmm.NewProc("waveOutReset")
)

type waveOutCaps struct {
	Mid, Pid uint16
	Version  uint32
	Name     [32]uint16
	Formats  uint32
	Channels uint16
	Reserved uint16
	Support  uint32
}

// outWanted is the chosen output device name ("" = the Windows default).
var outWanted string

func outList() []string {
	n, _, _ := pWaveOutGetNumDevs.Call()
	var names []string
	for i := uintptr(0); i < n; i++ {
		var c waveOutCaps
		pWaveOutGetDevCaps.Call(i, uintptr(unsafe.Pointer(&c)), unsafe.Sizeof(c))
		names = append(names, syscall.UTF16ToString(c.Name[:]))
	}
	return names
}

func outIndex() uintptr {
	if outWanted == "" {
		return 0xFFFFFFFF
	}
	for i, n := range outList() {
		if n == outWanted {
			return uintptr(i)
		}
	}
	return 0xFFFFFFFF
}

var (
	outMu  sync.Mutex
	outH   uintptr
	outHdr *waveHdr
	outBuf []byte
	outGen int
)

// parseWAV returns the format and PCM data of a simple PCM WAV.
func parseWAV(w []byte) (waveFormat, []byte, bool) {
	var f waveFormat
	if len(w) < 12 || string(w[:4]) != "RIFF" || string(w[8:12]) != "WAVE" {
		return f, nil, false
	}
	p := 12
	gotFmt := false
	for p+8 <= len(w) {
		id := string(w[p : p+4])
		sz := int(binary.LittleEndian.Uint32(w[p+4:]))
		body := p + 8
		if id == "fmt " && body+16 <= len(w) {
			f.Tag = binary.LittleEndian.Uint16(w[body:])
			f.Channels = binary.LittleEndian.Uint16(w[body+2:])
			f.SamplesPerSec = binary.LittleEndian.Uint32(w[body+4:])
			f.AvgBytesPerSec = binary.LittleEndian.Uint32(w[body+8:])
			f.BlockAlign = binary.LittleEndian.Uint16(w[body+12:])
			f.BitsPerSample = binary.LittleEndian.Uint16(w[body+14:])
			gotFmt = f.Tag == 1
		}
		if id == "data" && gotFmt {
			end := body + sz
			if end > len(w) || sz <= 0 {
				end = len(w)
			}
			return f, w[body:end], true
		}
		p = body + sz + sz%2
	}
	return f, nil, false
}

func stopOut() {
	outMu.Lock()
	defer outMu.Unlock()
	closeOutLocked()
}

func closeOutLocked() {
	if outH == 0 {
		return
	}
	outGen++
	pWaveOutReset.Call(outH)
	if outHdr != nil {
		pWaveOutUnprepare.Call(outH, uintptr(unsafe.Pointer(outHdr)), unsafe.Sizeof(*outHdr))
	}
	pWaveOutClose.Call(outH)
	outH, outHdr, outBuf = 0, nil, nil
}

// playOnChosenDevice plays a PCM WAV on the chosen output device. It returns false if it could not.
func playOnChosenDevice(w []byte) bool {
	f, pcm, ok := parseWAV(w)
	if !ok || len(pcm) == 0 {
		return false
	}
	outMu.Lock()
	defer outMu.Unlock()
	closeOutLocked()
	f.CbSize = 0
	var h uintptr
	if rc, _, _ := pWaveOutOpen.Call(uintptr(unsafe.Pointer(&h)), outIndex(), uintptr(unsafe.Pointer(&f)), 0, 0, 0); rc != 0 {
		return false
	}
	outBuf = append([]byte(nil), pcm...)
	hdr := &waveHdr{Data: uintptr(unsafe.Pointer(&outBuf[0])), Length: uint32(len(outBuf))}
	if rc, _, _ := pWaveOutPrepare.Call(h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr)); rc != 0 {
		pWaveOutClose.Call(h)
		return false
	}
	if rc, _, _ := pWaveOutWrite.Call(h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr)); rc != 0 {
		pWaveOutUnprepare.Call(h, uintptr(unsafe.Pointer(hdr)), unsafe.Sizeof(*hdr))
		pWaveOutClose.Call(h)
		return false
	}
	outH, outHdr = h, hdr
	gen := outGen
	go func() {
		for {
			time.Sleep(200 * time.Millisecond)
			outMu.Lock()
			if outGen != gen || outH != h {
				outMu.Unlock()
				return
			}
			if hdr.Flags&1 != 0 { // WHDR_DONE
				closeOutLocked()
				outMu.Unlock()
				return
			}
			outMu.Unlock()
		}
	}()
	return true
}
