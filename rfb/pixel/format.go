// Derived from TigerVNC common/rfb/PixelFormat.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright (C) 2011 D. R. Commander.  All Rights Reserved.
// Copyright 2009-2022 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package pixel

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"strings"
	"sync"
	"sync/atomic"
)

// Pixel is one pixel value in a Format, as TigerVNC's rfb::Pixel.
type Pixel = uint32

// upTab[bits][v] = v * 255 / ((1<<bits)-1) for bits in 1..8.
// downTab[bits][v] = (v*((1<<bits)-1) + 128) / 255 for bits in 1..8.
var (
	upTab   [9][256]uint8
	downTab [9][256]uint8
)

func init() {
	for b := 1; b <= 8; b++ {
		m := (1 << b) - 1
		for v := 0; v <= m; v++ {
			upTab[b][v] = uint8(v * 255 / m)
		}
		for v := 0; v < 256; v++ {
			downTab[b][v] = uint8((v*m + 128) / 255)
		}
	}
}

// chanBits is TigerVNC's bits(): the number of significant bits of max.
func chanBits(max uint16) int { return bits.Len16(max) }

// IsValid reports whether f is a format TigerVNC accepts
// (PixelFormat::isSane): 8, 16 or 32 bpp, depth <= bpp, colour maps only
// at depth 8, and true-colour channels of 1 to 8 bits each that are
// contiguous (max = 2^n-1), fit in bpp and do not overlap.
func (f Format) IsValid() bool {
	if f.BPP != 8 && f.BPP != 16 && f.BPP != 32 {
		return false
	}
	if f.Depth > f.BPP {
		return false
	}
	if !f.TrueColor {
		if f.Depth != 8 {
			return false
		}
		return true
	}
	maxes := [3]uint16{f.RedMax, f.GreenMax, f.BlueMax}
	shifts := [3]uint8{f.RedShift, f.GreenShift, f.BlueShift}
	total := 0
	var masks [3]uint64
	for i, m := range maxes {
		// True-colour channels must be 1..8 contiguous bits (m = 2^n-1).
		if m == 0 || m&(m+1) != 0 || m >= 1<<8 {
			return false
		}
		total += chanBits(m)
		if chanBits(m)+int(shifts[i]) > int(f.BPP) {
			return false
		}
		masks[i] = uint64(m) << shifts[i]
	}
	if total > int(f.Depth) {
		return false
	}
	return masks[0]&masks[1] == 0 && masks[0]&masks[2] == 0 && masks[1]&masks[2] == 0
}

// Is888 reports whether f is 32 bpp, depth 24 true colour with each
// channel exactly one byte (PixelFormat::is888).
func (f Format) Is888() bool {
	return f.TrueColor && f.BPP == 32 && f.Depth == 24 &&
		f.RedMax == 255 && f.GreenMax == 255 && f.BlueMax == 255 &&
		f.RedShift&7 == 0 && f.GreenShift&7 == 0 && f.BlueShift&7 == 0
}

// ParseFormat parses TigerVNC's short format names such as "rgb888",
// "bgr565" or "rgb332" (PixelFormat::parse): "rgb" puts the first
// channel (red) in the most significant bits, "bgr" puts blue there.
// The result is little-endian: TigerVNC uses the host byte order and
// every Windows target Go supports is little-endian.
func ParseFormat(s string) (Format, error) {
	bad := fmt.Errorf("pixel: bad format %q", s)
	// sscanf("%3s%1d%1d%1d"): leading space skipped before each item.
	s = strings.TrimLeft(s, " \t\r\n\v\f")
	if len(s) < 3 {
		return Format{}, bad
	}
	name := strings.ToLower(s[:3])
	s = s[3:]
	var b [3]int
	for i := range b {
		s = strings.TrimLeft(s, " \t\r\n\v\f")
		if s == "" || s[0] < '0' || s[0] > '9' {
			return Format{}, bad
		}
		b[i] = int(s[0] - '0')
		s = s[1:]
		// TigerVNC would build a zero-width channel and index its tables
		// at -1; refuse it instead.
		if b[i] == 0 {
			return Format{}, bad
		}
	}
	depth := b[0] + b[1] + b[2]
	f := Format{Depth: uint8(depth), TrueColor: true,
		GreenShift: uint8(b[2]), GreenMax: 1<<b[1] - 1}
	switch {
	case depth <= 8:
		f.BPP = 8
	case depth <= 16:
		f.BPP = 16
	default:
		f.BPP = 32
	}
	switch name {
	case "bgr":
		f.RedShift, f.RedMax = 0, 1<<b[2]-1
		f.BlueShift, f.BlueMax = uint8(b[2]+b[1]), 1<<b[0]-1
	case "rgb":
		f.BlueShift, f.BlueMax = 0, 1<<b[2]-1
		f.RedShift, f.RedMax = uint8(b[2]+b[1]), 1<<b[0]-1
	default:
		return Format{}, bad
	}
	if !f.IsValid() { // TigerVNC asserts here, e.g. "rgb999"
		return Format{}, bad
	}
	return f, nil
}

// String describes f as PixelFormat::print does, e.g.
// "depth 24 (32bpp) little-endian bgr888".
func (f Format) String() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "depth %d (%dbpp)", f.Depth, f.BPP)
	if f.BPP != 8 {
		if f.BigEndian {
			sb.WriteString(" big-endian")
		} else {
			sb.WriteString(" little-endian")
		}
	}
	if !f.TrueColor {
		sb.WriteString(" color-map")
		return sb.String()
	}
	d, rs, gs, bs := int(f.Depth), int(f.RedShift), int(f.GreenShift), int(f.BlueShift)
	rm, gm, bm := int(f.RedMax), int(f.GreenMax), int(f.BlueMax)
	if bs == 0 && gs > bs && rs > gs && bm == 1<<gs-1 && gm == 1<<(rs-gs)-1 && rm == 1<<(d-rs)-1 {
		fmt.Fprintf(&sb, " rgb%d%d%d", d-rs, rs-gs, gs)
		return sb.String()
	}
	if rs == 0 && gs > rs && bs > gs && rm == 1<<gs-1 && gm == 1<<(bs-gs)-1 && bm == 1<<(d-bs)-1 {
		fmt.Fprintf(&sb, " bgr%d%d%d", d-bs, bs-gs, gs)
		return sb.String()
	}
	fmt.Fprintf(&sb, " rgb max %d,%d,%d shift %d,%d,%d", rm, gm, bm, rs, gs, bs)
	return sb.String()
}

// PixelFromBuffer reads one pixel of f from b.
func (f *Format) PixelFromBuffer(b []byte) Pixel {
	switch {
	case f.BPP == 8:
		return Pixel(b[0])
	case f.BPP == 16 && f.BigEndian:
		return Pixel(b[0])<<8 | Pixel(b[1])
	case f.BPP == 16:
		return Pixel(b[1])<<8 | Pixel(b[0])
	case f.BigEndian:
		return Pixel(b[0])<<24 | Pixel(b[1])<<16 | Pixel(b[2])<<8 | Pixel(b[3])
	default:
		return Pixel(b[3])<<24 | Pixel(b[2])<<16 | Pixel(b[1])<<8 | Pixel(b[0])
	}
}

// BufferFromPixel writes p as one pixel of f into b.
func (f *Format) BufferFromPixel(b []byte, p Pixel) {
	switch {
	case f.BPP == 8:
		b[0] = byte(p)
	case f.BPP == 16 && f.BigEndian:
		b[0], b[1] = byte(p>>8), byte(p)
	case f.BPP == 16:
		b[0], b[1] = byte(p), byte(p>>8)
	case f.BigEndian:
		b[0], b[1], b[2], b[3] = byte(p>>24), byte(p>>16), byte(p>>8), byte(p)
	default:
		b[0], b[1], b[2], b[3] = byte(p), byte(p>>8), byte(p>>16), byte(p>>24)
	}
}

// upconv scales a channel value v in 0..max to 0..255 (TigerVNC's
// upconvTable: v*255/max).
func upconv(v Pixel, max uint16) uint8 {
	if max == 0 {
		return 0
	}
	if max&(max+1) == 0 && max < 256 {
		return upTab[bits.Len16(max)][v&Pixel(max)]
	}
	return uint8((v & Pixel(max)) * 255 / Pixel(max))
}

// downconv scales an 8-bit value to 0..max, rounding (downconvTable).
func downconv(v uint8, max uint16) Pixel {
	if max&(max+1) == 0 && max < 256 {
		return Pixel(downTab[bits.Len16(max)][v])
	}
	return (Pixel(v)*Pixel(max) + 128) / 255
}

// RGBFromPixel returns the 8-bit red, green and blue of p.
func (f *Format) RGBFromPixel(p Pixel) (r, g, b uint8) {
	return upconv(p>>f.RedShift, f.RedMax), upconv(p>>f.GreenShift, f.GreenMax), upconv(p>>f.BlueShift, f.BlueMax)
}

// RGB16FromPixel returns the 16-bit red, green and blue of p.
func (f *Format) RGB16FromPixel(p Pixel) (r, g, b uint16) {
	r8, g8, b8 := f.RGBFromPixel(p)
	return uint16(r8)<<8 | uint16(r8), uint16(g8)<<8 | uint16(g8), uint16(b8)<<8 | uint16(b8)
}

// PixelFromRGB encodes 8-bit red, green and blue as a pixel of f.
func (f *Format) PixelFromRGB(r, g, b uint8) Pixel {
	return downconv(r, f.RedMax)<<f.RedShift | downconv(g, f.GreenMax)<<f.GreenShift | downconv(b, f.BlueMax)<<f.BlueShift
}

// PixelFromRGB16 encodes 16-bit red, green and blue as a pixel of f.
func (f *Format) PixelFromRGB16(r, g, b uint16) Pixel {
	return f.PixelFromRGB(uint8(r>>8), uint8(g>>8), uint8(b>>8))
}

// PixelFromPixel converts p from format src to f.
func (f *Format) PixelFromPixel(src *Format, p Pixel) Pixel {
	return f.PixelFromRGB16(src.RGB16FromPixel(p))
}

// wireByteOffset returns the byte index (0..3) of an 8-bit channel inside a
// 32-bit wire pixel for an Is888() format.
func (f Format) wireByteOffset(shift uint8) int {
	b := int(shift >> 3)
	if f.BigEndian {
		return 3 - b
	}
	return b
}

// packWire16 returns the little-endian uint16 wire representation of pixel p in f.
func (f Format) packWire16(p Pixel) uint16 {
	if f.BigEndian {
		return bits.ReverseBytes16(uint16(p))
	}
	return uint16(p)
}

// packWire32 returns the little-endian uint32 wire representation of pixel p in f.
func (f Format) packWire32(p Pixel) uint32 {
	if f.BigEndian {
		return bits.ReverseBytes32(p)
	}
	return p
}

// formatLUT holds precomputed per-format tables for RGBFromBuffer and BufferFromRGB.
type formatLUT struct {
	f       Format
	is888   bool
	rOff    int
	gOff    int
	bOff    int
	rgb8    *[256][3]byte
	rgb16   *[65536][3]byte
	toWireR [256]uint32 // pre-shifted and pre-byte-ordered for dst wire layout
	toWireG [256]uint32
	toWireB [256]uint32
}

var (
	fmtCache sync.Map // Format -> *formatLUT
	fmtLast  atomic.Pointer[formatLUT]
)

func getFormatLUT(f Format) *formatLUT {
	if l := fmtLast.Load(); l != nil && l.f == f {
		return l
	}
	if v, ok := fmtCache.Load(f); ok {
		l := v.(*formatLUT)
		fmtLast.Store(l)
		return l
	}
	l := &formatLUT{f: f, is888: f.Is888()}
	if l.is888 {
		l.rOff = f.wireByteOffset(f.RedShift)
		l.gOff = f.wireByteOffset(f.GreenShift)
		l.bOff = f.wireByteOffset(f.BlueShift)
	}
	for v := 0; v < 256; v++ {
		rp := downconv(uint8(v), f.RedMax) << f.RedShift
		gp := downconv(uint8(v), f.GreenMax) << f.GreenShift
		bp := downconv(uint8(v), f.BlueMax) << f.BlueShift
		switch f.BPP {
		case 8:
			l.toWireR[v], l.toWireG[v], l.toWireB[v] = rp, gp, bp
		case 16:
			l.toWireR[v] = uint32(f.packWire16(rp))
			l.toWireG[v] = uint32(f.packWire16(gp))
			l.toWireB[v] = uint32(f.packWire16(bp))
		case 32:
			l.toWireR[v] = f.packWire32(rp)
			l.toWireG[v] = f.packWire32(gp)
			l.toWireB[v] = f.packWire32(bp)
		}
	}
	switch f.BPP {
	case 8:
		t := new([256][3]byte)
		for i := 0; i < 256; i++ {
			r, g, b := f.RGBFromPixel(Pixel(i))
			t[i] = [3]byte{r, g, b}
		}
		l.rgb8 = t
	case 16:
		t := new([65536][3]byte)
		for raw := 0; raw < 65536; raw++ {
			p := Pixel(raw)
			if f.BigEndian {
				p = Pixel(bits.ReverseBytes16(uint16(raw)))
			}
			r, g, b := f.RGBFromPixel(p)
			t[raw] = [3]byte{r, g, b}
		}
		l.rgb16 = t
	}
	actual, _ := fmtCache.LoadOrStore(f, l)
	l = actual.(*formatLUT)
	fmtLast.Store(l)
	return l
}

// pairKey identifies a (dst, src) conversion pair.
type pairKey struct {
	dst, src Format
}

// pairPlan holds precomputed conversion tables for BufferFromBuffer.
type pairPlan struct {
	key       pairKey
	lut8to8   *[256]uint8
	lut8to16  *[256]uint16
	lut8to32  *[256]uint32
	lut16to8  *[65536]uint8
	lut16to16 *[65536]uint16
	lut16to32 *[65536]uint32
	src888    bool
	dst888    bool
	srOff     int
	sgOff     int
	sbOff     int
	drOff     int
	dgOff     int
	dbOff     int
	dstLUT    *formatLUT
}

var (
	pairCache sync.Map // pairKey -> *pairPlan
	pairLast  atomic.Pointer[pairPlan]
)

func getPairPlan(dst, src Format) *pairPlan {
	k := pairKey{dst: dst, src: src}
	if p := pairLast.Load(); p != nil && p.key == k {
		return p
	}
	if v, ok := pairCache.Load(k); ok {
		p := v.(*pairPlan)
		pairLast.Store(p)
		return p
	}
	p := &pairPlan{key: k, dstLUT: getFormatLUT(dst)}
	switch src.BPP {
	case 8:
		switch dst.BPP {
		case 8:
			t := new([256]uint8)
			for i := 0; i < 256; i++ {
				t[i] = uint8(dst.PixelFromRGB(src.RGBFromPixel(Pixel(i))))
			}
			p.lut8to8 = t
		case 16:
			t := new([256]uint16)
			for i := 0; i < 256; i++ {
				t[i] = dst.packWire16(dst.PixelFromRGB(src.RGBFromPixel(Pixel(i))))
			}
			p.lut8to16 = t
		case 32:
			t := new([256]uint32)
			for i := 0; i < 256; i++ {
				t[i] = dst.packWire32(dst.PixelFromRGB(src.RGBFromPixel(Pixel(i))))
			}
			p.lut8to32 = t
		}
	case 16:
		switch dst.BPP {
		case 8:
			t := new([65536]uint8)
			for raw := 0; raw < 65536; raw++ {
				px := Pixel(raw)
				if src.BigEndian {
					px = Pixel(bits.ReverseBytes16(uint16(raw)))
				}
				t[raw] = uint8(dst.PixelFromRGB(src.RGBFromPixel(px)))
			}
			p.lut16to8 = t
		case 16:
			t := new([65536]uint16)
			for raw := 0; raw < 65536; raw++ {
				px := Pixel(raw)
				if src.BigEndian {
					px = Pixel(bits.ReverseBytes16(uint16(raw)))
				}
				t[raw] = dst.packWire16(dst.PixelFromRGB(src.RGBFromPixel(px)))
			}
			p.lut16to16 = t
		case 32:
			t := new([65536]uint32)
			for raw := 0; raw < 65536; raw++ {
				px := Pixel(raw)
				if src.BigEndian {
					px = Pixel(bits.ReverseBytes16(uint16(raw)))
				}
				t[raw] = dst.packWire32(dst.PixelFromRGB(src.RGBFromPixel(px)))
			}
			p.lut16to32 = t
		}
	case 32:
		if src.Is888() {
			p.src888 = true
			p.srOff = src.wireByteOffset(src.RedShift)
			p.sgOff = src.wireByteOffset(src.GreenShift)
			p.sbOff = src.wireByteOffset(src.BlueShift)
			if dst.Is888() {
				p.dst888 = true
				p.drOff = dst.wireByteOffset(dst.RedShift)
				p.dgOff = dst.wireByteOffset(dst.GreenShift)
				p.dbOff = dst.wireByteOffset(dst.BlueShift)
			}
		}
	}
	actual, _ := pairCache.LoadOrStore(k, p)
	p = actual.(*pairPlan)
	pairLast.Store(p)
	return p
}

// BufferFromBuffer converts a w x h block of src pixels to f. Strides
// are in pixels.
func (f *Format) BufferFromBuffer(dst []byte, src *Format, s []byte, w, h, dstStride, srcStride int) {
	if w <= 0 || h <= 0 {
		return
	}
	dsz, ssz := int(f.BPP)/8, int(src.BPP)/8
	if *f == *src {
		if dstStride == w && srcStride == w {
			copy(dst[:w*h*dsz], s[:w*h*ssz])
			return
		}
		rowBytes := w * dsz
		dStep, sStep := dstStride*dsz, srcStride*ssz
		for y := 0; y < h; y++ {
			copy(dst[y*dStep:y*dStep+rowBytes], s[y*sStep:y*sStep+rowBytes])
		}
		return
	}
	p := getPairPlan(*f, *src)
	dStep, sStep := dstStride*dsz, srcStride*ssz
	switch {
	case p.lut8to8 != nil:
		lut := p.lut8to8
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:y*dStep+w], s[y*sStep:y*sStep+w]
			for x, v := range sr {
				d[x] = lut[v]
			}
		}
	case p.lut8to16 != nil:
		lut := p.lut8to16
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:y*dStep+w*2], s[y*sStep:y*sStep+w]
			for x, v := range sr {
				binary.LittleEndian.PutUint16(d[x*2:], lut[v])
			}
		}
	case p.lut8to32 != nil:
		lut := p.lut8to32
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:y*dStep+w*4], s[y*sStep:y*sStep+w]
			for x, v := range sr {
				binary.LittleEndian.PutUint32(d[x*4:], lut[v])
			}
		}
	case p.lut16to8 != nil:
		lut := p.lut16to8
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:y*dStep+w], s[y*sStep:y*sStep+w*2]
			for x := 0; x < w; x++ {
				d[x] = lut[binary.LittleEndian.Uint16(sr[x*2:])]
			}
		}
	case p.lut16to16 != nil:
		lut := p.lut16to16
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:y*dStep+w*2], s[y*sStep:y*sStep+w*2]
			for x := 0; x < w; x++ {
				binary.LittleEndian.PutUint16(d[x*2:], lut[binary.LittleEndian.Uint16(sr[x*2:])])
			}
		}
	case p.lut16to32 != nil:
		lut := p.lut16to32
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:y*dStep+w*4], s[y*sStep:y*sStep+w*2]
			for x := 0; x < w; x++ {
				binary.LittleEndian.PutUint32(d[x*4:], lut[binary.LittleEndian.Uint16(sr[x*2:])])
			}
		}
	case p.src888 && p.dst888:
		srOff, sgOff, sbOff := p.srOff, p.sgOff, p.sbOff
		drShift, dgShift, dbShift := uint(p.drOff*8), uint(p.dgOff*8), uint(p.dbOff*8)
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:y*dStep+w*4], s[y*sStep:y*sStep+w*4]
			for i := 0; i < w*4; i += 4 {
				r := uint32(sr[i+srOff])
				g := uint32(sr[i+sgOff])
				b := uint32(sr[i+sbOff])
				binary.LittleEndian.PutUint32(d[i:], r<<drShift|g<<dgShift|b<<dbShift)
			}
		}
	case p.src888:
		srOff, sgOff, sbOff := p.srOff, p.sgOff, p.sbOff
		rt, gt, bt := &p.dstLUT.toWireR, &p.dstLUT.toWireG, &p.dstLUT.toWireB
		switch f.BPP {
		case 8:
			for y := 0; y < h; y++ {
				d, sr := dst[y*dStep:y*dStep+w], s[y*sStep:y*sStep+w*4]
				for x := 0; x < w; x++ {
					i := x * 4
					d[x] = byte(rt[sr[i+srOff]] | gt[sr[i+sgOff]] | bt[sr[i+sbOff]])
				}
			}
		case 16:
			for y := 0; y < h; y++ {
				d, sr := dst[y*dStep:y*dStep+w*2], s[y*sStep:y*sStep+w*4]
				for x := 0; x < w; x++ {
					i := x * 4
					binary.LittleEndian.PutUint16(d[x*2:], uint16(rt[sr[i+srOff]]|gt[sr[i+sgOff]]|bt[sr[i+sbOff]]))
				}
			}
		default:
			for y := 0; y < h; y++ {
				d, sr := dst[y*dStep:y*dStep+w*4], s[y*sStep:y*sStep+w*4]
				for i := 0; i < w*4; i += 4 {
					binary.LittleEndian.PutUint32(d[i:], rt[sr[i+srOff]]|gt[sr[i+sgOff]]|bt[sr[i+sbOff]])
				}
			}
		}
	default:
		for y := 0; y < h; y++ {
			d, sr := dst[y*dStep:], s[y*sStep:]
			for x := 0; x < w; x++ {
				f.BufferFromPixel(d[x*dsz:], f.PixelFromRGB(src.RGBFromPixel(src.PixelFromBuffer(sr[x*ssz:]))))
			}
		}
	}
}

// RGBFromBuffer converts a w x h block of f pixels into packed R, G, B
// bytes. stride is the pixel stride of src, as in TigerVNC.
func (f *Format) RGBFromBuffer(dst, src []byte, w, stride, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	l := getFormatLUT(*f)
	sz := int(f.BPP) / 8
	sStep := stride * sz
	dStep := w * 3
	switch {
	case l.is888:
		rOff, gOff, bOff := l.rOff, l.gOff, l.bOff
		for y := 0; y < h; y++ {
			sr := src[y*sStep : y*sStep+w*4]
			d := dst[y*dStep : y*dStep+dStep]
			for x := 0; x < w; x++ {
				si, di := x*4, x*3
				d[di], d[di+1], d[di+2] = sr[si+rOff], sr[si+gOff], sr[si+bOff]
			}
		}
	case l.rgb8 != nil:
		lut := l.rgb8
		for y := 0; y < h; y++ {
			sr := src[y*sStep : y*sStep+w]
			d := dst[y*dStep : y*dStep+dStep]
			for x, v := range sr {
				rgb := lut[v]
				di := x * 3
				d[di], d[di+1], d[di+2] = rgb[0], rgb[1], rgb[2]
			}
		}
	case l.rgb16 != nil:
		lut := l.rgb16
		for y := 0; y < h; y++ {
			sr := src[y*sStep : y*sStep+w*2]
			d := dst[y*dStep : y*dStep+dStep]
			for x := 0; x < w; x++ {
				rgb := lut[binary.LittleEndian.Uint16(sr[x*2:])]
				di := x * 3
				d[di], d[di+1], d[di+2] = rgb[0], rgb[1], rgb[2]
			}
		}
	default:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				i := y*stride + x
				r, g, b := f.RGBFromPixel(f.PixelFromBuffer(src[i*sz:]))
				o := (y*w + x) * 3
				dst[o], dst[o+1], dst[o+2] = r, g, b
			}
		}
	}
}

// BufferFromRGB converts packed R, G, B bytes into a w x h block of f
// pixels with the given pixel stride.
func (f *Format) BufferFromRGB(dst, src []byte, w, stride, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	l := getFormatLUT(*f)
	sz := int(f.BPP) / 8
	dStep := stride * sz
	sStep := w * 3
	if l.is888 {
		rShift, gShift, bShift := uint(l.rOff*8), uint(l.gOff*8), uint(l.bOff*8)
		for y := 0; y < h; y++ {
			d := dst[y*dStep : y*dStep+w*4]
			sr := src[y*sStep : y*sStep+sStep]
			for x := 0; x < w; x++ {
				si := x * 3
				binary.LittleEndian.PutUint32(d[x*4:], uint32(sr[si])<<rShift|uint32(sr[si+1])<<gShift|uint32(sr[si+2])<<bShift)
			}
		}
		return
	}
	rt, gt, bt := &l.toWireR, &l.toWireG, &l.toWireB
	switch f.BPP {
	case 8:
		for y := 0; y < h; y++ {
			d := dst[y*dStep : y*dStep+w]
			sr := src[y*sStep : y*sStep+sStep]
			for x := 0; x < w; x++ {
				si := x * 3
				d[x] = byte(rt[sr[si]] | gt[sr[si+1]] | bt[sr[si+2]])
			}
		}
	case 16:
		for y := 0; y < h; y++ {
			d := dst[y*dStep : y*dStep+w*2]
			sr := src[y*sStep : y*sStep+sStep]
			for x := 0; x < w; x++ {
				si := x * 3
				binary.LittleEndian.PutUint16(d[x*2:], uint16(rt[sr[si]]|gt[sr[si+1]]|bt[sr[si+2]]))
			}
		}
	default:
		for y := 0; y < h; y++ {
			d := dst[y*dStep : y*dStep+w*4]
			sr := src[y*sStep : y*sStep+sStep]
			for x := 0; x < w; x++ {
				si := x * 3
				binary.LittleEndian.PutUint32(d[x*4:], rt[sr[si]]|gt[sr[si+1]]|bt[sr[si+2]])
			}
		}
	}
}
