package main

// Webcam capture through Media Foundation, called directly (no cgo).

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

type guid struct {
	D1 uint32
	D2 uint16
	D3 uint16
	D4 [8]byte
}

var (
	gSourceType  = guid{0xC60AC5FE, 0x252A, 0x478F, [8]byte{0xA0, 0xEF, 0xBC, 0x8F, 0xA5, 0xF7, 0xCA, 0xD3}}
	gVidcap      = guid{0x8AC3587A, 0x4AE7, 0x42D8, [8]byte{0x99, 0xE0, 0x0A, 0x60, 0x13, 0xEE, 0xF9, 0x0F}}
	gFriendly    = guid{0x60D0E559, 0x52F8, 0x4FA2, [8]byte{0xBB, 0xCE, 0xAC, 0xDB, 0x34, 0xA8, 0xEC, 0x01}}
	gEnableVP    = guid{0xFB394F3D, 0xCCF1, 0x42EE, [8]byte{0xBB, 0xB3, 0xF9, 0xB8, 0x45, 0xD5, 0x68, 0x1D}}
	gMajor       = guid{0x48EBA18E, 0xF8C9, 0x4687, [8]byte{0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F}}
	gSubtype     = guid{0xF7E34C9A, 0x42E8, 0x4714, [8]byte{0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5}}
	gVideo       = guid{0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	gRGB32       = guid{0x00000016, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	gFrameSize   = guid{0x1652C33D, 0xD6B2, 0x4012, [8]byte{0xB8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xA3, 0x7D}}
	gDefStride   = guid{0x644B4E48, 0x1E02, 0x4516, [8]byte{0xB0, 0xEB, 0xC0, 0x1C, 0xA9, 0xD4, 0x9A, 0xC6}}
	iidMediaSrc  = guid{0x279A808D, 0xAEC7, 0x40C8, [8]byte{0x9C, 0x6B, 0xA6, 0xB4, 0x92, 0xC7, 0x8A, 0x66}}
	mfPlat       = syscall.NewLazyDLL("mfplat.dll")
	mfDll        = syscall.NewLazyDLL("mf.dll")
	mfRW         = syscall.NewLazyDLL("mfreadwrite.dll")
	ole32        = syscall.NewLazyDLL("ole32.dll")
	pMFStartup   = mfPlat.NewProc("MFStartup")
	pMFCreateAtt = mfPlat.NewProc("MFCreateAttributes")
	pMFCreateMT  = mfPlat.NewProc("MFCreateMediaType")
	pMFEnum      = mfDll.NewProc("MFEnumDeviceSources")
	pMFReader    = mfRW.NewProc("MFCreateSourceReaderFromMediaSource")
	pCoInit      = ole32.NewProc("CoInitializeEx")
	pCoFree      = ole32.NewProc("CoTaskMemFree")
)

const firstVideoStream = 0xFFFFFFFC

type com = unsafe.Pointer

func vt(o com, idx int, args ...uintptr) int32 {
	vtbl := *(*com)(o)
	fn := *(*uintptr)(unsafe.Add(vtbl, idx*int(unsafe.Sizeof(uintptr(0)))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(o)}, args...)...)
	return int32(uint32(r))
}
func release(o com) {
	if o != nil {
		vt(o, 2)
	}
}
func hr(what string, r int32) error {
	if r < 0 {
		return fmt.Errorf("%s: error 0x%08X", what, uint32(r))
	}
	return nil
}
func gp(g *guid) uintptr { return uintptr(unsafe.Pointer(g)) }

func mfInit() error {
	pCoInit.Call(0, 0) // multithreaded; an "already initialised" result is fine
	r, _, _ := pMFStartup.Call(0x00020070, 0)
	return hr("MFStartup", int32(uint32(r)))
}

func friendlyName(act com) string {
	var p *uint16
	var n uint32
	if vt(act, 13, gp(&gFriendly), uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n))) < 0 || p == nil {
		return ""
	}
	s := utf16.Decode(unsafe.Slice(p, n))
	pCoFree.Call(uintptr(unsafe.Pointer(p)))
	return string(s)
}

// enumCams returns the activation objects and their names. Caller releases them.
func enumCams() ([]com, []string, error) {
	var attr com
	r, _, _ := pMFCreateAtt.Call(uintptr(unsafe.Pointer(&attr)), 1)
	if err := hr("MFCreateAttributes", int32(uint32(r))); err != nil {
		return nil, nil, err
	}
	defer release(attr)
	if err := hr("tipo de dispositivo", vt(attr, 24, gp(&gSourceType), gp(&gVidcap))); err != nil {
		return nil, nil, err
	}
	var arr *com
	var n uint32
	r, _, _ = pMFEnum.Call(uintptr(attr), uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n)))
	if err := hr("MFEnumDeviceSources", int32(uint32(r))); err != nil {
		return nil, nil, err
	}
	var acts []com
	var names []string
	if arr != nil {
		for _, a := range unsafe.Slice(arr, n) {
			acts = append(acts, a)
			names = append(names, friendlyName(a))
		}
		pCoFree.Call(uintptr(unsafe.Pointer(arr)))
	}
	return acts, names, nil
}

// camList lists webcam names.
func camList() (names []string, err error) {
	defer func() {
		if m := recovered("lista de cámaras"); m != "" {
			err = errors.New(m)
		}
	}()
	type res struct {
		n []string
		e error
	}
	ch := make(chan res, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- res{nil, errors.New("error interno")}
			}
		}()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if e := mfInit(); e != nil {
			ch <- res{nil, e}
			return
		}
		acts, ns, e := enumCams()
		for _, a := range acts {
			release(a)
		}
		ch <- res{ns, e}
	}()
	select {
	case r := <-ch:
		return r.n, r.e
	case <-time.After(10 * time.Second):
		return nil, errors.New("Windows no responde a la lista de cámaras")
	}
}

// camStart opens the camera (empty name = first one) and calls onFrame with
// I420 pictures of vidW x vidH, about fps times a second. flip turns the picture upside down.
func camStart(name string, fps int, flip bool, onFrame func([]byte)) (stop func(), err error) {
	quit := make(chan struct{})
	ready := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer func() {
			if r := recover(); r != nil {
				logCall("cámara: fallo interno %v", r)
				select {
				case ready <- errors.New("error interno de la cámara"):
				default:
				}
			}
		}()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		camLoop(name, fps, flip, onFrame, quit, ready)
	}()
	select {
	case e := <-ready:
		if e != nil {
			close(quit)
			<-finished
			return nil, e
		}
	case <-time.After(12 * time.Second):
		close(quit)
		return nil, errors.New("la cámara no responde")
	}
	var once bool
	return func() {
		if !once {
			once = true
			close(quit)
			select {
			case <-finished:
			case <-time.After(3 * time.Second):
			}
		}
	}, nil
}

func camLoop(name string, fps int, flip bool, onFrame func([]byte), quit chan struct{}, ready chan error) {
	fail := func(e error) {
		logCall("cámara: %v", e)
		select {
		case ready <- e:
		default:
		}
	}
	if e := mfInit(); e != nil {
		fail(e)
		return
	}
	acts, names, e := enumCams()
	if e != nil {
		fail(e)
		return
	}
	defer func() {
		for _, a := range acts {
			release(a)
		}
	}()
	if len(acts) == 0 {
		fail(errors.New("no hay ninguna cámara conectada"))
		return
	}
	pick := 0
	for i, n := range names {
		if name != "" && n == name {
			pick = i
		}
	}
	logCall("cámara: abriendo %q (%d encontradas)", names[pick], len(acts))
	var src com
	if e := hr("abrir cámara", vt(acts[pick], 33, gp(&iidMediaSrc), uintptr(unsafe.Pointer(&src)))); e != nil {
		fail(errors.New("no puedo abrir la cámara, quizá la usa otra aplicación o Windows la bloquea en Privacidad"))
		logCall("cámara: %v", e)
		return
	}
	defer func() { vt(src, 12); release(src) }()
	var attr com
	pMFCreateAtt.Call(uintptr(unsafe.Pointer(&attr)), 1)
	vt(attr, 21, gp(&gEnableVP), 1)
	var rd com
	r, _, _ := pMFReader.Call(uintptr(src), uintptr(attr), uintptr(unsafe.Pointer(&rd)))
	release(attr)
	if e := hr("lector de cámara", int32(uint32(r))); e != nil {
		fail(e)
		return
	}
	defer release(rd)
	var mt com
	pMFCreateMT.Call(uintptr(unsafe.Pointer(&mt)))
	vt(mt, 24, gp(&gMajor), gp(&gVideo))
	vt(mt, 24, gp(&gSubtype), gp(&gRGB32))
	e = hr("formato de cámara", vt(rd, 7, firstVideoStream, 0, uintptr(mt)))
	release(mt)
	if e != nil {
		fail(e)
		return
	}
	var cur com
	if e := hr("leer formato", vt(rd, 6, firstVideoStream, uintptr(unsafe.Pointer(&cur)))); e != nil {
		fail(e)
		return
	}
	var fs uint64
	vt(cur, 8, gp(&gFrameSize), uintptr(unsafe.Pointer(&fs)))
	var strideU uint32
	hasStride := vt(cur, 7, gp(&gDefStride), uintptr(unsafe.Pointer(&strideU))) >= 0
	release(cur)
	w, h := int(fs>>32), int(fs&0xFFFFFFFF)
	if w < 16 || h < 16 || w > 8192 || h > 8192 {
		fail(fmt.Errorf("tamaño de imagen raro %dx%d", w, h))
		return
	}
	stride := int(int32(strideU))
	bottomUp := !hasStride || stride < 0
	if stride < 0 {
		stride = -stride
	}
	if stride < w*4 {
		stride = w * 4
	}
	if flip {
		bottomUp = !bottomUp
	}
	logCall("cámara: %dx%d, stride %d, de abajo arriba %v", w, h, stride, bottomUp)
	select {
	case ready <- nil:
	default:
	}
	interval := time.Second / time.Duration(fps)
	last := time.Time{}
	bad := 0
	for {
		select {
		case <-quit:
			return
		default:
		}
		var flags uint32
		var ts int64
		var sample com
		rr := vt(rd, 9, firstVideoStream, 0, 0, uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Pointer(&ts)), uintptr(unsafe.Pointer(&sample)))
		if rr < 0 || flags&0x3 != 0 { // error or end of stream
			bad++
			if bad > 20 {
				logCall("cámara: se ha cortado 0x%X flags %X", uint32(rr), flags)
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if sample == nil {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		bad = 0
		if time.Since(last) >= interval {
			var buf com
			if vt(sample, 41, uintptr(unsafe.Pointer(&buf))) >= 0 {
				var p *byte
				var mx, cl uint32
				if vt(buf, 3, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&mx)), uintptr(unsafe.Pointer(&cl))) >= 0 {
					if int(cl) >= stride*(h-1)+w*4 {
						onFrame(rgbToI420(unsafe.Slice(p, int(cl)), w, h, stride, bottomUp))
						last = time.Now()
					}
					vt(buf, 4)
				}
				release(buf)
			}
		}
		release(sample)
	}
}

// rgbToI420 crops the camera picture to the output aspect, shrinks it and converts it.
func rgbToI420(src []byte, w, h, stride int, bottomUp bool) []byte {
	cw, chh := w, h
	if cw*vidH > chh*vidW {
		cw = chh * vidW / vidH
	} else {
		chh = cw * vidH / vidW
	}
	x0, y0 := (w-cw)/2, (h-chh)/2
	out := make([]byte, vidW*vidH*3/2)
	us := make([]int, vidW*vidH)
	vs := make([]int, vidW*vidH)
	for y := 0; y < vidH; y++ {
		for x := 0; x < vidW; x++ {
			var rs, gs, bs int
			for sy := 0; sy < 2; sy++ {
				for sx := 0; sx < 2; sx++ {
					px := x0 + (x*cw*2+(2*sx+1)*cw)/(2*vidW)
					py := y0 + (y*chh*2+(2*sy+1)*chh)/(2*vidH)
					if px >= w {
						px = w - 1
					}
					if py >= h {
						py = h - 1
					}
					row := py
					if bottomUp {
						row = h - 1 - py
					}
					o := row*stride + px*4
					bs += int(src[o])
					gs += int(src[o+1])
					rs += int(src[o+2])
				}
			}
			r, g, b := rs/4, gs/4, bs/4
			yy := (66*r+129*g+25*b+128)>>8 + 16
			out[y*vidW+x] = byte(clampInt(yy, 16, 235))
			us[y*vidW+x] = (-38*r-74*g+112*b+128)>>8 + 128
			vs[y*vidW+x] = (112*r-94*g-18*b+128)>>8 + 128
		}
	}
	cw2, base := vidW/2, vidW*vidH
	for y := 0; y < vidH/2; y++ {
		for x := 0; x < cw2; x++ {
			i := (2*y)*vidW + 2*x
			u := (us[i] + us[i+1] + us[i+vidW] + us[i+vidW+1]) / 4
			v := (vs[i] + vs[i+1] + vs[i+vidW] + vs[i+vidW+1]) / 4
			out[base+y*cw2+x] = byte(clampInt(u, 16, 240))
			out[base+cw2*(vidH/2)+y*cw2+x] = byte(clampInt(v, 16, 240))
		}
	}
	return out
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
