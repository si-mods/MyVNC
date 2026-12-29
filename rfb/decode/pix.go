// Derived from TigerVNC common/rfb/PixelFormat.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright (C) 2011 D. R. Commander.  All Rights Reserved.
// Copyright 2009-2022 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"encoding/binary"
	"errors"
	"io"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

type convMode int

const (
	modeNormal convMode = iota
	modeRGB             // Tight 24-bit TPIXEL: R, G, B bytes
	modeCLow            // ZRLE CPIXEL, 3 bytes in the low memory bytes
	modeCHigh           // ZRLE CPIXEL, 3 bytes in the high memory bytes
)

// conv converts wire pixels to RGBA.
type conv struct {
	pf   *pixel.Format
	mode convMode
	size int // bytes per wire pixel
	fast bool
	// alphaShift is the bit shift of the byte outside R/G/B for Depth-32
	// formats (CursorWithAlpha), else -1: pixels are opaque.
	alphaShift int
}

func newConv(pf *pixel.Format) (*conv, error) {
	if !pf.TrueColor {
		return nil, errors.New("decode: colour-map pixel formats are not supported")
	}
	if pf.BPP != 8 && pf.BPP != 16 && pf.BPP != 32 {
		return nil, errors.New("decode: unsupported bits per pixel")
	}
	if pf.RedMax == 0 || pf.GreenMax == 0 || pf.BlueMax == 0 {
		return nil, errors.New("decode: bad colour maximum")
	}
	c := &conv{pf: pf, size: int(pf.BPP) / 8, fast: *pf == pixel.RGBA, alphaShift: -1}
	if pf.BPP == 32 && pf.Depth == 32 {
		for _, s := range [4]uint8{0, 8, 16, 24} {
			if s != pf.RedShift && s != pf.GreenShift && s != pf.BlueShift {
				c.alphaShift = int(s)
			}
		}
	}
	return c, nil
}

// newTightConv returns the converter for Tight pixels (TPIXEL).
func newTightConv(pf *pixel.Format) (*conv, error) {
	c, err := newConv(pf)
	if err == nil && pf.Is888() { // TigerVNC: TPIXEL only when is888(), byte-aligned shifts
		c.mode, c.size = modeRGB, 3
	}
	return c, err
}

// newZRLEConv returns the converter for ZRLE pixels (CPIXEL).
func newZRLEConv(pf *pixel.Format) (*conv, error) {
	c, err := newConv(pf)
	if err != nil || pf.BPP != 32 || pf.Depth > 24 {
		return c, err
	}
	max := uint32(pf.RedMax)<<pf.RedShift | uint32(pf.GreenMax)<<pf.GreenShift | uint32(pf.BlueMax)<<pf.BlueShift
	ls3 := max < 1<<24
	ms3 := max&0xff == 0
	switch {
	case (ls3 && !pf.BigEndian) || (ms3 && pf.BigEndian):
		c.mode, c.size = modeCLow, 3
	case (ls3 && pf.BigEndian) || (ms3 && !pf.BigEndian):
		c.mode, c.size = modeCHigh, 3
	}
	return c, nil
}

// put converts one wire pixel src into 4 RGBA bytes in dst.
func (c *conv) put(dst, src []byte) {
	dst[3] = 0xff
	switch c.mode {
	case modeRGB:
		dst[0], dst[1], dst[2] = src[0], src[1], src[2]
		return
	case modeCLow:
		if c.fast {
			dst[0], dst[1], dst[2] = src[0], src[1], src[2]
			return
		}
		var tmp [4]byte
		tmp[0], tmp[1], tmp[2] = src[0], src[1], src[2]
		src = tmp[:]
	case modeCHigh:
		var tmp [4]byte
		tmp[1], tmp[2], tmp[3] = src[0], src[1], src[2]
		src = tmp[:]
	}
	if c.fast {
		dst[0], dst[1], dst[2] = src[0], src[1], src[2]
		return
	}
	pf := c.pf
	v := pf.PixelFromBuffer(src)
	dst[0], dst[1], dst[2] = pf.RGBFromPixel(v)
	if c.alphaShift >= 0 {
		dst[3] = byte(v >> c.alphaShift)
	}
}

// pixelU32 converts one wire pixel src into a little-endian RGBA uint32.
func (c *conv) pixelU32(src []byte) uint32 {
	if c.mode == modeRGB || (c.fast && (c.mode == modeNormal || c.mode == modeCLow)) {
		return uint32(src[0]) | uint32(src[1])<<8 | uint32(src[2])<<16 | 0xff000000
	}
	var px [4]byte
	c.put(px[:], src)
	return binary.LittleEndian.Uint32(px[:])
}

// read reads one pixel from r.
func (c *conv) read(r io.Reader) (px [4]byte, err error) {
	var b [4]byte
	if _, err = io.ReadFull(r, b[:c.size]); err != nil {
		return
	}
	c.put(px[:], b[:c.size])
	return
}

// readN reads n pixels into out (4*n bytes).
func (c *conv) readN(r io.Reader, n int, out []byte) error {
	if c.fast && c.mode == modeNormal {
		if _, err := io.ReadFull(r, out[:n*4]); err != nil {
			return err
		}
		setOpaqueRGBA(out[:n*4])
		return nil
	}
	raw := make([]byte, n*c.size)
	if _, err := io.ReadFull(r, raw); err != nil {
		return err
	}
	c.convert(raw, n, out)
	return nil
}

// readNScratch reads n pixels into out reusing scratch to avoid heap allocations.
func (c *conv) readNScratch(r io.Reader, n int, out, scratch []byte) ([]byte, error) {
	if c.fast && c.mode == modeNormal {
		if _, err := io.ReadFull(r, out[:n*4]); err != nil {
			return scratch, err
		}
		setOpaqueRGBA(out[:n*4])
		return scratch, nil
	}
	need := n * c.size
	if cap(scratch) < need {
		scratch = make([]byte, need)
	} else {
		scratch = scratch[:need]
	}
	if _, err := io.ReadFull(r, scratch); err != nil {
		return scratch, err
	}
	c.convert(scratch, n, out)
	return scratch, nil
}

// setOpaqueRGBA sets every 4th byte (alpha) of pix to 0xff, processing 2 pixels
// per 64-bit word.
func setOpaqueRGBA(pix []byte) {
	const alphaMask64 = uint64(0xff000000ff000000)
	n := len(pix)
	i := 0
	for ; i+8 <= n; i += 8 {
		v := binary.LittleEndian.Uint64(pix[i:])
		binary.LittleEndian.PutUint64(pix[i:], v|alphaMask64)
	}
	for ; i+4 <= n; i += 4 {
		pix[i+3] = 0xff
	}
}

func (c *conv) convert(raw []byte, n int, out []byte) {
	if n == 0 {
		return
	}
	if c.fast && c.mode == modeNormal {
		copy(out[:n*4], raw[:n*4])
		setOpaqueRGBA(out[:n*4])
		return
	}
	if c.mode == modeRGB || (c.fast && c.mode == modeCLow) {
		_ = raw[n*3-1]
		_ = out[n*4-1]
		si, di := 0, 0
		for i := 0; i < n; i++ {
			v := uint32(raw[si]) | uint32(raw[si+1])<<8 | uint32(raw[si+2])<<16 | 0xff000000
			binary.LittleEndian.PutUint32(out[di:], v)
			si += 3
			di += 4
		}
		return
	}
	for i := 0; i < n; i++ {
		c.put(out[i*4:i*4+4], raw[i*c.size:(i+1)*c.size])
	}
}

// quantize mimics bufferFromRGB followed by rgbFromBuffer.
func (c *conv) quantize(p []byte) {
	if c.mode == modeRGB || c.fast {
		return
	}
	pf := c.pf
	for i, m := range [3]uint16{pf.RedMax, pf.GreenMax, pf.BlueMax} {
		d := (uint32(p[i])*uint32(m) + 128) / 255
		p[i] = byte(d * 255 / uint32(m))
	}
}
