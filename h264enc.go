package main

// Minimal H.264 (Baseline) encoder. Every macroblock is either skipped (copy of the
// previous picture) or sent as I_PCM (lossless). Pure Go, no dependencies.
// Output is Annex B access units.

const (
	vidW   = 160
	vidH   = 128
	vidMBW = vidW / 16
	vidMBH = vidH / 16
)

type bitWriter struct {
	buf  []byte
	cur  byte
	nbit uint
}

func (b *bitWriter) bit(v uint) {
	b.cur = b.cur<<1 | byte(v&1)
	b.nbit++
	if b.nbit == 8 {
		b.buf = append(b.buf, b.cur)
		b.cur, b.nbit = 0, 0
	}
}
func (b *bitWriter) bits(v uint, n int) {
	for i := n - 1; i >= 0; i-- {
		b.bit(v >> uint(i))
	}
}
func (b *bitWriter) ue(v uint) {
	v++
	n := 0
	for t := v; t > 1; t >>= 1 {
		n++
	}
	b.bits(0, n)
	b.bits(v, n+1)
}
func (b *bitWriter) se(v int) {
	if v > 0 {
		b.ue(uint(2*v - 1))
	} else {
		b.ue(uint(-2 * v))
	}
}
func (b *bitWriter) aligned() bool { return b.nbit == 0 }
func (b *bitWriter) alignZero() {
	for b.nbit != 0 {
		b.bit(0)
	}
}
func (b *bitWriter) trailing() {
	b.bit(1)
	b.alignZero()
}

// nal wraps an RBSP in a start code, header and emulation prevention.
func nal(refIdc, typ int, rbsp []byte) []byte {
	out := []byte{0, 0, 0, 1, byte(refIdc<<5 | typ)}
	zeros := 0
	for _, c := range rbsp {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func h264Params() []byte {
	var s bitWriter
	s.bits(66, 8)
	s.bits(0xC0, 8)
	s.bits(30, 8)
	s.ue(0)          // sps id
	s.ue(0)          // log2_max_frame_num-4
	s.ue(2)          // poc type 2
	s.ue(1)          // ref frames
	s.bit(0)         // gaps
	s.ue(vidMBW - 1) // width
	s.ue(vidMBH - 1) // height
	s.bit(1)         // frame_mbs_only
	s.bit(1)         // direct 8x8
	s.bit(0)         // cropping
	s.bit(0)         // vui
	s.trailing()
	var p bitWriter
	p.ue(0)
	p.ue(0)
	p.bit(0) // cavlc
	p.bit(0)
	p.ue(0)
	p.ue(0)
	p.ue(0)
	p.bit(0)
	p.bits(0, 2)
	p.se(0)
	p.se(0)
	p.se(0)
	p.bit(0) // deblocking control
	p.bit(0)
	p.bit(0)
	p.trailing()
	return append(nal(3, 7, s.buf), nal(3, 8, p.buf)...)
}

// vidEnc keeps the picture the decoder currently shows.
type vidEnc struct {
	ref      []byte // I420, vidW*vidH*3/2
	frameNum int
	sinceIDR int
	forceIDR bool
	params   []byte
}

func newVidEnc() *vidEnc {
	return &vidEnc{ref: make([]byte, vidW*vidH*3/2), forceIDR: true, params: h264Params()}
}

func (e *vidEnc) RequestKeyframe() { e.forceIDR = true }

func clampPCM(v byte) byte {
	if v == 0 {
		return 1
	}
	return v
}

func (e *vidEnc) mbChanged(cur []byte, mx, my int) bool {
	sum := 0
	for y := 0; y < 16; y++ {
		o := (my*16+y)*vidW + mx*16
		for x := 0; x < 16; x++ {
			d := int(cur[o+x]) - int(e.ref[o+x])
			if d < 0 {
				d = -d
			}
			sum += d
		}
	}
	return sum > 256*3
}

// Encode turns one I420 picture (vidW x vidH) into an access unit.
func (e *vidEnc) Encode(cur []byte) []byte {
	idr := e.forceIDR || e.sinceIDR >= 24
	var w bitWriter
	w.ue(0)
	if idr {
		w.ue(7)
	} else {
		w.ue(5)
	}
	w.ue(0)
	if idr {
		e.frameNum = 0
	}
	w.bits(uint(e.frameNum), 4)
	if idr {
		w.ue(0) // idr_pic_id
	} else {
		w.bit(0) // num_ref_idx override
		w.bit(0) // ref list modification
	}
	if idr {
		w.bit(0)
		w.bit(0)
	} else {
		w.bit(0)
	}
	w.se(0) // slice_qp_delta
	cw, ch := vidW/2, vidH/2
	run := 0
	sent := 0
	for my := 0; my < vidMBH; my++ {
		for mx := 0; mx < vidMBW; mx++ {
			if !idr && !e.mbChanged(cur, mx, my) {
				run++
				continue
			}
			if !idr {
				w.ue(uint(run))
				run = 0
				w.ue(30) // I_PCM inside a P slice
			} else {
				w.ue(25)
			}
			w.alignZero()
			sent++
			for y := 0; y < 16; y++ {
				o := (my*16+y)*vidW + mx*16
				for x := 0; x < 16; x++ {
					v := clampPCM(cur[o+x])
					e.ref[o+x] = v
					w.buf = append(w.buf, v)
				}
			}
			for pl := 0; pl < 2; pl++ {
				base := vidW*vidH + pl*cw*ch
				for y := 0; y < 8; y++ {
					o := base + (my*8+y)*cw + mx*8
					for x := 0; x < 8; x++ {
						v := clampPCM(cur[o+x])
						e.ref[o+x] = v
						w.buf = append(w.buf, v)
					}
				}
			}
		}
	}
	if run > 0 {
		w.ue(uint(run))
	}
	w.trailing()
	if !idr && sent == 0 {
		// nothing changed: still send the (tiny) slice so the receiver sees activity
	}
	var out []byte
	if idr {
		out = append(out, e.params...)
		out = append(out, nal(3, 5, w.buf)...)
		e.forceIDR = false
		e.sinceIDR = 0
	} else {
		out = nal(2, 1, w.buf)
		e.sinceIDR++
	}
	e.frameNum = (e.frameNum + 1) & 15
	return out
}
