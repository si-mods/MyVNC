// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"fmt"
	"image"
	"math/bits"
	"slices"
)

// ClearCodec ([MS-RDPEGFX] 2.2.4.1, 3.3.8.1) decoding for the graphics pipeline.

const gfxCodecClearCodec uint16 = 0x0008 // RDPGFX_CODECID_CLEARCODEC

// CLEARCODEC_BITMAP_STREAM flags ([MS-RDPEGFX] 2.2.4.1).
const (
	clearFlagGlyphIndex = 0x01
	clearFlagGlyphHit   = 0x02
	clearFlagCacheReset = 0x04
)

// Storage sizes of the ClearCodec ADM elements ([MS-RDPEGFX] 3.3.1.9 to 3.3.1.13).
const (
	clearGlyphSlots     = 4000
	clearGlyphMaxPixels = 1024
	clearVBarSlots      = 32768
	clearShortVBarSlots = 16384
	clearMaxBandHeight  = 52
)

// clearCodec holds the ClearCodec state of one graphics channel. The V-Bar,
// Short V-Bar and glyph storages persist across PDUs; entries are top-down
// RGBA pixels.
type clearCodec struct {
	vbars       [][]byte
	shortVBars  [][]byte
	glyphs      [][]byte
	vbarCursor  int
	shortCursor int
	scratch     []byte
}

func newClearCodec() *clearCodec {
	return &clearCodec{
		vbars:      make([][]byte, clearVBarSlots),
		shortVBars: make([][]byte, clearShortVBarSlots),
		glyphs:     make([][]byte, clearGlyphSlots),
	}
}

// gfxClearCodec decodes a ClearCodec update of WireToSurface1 into surface s.
// A malformed update is counted as skipped and leaves the surface unchanged.
func (c *Client) gfxClearCodec(id uint16, s *gfxSurface, dest image.Rectangle, data []byte) {
	w, h := dest.Dx(), dest.Dy()
	if w > gfxMaxSurfaceSide || h > gfxMaxSurfaceSide {
		c.gfxSkip("ClearCodec update larger than 8192x8192", "surface", id)
		return
	}
	if c.gfx.clearCodec == nil {
		c.gfx.clearCodec = newClearCodec()
	}
	d := c.gfx.clearCodec
	d.scratch = slices.Grow(d.scratch[:0], w*h*4)[:w*h*4]
	pix := d.scratch
	// Layers only overwrite the pixels they code; the rest keeps the surface content.
	clear(pix)
	if target := dest.Intersect(s.bounds()); !target.Empty() && s.pix != nil {
		copyPixels(pix, w, target.Sub(dest.Min), s.pix, s.width, target.Min)
	}
	if err := d.decode(pix, data, w, h); err != nil {
		c.gfxSkip("malformed ClearCodec update", "surface", id, "err", err)
		return
	}
	c.gfxBlit(s, dest, pix)
}

// decode decodes a CLEARCODEC_BITMAP_STREAM of a width x height bitmap onto
// pix, which holds width*height top-down RGBA pixels. Every failure wraps
// ErrMalformed.
func (d *clearCodec) decode(pix, data []byte, width, height int) error {
	err := d.decodeStream(pix, data, width, height)
	if err != nil && !errors.Is(err, ErrMalformed) {
		err = fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	return err
}

func (d *clearCodec) decodeStream(pix, data []byte, width, height int) error {
	r := newWireReader(data)
	flags, err := r.u8("clearcodec flags")
	if err != nil {
		return err
	}
	// seqNumber only orders the stream; the channel already delivers in order.
	if _, err := r.u8("clearcodec seqNumber"); err != nil {
		return err
	}
	glyph := -1
	if flags&clearFlagGlyphIndex != 0 {
		idx, err := r.u16le("clearcodec glyphIndex")
		if err != nil {
			return err
		}
		if idx >= clearGlyphSlots {
			return errMalformed("clearcodec glyphIndex above 3999")
		}
		if width*height > clearGlyphMaxPixels {
			return errMalformed("clearcodec glyph larger than 1024 pixels")
		}
		glyph = int(idx)
	} else if flags&clearFlagGlyphHit != 0 {
		return errMalformed("clearcodec GLYPH_HIT without GLYPH_INDEX")
	}
	if flags&clearFlagCacheReset != 0 {
		d.vbarCursor, d.shortCursor = 0, 0
	}
	if glyph >= 0 && flags&clearFlagGlyphHit != 0 {
		// A stored glyph is a linear pixel stream; any rectangle of the same
		// area shows it ([MS-RDPEGFX] 4.1.1, example 5).
		g := d.glyphs[glyph]
		if g == nil || len(g) != len(pix) {
			return errMalformed("clearcodec glyph hit does not match the stored glyph")
		}
		copy(pix, g)
		return nil
	}

	var counts [3]uint32
	for i := range counts {
		if counts[i], err = r.u32le("clearcodec composite byte count"); err != nil {
			return err
		}
	}
	if uint64(counts[0])+uint64(counts[1])+uint64(counts[2]) > uint64(r.remaining()) {
		return errMalformed("clearcodec layers exceed the stream")
	}
	residual, _ := r.bytes(int(counts[0]), "clearcodec residualData")
	bands, _ := r.bytes(int(counts[1]), "clearcodec bandsData")
	subcodecs, _ := r.bytes(int(counts[2]), "clearcodec subcodecData")
	if err := clearResidual(pix, width, height, residual); err != nil {
		return err
	}
	if err := d.decodeBands(pix, width, height, bands); err != nil {
		return err
	}
	if err := clearSubcodecs(pix, width, height, subcodecs); err != nil {
		return err
	}
	if glyph >= 0 {
		d.glyphs[glyph] = append(d.glyphs[glyph][:0], pix...)
	}
	return nil
}

// clearRunLength reads runLengthFactor1 and its optional 16-bit and 32-bit
// extensions, shared by CLEARCODEC_RGB_RUN_SEGMENT and
// CLEARCODEC_SUBCODEC_RLEX_SEGMENT.
func clearRunLength(r *wireReader) (uint64, error) {
	f1, err := r.u8("clearcodec runLengthFactor1")
	if err != nil || f1 < 0xFF {
		return uint64(f1), err
	}
	f2, err := r.u16le("clearcodec runLengthFactor2")
	if err != nil || f2 < 0xFFFF {
		return uint64(f2), err
	}
	f3, err := r.u32le("clearcodec runLengthFactor3")
	return uint64(f3), err
}

// clearRegion writes pixel runs in raster order into a w x h rectangle at
// (x0, y0) of a pixel buffer with the given stride.
type clearRegion struct {
	pix            []byte
	stride, x0, y0 int
	w, h           int
	pos            int
}

func (g *clearRegion) left() uint64 { return uint64(g.w*g.h - g.pos) }

// put writes px n times; the caller checks n against left.
func (g *clearRegion) put(px [4]byte, n int) {
	for n > 0 {
		row, col := g.pos/g.w, g.pos%g.w
		k := min(n, g.w-col)
		o := ((g.y0+row)*g.stride + g.x0 + col) * 4
		fillPixels(g.pix[o:o+k*4], px)
		g.pos += k
		n -= k
	}
}

func fillPixels(dst []byte, px [4]byte) {
	if len(dst) == 0 {
		return
	}
	copy(dst, px[:])
	for f := 4; f < len(dst); f *= 2 {
		copy(dst[f:], dst[:f])
	}
}

// clearResidual decodes CLEARCODEC_RESIDUAL_DATA ([MS-RDPEGFX] 2.2.4.1.1.1).
func clearResidual(pix []byte, width, height int, data []byte) error {
	r := newWireReader(data)
	out := clearRegion{pix: pix, stride: width, w: width, h: height}
	for !r.isAtEnd() {
		bgr, err := r.bytes(3, "clearcodec residual pixel")
		if err != nil {
			return err
		}
		n, err := clearRunLength(&r)
		if err != nil {
			return err
		}
		if n > out.left() {
			return errMalformed("clearcodec residual runs exceed the bitmap")
		}
		out.put([4]byte{bgr[2], bgr[1], bgr[0], 0xFF}, int(n))
	}
	return nil
}

// decodeBands decodes CLEARCODEC_BANDS_DATA ([MS-RDPEGFX] 2.2.4.1.1.2).
func (d *clearCodec) decodeBands(pix []byte, width, height int, data []byte) error {
	r := newWireReader(data)
	for !r.isAtEnd() {
		var hdr [4]uint16
		for i := range hdr {
			v, err := r.u16le("clearcodec band header")
			if err != nil {
				return err
			}
			hdr[i] = v
		}
		bkg, err := r.bytes(3, "clearcodec band background")
		if err != nil {
			return err
		}
		xStart, xEnd, yStart, yEnd := int(hdr[0]), int(hdr[1]), int(hdr[2]), int(hdr[3])
		if xEnd < xStart || yEnd < yStart {
			return errMalformed("clearcodec band is inverted")
		}
		h := yEnd - yStart + 1
		if h > clearMaxBandHeight {
			return errMalformed("clearcodec band taller than 52 pixels")
		}
		bg := [4]byte{bkg[2], bkg[1], bkg[0], 0xFF}
		for x := xStart; x <= xEnd; x++ {
			col, err := d.decodeVBar(&r, bg, h)
			if err != nil {
				return err
			}
			if x >= width {
				continue
			}
			for i := 0; i < h && yStart+i < height; i++ {
				o := ((yStart+i)*width + x) * 4
				copy(pix[o:o+4], col[i*4:])
			}
		}
	}
	return nil
}

// decodeVBar decodes one CLEARCODEC_VBAR of a band h pixels tall and returns
// its RGBA column ([MS-RDPEGFX] 2.2.4.1.1.2.1.1).
func (d *clearCodec) decodeVBar(r *wireReader, bg [4]byte, h int) ([]byte, error) {
	v, err := r.u16le("clearcodec vBarHeader")
	if err != nil {
		return nil, err
	}
	switch {
	case v&0x8000 != 0: // VBAR_CACHE_HIT
		col := d.vbars[v&0x7FFF]
		if len(col) != h*4 {
			return nil, errMalformed("clearcodec V-Bar hit does not match the band height")
		}
		return col, nil
	case v>>14 == 1: // SHORT_VBAR_CACHE_HIT
		yOn, err := r.u8("clearcodec shortVBarYOn")
		if err != nil {
			return nil, err
		}
		short := d.shortVBars[v&0x3FFF]
		if int(yOn)+len(short)/4 > h {
			return nil, errMalformed("clearcodec Short V-Bar hit exceeds the band")
		}
		return d.storeVBar(bg, h, int(yOn), short), nil
	default: // SHORT_VBAR_CACHE_MISS
		yOn, yOff := int(v&0xFF), int(v>>8&0x3F)
		if yOff < yOn || yOff > h {
			return nil, errMalformed("clearcodec Short V-Bar miss exceeds the band")
		}
		bgr, err := r.bytes(3*(yOff-yOn), "clearcodec shortVBarPixels")
		if err != nil {
			return nil, err
		}
		short := d.shortVBars[d.shortCursor][:0]
		for i := 0; i < len(bgr); i += 3 {
			short = append(short, bgr[i+2], bgr[i+1], bgr[i], 0xFF)
		}
		d.shortVBars[d.shortCursor] = short
		d.shortCursor = (d.shortCursor + 1) % clearShortVBarSlots
		return d.storeVBar(bg, h, yOn, short), nil
	}
}

// storeVBar composes a V-Bar from a Short V-Bar starting at yOn over the band
// background, stores it at the V-Bar Storage Cursor and returns it.
func (d *clearCodec) storeVBar(bg [4]byte, h, yOn int, short []byte) []byte {
	col := slices.Grow(d.vbars[d.vbarCursor][:0], h*4)[:h*4]
	fillPixels(col[:yOn*4], bg)
	end := yOn*4 + copy(col[yOn*4:], short)
	fillPixels(col[end:], bg)
	d.vbars[d.vbarCursor] = col
	d.vbarCursor = (d.vbarCursor + 1) % clearVBarSlots
	return col
}

// CLEARCODEC_SUBCODEC subCodecId values ([MS-RDPEGFX] 2.2.4.1.1.3.1).
const (
	clearSubcodecUncompressed = 0x00
	clearSubcodecNSCodec      = 0x01
	clearSubcodecRLEX         = 0x02
)

// clearSubcodecs decodes CLEARCODEC_SUBCODECS_DATA ([MS-RDPEGFX] 2.2.4.1.1.3).
func clearSubcodecs(pix []byte, width, height int, data []byte) error {
	r := newWireReader(data)
	for !r.isAtEnd() {
		var hdr [4]uint16
		for i := range hdr {
			v, err := r.u16le("clearcodec subcodec header")
			if err != nil {
				return err
			}
			hdr[i] = v
		}
		n, err := r.u32le("clearcodec bitmapDataByteCount")
		if err != nil {
			return err
		}
		id, err := r.u8("clearcodec subCodecId")
		if err != nil {
			return err
		}
		if uint64(n) > uint64(r.remaining()) {
			return errMalformed("clearcodec subcodec bitmapData exceeds the stream")
		}
		payload, _ := r.bytes(int(n), "clearcodec subcodec bitmapData")
		x0, y0, w, h := int(hdr[0]), int(hdr[1]), int(hdr[2]), int(hdr[3])
		if uint64(n) > 3*uint64(w)*uint64(h) {
			return errMalformed("clearcodec subcodec bitmapData above 3 bytes per pixel")
		}
		if x0+w > width || y0+h > height {
			return errMalformed("clearcodec subcodec outside the bitmap")
		}
		if w == 0 || h == 0 {
			continue
		}
		switch id {
		case clearSubcodecUncompressed:
			if int(n) != 3*w*h {
				return errMalformed("clearcodec uncompressed subcodec size")
			}
			for y := range h {
				row := pix[((y0+y)*width+x0)*4:]
				src := payload[y*w*3 : (y+1)*w*3]
				for x := range w {
					row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = src[x*3+2], src[x*3+1], src[x*3], 0xFF
				}
			}
		case clearSubcodecNSCodec:
			rgba, err := decodeNSCodec(payload, w, h)
			if err != nil {
				return err
			}
			for y := range h {
				row := pix[((y0+y)*width+x0)*4 : ((y0+y)*width+x0+w)*4]
				copy(row, rgba[y*w*4:])
				for i := 3; i < len(row); i += 4 {
					row[i] = 0xFF // ClearCodec bitmaps are opaque
				}
			}
		case clearSubcodecRLEX:
			out := clearRegion{pix: pix, stride: width, x0: x0, y0: y0, w: w, h: h}
			if err := clearRLEX(&out, payload); err != nil {
				return err
			}
		default:
			return errMalformed("clearcodec unknown subCodecId")
		}
	}
	return nil
}

// clearRLEX decodes CLEARCODEC_SUBCODEC_RLEX ([MS-RDPEGFX] 2.2.4.1.1.3.1.1).
func clearRLEX(out *clearRegion, data []byte) error {
	r := newWireReader(data)
	count, err := r.u8("clearcodec rlex paletteCount")
	if err != nil {
		return err
	}
	if count == 0 || count > 0x7F {
		return errMalformed("clearcodec rlex paletteCount outside 1..127")
	}
	entries, err := r.bytes(3*int(count), "clearcodec rlex paletteEntries")
	if err != nil {
		return err
	}
	palette := make([][4]byte, count)
	for i := range palette {
		palette[i] = [4]byte{entries[3*i+2], entries[3*i+1], entries[3*i], 0xFF}
	}
	// stopIndex takes floor(log2(paletteCount - 1)) + 1 bits, at least one.
	stopBits := max(1, bits.Len8(count-1))
	for !r.isAtEnd() {
		b, _ := r.u8("clearcodec rlex segment")
		stop := int(b) & (1<<stopBits - 1)
		depth := int(b) >> stopBits
		run, err := clearRunLength(&r)
		if err != nil {
			return err
		}
		start := stop - depth
		if stop >= int(count) || start < 0 {
			return errMalformed("clearcodec rlex index outside the palette")
		}
		if run+uint64(depth)+1 > out.left() {
			return errMalformed("clearcodec rlex segments exceed the subcodec area")
		}
		// startColor repeats run times, then the suite runs from startIndex to stopIndex.
		out.put(palette[start], int(run))
		for i := start; i <= stop; i++ {
			out.put(palette[i], 1)
		}
	}
	return nil
}
