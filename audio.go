package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"strings"

	opusgo "github.com/kazzmir/opus-go"
	"github.com/kazzmir/opus-go/ogg"
	"github.com/kazzmir/opus-go/opus"
	"github.com/kazzmir/opus-go/wav"
)

// oggToWAV decodes an Ogg/Opus voice note into a playable 16-bit WAV and its length in seconds.
func oggToWAV(data []byte) ([]byte, int, error) {
	p, err := opusgo.NewPlayerFromReader(bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	pcm, err := io.ReadAll(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	ch, rate := p.Channels(), p.SampleRate()
	if ch < 1 || rate < 8000 || len(pcm) == 0 {
		return nil, 0, errors.New("audio vacío")
	}
	var b bytes.Buffer
	dl := uint32(len(pcm))
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, 36+dl)
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint16(ch))
	binary.Write(&b, binary.LittleEndian, uint32(rate))
	binary.Write(&b, binary.LittleEndian, uint32(rate*ch*2))
	binary.Write(&b, binary.LittleEndian, uint16(ch*2))
	binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, dl)
	b.Write(pcm)
	secs := len(pcm) / (rate * ch * 2)
	return b.Bytes(), secs, nil
}

// wavToOgg encodes a mono 16 kHz 16-bit WAV as an Ogg/Opus voice note (what WhatsApp expects).
func wavToOgg(wavData []byte) ([]byte, int, error) {
	wr, err := wav.NewReader(bytes.NewReader(wavData))
	if err != nil {
		return nil, 0, err
	}
	rate := int(wr.SampleRate())
	if wr.Channels() != 1 || (rate != 16000 && rate != 48000) {
		return nil, 0, errors.New("formato de grabación no válido")
	}
	enc, err := opus.NewEncoder(rate, 1, opus.ApplicationVoIP)
	if err != nil {
		return nil, 0, err
	}
	defer enc.Close()
	br := 24000
	if rate == 48000 {
		br = 40000 // clearer voice notes: recorded at 48 kHz, wideband+ at 40 kbps
	}
	enc.SetBitrate(br)
	enc.SetVBR(true)
	enc.SetComplexity(10)
	lookahead, _ := enc.Lookahead()
	preSkip, _ := enc.PreSkip()

	var out bytes.Buffer
	var sb [4]byte
	rand.Read(sb[:])
	pw := ogg.NewPageWriter(&out, binary.LittleEndian.Uint32(sb[:]))
	headPkt, err := ogg.BuildOpusHeadPacket(ogg.OpusHead{Version: 1, Channels: 1, PreSkip: uint16(preSkip), InputSampleRate: uint32(rate)})
	if err != nil {
		return nil, 0, err
	}
	tagsPkt, err := ogg.BuildOpusTagsPacket(ogg.OpusTags{Vendor: "WhatsAppAccesible"})
	if err != nil {
		return nil, 0, err
	}
	if err := pw.WriteHeaderPacket(headPkt, true); err != nil {
		return nil, 0, err
	}
	if err := pw.WriteHeaderPacket(tagsPkt, false); err != nil {
		return nil, 0, err
	}

	var samples []int16
	chunk := make([]int16, 4096)
	for {
		n, err := wr.ReadInt16PCM(chunk)
		samples = append(samples, chunk[:n]...)
		if n == 0 || err != nil {
			break
		}
	}
	real := len(samples)
	if real < rate/10 {
		return nil, 0, errors.New("grabación demasiado corta")
	}
	frame := rate / 50    // 20 ms
	scale := 48000 / rate // granule counts at 48 kHz
	packet := make([]byte, 4000)
	pcm := make([]int16, frame)
	var held []byte
	var heldGranule uint64
	fed := 0
	for fed < real+lookahead {
		clear(pcm)
		if fed < real {
			copy(pcm, samples[fed:])
		}
		nb, err := enc.Encode(pcm, frame, packet)
		if err != nil {
			return nil, 0, err
		}
		fed += frame
		if held != nil {
			if err := pw.WritePacket(held, heldGranule, false); err != nil {
				return nil, 0, err
			}
		}
		held = append(held[:0], packet[:nb]...)
		heldGranule = uint64(fed * scale)
	}
	if err := pw.WritePacket(held, uint64(preSkip+real*scale), true); err != nil {
		return nil, 0, err
	}
	if err := pw.Flush(); err != nil {
		return nil, 0, err
	}
	secs := (real + rate - 1) / rate
	return out.Bytes(), secs, nil
}

// wavPeak returns the loudest sample (0 to 32767) of a 16-bit PCM WAV, to spot a silent (blocked) microphone.
func wavPeak(w []byte) int {
	if len(w) < 46 {
		return 0
	}
	peak := 0
	for i := 44; i+1 < len(w); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(w[i:])))
		if v < 0 {
			v = -v
		}
		if v > peak {
			peak = v
		}
	}
	return peak
}

// audioExt picks a file extension for MCI/DirectShow from the content, then the mimetype.
func audioExt(d []byte, mime string) string {
	switch {
	case len(d) > 3 && string(d[:3]) == "ID3", len(d) > 2 && d[0] == 0xFF && d[1]&0xE0 == 0xE0:
		if len(d) > 2 && d[0] == 0xFF && (d[1]&0xF6) == 0xF0 {
			return ".aac" // ADTS
		}
		return ".mp3"
	case len(d) > 8 && string(d[4:8]) == "ftyp":
		return ".m4a"
	case len(d) > 4 && string(d[:4]) == "fLaC":
		return ".flac"
	case len(d) > 6 && string(d[:6]) == "#!AMR\n":
		return ".amr"
	case len(d) > 4 && string(d[:4]) == "\x30\x26\xb2\x75":
		return ".wma"
	}
	switch {
	case strings.Contains(mime, "mpeg"):
		return ".mp3"
	case strings.Contains(mime, "mp4"), strings.Contains(mime, "m4a"):
		return ".m4a"
	case strings.Contains(mime, "aac"):
		return ".aac"
	case strings.Contains(mime, "amr"):
		return ".amr"
	}
	return ".mp3"
}
