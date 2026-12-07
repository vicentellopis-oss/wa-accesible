package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	pWaveInGetNumDevs   = winmm.NewProc("waveInGetNumDevs")
	pWaveInGetDevCaps   = winmm.NewProc("waveInGetDevCapsW")
	pWaveInOpen         = winmm.NewProc("waveInOpen")
	pWaveInClose        = winmm.NewProc("waveInClose")
	pWaveInPrepare      = winmm.NewProc("waveInPrepareHeader")
	pWaveInUnprepare    = winmm.NewProc("waveInUnprepareHeader")
	pWaveInAddBuffer    = winmm.NewProc("waveInAddBuffer")
	pWaveInStart        = winmm.NewProc("waveInStart")
	pWaveInStop         = winmm.NewProc("waveInStop")
	pWaveInReset        = winmm.NewProc("waveInReset")
	pWaveInGetErrorText = winmm.NewProc("waveInGetErrorTextW")
	pMciGetErrorString  = winmm.NewProc("mciGetErrorStringW")
)

type waveFormat struct {
	Tag, Channels  uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	CbSize         uint16
}

type waveHdr struct {
	Data     uintptr
	Length   uint32
	Recorded uint32
	User     uintptr
	Flags    uint32
	Loops    uint32
	Next     uintptr
	Reserved uintptr
}

type waveInCaps struct {
	Mid, Pid uint16
	Version  uint32
	Name     [32]uint16
	Formats  uint32
	Channels uint16
	Reserved uint16
}

func waveInErr(code uintptr) string {
	var buf [256]uint16
	pWaveInGetErrorText.Call(code, uintptr(unsafe.Pointer(&buf[0])), 256)
	return fmt.Sprintf("código %d, %s", code, syscall.UTF16ToString(buf[:]))
}

// micWanted is the chosen input device name ("" = the Windows default).
var micWanted string

func micList() []string {
	n, _, _ := pWaveInGetNumDevs.Call()
	var names []string
	for i := uintptr(0); i < n; i++ {
		var c waveInCaps
		pWaveInGetDevCaps.Call(i, uintptr(unsafe.Pointer(&c)), unsafe.Sizeof(c))
		names = append(names, syscall.UTF16ToString(c.Name[:]))
	}
	return names
}

// micIndex returns the waveIn device id to open: WAVE_MAPPER for the default or if the chosen one is gone.
func micIndex() uintptr {
	if micWanted == "" {
		return 0xFFFFFFFF
	}
	for i, n := range micList() {
		if n == micWanted {
			return uintptr(i)
		}
	}
	return 0xFFFFFFFF
}

// recDevices lists the input (microphone) devices Windows reports.
func recDevices() string {
	n, _, _ := pWaveInGetNumDevs.Call()
	if n == 0 {
		return "Dispositivos de entrada de audio: ninguno detectado"
	}
	var names []string
	for i := uintptr(0); i < n; i++ {
		var c waveInCaps
		pWaveInGetDevCaps.Call(i, uintptr(unsafe.Pointer(&c)), unsafe.Sizeof(c))
		names = append(names, syscall.UTF16ToString(c.Name[:]))
	}
	return fmt.Sprintf("Dispositivos de entrada de audio: %d. %s", n, strings.Join(names, ". "))
}

type waveRec struct {
	h    uintptr
	hdrs []*waveHdr
	bufs [][]byte
	mu   sync.Mutex
	pcm  []byte
	rate uint32
	stop chan struct{}
	done chan struct{}
}

var wrec *waveRec

func (r *waveRec) collect() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, h := range r.hdrs {
		if h.Flags&1 != 0 { // WHDR_DONE
			r.pcm = append(r.pcm, r.bufs[i][:h.Recorded]...)
			h.Recorded = 0
			h.Flags &^= 1
			pWaveInAddBuffer.Call(r.h, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
		}
	}
}

// waveStart records 16 kHz mono 16-bit from the default input device (WAVE_MAPPER).
func waveStart() error {
	r := &waveRec{stop: make(chan struct{}), done: make(chan struct{})}
	var rc uintptr
	for _, hz := range []uint32{48000, 16000} { // 48 kHz for clearer voice notes, 16 kHz if the device refuses
		f := waveFormat{Tag: 1, Channels: 1, SamplesPerSec: hz, AvgBytesPerSec: hz * 2, BlockAlign: 2, BitsPerSample: 16}
		rc, _, _ = pWaveInOpen.Call(uintptr(unsafe.Pointer(&r.h)), micIndex(), uintptr(unsafe.Pointer(&f)), 0, 0, 0)
		if rc == 0 {
			r.rate = hz
			break
		}
	}
	if rc != 0 {
		return errors.New("waveInOpen " + waveInErr(rc))
	}
	for i := 0; i < 8; i++ {
		b := make([]byte, int(r.rate)/4) // 125 ms
		h := &waveHdr{Data: uintptr(unsafe.Pointer(&b[0])), Length: uint32(len(b))}
		r.bufs = append(r.bufs, b)
		r.hdrs = append(r.hdrs, h)
		if rc, _, _ := pWaveInPrepare.Call(r.h, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h)); rc != 0 {
			pWaveInClose.Call(r.h)
			return errors.New("waveInPrepareHeader " + waveInErr(rc))
		}
		if rc, _, _ := pWaveInAddBuffer.Call(r.h, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h)); rc != 0 {
			pWaveInClose.Call(r.h)
			return errors.New("waveInAddBuffer " + waveInErr(rc))
		}
	}
	if rc, _, _ := pWaveInStart.Call(r.h); rc != 0 {
		pWaveInClose.Call(r.h)
		return errors.New("waveInStart " + waveInErr(rc))
	}
	wrec = r
	go func() {
		defer close(r.done)
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-r.stop:
				return
			case <-t.C:
				r.collect()
			}
		}
	}()
	return nil
}

func waveStop() ([]byte, error) {
	r := wrec
	if r == nil {
		return nil, errors.New("no hay grabación")
	}
	wrec = nil
	close(r.stop)
	<-r.done
	pWaveInStop.Call(r.h)
	pWaveInReset.Call(r.h) // returns every pending buffer as done
	r.collect()
	for _, h := range r.hdrs {
		pWaveInUnprepare.Call(r.h, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
	}
	pWaveInClose.Call(r.h)
	var b bytes.Buffer
	dl := uint32(len(r.pcm))
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, 36+dl)
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, r.rate)
	binary.Write(&b, binary.LittleEndian, r.rate*2)
	binary.Write(&b, binary.LittleEndian, uint16(2))
	binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, dl)
	b.Write(r.pcm)
	return b.Bytes(), nil
}

func waveCancel() {
	if wrec != nil {
		waveStop()
	}
}

func mciErrText(code uintptr) string {
	var buf [256]uint16
	pMciGetErrorString.Call(code, uintptr(unsafe.Pointer(&buf[0])), 256)
	return fmt.Sprintf("código %d, %s", code, syscall.UTF16ToString(buf[:]))
}
