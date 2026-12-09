package main

import (
	"strings"
	"context"
	"errors"
	"image"
	"image/draw"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gen2brain/h264/avc"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
)

const camFPS = 8

var camEnc atomic.Pointer[vidEnc]
var camWanted string
var camFlipWanted bool

type camSource struct{ frames *engine.Mailbox[[]byte] }

func (c *camSource) VideoFrames() *engine.Mailbox[[]byte] { return c.frames }
func (c *camSource) TimedVideoFrames() *engine.Mailbox[engine.TimedVideoFrame] {
	return nil
}
func (c *camSource) RTPTimestampStride() uint32 { return 90000 / camFPS }

type camSink struct {
	box *engine.Mailbox[h264.VideoFrame]
}

func (c *camSink) VideoPlayout() *engine.Mailbox[h264.VideoFrame] { return c.box }

var camState struct {
	mu      sync.Mutex
	on      bool
	started bool
	stop    func()
	src     *camSource
	sink    *camSink
	closeC  chan struct{}
	rx      atomic.Int64
}

// resetCamera forgets the camera between calls.
func resetCamera() {
	camState.mu.Lock()
	st, cl := camState.stop, camState.closeC
	camState.on, camState.started, camState.stop, camState.src, camState.sink, camState.closeC = false, false, nil, nil, nil, nil
	camState.mu.Unlock()
	if st != nil {
		st()
	}
	if cl != nil {
		close(cl)
	}
}

// ToggleCamera turns the webcam on or off in the current call. It returns the new state.
func (w *WA) ToggleCamera() (on bool, rerr error) {
	defer func() {
		if m := recovered("cámara"); m != "" {
			on, rerr = false, errors.New(m)
		}
	}()
	vs.mu.Lock()
	h := vs.handle
	vs.mu.Unlock()
	if h == nil {
		return false, errors.New("no hay ninguna llamada en curso")
	}
	camState.mu.Lock()
	defer camState.mu.Unlock()
	ctx, cancel := context.WithTimeout(w.ctx, 15*time.Second)
	defer cancel()
	if camState.on {
		if camState.stop != nil {
			camState.stop()
			camState.stop = nil
		}
		camState.on = false
		if err := h.StopVideo(ctx); err != nil {
			logCall("cámara: StopVideo %v", err)
		}
		return false, nil
	}
	if camState.src == nil {
		camState.src = &camSource{frames: engine.NewBoundedMailbox[[]byte](4)}
		camState.sink = &camSink{box: engine.NewBoundedMailbox[h264.VideoFrame](8)}
		camState.closeC = make(chan struct{})
		go drainVideo(camState.sink.box, camState.closeC)
	}
	enc := newVidEnc()
	camEnc.Store(enc)
	src := camState.src
	stop, err := camStart(camWanted, camFPS, camFlipWanted, func(f []byte) {
		src.frames.ForceSend(enc.Encode(f))
	})
	if err != nil {
		return false, err
	}
	// ask for full pictures often during the first seconds so the other side locks on
	go func(closeC chan struct{}) {
		defer recovered("keyframes")
		for i := 0; i < 8; i++ {
			select {
			case <-closeC:
				return
			case <-time.After(time.Second):
				enc.RequestKeyframe()
			}
		}
	}(camState.closeC)
	var verr error
	if !camState.started {
		verr = h.StartVideo(ctx, camState.src, camState.sink)
	} else {
		verr = h.ResumeVideo(ctx, camState.src, camState.sink)
		if verr != nil && strings.Contains(verr.Error(), "already sending") {
			logCall("cámara: el vídeo ya estaba en marcha desde el inicio de la llamada, se da por activado")
			verr = nil
		} else if verr != nil {
			logCall("cámara: ResumeVideo %v, pruebo StartVideo", verr)
			verr = h.StartVideo(ctx, camState.src, camState.sink)
		}
	}
	if verr != nil {
		stop()
		logCall("cámara: vídeo %v", verr)
		return false, errors.New("la llamada no admite vídeo ahora: " + verr.Error())
	}
	camState.started, camState.on, camState.stop = true, true, stop
	return true, nil
}

var (
	videoShow    atomic.Bool
	videoNeedKey atomic.Bool
	onVideoImage func(*image.RGBA)
)

// setVideoShow turns picture decoding on or off. While off, received video is only counted.
func (w *WA) setVideoShow(on bool) {
	videoShow.Store(on)
	if on {
		videoNeedKey.Store(true)
		vs.mu.Lock()
		h := vs.handle
		vs.mu.Unlock()
		if h != nil {
			h.RequestPeerKeyframe(engine.MediaKeyframeCoalesced)
		}
	}
}

// ensureVideoSink makes sure a sink exists so incoming video is received even with our camera off.
func (w *WA) ensureVideoSink() {
	camState.mu.Lock()
	defer camState.mu.Unlock()
	if camState.sink == nil {
		camState.src = &camSource{frames: engine.NewBoundedMailbox[[]byte](4)}
		camState.sink = &camSink{box: engine.NewBoundedMailbox[h264.VideoFrame](8)}
		camState.closeC = make(chan struct{})
		go drainVideo(camState.sink.box, camState.closeC)
	}
}

func rotateRGBA(src *image.RGBA, quarter int) *image.RGBA {
	for ; quarter > 0; quarter-- {
		b := src.Bounds()
		w, h := b.Dx(), b.Dy()
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetRGBA(h-1-y, x, src.RGBAAt(x, y))
			}
		}
		src = dst
	}
	return src
}

// drainVideo counts received video, tells NVDA once, and decodes it to pictures when shown.
func drainVideo(box *engine.Mailbox[h264.VideoFrame], closeC chan struct{}) {
	defer recovered("vídeo recibido")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-closeC; cancel() }()
	first := true
	var dec *avc.Decoder
	var lastShown time.Time
	wasShown := false
	for {
		fr, err := box.Recv(ctx)
		if err != nil {
			return
		}
		camState.rx.Add(1)
		if first {
			first = false
			logCall("vídeo: primera imagen recibida, %d bytes, clave %v, orientación %d", len(fr.Data), fr.Keyframe, fr.Orientation)
			if onCallSay != nil {
				onCallSay("La otra persona tiene el vídeo activado")
			}
		}
		if !videoShow.Load() {
			dec, wasShown = nil, false
			continue
		}
		func() {
			defer recovered("decodificar vídeo")
			if !wasShown {
				wasShown = true
				dec = &avc.Decoder{}
			}
			isKey := fr.Keyframe || h264.AuHasIDR(fr.Data)
			if videoNeedKey.Load() {
				if !isKey {
					return
				}
				videoNeedKey.Store(false)
			}
			for _, n := range avc.SplitAnnexB(fr.Data) {
				pics, err := dec.DecodeNAL(n)
				if err != nil {
					logCall("vídeo: error al decodificar %v", err)
					videoNeedKey.Store(true)
					return
				}
				for _, p := range pics {
					if time.Since(lastShown) >= 100*time.Millisecond && onVideoImage != nil && p.Y != nil && p.CropW > 0 {
						lastShown = time.Now()
						yc := &image.YCbCr{Y: p.Y, Cb: p.Cb, Cr: p.Cr, YStride: p.StrideY, CStride: p.StrideC,
							SubsampleRatio: image.YCbCrSubsampleRatio420, Rect: image.Rect(p.CropX, p.CropY, p.CropX+p.CropW, p.CropY+p.CropH)}
						rgba := image.NewRGBA(image.Rect(0, 0, p.CropW, p.CropH))
						draw.Draw(rgba, rgba.Bounds(), yc, yc.Rect.Min, draw.Src)
						onVideoImage(rotateRGBA(rgba, int(fr.Orientation)&3))
					}
					p.Release()
				}
			}
		}()
	}
}
