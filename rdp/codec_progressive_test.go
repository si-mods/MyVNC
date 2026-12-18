// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// ---- Test-only encoder: forward DWT, quantization, RLGR1, SRL and raw bits ----

// testBits writes a bit stream most significant bit first.
type testBits struct {
	buf []byte
	acc byte
	n   uint
}

func (w *testBits) put(v uint64, n uint) {
	for i := n; i > 0; i-- {
		w.acc = w.acc<<1 | byte(v>>(i-1)&1)
		if w.n++; w.n == 8 {
			w.buf = append(w.buf, w.acc)
			w.acc, w.n = 0, 0
		}
	}
}

func (w *testBits) bytes() []byte {
	if w.n == 0 {
		return slices.Clone(w.buf)
	}
	return append(slices.Clone(w.buf), w.acc<<(8-w.n))
}

// testGR writes a Golomb-Rice code and adapts krp ([MS-RDPRFX] CodeGR).
func testGR(w *testBits, krp *int, val int) {
	kr := uint(*krp >> rlgrLSGR)
	vk := val >> kr
	for range vk {
		w.put(1, 1)
	}
	w.put(0, 1)
	w.put(uint64(val&(1<<kr-1)), kr)
	if vk == 0 {
		rlgrUpdate(krp, -2)
	} else if vk > 1 {
		rlgrUpdate(krp, vk)
	}
}

// rlgr1Encode follows the RLGR1 encoder of [MS-RDPRFX] 3.1.8.1.7.3.2.
func rlgr1Encode(in []int16) []byte {
	var w testBits
	kp, krp := 8, 8
	k := uint(1)
	for i := 0; i < len(in); {
		if k != 0 {
			nz := 0
			for i < len(in) && in[i] == 0 {
				nz++
				i++
			}
			for nz >= 1<<k {
				w.put(0, 1)
				nz -= 1 << k
				k = rlgrUpdate(&kp, rlgrUpGR)
			}
			if i == len(in) {
				if nz > 0 {
					w.put(1, 1)
					w.put(uint64(nz), k)
				}
				break
			}
			w.put(1, 1)
			w.put(uint64(nz), k)
			v := int(in[i])
			i++
			w.put(boolBit(v < 0), 1)
			testGR(&w, &krp, abs(v)-1)
			k = rlgrUpdate(&kp, -rlgrDnGR)
			continue
		}
		v := int(in[i])
		i++
		twoMs := 2*abs(v) - int(boolBit(v < 0))
		testGR(&w, &krp, twoMs)
		if twoMs == 0 {
			k = rlgrUpdate(&kp, rlgrUqGR)
		} else {
			k = rlgrUpdate(&kp, -rlgrDqGR)
		}
	}
	return w.bytes()
}

func boolBit(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func abs(v int) int { return max(v, -v) }

// testSRL is the Simplified Run-Length encoder of [MS-RDPEGFX] 3.1.8.1.5.
type testSRL struct {
	w     testBits
	kp    int
	zeros int
}

func (s *testSRL) run(final bool) {
	k := uint(s.kp >> rlgrLSGR)
	for s.zeros >= 1<<k {
		s.w.put(0, 1)
		s.zeros -= 1 << k
		s.kp = min(s.kp+rlgrUpGR, rlgrKPMax)
		k = uint(s.kp >> rlgrLSGR)
	}
	if final && s.zeros == 0 {
		return
	}
	s.w.put(1, 1)
	s.w.put(uint64(s.zeros), k)
	s.kp = max(s.kp-rlgrDnGR, 0)
	s.zeros = 0
}

func (s *testSRL) put(v int, nBits uint) {
	if v == 0 {
		s.zeros++
		return
	}
	s.run(false)
	s.w.put(boolBit(v < 0), 1)
	mag, maxMag := abs(v), 1<<nBits-1
	for range mag - 1 {
		s.w.put(0, 1)
	}
	if mag < maxMag {
		s.w.put(1, 1)
	}
}

func (s *testSRL) bytes() []byte {
	if s.zeros > 0 {
		s.run(true)
	}
	return s.w.bytes()
}

// progEncComp mirrors what the decoder holds for one component of one tile
// ([MS-RDPEGFX] 3.2.8.1.5): Ref, the data remaining to send and the signs.
type progEncComp struct {
	ref    []int16
	drs    []int32
	sign   []int8
	bitPos []uint8
}

func newProgEncComp(n, bands int) *progEncComp {
	return &progEncComp{ref: make([]int16, n), drs: make([]int32, n), sign: make([]int8, n), bitPos: make([]uint8, bands)}
}

// first encodes a first progressive pass (or a whole tile when bitPos is all
// zero) of dwtq, as an original tile or as a difference to Ref.
func (e *progEncComp) first(dwtq []int16, bands []rfxBand, bitPos []uint8, diff bool) []byte {
	sb := make([]int32, len(dwtq))
	for i, v := range dwtq {
		sb[i] = int32(v)
		if diff {
			sb[i] -= int32(e.ref[i])
		}
	}
	if !diff {
		clear(e.ref)
	}
	entries := make([]int16, len(dwtq))
	last := len(bands) - 1
	for b, bd := range bands {
		sh := bitPos[b]
		for i := bd.off; i < bd.off+bd.w*bd.h; i++ {
			q := sb[i] >> sh // LL3 rounds toward minus infinity
			if b != last && sb[i] < 0 {
				q = -((-sb[i]) >> sh) // the other bands toward zero
			}
			entries[i] = int16(q)
			e.ref[i] += int16(q << sh)
			e.drs[i] = sb[i] - q<<sh
			e.sign[i] = progSign(int(q))
		}
	}
	ll := bands[last]
	prev := int16(0)
	for i := ll.off; i < ll.off+ll.w*ll.h; i++ {
		entries[i], prev = entries[i]-prev, entries[i]
	}
	copy(e.bitPos, bitPos)
	return rlgr1Encode(entries)
}

// upgrade encodes an upgrade pass to target and returns the SRL and raw data.
func (e *progEncComp) upgrade(bands []rfxBand, target []uint8) (srlData, rawData []byte) {
	srl := testSRL{kp: 8}
	var raw testBits
	last := len(bands) - 1
	for b, bd := range bands {
		nBits := uint(e.bitPos[b] - target[b])
		if nBits == 0 {
			continue
		}
		sh := target[b]
		for i := bd.off; i < bd.off+bd.w*bd.h; i++ {
			q := e.drs[i] >> sh
			if e.drs[i] < 0 {
				q = -((-e.drs[i]) >> sh)
			}
			switch {
			case b == last:
				raw.put(uint64(q), nBits)
			case e.sign[i] != 0:
				raw.put(uint64(abs(int(q))), nBits)
			default:
				srl.put(int(q), nBits)
				e.sign[i] = progSign(int(q))
			}
			e.ref[i] += int16(q << sh)
			e.drs[i] -= q << sh
		}
	}
	copy(e.bitPos, target)
	return srl.bytes(), raw.bytes()
}

// fdwt1D is the forward 5/3 lifting of [MS-RDPRFX] 3.1.8.1.4 with mirrored
// edges; extrapolate adds the 65th input of [MS-RDPEGFX] 3.2.8.1.2.2 and
// drops the last (zero) high-frequency result.
func fdwt1D(x []int32, extrapolate bool) (lo, hi []int32) {
	if extrapolate {
		x = append(slices.Clone(x), 2*x[len(x)-1]-x[len(x)-2])
	}
	n := len(x)
	nH := n / 2
	at := func(i int) int32 {
		if i >= n {
			i = 2*(n-1) - i
		}
		return x[i]
	}
	hi = make([]int32, nH)
	for k := range hi {
		hi[k] = (x[2*k+1] - (x[2*k]+at(2*k+2))>>1) >> 1
	}
	lo = make([]int32, n-nH)
	for k := range lo {
		lo[k] = x[2*k] + (hi[max(k-1, 0)]+hi[min(k, nH-1)])>>1
	}
	if extrapolate {
		hi = hi[:nH-1]
	}
	return lo, hi
}

// fdwt2D runs one forward level, columns first, and returns LL, HL, LH, HH.
func fdwt2D(block [][]int32, extrapolate bool) (ll, hl, lh, hh [][]int32) {
	side := len(block)
	var lRows, hRows [][]int32
	for c := range side {
		col := make([]int32, side)
		for r := range side {
			col[r] = block[r][c]
		}
		lo, hi := fdwt1D(col, extrapolate)
		if c == 0 {
			lRows, hRows = make([][]int32, len(lo)), make([][]int32, len(hi))
			for i := range lRows {
				lRows[i] = make([]int32, side)
			}
			for i := range hRows {
				hRows[i] = make([]int32, side)
			}
		}
		for i, v := range lo {
			lRows[i][c] = v
		}
		for i, v := range hi {
			hRows[i][c] = v
		}
	}
	for _, row := range lRows {
		lo, hi := fdwt1D(row, extrapolate)
		ll, hl = append(ll, lo), append(hl, hi)
	}
	for _, row := range hRows {
		lo, hi := fdwt1D(row, extrapolate)
		lh, hh = append(lh, lo), append(hh, hi)
	}
	return ll, hl, lh, hh
}

// rfxForward transforms a 64x64 component (11.5 fixed point) and quantizes
// it into the linear sub-band order of layout l ([MS-RDPRFX] 3.1.8.1.5-6).
func rfxForward(samples [][]int32, l *rfxLayout, extrapolate bool, quant *[rfxBands]uint8) []int16 {
	out := make([]int16, 4096)
	put := func(band int, m [][]int32) {
		bd := l.bands[band]
		for y := range bd.h {
			for x := range bd.w {
				v := float64(m[y][x]) / float64(int(1)<<(quant[band]-1))
				out[bd.off+y*bd.w+x] = int16(math.Round(v))
			}
		}
	}
	ll := samples
	for lv := range 3 {
		var hl, lh, hh [][]int32
		ll, hl, lh, hh = fdwt2D(ll, extrapolate && lv == 0)
		put(lv*3, hl)
		put(lv*3+1, lh)
		put(lv*3+2, hh)
	}
	put(rfxLL3, ll)
	return out
}

// rgbToYCbCr is the level-shifted forward transform of [MS-RDPRFX]
// 3.1.8.1.3 in 11.5 fixed point.
func rgbToYCbCr(r, g, b uint8) [3]int32 {
	R, G, B := float64(r), float64(g), float64(b)
	y := 0.299*R + 0.587*G + 0.114*B - 128
	cb := -0.168935*R - 0.331665*G + 0.50059*B
	cr := 0.499813*R - 0.418531*G - 0.081282*B
	return [3]int32{int32(math.Round(y * 32)), int32(math.Round(cb * 32)), int32(math.Round(cr * 32))}
}

// progTileDwtQ returns the quantized coefficients of the three components
// of tile (tx, ty) of img; pixels past the image edge repeat the edge.
func progTileDwtQ(img *image.RGBA, tx, ty int, extrapolate bool, quant *[rfxBands]uint8) [3][]int16 {
	var planes [3][][]int32
	for c := range planes {
		planes[c] = make([][]int32, 64)
		for y := range planes[c] {
			planes[c][y] = make([]int32, 64)
		}
	}
	b := img.Bounds()
	for y := range 64 {
		for x := range 64 {
			px := img.RGBAAt(min(tx*64+x, b.Max.X-1), min(ty*64+y, b.Max.Y-1))
			ycc := rgbToYCbCr(px.R, px.G, px.B)
			for c := range 3 {
				planes[c][y][x] = ycc[c]
			}
		}
	}
	l := &rfxLayouts[boolIndex(extrapolate)]
	var out [3][]int16
	for c := range out {
		out[c] = rfxForward(planes[c], l, extrapolate, quant)
	}
	return out
}

func boolIndex(b bool) int { return int(boolBit(b)) }

// ---- Block builders ----

func progTestBlock(typ uint16, build func(w *wireWriter)) []byte {
	body := newWireWriter(64)
	build(&body)
	w := newWireWriter(6 + body.len())
	w.u16le(typ)
	w.u32le(uint32(6 + body.len()))
	w.bytes(body.data)
	return w.data
}

func progQuantBytes(q [rfxBands]uint8) []byte {
	order := [rfxBands]int{rfxLL3, rfxHL3, rfxLH3, rfxHH3, rfxHL2, rfxLH2, rfxHH2, rfxHL1, rfxLH1, rfxHH1}
	out := make([]byte, 5)
	for i, band := range order {
		out[i/2] |= q[band] << (4 * (i % 2))
	}
	return out
}

func uniformQuant(v uint8) [rfxBands]uint8 {
	var q [rfxBands]uint8
	for i := range q {
		q[i] = v
	}
	return q
}

type progTestTile struct {
	kind    uint16
	x, y    int
	diff    bool
	quality uint8
	quant   [3]uint8
	data    [3][]byte // RLGR1, or SRL for upgrades
	raw     [3][]byte
}

func (t progTestTile) bytes() []byte {
	return progTestBlock(t.kind, func(w *wireWriter) {
		w.bytes(t.quant[:])
		w.u16le(uint16(t.x))
		w.u16le(uint16(t.y))
		if t.kind == progBlockTileUpgrade {
			w.u8(t.quality)
			for c := range 3 {
				w.u16le(uint16(len(t.data[c])))
				w.u16le(uint16(len(t.raw[c])))
			}
			for c := range 3 {
				w.bytes(t.data[c])
				w.bytes(t.raw[c])
			}
			return
		}
		w.u8(byte(boolBit(t.diff)))
		if t.kind == progBlockTileFirst {
			w.u8(t.quality)
		}
		for c := range 3 {
			w.u16le(uint16(len(t.data[c])))
		}
		w.u16le(0) // tailLen
		for c := range 3 {
			w.bytes(t.data[c])
		}
	})
}

type progTestRegion struct {
	extrapolate bool
	rects       []image.Rectangle
	quant       [][rfxBands]uint8
	progQuant   [][3][rfxBands]uint8
	tiles       [][]byte
}

func (r progTestRegion) bytes() []byte {
	tiles := bytes.Join(r.tiles, nil)
	return progTestBlock(progBlockRegion, func(w *wireWriter) {
		w.u8(64)
		w.u16le(uint16(len(r.rects)))
		w.u8(uint8(len(r.quant)))
		w.u8(uint8(len(r.progQuant)))
		w.u8(byte(boolBit(r.extrapolate)))
		w.u16le(uint16(len(r.tiles)))
		w.u32le(uint32(len(tiles)))
		for _, rc := range r.rects {
			w.u16le(uint16(rc.Min.X))
			w.u16le(uint16(rc.Min.Y))
			w.u16le(uint16(rc.Dx()))
			w.u16le(uint16(rc.Dy()))
		}
		for _, q := range r.quant {
			w.bytes(progQuantBytes(q))
		}
		for _, pq := range r.progQuant {
			w.u8(50)
			for c := range 3 {
				w.bytes(progQuantBytes(pq[c]))
			}
		}
		w.bytes(tiles)
	})
}

// progTestStream wraps regions in SYNC, CONTEXT, FRAME_BEGIN and FRAME_END.
func progTestStream(regions ...progTestRegion) []byte {
	out := progTestBlock(progBlockSync, func(w *wireWriter) {
		w.u32le(0xCACCACCA)
		w.u16le(0x0100)
	})
	out = append(out, progTestBlock(progBlockContext, func(w *wireWriter) {
		w.u8(0)
		w.u16le(64)
		w.u8(1) // RFX_SUBBAND_DIFFING
	})...)
	out = append(out, progTestBlock(progBlockFrameBegin, func(w *wireWriter) {
		w.u32le(1)
		w.u16le(uint16(len(regions)))
	})...)
	for _, r := range regions {
		out = append(out, r.bytes()...)
	}
	return append(out, progTestBlock(progBlockFrameEnd, func(*wireWriter) {})...)
}

// progTestEncoder encodes whole images tile by tile and keeps the
// encoder-side state of every tile for progressive passes.
type progTestEncoder struct {
	extrapolate bool
	quant       [rfxBands]uint8
	state       map[image.Point]*[3]*progEncComp
}

func newProgTestEncoder(extrapolate bool, quant [rfxBands]uint8) *progTestEncoder {
	return &progTestEncoder{extrapolate: extrapolate, quant: quant, state: map[image.Point]*[3]*progEncComp{}}
}

func (e *progTestEncoder) comps(tx, ty int) *[3]*progEncComp {
	p := image.Pt(tx, ty)
	if e.state[p] == nil {
		e.state[p] = &[3]*progEncComp{newProgEncComp(4096, rfxBands), newProgEncComp(4096, rfxBands), newProgEncComp(4096, rfxBands)}
	}
	return e.state[p]
}

func (e *progTestEncoder) bands() []rfxBand { return rfxLayouts[boolIndex(e.extrapolate)].bands[:] }

// first encodes tile (tx, ty) of img as TILE_SIMPLE (quality 0xFF, prog nil)
// or TILE_FIRST at prog.
func (e *progTestEncoder) first(img *image.RGBA, tx, ty int, kind uint16, quality uint8, prog *[3][rfxBands]uint8, diff bool) []byte {
	q := progTileDwtQ(img, tx, ty, e.extrapolate, &e.quant)
	var target [3][rfxBands]uint8
	if prog != nil {
		target = *prog
	}
	t := progTestTile{kind: kind, x: tx, y: ty, diff: diff, quality: quality}
	for c, comp := range e.comps(tx, ty) {
		t.data[c] = comp.first(q[c], e.bands(), target[c][:], diff)
	}
	return t.bytes()
}

func (e *progTestEncoder) upgrade(tx, ty int, quality uint8, prog *[3][rfxBands]uint8) []byte {
	var target [3][rfxBands]uint8
	if prog != nil {
		target = *prog
	}
	t := progTestTile{kind: progBlockTileUpgrade, x: tx, y: ty, quality: quality}
	for c, comp := range e.comps(tx, ty) {
		t.data[c], t.raw[c] = comp.upgrade(e.bands(), target[c][:])
	}
	return t.bytes()
}

// frame encodes every tile of img with fn into one region covering rect.
func (e *progTestEncoder) frame(img *image.RGBA, rect image.Rectangle, prog [][3][rfxBands]uint8, fn func(tx, ty int) []byte) []byte {
	reg := progTestRegion{extrapolate: e.extrapolate, rects: []image.Rectangle{rect}, quant: [][rfxBands]uint8{e.quant}, progQuant: prog}
	b := img.Bounds()
	for ty := 0; ty*64 < b.Dy(); ty++ {
		for tx := 0; tx*64 < b.Dx(); tx++ {
			reg.tiles = append(reg.tiles, fn(tx, ty))
		}
	}
	return progTestStream(reg)
}

// progTestImage draws gradients, a hard-edged box and fine texture.
func progTestImage(w, h, seed int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			r := uint8((x*255/max(w-1, 1) + seed*40) % 256)
			g := uint8(y * 255 / max(h-1, 1))
			b := uint8(128 + 60*math.Sin(float64(x+y+seed*7)/9))
			if x > w/4 && x < w/2 && y > h/4 && y < 3*h/4 {
				r, g, b = 250, 240, uint8(20+seed*30)
			}
			if (x/3+y/5+seed)%11 == 0 {
				r, g, b = r/2, g/2, b/2
			}
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = r, g, b, 0xFF
		}
	}
	return img
}

// psnr compares the RGB channels of rect in the framebuffer with img.
func psnr(t *testing.T, fb, img *image.RGBA, rect image.Rectangle) float64 {
	t.Helper()
	var sum float64
	n := 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			a, b := fb.Pix[fb.PixOffset(x, y):], img.Pix[img.PixOffset(x, y):]
			for c := range 3 {
				d := float64(a[c]) - float64(b[c])
				sum += d * d
				n++
			}
		}
	}
	if sum == 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(255*255/(sum/float64(n)))
}

func gfxWireToSurface2(id, codec uint16, ctx uint32, data []byte) []byte {
	return gfxTestPDU(gfxCmdWireToSurface2, func(w *wireWriter) {
		w.u16le(id)
		w.u16le(codec)
		w.u32le(ctx)
		w.u8(gfxPixelFormatARGB - 1)
		w.u32le(uint32(len(data)))
		w.bytes(data)
	})
}

func gfxDeleteEncodingContext(id uint16, ctx uint32) []byte {
	return gfxTestPDU(gfxCmdDeleteEncodingContext, func(w *wireWriter) {
		w.u16le(id)
		w.u32le(ctx)
	})
}

func progHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ---- Spec vectors ----

// The tile of [MS-RDPEGFX] 4.1.2: one component with bands HL (5), LH (5) and LL (4).
var progSpecBands = []rfxBand{{off: 0, w: 5, h: 1}, {off: 5, w: 5, h: 1}, {off: 10, w: 4, h: 1}}

var (
	progSpec25  = []uint8{4, 3, 2}
	progSpec50  = []uint8{0, 1, 2}
	progSpec100 = []uint8{0, 0, 0}
)

func TestRLGR1SpecVectors(t *testing.T) {
	// [MS-RDPEGFX] 4.1.2.1.1 and 4.1.2.1.3.
	cases := []struct {
		data string
		want []int16
	}{
		{"A8 62 6D FF F7 00", []int16{-2, 0, 0, 0, 0, 0, 0, 0, 0, 1, 3, 1, -7, 6}},
		{"88 76 BD FF FE F2", []int16{2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3, -4, 8, -9}},
	}
	for _, tc := range cases {
		data := progHex(t, tc.data)
		got := make([]int16, len(tc.want))
		rlgrDecode(data, got, false)
		if !slices.Equal(got, tc.want) {
			t.Errorf("rlgrDecode(%s) = %v, want %v", tc.data, got, tc.want)
		}
		if enc := rlgr1Encode(tc.want); !bytes.Equal(enc, data) {
			t.Errorf("rlgr1Encode(%v) = % X, want %s", tc.want, enc, tc.data)
		}
	}
}

func TestProgressiveSpecExample(t *testing.T) {
	// [MS-RDPEGFX] 4.1.2: frame 1 at 25% and 50%, then frame 2 as a
	// difference tile at 25%, 50% and 100%.
	frame1 := []int16{-34, -13, 15, -3, 0, 0, -7, 5, -3, 9, 15, 17, -9, 12}
	frame2 := []int16{-2, -2, 3, -3, 1, 3, -7, 5, -2, 1, 24, 13, 18, 5}
	steps := []struct {
		name       string
		upgrade    bool
		frame      []int16
		diff       bool
		prev, prog []uint8
		rlgr       string // first pass data
		srl, raw   string // upgrade data
		wantCoef   []int16
		wantSign   []int8
	}{
		{name: "frame 1 at 25%", frame: frame1, prog: progSpec25, rlgr: "A8 62 6D FF F7 00",
			wantCoef: []int16{-32, 0, 0, 0, 0, 0, 0, 0, 0, 8, 12, 16, -12, 12},
			wantSign: []int8{-1, 0, 0, 0, 0, 0, 0, 0, 0, 1}},
		{name: "frame 1 at 50%", upgrade: true, prev: progSpec25, prog: progSpec50,
			srl: "A0 01 80 00 C9 49 E0", raw: "20",
			wantCoef: []int16{-34, -13, 15, -3, 0, 0, -6, 4, -2, 8, 12, 16, -12, 12},
			wantSign: []int8{-1, -1, 1, -1, 0, 0, -1, 1, -1, 1}},
		{name: "frame 2 at 25%", frame: frame2, diff: true, prog: progSpec25, rlgr: "88 76 BD FF FE F2",
			wantCoef: []int16{-2, -13, 15, -3, 0, 0, -6, 4, -2, 8, 24, 12, 16, 4},
			wantSign: []int8{1, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
		// [MS-RDPEGFX] 4.1.2.1.4 gives the SRL data as 80 07 00 16 9C, which
		// leaves out the bits "01" of the value +1 of the fifth HL element that
		// its own tables list (SRL entries 11 -12 0 1 1 0 0 0 -3). Decoded as
		// printed, that element would become -2. The stream here restores the
		// two bits; the expected results are the tables of 4.1.2.2.4.
		{name: "frame 2 at 50%", upgrade: true, prev: progSpec25, prog: progSpec50,
			srl: "80 07 00 15 A7 00", raw: "00",
			wantCoef: []int16{-2, -2, 3, -3, 1, 2, -6, 4, -2, 2, 24, 12, 16, 4},
			wantSign: []int8{1, 1, -1, 0, 1, 1, 0, 0, 0, -1}},
		{name: "frame 2 at 100%", upgrade: true, prev: progSpec50, prog: progSpec100,
			srl: "B0", raw: "C6 40",
			wantCoef: frame2,
			wantSign: []int8{1, 1, -1, 0, 1, 1, -1, 1, 0, -1}},
	}
	coef := make([]int16, 14)
	sign := make([]int8, 14)
	buf := make([]int16, 14)
	enc := newProgEncComp(14, 3)
	for _, st := range steps {
		if st.upgrade {
			srl, raw := progHex(t, st.srl), progHex(t, st.raw)
			progUpgradePass(coef, sign, srl, raw, progSpecBands, st.prev, st.prog)
			gotSRL, gotRaw := enc.upgrade(progSpecBands, st.prog)
			if !bytes.Equal(gotSRL, srl) || !bytes.Equal(gotRaw, raw) {
				t.Errorf("%s: encoder SRL % X raw % X, want %s / %s", st.name, gotSRL, gotRaw, st.srl, st.raw)
			}
		} else {
			data := progHex(t, st.rlgr)
			progFirstPass(coef, sign, buf, data, progSpecBands, st.prog, st.diff)
			if got := enc.first(st.frame, progSpecBands, st.prog, st.diff); !bytes.Equal(got, data) {
				t.Errorf("%s: encoder RLGR1 % X, want %s", st.name, got, st.rlgr)
			}
		}
		if !slices.Equal(coef, st.wantCoef) {
			t.Errorf("%s: DecDwtQ = %v, want %v", st.name, coef, st.wantCoef)
		}
		if !slices.Equal(sign[:10], st.wantSign) {
			t.Errorf("%s: Sign = %v, want %v", st.name, sign[:10], st.wantSign)
		}
		if !slices.Equal(enc.ref, coef) {
			t.Errorf("%s: encoder Ref %v differs from decoder %v", st.name, enc.ref, coef)
		}
	}
}

// rfxSpecTileset is the TS_RFX_TILESET of [MS-RDPRFX] 4.2.4.1: one 64x64
// tile, RLGR3, quantization 66 66 77 88 98.
const rfxSpecTileset = `
	c7cc3e0b00000100c2ca0000515001400100230b00006666778898c3ca230b00
	0000000000000000ae03cf039303c00101154899c741a1126811dc222974effd
	2092e04ea8693bfd4183bf28530c1fe2540c777ca3057c30d09ce809391a5dff
	e2012213809087d29ffdfd50090d24a08fabfe3c0484c69cdef880c32250af4c
	2a7ffee05ca9528a067d3d090365a3afd2611f7204508d3e164a3ffffd414287
	243706172e56059c1cb3846afffb438ba37a324328e11f5054fccaa5dfff0804
	481561d97643f82a07e965f7c6892d40a1c3358df5edf591ae2fcc01ce0348c0
	8d63f4fd50202d0c9bb08d13c08a09521b026e423bd0134e840126886a048434
	2aa500ba544858ea5402b41da7fa4782ec7a77fd0092666204a69bfff680c069
	01c23e9014202ffc409659580cb11368202eb5f5dffff8fc5688602453b54146
	5ff8f17ede4a0897e055038fe5756103f2e19001a28e88049805936bffeac060
	a1880449bff7ff8cb4599080306453fff5c448dadacb80386157b2af00e87b46
	e6d802038a0618143283d08aeebc81b428c47ff9a1690091c551fffe3fe9f170
	302410a7cb1f8a2493ed83003620d150e7d8ad5820092280d0ca5d1ad7f16075
	2af2d7f8c0324586004301fe80f7428174844ca1604ccb1458014d18a1aa470e
	111a407d4102e330cd338134064683a2471c04aa2012a28b81c49ca02e0632f8
	868501e870f946096abfe0f5a4c878e7d2970bbc3c97ffd54094b2c11818111f
	43c118c3837f9a31c48e7056daf617ded1020d422113dc3a3c409ef40143ea0c
	4673a27b0c80ffe4ad2e09b463b08c5459faac76361005f098888342002071cc
	c1a9973e5a0d04509223200d0a1c57d7ff10f2030f581ba511f8f1b412db1a48
	561fe3c750e916b4bcb04093eab55b2ffc500a6fcc25e006ab5f24fe8bcb4243
	7e690225c738006ee580a8a43044158fe90cd3a6c214344afe037f06a5910254
	f1a1a153bf11f28f8367800908123ffd4491c28330500702824d31340641796f
	f0cc0379002c0524ec8d2915af44c8eb4fe1fdf141488108affe5148cee7f9b6
	0a308311f00c3bd2a62424ef25fa5a3e923e790e3561c8aa1c2e9a277ffff07d
	305bbc91fffe43242866a77099286e2b182bd4a1773b969ff7ebbe1f04347584
	31424c65aa0950a0c45131d3263a1bf46e4a4e172584787d2c3f4618ca5ff9e5
	382fd8719494e2cca315b0daa9cb58e41877938a51c623c44e6dd9141e9b8dbc
	cb9dc41805f5a929f86d2938c744e53acdba61984a5702964202d93711de2dd4
	3ffe61e733d7894addb03447f4dcadaac99d7e6d4bccdc178957fdbb3775475a
	ec2c6e3c159254642cab9eab2bdd3c66a08f475e931a3716f489230000b03356
	fa141eff487a7e0f101ff491c8105684ff08ecb4ac0e0fffadc5e01a2f82049f
	91c20efe483679014214fffe30f00818f181459a60c179f0141210ceea315aff
	fc2013822fc9021f81cb00e110d2b4be87ffb01e2781b704063cc204f6060e28
	bc40bf121e86d46a7f181b96854c1680df2ca58d86a34a8ab41ba138a9d5ffff
	ea0620d2951ef42fb2120e61784a17525de4251ffec0b31fffffec0282809041
	88de482c42520b2f437e5078f2677841343dc80f67a1eb21fec01f2260416c00
	924b6010d00d0135050e87a2a05d1fa3af7ff1be8fcda5001c104015768105ef
	ee0060840099404a8217e9fcc47ffffd04800606dcafa77e9475740100e09100
	857f8ed60b202130ca628e0704e945405f474a301541cbdffffcbfc3b4466a01
	40d0a73418241c2a45fea8050861fda8807101259cc1471737027a15fff30145
	7fd680608367f89d2ff4dd8c30015142bc437a6b9f841e0048c1e0b7e07e99f2
	4ae9400281c300243ac5520f91c868254099a4251a04d0a291ddeb9300214924
	8b40753814a1fd3f8825bf3200e319fcb9f86f81c001b3932009082584e134d4
	1b488811a01559d70781813ba1402e2f487009c476490f2e502e4619a416a21b
	84a28958fc4f3f40904ca301320902809c91132cbade5d99f2ffff3d5a1fa902
	908ff308bd01f8d02a95410c400a20c4d4cc6b0ff080b15d283d08c2f8310249
	881428ede8863b009f95063715a459c880b610f0e5b81800561cff95210e7f2b
	c5085910e146318dece0a199bb21fffe3010d005e30850fcf30e008d688e07a6
	803442ed1f8800f08a21aef7fb8028860fffff82ea479591e00401440c29ff0e
	33e8c0540423fc815bf03c07107030d8216fefde460943fa5fff0d7230dd00db
	e44824970846b149c44d801260ffa4a6fff68c00400502b40ff03efc84388194
	8bfe49efc010498828a21c2a8b64d486d7ffffffeb916b111000694cbfb41cd8
	00071680600a1c8242278243c90a64205a5f4ebf8c388236020772790723b4bb
	575fe804dd39e90795be042bdd8e22dc142c61a3a9cd4f825da044dff496fff5
	2bfffe0119d2a29e43a57ff04c4c2b3c33e255ff0406292c0d225d7c93ba18af
	f932a6c3994679e306a6388b92224bdb1b3620b06c20ce3742e166d44934428b
	fa9c1299dc0687fa46f82f04a9d88207a6300fc0df35e890f0ffffa8e0d70260
	1ac32028a231293ceb04a5dd480e82a4b656220657e0da1027310e1177fe0260
	1648818c0d05177fcbbb7e252a41fd8a7fc9367ce0987e92ef7e0603133e203a
	bf4cc30f2e8074bf393cf0a6b2e93f41551f2cf5d27e8cae4eaa613cbc3fc4c7
	36dc23c8b852e28a80180000b246a2560d1294aabd0107fffa340c5ff80c1250
	afd6d18940a4ffe0cec449259dc1ff7e60245dcc10c0be5a12d3c3fe2d407c28
	9e7101d26e860bc8f29b45084c04527ef27ed9cc0b1c2080aeaffeb06d23f241
	e32e20114b7489ddffa838a3958215f0d0d5f1928eeec02681e947ffee0d2034
	313aef40b22947197f0427f1908509867d42e2545d5fe80ed02caa16bf04a7f8
	a2460b087a79e928627c33f40b1482fa61ebc1ff4ca4117f036844c11f813a6c
	7795022b5380e5101e90e8fd1fa6400b13ff4e4d7f52e8af9ac1800f0a14023c
	c00913e7dcc01a28a0e4838e0388d5af1abd9100b74ebadff8dbcc0243c4142a
	3fc80d091c44f4013cca285680a68500ea3e8feb9ffc6e07c4e03078a01e6f54
	7851ff564a0147024c213bfb900acc1dd247fffc701822c0b92fe97f91d3662f
	802c24a7fa8451ab6b7200ab3304cf43ff1751840c0150108f90344144848e08
	1904485084383d0252f97cd2d01f1342a02141c402023d09c8fd607d354f7fff
	f9976ad800c3830009504b908ac7944d47c16232282409522e2e1c9644a009c8
	ce64a91c190e523e3e1993a0362622089a00dd663a93d589d14006d4a822737b
	3d3fe30494ffffffff0c5677ace0c4061fb8a580fd681c321603de712a3d1419
	bec288d924925fc5900a85c23f8703a82617c406861287760a4816ed9693ec1b
	3073e81a3fff4dce40f30c514b849e672b15401aa0fc100fd8813587ff980f40
	00bac071e2001828b382cc806aa043ff2dd6048a68fffffffc1af31a2a06c001
	400c30c1d0d74fcb741f07d3b40d8898eada9fce2b3c55b34014ffffffeadb9b
	92d868080b410926408cf1b09a98c0808bf03de7ec19682103297fe16d4c0f01
	d151011a502a592780c16e33f180e14908e917ffffff805a1010365ecaf83a00
	1eb0068401f3071b4ac01e21438ea55577c7657cc2df5e0c4220d24861c81c65
	f8fe4c88711f825081a35409132852f5e082c3067ffa2ccff8f47ffffd0149a4
	b8de6284feed651f3c3cb25076305b03c008a66490c8cd146e69467ac61c87d7
	487b49052d5e7fcb67f0d90d1e9e53b764a5a5103906113fb1a9a6e84d4777da
	437689450970c2380f096fe72d823507fe64182eb80442548043126c9a55c90a
	a0794752652aff5011c94efe5b30a4e83063ff21121bdc1c0141511ffffac3e3
	55f166e2d5785efa4df261012615a9f9d9324190364eaee30b16568c6e425dd8
	1efe1d403a509f0914eb6e487a91887b7d8f724239b01c6518238b603000
`

// rfxSpecCoefSHA256 is the SHA-256 of the Y, Cb and Cr coefficients of
// [MS-RDPRFX] 4.2.4.2 as little-endian int16.
const rfxSpecCoefSHA256 = "343285b6188e386d543abecf26a4e2a8d0e961c8d01a6974e64e74726cd04568"

// rfxSpecPixels is every 4th pixel of every 4th row of the XRGB image of
// [MS-RDPRFX] 4.2.4.4, as RRGGBB.
const rfxSpecPixels = `
	229cdf 229cdf 229cdf 249ce0 2299dd 1f9be0 1b97df 1d93e0 208fde 1992df 168dde 118cd9 1288db 0f85d9 0d82d8 0d7ed6
	2caae7 29a6e5 28a5e6 28a1e8 279ee6 0ea7ff 89797e 5687af 1c97eb 1d95e2 1b94e1 1890e1 138cdd 1188e0 1187dd 0e81db
	5fc1e7 4ebae3 2fabe5 2daae5 f75d1c f48b31 fa8c37 f98635 f76532 f65237 1f96e5 1795e4 1692e0 0f8ee0 0f8bde 0f86dd
	3cb7ec 38b5ed 36b3ec 21b8fa f47c2d f6b54d fbb861 f5bd70 f6a75a 08a6fc 69a90d 0e99ff 1892e5 1593df 259dd1 1782a0
	42beef 3ebbed 3bb7e9 ff9744 f9913d f9c065 fae195 ffbe6b f8dea0 1ea4e9 b0e04e 9ad345 86c133 6cae2e 579a20 609a1d
	4ac5ef 43c0f1 41bdf0 f97931 f8b758 fcdc8b fbf5b5 fae183 fffccb 0b9dfb e4efa6 e0ef9e c2eb78 a3dd53 69b030 0995fc
	4dc6f2 47c5f3 34c7fb fc8432 f3ddb6 abd7bd ffffbd fbfce5 61c4f4 ffffd7 f2f9da f7fdd4 d4f199 abe754 7bc034 1795ee
	54ccf5 49c8f1 49cafc 46c4f3 56c1ea 6bd2f1 1fafe8 2bb3ee 26a9f2 ffffff feffe6 f3fecb edfccf ccf184 f4fbe9 1195f2
	56cff4 51cbf9 005cbb 019edb 7edcf0 b9f5f9 e9fdfa fdfffc 37b2f5 1baaf2 fcfdd7 f6fae1 ccea95 92cb33 0c97ff 1699f3
	5fd3f7 53cdf7 0785d6 0cbcee 8de7fb d4fcfa d9fffd a4eaf7 99dbf8 fffffd 16aaf9 21a9f6 12a2fb 6fc0b0 0b98fa 139aef
	62d4fc 53cef5 0787da 09bbeb 6ce3fc 9ce8fe acf3fc 28b4f3 fefff2 fefef0 fefed8 ffffce f8f87a f1e84f 179df4 1798f5
	67d4fd 1953af 157bd4 2dabe3 14b7ec 28c2ef 5dd2f8 35b8f4 fdfcd2 fcfecd fdfdb2 fdfc79 f6ef47 ffdd05 169cf3 1099f0
	5bd1f5 0e499a 53aad9 76defa 45b5ed 0282de 0099dc 1cb5ff fbf99a f6f98a fbfb75 f7f84a f0e328 049bff 169ef7 129af3
	60d5fb 55d0fe 4ecbf8 47c6fc 40c7f9 41c4fd 3bc5fe ded722 eae442 eaec3d f2f531 f4ec21 ecc917 1a9ff8 179ff9 1699f9
	65d7fb 50cff9 4accfb 45c8fa 40c5fa 3bc0f9 37bff9 35bbfa c5d52b b9c21b cac819 c8bd04 04a3ff 1aa1f6 169ff8 139cf6
	55d0f9 4dcffa 44caf8 42c8f9 40c5fa 39c0fa 34bdf8 32b8fc 2bb4f5 28b2fc 58bbe6 20aaf5 1ca5f8 1ba2f9 169ff8 129bf5
`

func TestRFXSpecTile(t *testing.T) {
	ts := progHex(t, rfxSpecTileset)
	tile := ts[0x1b:]
	if binary.LittleEndian.Uint16(tile) != 0xCAC3 {
		t.Fatalf("tile blockType = %#x", binary.LittleEndian.Uint16(tile))
	}
	lens := []int{int(binary.LittleEndian.Uint16(tile[13:])), int(binary.LittleEndian.Uint16(tile[15:])), int(binary.LittleEndian.Uint16(tile[17:]))}
	data := tile[19:]
	var coef [3][4096]int16
	h := sha256.New()
	for c, n := range lens {
		rlgrDecode(data[:n], coef[c][:], true)
		data = data[n:]
		binary.Write(h, binary.LittleEndian, coef[c][:])
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != rfxSpecCoefSHA256 {
		t.Fatalf("RLGR3 coefficients SHA-256 = %s, want %s", got, rfxSpecCoefSHA256)
	}

	// TS_RFX_CODEC_QUANT 66 66 77 88 98: LL3 LH3 HL3 HH3 LH2 HL2 HH2 LH1 HL1 HH1.
	var quant [rfxBands]uint8
	order := [rfxBands]int{rfxLL3, rfxLH3, rfxHL3, rfxHH3, rfxLH2, rfxHL2, rfxHH2, rfxLH1, rfxHL1, rfxHH1}
	q := ts[0x16:0x1b]
	for i, band := range order {
		quant[band] = q[i/2] >> (4 * (i % 2)) & 0x0F
	}
	l := &rfxLayouts[0]
	sc := new(rfxScratch)
	for c := range coef {
		ll := coef[c][l.bands[rfxLL3].off:]
		for i := 1; i < len(ll); i++ {
			ll[i] += ll[i-1]
		}
		rfxDequantIDWT(sc.plane[c][:], coef[c][:], &quant, l, sc)
	}
	rfxYCbCrToRGBA(sc.rgba[:], sc.plane[0][:], sc.plane[1][:], sc.plane[2][:], l.side)
	want := strings.Fields(rfxSpecPixels)
	worst := 0
	for i, w := range want {
		x, y := i%16*4, i/16*4
		px := sc.rgba[(y*64+x)*4:]
		exp := progHex(t, w)
		for c := range 3 {
			worst = max(worst, abs(int(px[c])-int(exp[c])))
		}
	}
	// The spec converts colors in floating point; fixed point may round differently.
	if worst > 1 {
		t.Fatalf("decoded pixels differ from [MS-RDPRFX] 4.2.4.4 by up to %d", worst)
	}
}

// refIDWT is a direct transcription of the inverse DWT equations
// ([MS-RDPRFX] 3.1.8.2.4) on 2-D slices with explicit mirroring, used to
// check the optimized rfxDequantIDWT.
func refIDWT(coef []int16, l *rfxLayout, extrapolate bool) [][]int64 {
	band := func(i int, pad bool) [][]int64 {
		bd := l.bands[i]
		w, h := bd.w, bd.h
		if pad {
			w, h = bd.pw, bd.ph
		}
		m := make([][]int64, h)
		for y := range m {
			m[y] = make([]int64, w)
			for x := range m[y] {
				if y < bd.h && x < bd.w {
					m[y][x] = int64(coef[bd.off+y*bd.w+x])
				}
			}
		}
		return m
	}
	floorHalf := func(v int64) int64 { return int64(math.Floor(float64(v) / 2)) }
	inv1D := func(lo, hi []int64) []int64 {
		n := len(lo) + len(hi)
		x := make([]int64, n)
		hAt := func(k int) int64 { return hi[min(max(k, 0), len(hi)-1)] }
		for k := range lo {
			x[2*k] = lo[k] - floorHalf(hAt(k-1)+hAt(k)+1)
		}
		xAt := func(i int) int64 {
			if i >= n {
				i = 2*(n-1) - i
			}
			return x[i]
		}
		for k := range hi {
			x[2*k+1] = 2*hi[k] + floorHalf(x[2*k]+xAt(2*k+2))
		}
		return x
	}
	column := func(m [][]int64, c int) []int64 {
		col := make([]int64, len(m))
		for r := range m {
			col[r] = m[r][c]
		}
		return col
	}
	ll := band(rfxLL3, false)
	for lv := 2; lv >= 0; lv-- {
		pad := extrapolate && lv == 0
		hl, lh, hh := band(lv*3, pad), band(lv*3+1, pad), band(lv*3+2, pad)
		var lRows, hRows [][]int64
		for r := range ll {
			lRows = append(lRows, inv1D(ll[r], hl[r]))
		}
		for r := range lh {
			hRows = append(hRows, inv1D(lh[r], hh[r]))
		}
		n := len(lRows[0])
		out := make([][]int64, n)
		for r := range out {
			out[r] = make([]int64, n)
		}
		for c := range n {
			for r, v := range inv1D(column(lRows, c), column(hRows, c)) {
				out[r][c] = v
			}
		}
		ll = out
	}
	return ll
}

func TestRFXIDWTMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	one := uniformQuant(1) // shift 0: the coefficients enter the IDWT unchanged
	sc := new(rfxScratch)
	for _, extrapolate := range []bool{false, true} {
		l := &rfxLayouts[boolIndex(extrapolate)]
		for range 20 {
			coef := make([]int16, 4096)
			for i := range coef {
				coef[i] = int16(rng.IntN(801) - 400)
			}
			out := make([]int32, 65*65)
			rfxDequantIDWT(out, coef, &one, l, sc)
			ref := refIDWT(coef, l, extrapolate)
			if len(ref) != l.side {
				t.Fatalf("extrapolate=%v: reference side %d, layout side %d", extrapolate, len(ref), l.side)
			}
			for y := range 64 {
				for x := range 64 {
					if int64(out[y*l.side+x]) != ref[y][x] {
						t.Fatalf("extrapolate=%v: sample (%d,%d) = %d, reference %d", extrapolate, x, y, out[y*l.side+x], ref[y][x])
					}
				}
			}
		}

		// A forward transform followed by the inverse restores smooth input closely.
		samples := make([][]int32, 64)
		for y := range samples {
			samples[y] = make([]int32, 64)
			for x := range samples[y] {
				samples[y][x] = int32(32 * (40*math.Sin(float64(x)/7) + 30*math.Cos(float64(y)/5) + float64(x+y)))
			}
		}
		coef := rfxForward(samples, l, extrapolate, &one)
		out := make([]int32, 65*65)
		rfxDequantIDWT(out, coef, &one, l, sc)
		worst := 0
		for y := range 64 {
			for x := range 64 {
				worst = max(worst, abs(int(out[y*l.side+x]-samples[y][x])))
			}
		}
		if worst > 32*2 { // 2 levels in 11.5 fixed point
			t.Errorf("extrapolate=%v: forward+inverse error up to %d", extrapolate, worst)
		}
	}
}

// ---- Graphics pipeline ----

func progSurfaceRGBA(c *Client, id uint16) []byte { return slices.Clone(c.gfx.surfaces[id].pix) }

func TestGFXProgressiveSimple(t *testing.T) {
	const w, h = 160, 100 // partial tiles at the right and bottom edges
	img := progTestImage(w, h, 0)
	for _, extrapolate := range []bool{false, true} {
		c, _ := newGFXTestClient(w, h)
		gfxSetup(t, c, w, h, w, h, 0, 0)
		enc := newProgTestEncoder(extrapolate, uniformQuant(6))
		stream := enc.frame(img, image.Rect(0, 0, w, h), nil, func(tx, ty int) []byte {
			return enc.first(img, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
		})
		mustGFX(t, c, gfxStartFrame(1), gfxWireToSurface2(1, gfxCodecCAProgressive, 3, stream), gfxEndFrame(1))
		if st := c.GFXStats(); st.Progressive != 1 || st.Skipped != 0 {
			t.Fatalf("extrapolate=%v: stats = %+v", extrapolate, st)
		}
		if p := psnr(t, c.fb, img, img.Bounds()); p < 40 {
			t.Errorf("extrapolate=%v: PSNR %.1f dB, want at least 40", extrapolate, p)
		}

		// A region rect limits what the tiles change.
		before := c.fb.SubImage(c.fb.Rect).(*image.RGBA)
		before = &image.RGBA{Pix: slices.Clone(before.Pix), Stride: before.Stride, Rect: before.Rect}
		img2 := progTestImage(w, h, 3)
		rect := image.Rect(10, 70, 90, 100)
		stream = enc.frame(img2, rect, nil, func(tx, ty int) []byte {
			return enc.first(img2, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
		})
		mustGFX(t, c, gfxStartFrame(2), gfxWireToSurface2(1, gfxCodecCAProgressive, 3, stream), gfxEndFrame(2))
		if p := psnr(t, c.fb, img2, rect); p < 40 {
			t.Errorf("extrapolate=%v: PSNR inside the rect %.1f dB", extrapolate, p)
		}
		for _, outside := range []image.Rectangle{image.Rect(0, 0, w, 70), image.Rect(0, 70, 10, 100), image.Rect(90, 70, w, 100)} {
			if p := psnr(t, c.fb, before, outside); !math.IsInf(p, 1) {
				t.Errorf("extrapolate=%v: pixels in %v outside the region changed", extrapolate, outside)
			}
		}
	}
}

func TestGFXProgressiveRefinement(t *testing.T) {
	const w, h = 128, 128
	img := progTestImage(w, h, 1)
	coarse := [3][rfxBands]uint8{}
	medium := [3][rfxBands]uint8{}
	for c := range 3 {
		for b := range rfxBands {
			coarse[c][b], medium[c][b] = 5, 2
		}
		coarse[c][rfxLL3], medium[c][rfxLL3] = 3, 1
	}
	prog := [][3][rfxBands]uint8{coarse, medium}
	full := image.Rect(0, 0, w, h)

	// Reference: the same image sent whole.
	ref, _ := newGFXTestClient(w, h)
	gfxSetup(t, ref, w, h, w, h, 0, 0)
	refEnc := newProgTestEncoder(true, uniformQuant(7))
	mustGFX(t, ref, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, refEnc.frame(img, full, nil, func(tx, ty int) []byte {
		return refEnc.first(img, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
	})), gfxEndFrame(1))

	c, _ := newGFXTestClient(w, h)
	gfxSetup(t, c, w, h, w, h, 0, 0)
	enc := newProgTestEncoder(true, uniformQuant(7))
	passes := [][]byte{
		enc.frame(img, full, prog, func(tx, ty int) []byte {
			return enc.first(img, tx, ty, progBlockTileFirst, 0, &prog[0], false)
		}),
		enc.frame(img, full, prog, func(tx, ty int) []byte { return enc.upgrade(tx, ty, 1, &prog[1]) }),
		enc.frame(img, full, prog, func(tx, ty int) []byte { return enc.upgrade(tx, ty, progFullQuality, nil) }),
	}
	last := 0.0
	for i, stream := range passes {
		mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, stream), gfxEndFrame(uint32(i+1)))
		p := psnr(t, c.fb, img, full)
		t.Logf("pass %d: PSNR %.2f dB", i, p)
		if p <= last {
			t.Fatalf("pass %d: PSNR %.2f dB does not improve on %.2f dB", i, p, last)
		}
		last = p
	}
	if !bytes.Equal(progSurfaceRGBA(c, 1), progSurfaceRGBA(ref, 1)) {
		t.Fatalf("full-quality refinement differs from the whole tile")
	}
	if st := c.GFXStats(); st.Progressive != 3 || st.Skipped != 0 {
		t.Fatalf("stats = %+v", st)
	}
	for _, tile := range c.gfx.surfaces[1].prog.tiles {
		if tile.sign != nil {
			t.Fatalf("progressive state kept after the final pass")
		}
	}

	// Sub-band diffing: the next image goes as difference tiles, first
	// coarse, then refined; the result matches the new image sent whole.
	img2 := progTestImage(w, h, 2)
	mustGFX(t, ref, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, refEnc.frame(img2, full, nil, func(tx, ty int) []byte {
		return refEnc.first(img2, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
	})), gfxEndFrame(4))
	mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, enc.frame(img2, full, prog, func(tx, ty int) []byte {
		return enc.first(img2, tx, ty, progBlockTileFirst, 0, &prog[0], true)
	})), gfxEndFrame(4))
	mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, enc.frame(img2, full, prog, func(tx, ty int) []byte {
		return enc.upgrade(tx, ty, progFullQuality, nil)
	})), gfxEndFrame(5))
	if !bytes.Equal(progSurfaceRGBA(c, 1), progSurfaceRGBA(ref, 1)) {
		t.Fatalf("difference tiles do not reach the new image")
	}
}

func TestGFXProgressiveContexts(t *testing.T) {
	const w, h = 64, 64
	img := progTestImage(w, h, 0)
	prog := [][3][rfxBands]uint8{{uniformQuant(3), uniformQuant(3), uniformQuant(3)}}
	full := image.Rect(0, 0, w, h)
	c, _ := newGFXTestClient(w, h)
	gfxSetup(t, c, w, h, w, h, 0, 0)
	enc := newProgTestEncoder(false, uniformQuant(6))
	first := enc.frame(img, full, prog, func(tx, ty int) []byte {
		return enc.first(img, tx, ty, progBlockTileFirst, 0, &prog[0], false)
	})
	upgrade := enc.frame(img, full, prog, func(tx, ty int) []byte { return enc.upgrade(tx, ty, progFullQuality, nil) })

	mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 7, first))
	p := c.gfx.progressive
	tile := c.gfx.surfaces[1].prog.tiles[0]
	if p.contexts[7] != 1 || tile.sign == nil {
		t.Fatalf("context 7 = %v, sign kept = %v", p.contexts, tile.sign != nil)
	}
	coef := tile.coef

	// Deleting the last context of the surface ends the refinement but keeps
	// the coefficients for sub-band diffing.
	mustGFX(t, c, gfxDeleteEncodingContext(1, 7))
	if len(p.contexts) != 0 || tile.sign != nil || tile.coef != coef || len(p.signs) != 1 {
		t.Fatalf("after delete: contexts %v, sign kept %v, free signs %d", p.contexts, tile.sign != nil, len(p.signs))
	}
	before := progSurfaceRGBA(c, 1)
	skipped := c.GFXStats().Skipped
	mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 8, upgrade))
	if c.GFXStats().Skipped != skipped+1 || !bytes.Equal(before, progSurfaceRGBA(c, 1)) {
		t.Fatalf("upgrade without progressive state was not skipped")
	}

	// A new first pass reuses the freed sign buffer.
	mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 8, first))
	if tile.sign == nil || len(p.signs) != 0 {
		t.Fatalf("first pass after delete: sign %v, free %d", tile.sign != nil, len(p.signs))
	}

	mustGFX(t, c, gfxTestPDU(gfxCmdDeleteSurface, func(w *wireWriter) { w.u16le(1) }))
	if len(p.contexts) != 0 {
		t.Fatalf("DeleteSurface kept contexts %v", p.contexts)
	}
	mustGFX(t, c, gfxResetGraphics(w, h))
	if c.gfx.progressive != nil {
		t.Fatalf("ResetGraphics kept the progressive codec")
	}
}

func TestGFXProgressiveParallelDeterministic(t *testing.T) {
	const w, h = 512, 200
	img := progTestImage(w, h, 4)
	enc := newProgTestEncoder(true, [rfxBands]uint8{8, 8, 9, 7, 7, 8, 6, 6, 7, 6})
	stream := enc.frame(img, image.Rect(0, 0, w, h), nil, func(tx, ty int) []byte {
		return enc.first(img, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
	})
	var outs [][]byte
	defer func(n int) { progWorkers = n }(progWorkers)
	for _, workers := range []int{1, 3, 16} {
		progWorkers = workers
		c, _ := newGFXTestClient(w, h)
		gfxSetup(t, c, w, h, w, h, 0, 0)
		mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, stream))
		outs = append(outs, progSurfaceRGBA(c, 1))
	}
	for i := 1; i < len(outs); i++ {
		if !bytes.Equal(outs[0], outs[i]) {
			t.Fatalf("output with %d workers differs from 1 worker", []int{1, 3, 16}[i])
		}
	}
}

func TestGFXProgressiveMalformed(t *testing.T) {
	enc := newProgTestEncoder(false, uniformQuant(6))
	img := progTestImage(64, 64, 0)
	tile := progTestTile{kind: progBlockTileSimple, data: [3][]byte{{0x80}, {0x80}, {0x80}}}
	region := func(mod func(r *progTestRegion)) []byte {
		r := progTestRegion{rects: []image.Rectangle{image.Rect(0, 0, 64, 64)}, quant: [][rfxBands]uint8{uniformQuant(6)}, tiles: [][]byte{tile.bytes()}}
		mod(&r)
		return progTestStream(r)
	}
	good := enc.frame(img, image.Rect(0, 0, 64, 64), nil, func(tx, ty int) []byte {
		return enc.first(img, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
	})
	outside := tile
	outside.x = 1
	badQuant := tile
	badQuant.quant[2] = 1
	badQuality := tile
	badQuality.kind, badQuality.quality = progBlockTileFirst, 0
	cases := map[string][]byte{
		"truncated block":    good[:len(good)-3],
		"short blockLen":     {0xC0, 0xCC, 5, 0, 0, 0},
		"tile size 32":       append(progTestBlock(progBlockContext, func(w *wireWriter) { w.u8(0); w.u16le(32); w.u8(0) }), good...),
		"no rects":           region(func(r *progTestRegion) { r.rects = nil }),
		"eight quant tables": region(func(r *progTestRegion) { r.quant = make([][rfxBands]uint8, 8) }),
		"quant index":        region(func(r *progTestRegion) { r.tiles = [][]byte{badQuant.bytes()} }),
		"quality index":      region(func(r *progTestRegion) { r.tiles = [][]byte{badQuality.bytes()} }),
		"tile outside":       region(func(r *progTestRegion) { r.tiles = [][]byte{outside.bytes()} }),
		"non-tile block":     region(func(r *progTestRegion) { r.tiles = [][]byte{progTestBlock(progBlockSync, func(*wireWriter) {})} }),
	}
	// A tile whose yLen runs past the end of its block.
	long := tile.bytes()
	long[14] = 100
	cases["tile data length"] = region(func(r *progTestRegion) { r.tiles = [][]byte{long} })
	// A region whose tileSize is not 64.
	rs := region(func(*progTestRegion) {})
	i := bytes.Index(rs, []byte{0xC4, 0xCC})
	rs[i+6] = 32
	cases["region tile size"] = rs
	for name, data := range cases {
		c, _ := newGFXTestClient(64, 64)
		gfxSetup(t, c, 64, 64, 64, 64, 0, 0)
		before := progSurfaceRGBA(c, 1)
		mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, data))
		if st := c.GFXStats(); st.Skipped != 1 || st.Progressive != 0 {
			t.Errorf("%s: stats = %+v, want one skipped update", name, st)
		}
		if !bytes.Equal(before, progSurfaceRGBA(c, 1)) {
			t.Errorf("%s: surface changed", name)
		}
	}

	// A region outside FRAME_BEGIN..FRAME_END is ignored, not malformed.
	c, _ := newGFXTestClient(64, 64)
	gfxSetup(t, c, 64, 64, 64, 64, 0, 0)
	mustGFX(t, c, gfxWireToSurface2(1, gfxCodecCAProgressive, 1, progTestRegion{
		rects: []image.Rectangle{image.Rect(0, 0, 64, 64)}, quant: [][rfxBands]uint8{uniformQuant(6)}, tiles: [][]byte{tile.bytes()},
	}.bytes()))
	if st := c.GFXStats(); st.Skipped != 0 || st.Progressive != 1 || c.gfx.surfaces[1].prog.tiles[0] != nil {
		t.Fatalf("stray region: stats %+v", st)
	}
}

func progFuzzSeeds() [][]byte {
	img := progTestImage(128, 64, 0)
	full := image.Rect(0, 0, 128, 64)
	prog := [][3][rfxBands]uint8{{uniformQuant(4), uniformQuant(4), uniformQuant(4)}}
	var seeds [][]byte
	for _, extrapolate := range []bool{false, true} {
		enc := newProgTestEncoder(extrapolate, uniformQuant(6))
		seeds = append(seeds,
			enc.frame(img, full, nil, func(tx, ty int) []byte {
				return enc.first(img, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
			}),
			enc.frame(img, full, prog, func(tx, ty int) []byte {
				return enc.first(img, tx, ty, progBlockTileFirst, 0, &prog[0], true)
			}),
			enc.frame(img, full, prog, func(tx, ty int) []byte { return enc.upgrade(tx, ty, progFullQuality, nil) }))
	}
	return seeds
}

func FuzzProgressive(f *testing.F) {
	for _, s := range progFuzzSeeds() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		c, _ := newGFXTestClient(128, 64)
		mustGFX(t, c, gfxResetGraphics(128, 64), gfxCreateSurface(1, 100, 64, gfxPixelFormatARGB-1))
		s := c.gfx.surfaces[1]
		for range 2 { // the second pass meets the state the first one left
			c.gfxProgressive(1, 1, s, data)
		}
	})
}

// BenchmarkProgressive1080p decodes one full 1920x1080 frame of TILE_SIMPLE
// tiles (Reduce-Extrapolate, 510 tiles) into a surface.
func BenchmarkProgressive1080p(b *testing.B) { benchmarkProgressive1080p(b) }

// BenchmarkProgressive1080pSerial decodes the same frame on one goroutine.
func BenchmarkProgressive1080pSerial(b *testing.B) {
	defer func(n int) { progWorkers = n }(progWorkers)
	progWorkers = 1
	benchmarkProgressive1080p(b)
}

func benchmarkProgressive1080p(b *testing.B) {
	const w, h = 1920, 1080
	img := progTestImage(w, h, 5)
	enc := newProgTestEncoder(true, [rfxBands]uint8{8, 8, 9, 7, 7, 8, 6, 6, 7, 6})
	stream := enc.frame(img, image.Rect(0, 0, w, h), nil, func(tx, ty int) []byte {
		return enc.first(img, tx, ty, progBlockTileSimple, progFullQuality, nil, false)
	})
	c, _ := newGFXTestClient(w, h)
	if _, err := c.handleGFXMessage(gfxSegmented(gfxResetGraphics(w, h), gfxCreateSurface(1, w, h, gfxPixelFormatARGB-1))); err != nil {
		b.Fatal(err)
	}
	s := c.gfx.surfaces[1]
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	for b.Loop() {
		c.gfxProgressive(1, 1, s, stream)
	}
	if c.GFXStats().Skipped != 0 {
		b.Fatal("benchmark frame was skipped")
	}
}
