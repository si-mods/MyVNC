// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"strings"
	"testing"
)

func clearHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatalf("bad hex: %v", err)
	}
	return b
}

// clearRunLen writes runLengthFactor1 and its 16-bit and 32-bit extensions.
func clearRunLen(w *wireWriter, n int) {
	switch {
	case n < 0xFF:
		w.u8(byte(n))
	case n < 0xFFFF:
		w.u8(0xFF)
		w.u16le(uint16(n))
	default:
		w.u8(0xFF)
		w.u16le(0xFFFF)
		w.u32le(uint32(n))
	}
}

func clearBGR(w *wireWriter, c color.RGBA) { w.bytes([]byte{c.B, c.G, c.R}) }

func clearResidualRun(w *wireWriter, c color.RGBA, n int) {
	clearBGR(w, c)
	clearRunLen(w, n)
}

func clearBand(w *wireWriter, x0, x1, y0, y1 int, bg color.RGBA) {
	w.u16le(uint16(x0))
	w.u16le(uint16(x1))
	w.u16le(uint16(y0))
	w.u16le(uint16(y1))
	clearBGR(w, bg)
}

func clearShortMiss(w *wireWriter, yOn int, px ...color.RGBA) {
	w.u16le(uint16(yOn | (yOn+len(px))<<8))
	for _, c := range px {
		clearBGR(w, c)
	}
}

func clearShortHit(w *wireWriter, idx, yOn int) {
	w.u16le(uint16(0x4000 | idx))
	w.u8(byte(yOn))
}

func clearVBarHit(w *wireWriter, idx int) { w.u16le(uint16(0x8000 | idx)) }

func clearSubcodec(w *wireWriter, x, y, width, height int, id byte, data []byte) {
	w.u16le(uint16(x))
	w.u16le(uint16(y))
	w.u16le(uint16(width))
	w.u16le(uint16(height))
	w.u32le(uint32(len(data)))
	w.u8(id)
	w.bytes(data)
}

// clearStream builds a CLEARCODEC_BITMAP_STREAM; glyph < 0 omits glyphIndex.
func clearStream(flags byte, glyph int, residual, bands, subcodecs []byte) []byte {
	w := newWireWriter(64)
	w.u8(flags)
	w.u8(0) // seqNumber
	if glyph >= 0 {
		w.u16le(uint16(glyph))
	}
	if flags&clearFlagGlyphHit != 0 {
		return w.data
	}
	w.u32le(uint32(len(residual)))
	w.u32le(uint32(len(bands)))
	w.u32le(uint32(len(subcodecs)))
	w.bytes(residual)
	w.bytes(bands)
	w.bytes(subcodecs)
	return w.data
}

func layer(build func(w *wireWriter)) []byte {
	w := newWireWriter(64)
	build(&w)
	return w.data
}

func mustClear(t *testing.T, d *clearCodec, pix, data []byte, width, height int) {
	t.Helper()
	if err := d.decode(pix, data, width, height); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

func pixAt(pix []byte, width, x, y int) color.RGBA {
	o := (y*width + x) * 4
	return color.RGBA{pix[o], pix[o+1], pix[o+2], pix[o+3]}
}

func checkColumn(t *testing.T, pix []byte, width, x, y0 int, want ...color.RGBA) {
	t.Helper()
	for i, c := range want {
		if got := pixAt(pix, width, x, y0+i); got != c {
			t.Fatalf("pixel (%d,%d) = %v, want %v", x, y0+i, got, c)
		}
	}
}

var (
	clearGray  = color.RGBA{0x80, 0x80, 0x80, 0xFF}
	clearWhite = color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	clearNone  = color.RGBA{}
)

func TestClearCodecResidual(t *testing.T) {
	const w, h = 300, 250
	residual := layer(func(l *wireWriter) {
		clearResidualRun(l, gfxRed, 100)    // runLengthFactor1
		clearResidualRun(l, gfxGreen, 1000) // runLengthFactor2
		clearResidualRun(l, gfxBlue, 73800) // runLengthFactor3
	})
	pix := make([]byte, w*h*4)
	mustClear(t, newClearCodec(), pix, clearStream(0, -1, residual, nil, nil), w, h)
	for _, c := range []struct {
		i    int
		want color.RGBA
	}{{0, gfxRed}, {99, gfxRed}, {100, gfxGreen}, {1099, gfxGreen}, {1100, gfxBlue}, {74899, gfxBlue}, {74900, clearNone}, {w*h - 1, clearNone}} {
		if got := pixAt(pix, w, c.i%w, c.i/w); got != c.want {
			t.Fatalf("pixel %d = %v, want %v", c.i, got, c.want)
		}
	}

	over := layer(func(l *wireWriter) { clearResidualRun(l, gfxRed, w*h+1) })
	if err := newClearCodec().decode(pix, clearStream(0, -1, over, nil, nil), w, h); !errors.Is(err, ErrMalformed) {
		t.Fatalf("overlong residual: err = %v", err)
	}
}

func TestClearCodecBands(t *testing.T) {
	const w, h = 6, 6
	d := newClearCodec()
	pix := make([]byte, w*h*4)
	bands := layer(func(l *wireWriter) {
		clearBand(l, 1, 3, 1, 4, clearGray)
		clearShortMiss(l, 1, gfxRed, gfxGreen) // Short V-Bar 0, V-Bar 0
		clearShortHit(l, 0, 2)                 // V-Bar 1
		clearVBarHit(l, 0)
	})
	mustClear(t, d, pix, clearStream(0, -1, nil, bands, nil), w, h)
	checkColumn(t, pix, w, 0, 0, clearNone, clearNone, clearNone, clearNone, clearNone, clearNone)
	checkColumn(t, pix, w, 1, 0, clearNone, clearGray, gfxRed, gfxGreen, clearGray, clearNone)
	checkColumn(t, pix, w, 2, 0, clearNone, clearGray, clearGray, gfxRed, gfxGreen, clearNone)
	checkColumn(t, pix, w, 3, 0, clearNone, clearGray, gfxRed, gfxGreen, clearGray, clearNone)
	if d.vbarCursor != 2 || d.shortCursor != 1 {
		t.Fatalf("cursors = %d/%d, want 2/1", d.vbarCursor, d.shortCursor)
	}

	// The storages survive into the next update.
	pix = make([]byte, w*h*4)
	bands = layer(func(l *wireWriter) {
		clearBand(l, 5, 5, 2, 5, gfxBlue)
		clearVBarHit(l, 1)
	})
	mustClear(t, d, pix, clearStream(0, -1, nil, bands, nil), w, h)
	checkColumn(t, pix, w, 5, 0, clearNone, clearNone, clearGray, clearGray, gfxRed, gfxGreen)

	// A cached V-Bar only fits a band of its own height.
	bands = layer(func(l *wireWriter) {
		clearBand(l, 0, 0, 0, 2, gfxBlue)
		clearVBarHit(l, 1)
	})
	if err := d.decode(pix, clearStream(0, -1, nil, bands, nil), w, h); !errors.Is(err, ErrMalformed) {
		t.Fatalf("V-Bar hit of another height: err = %v", err)
	}

	// Bands clip to the bitmap.
	pix = make([]byte, 2*2*4)
	bands = layer(func(l *wireWriter) {
		clearBand(l, 1, 2, 1, 2, clearGray)
		clearShortMiss(l, 0, gfxRed)
		clearShortMiss(l, 0)
	})
	mustClear(t, d, pix, clearStream(0, -1, nil, bands, nil), 2, 2)
	checkColumn(t, pix, 2, 1, 0, clearNone, gfxRed)
}

func TestClearCodecCacheReset(t *testing.T) {
	const w, h = 2, 2
	d := newClearCodec()
	pix := make([]byte, w*h*4)
	band := func(c color.RGBA) []byte {
		return layer(func(l *wireWriter) {
			clearBand(l, 0, 0, 0, 1, clearGray)
			clearShortMiss(l, 0, c, c)
		})
	}
	mustClear(t, d, pix, clearStream(0, -1, nil, band(gfxRed), nil), w, h)
	mustClear(t, d, pix, clearStream(0, -1, nil, band(gfxGreen), nil), w, h)
	if d.vbarCursor != 2 || d.shortCursor != 2 {
		t.Fatalf("cursors = %d/%d, want 2/2", d.vbarCursor, d.shortCursor)
	}
	mustClear(t, d, pix, clearStream(clearFlagCacheReset, -1, nil, band(gfxBlue), nil), w, h)
	if d.vbarCursor != 1 || d.shortCursor != 1 {
		t.Fatalf("cursors after reset = %d/%d, want 1/1", d.vbarCursor, d.shortCursor)
	}
	hits := layer(func(l *wireWriter) {
		clearBand(l, 0, 1, 0, 1, clearGray)
		clearVBarHit(l, 0) // overwritten after the reset
		clearVBarHit(l, 1) // kept: a reset only moves the cursors
	})
	mustClear(t, d, pix, clearStream(0, -1, nil, hits, nil), w, h)
	checkColumn(t, pix, w, 0, 0, gfxBlue, gfxBlue)
	checkColumn(t, pix, w, 1, 0, gfxGreen, gfxGreen)
}

// nscRaw builds an NSCODEC_BITMAP_STREAM with raw planes and no subsampling.
func nscRaw(colorLoss byte, luma, co, cg, alpha []byte) []byte {
	w := newWireWriter(64)
	w.u32le(uint32(len(luma)))
	w.u32le(uint32(len(co)))
	w.u32le(uint32(len(cg)))
	w.u32le(uint32(len(alpha)))
	w.u8(colorLoss)
	w.u8(0)
	w.u16le(0)
	w.bytes(luma)
	w.bytes(co)
	w.bytes(cg)
	w.bytes(alpha)
	return w.data
}

func TestClearCodecSubcodecs(t *testing.T) {
	const w, h = 16, 3
	pal := []color.RGBA{gfxRed, gfxGreen, gfxBlue}
	rlex := layer(func(l *wireWriter) {
		l.u8(byte(len(pal)))
		for _, c := range pal {
			clearBGR(l, c)
		}
		// Two stopIndex bits: stop 2, depth 2, run 1 -> 0, 0, 1, 2.
		l.u8(2 | 2<<2)
		l.u8(1)
		// stop 1, depth 0, run 3 -> 1, 1, 1, 1.
		l.u8(1)
		l.u8(3)
	})
	// An 8x2 NSCodec bitmap must use RLE planes to stay within 3 bytes per pixel.
	nsc := nscRaw(1,
		[]byte{100, 100, 10, 100, 100, 100, 100},
		[]byte{16, 16, 10, 16, 16, 16, 16},
		[]byte{0, 0, 6, 0xF8, 0xF8, 2, 0xF8, 0xF8, 0xF8, 0xF8}, nil)
	subcodecs := layer(func(l *wireWriter) {
		clearSubcodec(l, 0, 0, 2, 1, clearSubcodecUncompressed, []byte{1, 2, 3, 4, 5, 6})
		clearSubcodec(l, 2, 1, 8, 2, clearSubcodecNSCodec, nsc)
		clearSubcodec(l, 10, 0, 4, 2, clearSubcodecRLEX, rlex)
		clearSubcodec(l, 15, 2, 0, 0, clearSubcodecUncompressed, nil)
	})
	pix := make([]byte, w*h*4)
	mustClear(t, newClearCodec(), pix, clearStream(0, -1, nil, nil, subcodecs), w, h)
	want := map[image.Point]color.RGBA{
		{0, 0}: {3, 2, 1, 0xFF}, {1, 0}: {6, 5, 4, 0xFF}, {0, 1}: clearNone,
		// NSCodec: R = Y + Co/2 - Cg/2, G = Y + Cg/2, B = Y - Co/2 - Cg/2.
		{2, 1}: {116, 100, 84, 0xFF}, {9, 1}: {116, 100, 84, 0xFF},
		{2, 2}: {124, 92, 92, 0xFF}, {9, 2}: {124, 92, 92, 0xFF}, {2, 0}: clearNone,
		{10, 0}: gfxRed, {11, 0}: gfxRed, {12, 0}: gfxGreen, {13, 0}: gfxBlue,
		{10, 1}: gfxGreen, {13, 1}: gfxGreen, {14, 0}: clearNone,
	}
	for p, c := range want {
		if got := pixAt(pix, w, p.X, p.Y); got != c {
			t.Fatalf("pixel %v = %v, want %v", p, got, c)
		}
	}
}

func TestClearCodecGlyphs(t *testing.T) {
	d := newClearCodec()
	residual := layer(func(l *wireWriter) {
		clearResidualRun(l, gfxRed, 2)
		clearResidualRun(l, gfxGreen, 6)
		clearResidualRun(l, gfxBlue, 8)
	})
	store := make([]byte, 2*8*4)
	mustClear(t, d, store, clearStream(clearFlagGlyphIndex, 4, residual, nil, nil), 2, 8)

	// A hit may show the stored pixel stream in any rectangle of the same area.
	hit := clearStream(clearFlagGlyphIndex|clearFlagGlyphHit, 4, nil, nil, nil)
	pix := make([]byte, 4*4*4)
	mustClear(t, d, pix, hit, 4, 4)
	if !bytes.Equal(pix, store) {
		t.Fatalf("glyph hit = %x, want %x", pix, store)
	}
	checkColumn(t, pix, 4, 0, 0, gfxRed, gfxGreen, gfxBlue, gfxBlue)
	checkColumn(t, pix, 4, 1, 0, gfxRed, gfxGreen, gfxBlue, gfxBlue)

	for name, tc := range map[string]struct {
		data []byte
		w, h int
	}{
		"hit of another area": {hit, 3, 3},
		"hit of empty slot":   {clearStream(clearFlagGlyphIndex|clearFlagGlyphHit, 5, nil, nil, nil), 4, 4},
		"index above 3999":    {clearStream(clearFlagGlyphIndex, 4000, residual, nil, nil), 4, 4},
		"glyph above 1024 px": {clearStream(clearFlagGlyphIndex, 1, nil, nil, nil), 33, 32},
		"hit without index":   {clearStream(clearFlagGlyphHit, -1, nil, nil, nil), 4, 4},
	} {
		if err := d.decode(make([]byte, tc.w*tc.h*4), tc.data, tc.w, tc.h); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// ClearCodec examples of [MS-RDPEGFX] 4.1.1.
var (
	clearSpecExample2 = `
	00 0d 00 00 00 00 00 00 00 00 82 00 00 00 00 00
	00 00 4e 00 11 00 75 00 00 00 02 0e ff ff ff 00
	00 00 db ff ff 00 3a 90 ff b6 66 66 b6 ff b6 66
	00 90 db ff 00 00 3a db 90 3a 3a 90 db 66 00 00
	ff ff b6 64 64 64 11 04 11 4c 11 4c 11 4c 11 4c
	11 4c 00 47 13 00 01 01 04 00 01 00 00 47 16 00
	11 02 00 47 29 00 11 01 00 49 0a 00 01 00 04 00
	01 00 00 4a 0a 00 09 00 01 00 00 47 05 00 01 01
	1c 00 01 00 11 4c 11 4c 11 4c 00 47 0d 4d 00 4d`
	clearSpecExample3 = `
	00 df 0e 00 00 00 8b 00 00 00 00 00 00 00 fe fe
	fe ff 80 05 ff ff ff 40 fe fe fe 40 00 00 3f 00
	03 00 0b 00 fe fe fe c5 d0 c6 d0 c7 d0 68 d4 69
	d4 6a d4 6b d4 6c d4 6d d4 1a d4 1a d4 a6 d0 6e
	d4 6f d4 70 d4 71 d4 72 d4 73 d4 74 d4 21 d4 22
	d4 23 d4 24 d4 25 d4 d9 d0 da d0 db d0 c5 d0 c5
	d0 dc d0 c2 d0 21 d4 22 d4 23 d4 24 d4 25 d4 c9
	d0 ca d0 5a d4 2b d1 28 d1 2c d1 75 d4 27 d4 28
	d4 29 d4 2a d4 1a d4 1a d4 1a d4 b7 d0 b8 d0 b9
	d0 ba d0 bb d0 bc d0 bd d0 be d0 bf d0 c0 d0 c1
	d0 c2 d0 c3 d0 c4 d0`
	clearSpecExample4 = `
	01 0b 78 00 00 00 00 00 46 00 00 00 00 00 00 00
	00 00 06 00 00 00 0e 00 00 00 00 00 0f ff ff ff
	ff ff ff ff ff ff b6 ff ff ff ff ff ff ff ff ff
	b6 66 ff ff ff ff ff ff ff b6 66 db 90 3a ff ff
	b6 ff ff ff ff ff ff ff ff ff 46 91 47 91 48 91
	49 91 4a 91 1b 91`
)

// clearFillVBars gives every V-Bar slot a column of h pixels whose color
// encodes the slot index.
func clearFillVBars(d *clearCodec, h int) {
	for i := range d.vbars {
		c := clearSlotColor(i)
		col := make([]byte, h*4)
		fillPixels(col, [4]byte{c.R, c.G, c.B, c.A})
		d.vbars[i] = col
	}
}

func clearSlotColor(i int) color.RGBA { return color.RGBA{byte(i >> 8), byte(i), 0x5A, 0xFF} }

func TestClearCodecSpecExamples(t *testing.T) {
	t.Run("1 glyph hit", func(t *testing.T) {
		d := newClearCodec()
		glyph := make([]byte, 8*9*4)
		for i := range glyph {
			glyph[i] = byte(i * 7)
		}
		d.glyphs[17] = glyph
		pix := make([]byte, len(glyph))
		mustClear(t, d, pix, clearHex(t, "03 c3 11 00"), 8, 9)
		if !bytes.Equal(pix, glyph) {
			t.Fatalf("glyph 17 not drawn")
		}
	})
	t.Run("2 subcodec RLEX", func(t *testing.T) {
		const w, h = 78, 17
		pix := bytes.Repeat([]byte{1, 2, 3, 4}, w*h)
		mustClear(t, newClearCodec(), pix, clearHex(t, clearSpecExample2), w, h)
		black := color.RGBA{0, 0, 0, 0xFF}
		// Segment 1: five white pixels, then black; segment 2: 77 white, then black.
		for i, want := range map[int]color.RGBA{0: clearWhite, 4: clearWhite, 5: black, 6: clearWhite, 82: clearWhite, 83: black} {
			if got := pixAt(pix, w, i%w, i/w); got != want {
				t.Fatalf("pixel %d = %v, want %v", i, got, want)
			}
		}
		for i := 0; i < len(pix); i += 4 {
			if pix[i+3] != 0xFF {
				t.Fatalf("pixel %d not covered by the RLEX segments", i/4)
			}
		}
	})
	t.Run("3 residual and V-Bar hits", func(t *testing.T) {
		const w, h = 64, 24
		d := newClearCodec()
		clearFillVBars(d, 9)
		pix := make([]byte, w*h*4)
		mustClear(t, d, pix, clearHex(t, clearSpecExample3), w, h)
		offWhite := color.RGBA{0xFE, 0xFE, 0xFE, 0xFF}
		checkColumn(t, pix, w, 0, 0, offWhite, offWhite, offWhite)
		checkColumn(t, pix, w, 0, 21, offWhite, clearWhite, offWhite)
		checkColumn(t, pix, w, 63, 12, offWhite)
		checkColumn(t, pix, w, 0, 3, clearSlotColor(0x50C5), clearSlotColor(0x50C5))
		checkColumn(t, pix, w, 0, 11, clearSlotColor(0x50C5))
		checkColumn(t, pix, w, 63, 3, clearSlotColor(0x50C4))
		if d.vbarCursor != 0 || d.shortCursor != 0 {
			t.Fatalf("V-Bar hits moved the cursors")
		}
	})
	t.Run("4 glyph store with Short V-Bar miss", func(t *testing.T) {
		const w, h = 7, 15
		d := newClearCodec()
		clearFillVBars(d, h)
		d.vbarCursor = 0x100
		pix := make([]byte, w*h*4)
		mustClear(t, d, pix, clearHex(t, clearSpecExample4), w, h)
		checkColumn(t, pix, w, 0, 0, clearWhite)
		checkColumn(t, pix, w, 0, 10, color.RGBA{0x3A, 0x90, 0xDB, 0xFF})
		checkColumn(t, pix, w, 0, 14, clearWhite)
		checkColumn(t, pix, w, 1, 0, clearSlotColor(0x1146))
		checkColumn(t, pix, w, 6, 14, clearSlotColor(0x111B))
		if d.shortCursor != 1 || d.vbarCursor != 0x101 || len(d.shortVBars[0]) != h*4 {
			t.Fatalf("cursors = %#x/%d", d.vbarCursor, d.shortCursor)
		}
		if !bytes.Equal(d.glyphs[120], pix) {
			t.Fatalf("glyph 120 not stored")
		}
	})
}

func TestClearCodecMalformed(t *testing.T) {
	tooTall := layer(func(l *wireWriter) {
		clearBand(l, 0, 0, 0, 52, clearGray)
		clearShortMiss(l, 0)
	})
	inverted := layer(func(l *wireWriter) { clearBand(l, 1, 0, 0, 0, clearGray) })
	missTooLong := layer(func(l *wireWriter) {
		clearBand(l, 0, 0, 0, 1, clearGray)
		clearShortMiss(l, 1, gfxRed, gfxRed)
	})
	hitTooLong := layer(func(l *wireWriter) {
		clearBand(l, 0, 0, 0, 1, clearGray)
		clearShortMiss(l, 0, gfxRed, gfxRed)
		clearShortHit(l, 0, 1)
	})
	rlex := func(build func(l *wireWriter)) []byte {
		return layer(func(l *wireWriter) { clearSubcodec(l, 0, 0, 2, 2, clearSubcodecRLEX, layer(build)) })
	}
	cases := map[string][]byte{
		"empty":             nil,
		"no composite":      {0, 0},
		"layers too long":   clearStream(0, -1, []byte{1, 2, 3, 1}, nil, nil)[:15],
		"truncated run":     clearStream(0, -1, []byte{1, 2, 3, 0xFF, 0x10}, nil, nil),
		"band too tall":     clearStream(0, -1, nil, tooTall, nil),
		"band inverted":     clearStream(0, -1, nil, inverted, nil),
		"band truncated":    clearStream(0, -1, nil, []byte{0, 0, 0, 0, 0}, nil),
		"short miss > band": clearStream(0, -1, nil, missTooLong, nil),
		"short hit > band":  clearStream(0, -1, nil, hitTooLong, nil),
		"vbar hit empty":    clearStream(0, -1, nil, layer(func(l *wireWriter) { clearBand(l, 0, 0, 0, 0, clearGray); clearVBarHit(l, 9) }), nil),
		"subcodec outside":  clearStream(0, -1, nil, nil, layer(func(l *wireWriter) { clearSubcodec(l, 3, 0, 2, 1, 0, make([]byte, 6)) })),
		"subcodec id":       clearStream(0, -1, nil, nil, layer(func(l *wireWriter) { clearSubcodec(l, 0, 0, 1, 1, 3, []byte{0}) })),
		"raw size":          clearStream(0, -1, nil, nil, layer(func(l *wireWriter) { clearSubcodec(l, 0, 0, 2, 1, 0, make([]byte, 5)) })),
		"over 3 bytes/px":   clearStream(0, -1, nil, nil, layer(func(l *wireWriter) { clearSubcodec(l, 0, 0, 1, 1, 2, make([]byte, 4)) })),
		"subcodec trunc":    clearStream(0, -1, nil, nil, []byte{0, 0, 0, 0, 1, 0, 1, 0, 3, 0, 0, 0, 0}),
		"rlex no palette":   clearStream(0, -1, nil, nil, rlex(func(l *wireWriter) { l.u8(0) })),
		"rlex big palette":  clearStream(0, -1, nil, nil, rlex(func(l *wireWriter) { l.u8(0x80) })),
		"rlex stop index":   clearStream(0, -1, nil, nil, rlex(func(l *wireWriter) { l.u8(3); l.bytes(make([]byte, 9)); l.u8(0x03); l.u8(0) })),
		"rlex depth":        clearStream(0, -1, nil, nil, rlex(func(l *wireWriter) { l.u8(2); l.bytes(make([]byte, 6)); l.u8(0x04); l.u8(0) })),
		"rlex overflow":     clearStream(0, -1, nil, nil, rlex(func(l *wireWriter) { l.u8(2); l.bytes(make([]byte, 6)); l.u8(0x01); l.u8(4) })),
		"rlex truncated":    clearStream(0, -1, nil, nil, rlex(func(l *wireWriter) { l.u8(2); l.bytes(make([]byte, 6)); l.u8(0x01); l.u8(0xFF) })),
		"nsc color loss": clearStream(0, -1, nil, nil, layer(func(l *wireWriter) {
			clearSubcodec(l, 0, 0, 1, 1, 1, nscRaw(0, []byte{1}, []byte{1}, []byte{1}, nil)[:3])
		})),
	}
	for name, data := range cases {
		if err := newClearCodec().decode(make([]byte, 2*2*4), data, 2, 2); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
}

// NSCodec example of [MS-RDPNSC] 4: a 15x10 bitmap with subsampling, color
// loss level 3 and RLE planes; the decoded pixels are listed as BGRA.
const (
	nscSpecExample = `
	71 00 00 00 07 00 00 00 0b 00 00 00 07 00 00 00
	03 01 00 00 63 63 01 64 64 00 63 63 02 64 64 00
	63 63 00 64 64 01 63 63 01 64 64 01 63 63 01 64
	64 00 63 63 00 64 64 01 63 63 00 64 64 0c 63 63
	00 64 64 0c 63 63 00 64 64 0c 63 63 00 64 64 0c
	63 64 64 04 63 64 63 63 00 64 64 03 63 64 64 03
	63 63 00 64 63 63 00 64 64 03 65 63 64 64 01 63
	64 64 00 65 64 64 06 63 64 64 00 63 63 00 64 64
	04 64 65 65 65 22 22 22 22 22 22 22 37 37 19 36
	37 37 06 37 37 37 37 ff ff 90 ff ff ff ff`
	nscSpecExampleOut = `
	ff 3f 0f ff ff 3f 0f ff ff 3f 0f ff ff 40 10 ff
	ff 40 10 ff ff 3f 0f ff ff 3f 0f ff ff 3f 0f ff
	ff 3f 0f ff ff 40 10 ff ff 40 10 ff ff 3f 0f ff
	ff 3f 0f ff ff 40 10 ff ff 40 10 ff ff 3f 0f ff
	ff 3f 0f ff ff 3f 0f ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 3f 0f ff ff 3f 0f ff ff 3f 0f ff
	ff 40 10 ff ff 40 10 ff ff 3f 0f ff ff 3f 0f ff
	ff 40 10 ff ff 40 10 ff ff 3f 0f ff ff 3f 0f ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 3f 0f ff ff 3f 0f ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 3f 0f ff ff 3f 0f ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 3f 0f ff
	ff 3f 0f ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 3f 0f ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 3c 14 ff ff 3b 13 ff ff 40 10 ff ff 3f 0f ff
	ff 3f 0f ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 3f 0f ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 3b 13 ff
	ff 3b 13 ff ff 40 10 ff ff 3f 0f ff ff 3f 0f ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 41 11 ff ff 3f 0f ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 3f 0f ff ff 40 10 ff ff 40 10 ff
	ff 41 11 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 3f 0f ff ff 40 10 ff ff 40 10 ff ff 3f 0f ff
	ff 3f 0f ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 40 10 ff ff 40 10 ff ff 40 10 ff ff 40 10 ff
	ff 41 11 ff ff 41 11 ff`
)

// nscRLEConst RLE-encodes a plane of n bytes of value v (n > 4).
func nscRLEConst(v byte, n int) []byte {
	w := newWireWriter(11)
	w.u8(v)
	w.u8(v)
	w.u8(0xFF)
	w.u32le(uint32(n - 4))
	w.bytes([]byte{v, v, v, v})
	return w.data
}

func TestNSCodecSpecExample(t *testing.T) {
	got, err := decodeNSCodec(clearHex(t, nscSpecExample), 15, 10)
	if err != nil {
		t.Fatalf("decodeNSCodec: %v", err)
	}
	want := clearHex(t, nscSpecExampleOut)
	for i := 0; i < len(want); i += 4 {
		want[i], want[i+2] = want[i+2], want[i] // BGRA to RGBA
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded bitmap differs\ngot  %x\nwant %x", got, want)
	}
}

func TestNSCodecPlanes(t *testing.T) {
	// Raw planes with an alpha plane.
	got, err := decodeNSCodec(nscRaw(2, []byte{50, 60}, []byte{0x08, 0}, []byte{0, 0x04}, []byte{0x80, 0x40}), 2, 1)
	if err != nil {
		t.Fatalf("raw planes: %v", err)
	}
	if want := []byte{66, 50, 34, 0x80, 52, 68, 52, 0x40}; !bytes.Equal(got, want) {
		t.Fatalf("raw planes = %v, want %v", got, want)
	}
	// RLE: a long run (RunLengthFactor2), a literal and EndData.
	plane := make([]byte, 300)
	if err := nscDecodePlane(plane, []byte{7, 7, 0xFF, 0x27, 1, 0, 0, 9, 1, 2, 3, 4}); err != nil {
		t.Fatalf("RLE plane: %v", err)
	}
	if plane[0] != 7 || plane[298-4] != 7 || plane[295] != 9 || !bytes.Equal(plane[296:], []byte{1, 2, 3, 4}) {
		t.Fatalf("RLE plane = %v", plane)
	}
	for name, src := range map[string][]byte{
		"larger than raw": make([]byte, 301),
		"no EndData":      {1, 2, 3},
		"ends early":      {7, 7, 3, 1, 2, 3, 4},
		"run overflows":   {7, 7, 0xFF, 0xFF, 1, 0, 0, 1, 2, 3, 4},
		"run no length":   {7, 7, 1, 2, 3, 4},
	} {
		if err := nscDecodePlane(make([]byte, 300), src); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := decodeNSCodec(nscRaw(1, []byte{1}, []byte{1}, []byte{1}, nil)[:19], 1, 1); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short header: err = %v", err)
	}
	if _, err := decodeNSCodec(nscRaw(8, []byte{1}, []byte{1}, []byte{1}, nil), 1, 1); !errors.Is(err, ErrMalformed) {
		t.Fatalf("ColorLossLevel 8: err = %v", err)
	}
}

func TestGFXClearCodec(t *testing.T) {
	c, _ := newGFXTestClient(16, 8)
	gfxSetup(t, c, 16, 8, 8, 4, 0, 0)
	dest := image.Rect(2, 1, 6, 3)
	residual := layer(func(l *wireWriter) {
		clearResidualRun(l, gfxRed, 4)
		clearResidualRun(l, gfxGreen, 2)
	})
	bands := layer(func(l *wireWriter) {
		clearBand(l, 3, 3, 0, 1, clearGray)
		clearShortMiss(l, 1, gfxBlue)
	})
	mustGFX(t, c, gfxStartFrame(1),
		gfxSolidFill(1, clearWhite, image.Rect(0, 0, 8, 4)),
		gfxWireToSurface1(1, gfxCodecClearCodec, dest, clearStream(0, -1, residual, bands, nil)),
		gfxEndFrame(1))
	want := map[image.Point]color.RGBA{
		{1, 1}: clearWhite, {2, 1}: gfxRed, {4, 1}: gfxRed, {5, 1}: clearGray,
		{2, 2}: gfxGreen, {3, 2}: gfxGreen, {4, 2}: clearWhite, {5, 2}: gfxBlue, {6, 2}: clearWhite,
	}
	for p, col := range want {
		if got := c.fb.RGBAAt(p.X, p.Y); got != col {
			t.Fatalf("fb%v = %v, want %v", p, got, col)
		}
	}
	if c.gfx.clearCodec == nil || c.gfx.clearCodec.vbarCursor != 1 {
		t.Fatalf("ClearCodec state not kept on the channel")
	}

	// A malformed update is skipped without ending the session.
	before := c.GFXStats().Skipped
	mustGFX(t, c, gfxWireToSurface1(1, gfxCodecClearCodec, dest, []byte{0, 1, 2}))
	if c.GFXStats().Skipped != before+1 {
		t.Fatalf("malformed ClearCodec update not counted as skipped")
	}
	if got := c.gfx.surfaces[1].pix[(1*8+2)*4]; got != gfxRed.R {
		t.Fatalf("malformed update changed the surface")
	}

	mustGFX(t, c, gfxResetGraphics(16, 8))
	if c.gfx.clearCodec != nil {
		t.Fatalf("ResetGraphics kept the ClearCodec storages")
	}
}

func clearFuzzSeeds(f *testing.F) [][]byte {
	seeds := [][]byte{
		clearHex(f, clearSpecExample2), clearHex(f, clearSpecExample3), clearHex(f, clearSpecExample4),
		clearHex(f, "03 c3 11 00"),
	}
	residual := layer(func(l *wireWriter) { clearResidualRun(l, gfxRed, 20) })
	bands := layer(func(l *wireWriter) {
		clearBand(l, 0, 3, 0, 3, clearGray)
		clearShortMiss(l, 1, gfxRed, gfxGreen)
		clearShortHit(l, 0, 0)
		clearVBarHit(l, 0)
		clearVBarHit(l, 1)
	})
	subcodecs := layer(func(l *wireWriter) {
		clearSubcodec(l, 0, 0, 2, 2, clearSubcodecUncompressed, make([]byte, 12))
		clearSubcodec(l, 0, 0, 4, 4, clearSubcodecNSCodec, nscRaw(1, bytes.Repeat([]byte{9}, 16), nscRLEConst(3, 16), nscRLEConst(5, 16), nil))
		clearSubcodec(l, 0, 2, 2, 2, clearSubcodecRLEX, []byte{2, 1, 2, 3, 4, 5, 6, 0x01, 2})
	})
	return append(seeds,
		clearStream(clearFlagCacheReset|clearFlagGlyphIndex, 3, residual, bands, subcodecs),
		clearStream(clearFlagGlyphIndex|clearFlagGlyphHit, 3, nil, nil, nil))
}

func FuzzClearCodec(f *testing.F) {
	for _, s := range clearFuzzSeeds(f) {
		f.Add(s, uint8(4), uint8(4))
	}
	f.Fuzz(func(t *testing.T, data []byte, w, h uint8) {
		width, height := int(w%80), int(h%40)
		d := newClearCodec()
		pix := make([]byte, width*height*4)
		for range 2 { // the second pass decodes against filled storages
			if err := d.decode(pix, data, width, height); err != nil && !errors.Is(err, ErrMalformed) {
				t.Fatalf("error %v does not wrap ErrMalformed", err)
			}
		}
	})
}

func FuzzNSCodec(f *testing.F) {
	f.Add(clearHex(f, nscSpecExample), uint8(15), uint8(10))
	f.Add(nscRaw(3, []byte{1, 2, 3, 4}, []byte{5, 6, 7, 8}, []byte{9, 10, 11, 12}, []byte{0xFF, 0, 0xFF, 0}), uint8(2), uint8(2))
	f.Fuzz(func(t *testing.T, data []byte, w, h uint8) {
		width, height := int(w%64), int(h%64)
		out, err := decodeNSCodec(data, width, height)
		if err != nil {
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("error %v does not wrap ErrMalformed", err)
			}
			return
		}
		if len(out) != width*height*4 {
			t.Fatalf("output %d bytes for %dx%d", len(out), width, height)
		}
	})
}

// clearBenchStream builds a 1920x1080 update mixing all three layers: a
// residual background, bands of text-like V-Bars (Short V-Bar misses and
// hits, V-Bar hits) and uncompressed, NSCodec and RLEX subcodecs.
func clearBenchStream() []byte {
	const w, h = 1920, 1080
	residual := layer(func(l *wireWriter) {
		for y := range h {
			if y%40 == 0 {
				clearResidualRun(l, gfxBlue, w/4)
				clearResidualRun(l, clearGray, w-w/4)
				continue
			}
			clearResidualRun(l, clearWhite, w)
		}
	})
	bands := layer(func(l *wireWriter) {
		for b := range 40 {
			y0 := b * 26
			clearBand(l, 0, w-1, y0, y0+15, clearWhite)
			for x := range w {
				switch {
				case x < 64:
					clearShortMiss(l, 2+x%8, gfxRed, gfxGreen, gfxBlue, clearGray, gfxRed, gfxGreen)
				case x%3 == 0:
					clearShortHit(l, x%64, 1+x%4)
				default:
					clearVBarHit(l, x%64)
				}
			}
		}
	})
	raw := make([]byte, 256*256*3)
	for i := range raw {
		raw[i] = byte(i * 31)
	}
	n := 128 * 128
	luma := make([]byte, n)
	for i := range luma {
		luma[i] = byte(i ^ i>>7)
	}
	co, cg := nscRLEConst(0x10, n), nscRLEConst(0xF8, n)
	rlex := layer(func(l *wireWriter) {
		l.u8(16)
		for i := range 16 {
			clearBGR(l, color.RGBA{byte(i * 16), byte(255 - i*16), 0x40, 0xFF})
		}
		for p := 0; p+20 <= 256*256; p += 20 {
			l.u8(byte(p%11+4) | 3<<4) // stop 4..14, depth 3
			l.u8(16)
		}
	})
	subcodecs := layer(func(l *wireWriter) {
		clearSubcodec(l, 100, 600, 256, 256, clearSubcodecUncompressed, raw)
		clearSubcodec(l, 400, 600, 128, 128, clearSubcodecNSCodec, nscRaw(2, luma, co, cg, nil))
		clearSubcodec(l, 600, 600, 256, 256, clearSubcodecRLEX, rlex)
	})
	return clearStream(clearFlagCacheReset, -1, residual, bands, subcodecs)
}

func BenchmarkClearCodec1080p(b *testing.B) {
	const w, h = 1920, 1080
	data := clearBenchStream()
	d := newClearCodec()
	pix := make([]byte, w*h*4)
	if err := d.decode(pix, data, w, h); err != nil {
		b.Fatalf("decode: %v", err)
	}
	b.SetBytes(int64(len(pix)))
	b.ReportAllocs()
	for b.Loop() {
		if err := d.decode(pix, data, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func TestClearCodecTinySubcodecOver3BPP(t *testing.T) {
	const w, h = 4, 2
	// 2x2 RLEX with a 4-color palette: 1 + 12 + 2 = 15 bytes (> 3*2*2 = 12).
	pal := []color.RGBA{gfxRed, gfxGreen, gfxBlue, clearWhite}
	rlex := layer(func(l *wireWriter) {
		l.u8(byte(len(pal)))
		for _, c := range pal {
			clearBGR(l, c)
		}
		// stopBits = 2; stop 3, depth 3, run 0 -> palette[0..3].
		l.u8(3 | 3<<2)
		l.u8(0)
	})
	if len(rlex) <= 3*2*2 {
		t.Fatalf("rlex payload len = %d, want > 12", len(rlex))
	}

	// 2x2 NSCodec with raw planes: 20-byte header + 3*4 = 32 bytes (> 3*2*2 = 12).
	nsc := nscRaw(1,
		[]byte{100, 100, 100, 100},
		[]byte{16, 16, 16, 16},
		[]byte{0, 0, 0, 0}, nil)
	if len(nsc) <= 3*2*2 {
		t.Fatalf("nsc payload len = %d, want > 12", len(nsc))
	}

	subcodecs := layer(func(l *wireWriter) {
		clearSubcodec(l, 0, 0, 2, 2, clearSubcodecRLEX, rlex)
		clearSubcodec(l, 2, 0, 2, 2, clearSubcodecNSCodec, nsc)
	})
	pix := make([]byte, w*h*4)
	mustClear(t, newClearCodec(), pix, clearStream(0, -1, nil, nil, subcodecs), w, h)

	wantNSC := color.RGBA{116, 100, 84, 0xFF}
	want := map[image.Point]color.RGBA{
		{0, 0}: gfxRed, {1, 0}: gfxGreen, {0, 1}: gfxBlue, {1, 1}: clearWhite,
		{2, 0}: wantNSC, {3, 0}: wantNSC, {2, 1}: wantNSC, {3, 1}: wantNSC,
	}
	for p, c := range want {
		if got := pixAt(pix, w, p.X, p.Y); got != c {
			t.Fatalf("pixel %v = %v, want %v", p, got, c)
		}
	}
}
