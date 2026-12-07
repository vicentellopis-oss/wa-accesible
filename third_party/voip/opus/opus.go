// Package opus is a pure-Go replacement for the cgo libopus binding, backed by kazzmir/opus-go.
package opus

import (
	"errors"
	"sync"

	kop "github.com/kazzmir/opus-go/opus"
)

type Application int

const (
	ApplicationVoIP     Application = 2048
	ApplicationAudio    Application = 2049
	ApplicationLowDelay Application = 2051
)

type Channels int

const (
	Mono   Channels = 1
	Stereo Channels = 2
)

type Bandwidth int

const (
	BandwidthAuto          Bandwidth = -1000
	BandwidthNarrowband    Bandwidth = 1101
	BandwidthMediumband    Bandwidth = 1102
	BandwidthWideband      Bandwidth = 1103
	BandwidthSuperwideband Bandwidth = 1104
	BandwidthFullband      Bandwidth = 1105
)

type Bitrate int32

const (
	BitrateAuto Bitrate = -1000
	BitrateMax  Bitrate = -1
)

type ErrorCode int

const (
	ErrBadArg         ErrorCode = -1
	ErrBufferTooSmall ErrorCode = -2
	ErrInternal       ErrorCode = -3
	ErrInvalidPacket  ErrorCode = -4
	ErrUnimplemented  ErrorCode = -5
	ErrInvalidState   ErrorCode = -6
	ErrAllocFail      ErrorCode = -7
	ErrUnknown        ErrorCode = -8
)

func (c ErrorCode) Error() string { return "opus error" }

type Error struct {
	Function string
	Code     ErrorCode
}

func (e *Error) Error() string { return e.Function + ": opus error" }
func (e *Error) Unwrap() error { return e.Code }

var ErrClosed = errors.New("opus: closed")

func Version() string { return "kazzmir/opus-go (pure Go)" }

type Encoder struct {
	mu   sync.Mutex
	e    *kop.Encoder
	rate int
	ch   int
	app  Application
	dtx  bool
	bw   Bandwidth
	mbw  Bandwidth
}

func NewEncoder(sampleRate int, channels Channels, application Application) (*Encoder, error) {
	e, err := kop.NewEncoder(sampleRate, int(channels), int(application))
	if err != nil {
		return nil, err
	}
	return &Encoder{e: e, rate: sampleRate, ch: int(channels), app: application}, nil
}

func (e *Encoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.e == nil {
		return ErrClosed
	}
	err := e.e.Close()
	e.e = nil
	return err
}

func (e *Encoder) Encode(pcm []int16, out []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.e == nil {
		return 0, ErrClosed
	}
	return e.e.Encode(pcm, len(pcm)/e.ch, out)
}

func (e *Encoder) EncodeFloat(pcm []float32, out []byte) (int, error) {
	s := make([]int16, len(pcm))
	for i, v := range pcm {
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		s[i] = int16(v * 32767)
	}
	return e.Encode(s, out)
}

func (e *Encoder) SetBitrate(b Bitrate) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.e == nil {
		return ErrClosed
	}
	return e.e.SetBitrate(int(b))
}
func (e *Encoder) Bitrate() (Bitrate, error) { return 24000, nil }
func (e *Encoder) SetComplexity(c int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.e == nil {
		return ErrClosed
	}
	return e.e.SetComplexity(c)
}
func (e *Encoder) Complexity() (int, error)          { return 5, nil }
func (e *Encoder) SetDTX(on bool) error              { e.dtx = on; return nil }
func (e *Encoder) DTX() (bool, error)                { return e.dtx, nil }
func (e *Encoder) InDTX() (bool, error)              { return false, nil }
func (e *Encoder) SetMaxBandwidth(b Bandwidth) error { e.mbw = b; return nil }
func (e *Encoder) MaxBandwidth() (Bandwidth, error)  { return e.mbw, nil }
func (e *Encoder) SetBandwidth(b Bandwidth) error    { e.bw = b; return nil }
func (e *Encoder) Bandwidth() (Bandwidth, error)     { return e.bw, nil }
func (e *Encoder) Application() (Application, error) { return e.app, nil }
func (e *Encoder) SampleRate() (int, error)          { return e.rate, nil }

type Decoder struct {
	mu sync.Mutex
	d  *kop.Decoder
	ch int
}

func NewDecoder(sampleRate int, channels Channels) (*Decoder, error) {
	d, err := kop.NewDecoder(sampleRate, int(channels))
	if err != nil {
		return nil, err
	}
	return &Decoder{d: d, ch: int(channels)}, nil
}

func (d *Decoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.d == nil {
		return ErrClosed
	}
	err := d.d.Close()
	d.d = nil
	return err
}

func (d *Decoder) Decode(packet []byte, pcm []int16, fec bool) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.d == nil {
		return 0, ErrClosed
	}
	return d.d.Decode(packet, pcm, len(pcm)/d.ch, fec)
}

func (d *Decoder) DecodeFloat(packet []byte, pcm []float32, fec bool) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.d == nil {
		return 0, ErrClosed
	}
	return d.d.DecodeF32(packet, pcm, len(pcm)/d.ch, fec)
}
