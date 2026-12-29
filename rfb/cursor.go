// RFB cursor decoders (XCursor, Cursor, CursorWithAlpha, VMware, ARD).
//
// Derived from TigerVNC common/rfb/CMsgReader.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright 2009-2019 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package rfb

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"io"
	"slices"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

const maxCursorSize = 256

func (c *Client) cursorPos(p image.Point) {
	if ph, ok := c.h.(CursorPosHandler); ok {
		ph.CursorPos(p)
	}
}

// readSetXCursor reads a two-colour cursor: foreground and background
// RGB, then a bitmap and a mask, both 1 bpp.
func (c *Client) readSetXCursor(r image.Rectangle) error {
	w, h := r.Dx(), r.Dy()
	if w > maxCursorSize || h > maxCursorSize {
		return errors.New("rfb: received cursor is too large")
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if w*h > 0 {
		colors := c.rd.bytes(6)
		stride := (w + 7) / 8
		bits := c.rd.bytes(stride * h)
		mask := c.rd.bytes(stride * h)
		if c.rd.err != nil {
			return c.rd.err
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				bit := byte(0x80 >> (x % 8))
				if mask[y*stride+x/8]&bit == 0 {
					continue // transparent; premultiplied zero
				}
				p := img.Pix[(y*w+x)*4:]
				col := colors[3:6]
				if bits[y*stride+x/8]&bit != 0 {
					col = colors[0:3]
				}
				copy(p, col)
				p[3] = 0xff
			}
		}
	}
	c.h.Cursor(img, r.Min)
	return nil
}

func (c *Client) readSetCursor(r image.Rectangle) error {
	w, h := r.Dx(), r.Dy()
	if w > maxCursorSize || h > maxCursorSize {
		return errors.New("rfb: received cursor is too large")
	}
	bpp := int(c.pf.BPP) / 8
	data := c.rd.bytes(w * h * bpp)
	stride := (w + 7) / 8
	mask := c.rd.bytes(stride * h)
	if c.rd.err != nil {
		return c.rd.err
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*w + x
			if mask[y*stride+x/8]&(0x80>>(x%8)) == 0 {
				continue
			}
			p := img.Pix[i*4 : i*4+4]
			p[0], p[1], p[2] = c.pf.RGBFromPixel(c.pf.PixelFromBuffer(data[i*bpp:]))
			p[3] = 0xff
		}
	}
	c.h.Cursor(img, r.Min)
	return nil
}

// cursorPF describes the cursor-with-alpha payload for non-Raw decoders.
// TigerVNC declares (32, 32, LE, 16/8/0) but only ever moves the bytes,
// which are R, G, B, A in memory (SMsgWriter writes them so, and
// CMsgReader hands the buffer to setCursor as RGBA); in Go's decoders,
// which convert by shift, that is red at shift 0.
var cursorPF = pixel.Format{
	BPP: 32, Depth: 32, TrueColor: true,
	RedMax: 255, GreenMax: 255, BlueMax: 255,
	RedShift: 0, GreenShift: 8, BlueShift: 16,
}

func (c *Client) readSetCursorWithAlpha(r image.Rectangle) error {
	w, h := r.Dx(), r.Dy()
	if w > maxCursorSize || h > maxCursorSize {
		return errors.New("rfb: received cursor is too large")
	}
	enc := c.rd.s32()
	if c.rd.err != nil {
		return c.rd.err
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if enc == EncodingRaw {
		c.rd.read(img.Pix)
		if c.rd.err != nil {
			return c.rd.err
		}
	} else {
		// TigerVNC master decodes any encoding here and keeps the
		// alpha byte. Limitation: pixel.Decoder writes opaque pixels, so
		// non-Raw cursors lose their alpha until rfb/decode keeps the
		// fourth byte for Depth 32 formats; servers (TigerVNC included)
		// send Raw.
		dec := c.opt.Decoders[enc]
		if dec == nil {
			return fmt.Errorf("rfb: unknown cursor encoding %d", enc)
		}
		// The decoder's state (zlib streams) may be in use by workers.
		if err := c.flush(); err != nil {
			return err
		}
		if err := dec.Decode(c.rd.r, img.Rect, &cursorPF, img); err != nil {
			return err
		}
	}
	// Wire data is premultiplied, as image.RGBA wants; clamp bad input.
	for i := 0; i < len(img.Pix); i += 4 {
		a := img.Pix[i+3]
		img.Pix[i] = min(img.Pix[i], a)
		img.Pix[i+1] = min(img.Pix[i+1], a)
		img.Pix[i+2] = min(img.Pix[i+2], a)
	}
	c.h.Cursor(img, r.Min)
	return nil
}

// readSetVMwareCursor is TigerVNC's CMsgReader::readSetVMwareCursor:
// type 0 is an AND and an XOR mask in the pixel format, type 1 straight
// (not premultiplied) RGBA.
func (c *Client) readSetVMwareCursor(r image.Rectangle) error {
	w, h := r.Dx(), r.Dy()
	if w > maxCursorSize || h > maxCursorSize {
		return errors.New("rfb: received cursor is too large")
	}
	typ := c.rd.u8()
	c.rd.skip(1)
	if c.rd.err != nil {
		return c.rd.err
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	switch typ {
	case 0:
		bpp := int(c.pf.BPP) / 8
		and := c.rd.bytes(w * h * bpp)
		xor := c.rd.bytes(w * h * bpp)
		if c.rd.err != nil {
			return c.rd.err
		}
		zero := func(b []byte) bool { return !slices.ContainsFunc(b, func(v byte) bool { return v != 0 }) }
		for i := 0; i < w*h; i++ {
			a, x := and[i*bpp:(i+1)*bpp], xor[i*bpp:(i+1)*bpp]
			p := img.Pix[i*4 : i*4+4]
			switch {
			case zero(a): // opaque
				p[0], p[1], p[2] = c.pf.RGBFromPixel(c.pf.PixelFromBuffer(x))
				p[3] = 0xff
			case zero(x): // transparent
			default:
				// Inverted or partly inverted: black, as TigerVNC,
				// which cannot show those either.
				p[3] = 0xff
			}
		}
	case 1:
		c.rd.read(img.Pix)
		if c.rd.err != nil {
			return c.rd.err
		}
		// TigerVNC passes these to setCursor, which takes straight
		// alpha; image.RGBA wants it premultiplied.
		for i := 0; i < len(img.Pix); i += 4 {
			a := uint32(img.Pix[i+3])
			for k := i; k < i+3; k++ {
				img.Pix[k] = uint8(uint32(img.Pix[k]) * a / 255)
			}
		}
	default:
		return errors.New("rfb: unknown cursor type")
	}
	c.h.Cursor(img, r.Min)
	return nil
}

// ardCursor is a cached 1104 shape and its hotspot.
type ardCursor struct {
	img *image.RGBA
	hot image.Point
}

// readARDCursorAlpha reads a cursor store (size > 0; the rectangle is
// hotspot and size) or select (size 0, zero rectangle: the cache knows
// the shape), as desktop sends them.
func (c *Client) readARDCursorAlpha(r image.Rectangle) error {
	id := c.rd.u32()
	size := c.rd.u32()
	if c.rd.err != nil {
		return c.rd.err
	}
	if size == 0 {
		if cur, ok := c.cursorCache[id]; ok {
			c.cursorHits.Add(1)
			c.h.Cursor(cur.img, cur.hot)
		}
		return nil
	}
	w, h := r.Dx(), r.Dy()
	if size > 16<<20 || id < 1000 || w <= 0 || h <= 0 || w > maxCursorSize || h > maxCursorSize {
		c.rd.skip(int64(size))
		return c.rd.err
	}
	compressed := c.rd.bytes(int(size))
	if c.rd.err != nil {
		return c.rd.err
	}

	// BGRX pixels followed by an alpha plane; zlib ending in a sync
	// flush (no stream end), or raw deflate.
	raw := make([]byte, w*h*5)
	ok := false
	if zr, err := zlib.NewReader(bytes.NewReader(compressed)); err == nil {
		_, err = io.ReadFull(zr, raw)
		ok = err == nil
	}
	if !ok {
		_, err := io.ReadFull(flate.NewReader(bytes.NewReader(compressed)), raw)
		ok = err == nil
	}
	if !ok {
		c.h.Cursor(ardFallbackCursor(w, h), r.Min)
		return nil
	}

	// The colour is premultiplied, as image.RGBA wants: in desktop's
	// arrow and I-beam no channel exceeds alpha and the soft white edges
	// are c == a < 255 (#6). Clamp bad input.
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	alpha := raw[w*h*4:]
	for i := 0; i < w*h; i++ {
		a := alpha[i]
		p := img.Pix[i*4 : i*4+4]
		p[0], p[1], p[2], p[3] = min(raw[i*4+2], a), min(raw[i*4+1], a), min(raw[i*4], a), a
	}
	c.cursorCache[id] = ardCursor{img, r.Min}
	c.h.Cursor(img, r.Min)
	return nil
}

func ardFallbackCursor(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			edge := (x == 0 && y < 22) || (y == 0 && x < 14) ||
				(x == y/2 && y < 28) || (x == y/2+1 && y < 28) ||
				(y >= 20 && y <= 23 && x >= 8 && x <= 14) ||
				(x >= 11 && x <= 14 && y >= 22 && y < 36)
			fill := x <= y/2 && y < 22
			if !edge && !fill {
				continue
			}
			p := img.Pix[(y*w+x)*4:]
			if !edge {
				p[0], p[1], p[2] = 255, 255, 255
			}
			p[3] = 255
		}
	}
	return img
}
