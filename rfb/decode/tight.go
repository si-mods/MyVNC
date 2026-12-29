// Derived from TigerVNC common/rfb/TightDecoder.cxx, TightConstants.h.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2000-2003 Constantin Kaplinsky.  All Rights Reserved.
// Copyright 2004-2005 Cendio AB.
// Copyright 2009-2022 Pierre Ossman for Cendio AB
// Copyright (C) 2011 D. R. Commander.  All Rights Reserved.
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/draw"
	"image/jpeg"
	"io"
	"sync"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

const (
	tightExplicitFilter = 0x04
	tightFill           = 0x08
	tightJpeg           = 0x09
	tightMaxSubenc      = 0x09
	tightFilterCopy     = 0x00
	tightFilterPalette  = 0x01
	tightFilterGradient = 0x02
	tightMinToCompress  = 12
	tightMaxWidth       = 2048
)

var tightBufPool = sync.Pool{
	New: func() any { return new([]byte) },
}

func getPooledBytes(n int) (*[]byte, []byte) {
	bp := tightBufPool.Get().(*[]byte)
	b := *bp
	if cap(b) < n {
		b = make([]byte, n)
	} else {
		b = b[:n]
	}
	return bp, b
}

func putPooledBytes(bp *[]byte, b []byte) {
	if cap(b) <= 4<<20 {
		*bp = b[:0]
		tightBufPool.Put(bp)
	}
}

// Tight is the Tight encoding (7). It keeps four zlib streams.
type Tight struct {
	plain
	zs [4]zstream
}

func readCompact(r io.Reader) (int, error) {
	b, err := readU8(r)
	if err != nil {
		return 0, err
	}
	n := int(b & 0x7f)
	if b&0x80 != 0 {
		if b, err = readU8(r); err != nil {
			return 0, err
		}
		n |= int(b&0x7f) << 7
		if b&0x80 != 0 {
			if b, err = readU8(r); err != nil {
				return 0, err
			}
			n |= int(b) << 14
		}
	}
	return n, nil
}

func (t *Tight) Decode(r io.Reader, rect image.Rectangle, pf *pixel.Format, fb *image.RGBA) error {
	if err := check(fb, rect); err != nil {
		return err
	}
	c, err := newTightConv(pf)
	if err != nil {
		return err
	}
	ctl, err := readU8(r)
	if err != nil {
		return err
	}
	for i := range t.zs {
		if ctl&(1<<i) != 0 {
			t.zs[i].reset()
		}
	}
	comp := ctl >> 4
	if comp > tightMaxSubenc {
		return badFmt("bad Tight subencoding")
	}
	if comp == tightFill {
		px, err := c.read(r)
		if err != nil {
			return err
		}
		fill(fb, rect, px)
		return nil
	}
	if rect.Dx() > tightMaxWidth {
		return badFmt("too large Tight rectangle")
	}
	if comp == tightJpeg {
		n, err := readCompact(r)
		if err != nil {
			return err
		}
		bp, data := getPooledBytes(0)
		data, err = readChunk(r, n, data)
		defer func() { putPooledBytes(bp, data) }()
		if err != nil {
			return err
		}
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			return err
		}
		if img.Bounds().Dx() != rect.Dx() || img.Bounds().Dy() != rect.Dy() {
			return badFmt("Tight JPEG size mismatch")
		}
		if ycc, ok := img.(*image.YCbCr); ok && blitYCbCr(fb, rect, ycc) {
			return nil
		}
		draw.Draw(fb, rect, img, img.Bounds().Min, draw.Src)
		return nil
	}

	var pal [256]uint32
	palSize := 0
	gradient := false
	if comp&tightExplicitFilter != 0 {
		f, err := readU8(r)
		if err != nil {
			return err
		}
		switch f {
		case tightFilterPalette:
			b, err := readU8(r)
			if err != nil {
				return err
			}
			palSize = int(b) + 1
			var pbuf [256 * 4]byte
			rawPal := pbuf[:palSize*c.size]
			if _, err := io.ReadFull(r, rawPal); err != nil {
				return err
			}
			for i := 0; i < palSize; i++ {
				pal[i] = c.pixelU32(rawPal[i*c.size : (i+1)*c.size])
			}
		case tightFilterGradient:
			if pf.BPP == 8 {
				return badFmt("gradient filter with 8 bpp")
			}
			gradient = true
		case tightFilterCopy:
		default:
			return badFmt("invalid Tight filter")
		}
	}

	w, h := rect.Dx(), rect.Dy()
	var rowSize int
	switch {
	case palSize == 0:
		rowSize = w * c.size
	case palSize <= 2:
		rowSize = (w + 7) / 8
	default:
		rowSize = w
	}
	dataLen := rowSize * h
	dataBP, data := getPooledBytes(dataLen)
	defer putPooledBytes(dataBP, data)
	if dataLen < tightMinToCompress {
		if _, err := io.ReadFull(r, data); err != nil {
			return err
		}
	} else {
		n, err := readCompact(r)
		if err != nil {
			return err
		}
		chunkBP, chunk := getPooledBytes(0)
		chunk, rerr := readChunk(r, n, chunk)
		if rerr != nil {
			putPooledBytes(chunkBP, chunk)
			return rerr
		}
		err = t.zs[comp&3].inflateExact(chunk, data)
		putPooledBytes(chunkBP, chunk)
		if err != nil {
			return badFmt("failed to decode Tight rectangle: " + err.Error())
		}
	}

	baseOff := fb.PixOffset(rect.Min.X, rect.Min.Y)
	stride := fb.Stride
	pix := fb.Pix
	switch {
	case palSize == 0 && gradient:
		c.gradientToFB(data, w, h, pix, baseOff, stride)
	case palSize == 0:
		for y := 0; y < h; y++ {
			o := baseOff + y*stride
			c.convert(data[y*rowSize:(y+1)*rowSize], w, pix[o:o+w*4])
		}
	case palSize <= 2:
		p0, p1 := pal[0], pal[1]
		for y := 0; y < h; y++ {
			row := pix[baseOff+y*stride : baseOff+y*stride+w*4]
			srow := data[y*rowSize:]
			x := 0
			for ; x+8 <= w; x += 8 {
				b := srow[x>>3]
				for k := 0; k < 8; k++ {
					if b&(0x80>>k) != 0 {
						binary.LittleEndian.PutUint32(row[(x+k)*4:], p1)
					} else {
						binary.LittleEndian.PutUint32(row[(x+k)*4:], p0)
					}
				}
			}
			if x < w {
				b := srow[x>>3]
				for k := 0; x+k < w; k++ {
					if b&(0x80>>k) != 0 {
						binary.LittleEndian.PutUint32(row[(x+k)*4:], p1)
					} else {
						binary.LittleEndian.PutUint32(row[(x+k)*4:], p0)
					}
				}
			}
		}
	default:
		for y := 0; y < h; y++ {
			row := pix[baseOff+y*stride : baseOff+y*stride+w*4]
			srow := data[y*w : (y+1)*w]
			for x, idx := range srow {
				binary.LittleEndian.PutUint32(row[x*4:], pal[idx])
			}
		}
	}
	return nil
}

// blitYCbCr converts standard JPEG YCbCr subsamplings directly into fb at rect.
func blitYCbCr(fb *image.RGBA, rect image.Rectangle, src *image.YCbCr) bool {
	if src.Rect.Min != (image.Point{}) {
		return false
	}
	var xShift, yShift uint
	switch src.SubsampleRatio {
	case image.YCbCrSubsampleRatio444:
		xShift, yShift = 0, 0
	case image.YCbCrSubsampleRatio422:
		xShift, yShift = 1, 0
	case image.YCbCrSubsampleRatio420:
		xShift, yShift = 1, 1
	case image.YCbCrSubsampleRatio440:
		xShift, yShift = 0, 1
	default:
		return false
	}
	w, h := rect.Dx(), rect.Dy()
	yPix, cbPix, crPix := src.Y, src.Cb, src.Cr
	yStride, cStride := src.YStride, src.CStride
	baseOff := fb.PixOffset(rect.Min.X, rect.Min.Y)
	dStride := fb.Stride
	dp := fb.Pix
	for y := 0; y < h; y++ {
		yRow := yPix[y*yStride : y*yStride+w]
		cOff := (y >> yShift) * cStride
		cbRow := cbPix[cOff:]
		crRow := crPix[cOff:]
		dRow := dp[baseOff+y*dStride : baseOff+y*dStride+w*4]
		for x := 0; x < w; x++ {
			cx := x >> xShift
			yy1 := int32(yRow[x]) * 0x10101
			cb1 := int32(cbRow[cx]) - 128
			cr1 := int32(crRow[cx]) - 128
			r := yy1 + 91881*cr1
			if uint32(r)&0xff000000 == 0 {
				r >>= 16
			} else {
				r = ^(r >> 31) & 0xff
			}
			g := yy1 - 22554*cb1 - 46802*cr1
			if uint32(g)&0xff000000 == 0 {
				g >>= 16
			} else {
				g = ^(g >> 31) & 0xff
			}
			b := yy1 + 116130*cb1
			if uint32(b)&0xff000000 == 0 {
				b >>= 16
			} else {
				b = ^(b >> 31) & 0xff
			}
			binary.LittleEndian.PutUint32(dRow[x*4:], uint32(r)|uint32(g)<<8|uint32(b)<<16|0xff000000)
		}
	}
	return true
}

func (c *conv) gradientToFB(in []byte, w, h int, pix []byte, baseOff, stride int) {
	prev := make([]int, (w+1)*3)
	cur := make([]int, (w+1)*3)
	var px [4]byte
	var est [3]int
	for y := 0; y < h; y++ {
		dRow := pix[baseOff+y*stride : baseOff+y*stride+w*4]
		for x := 0; x < w; x++ {
			c.put(px[:], in[(y*w+x)*c.size:(y*w+x+1)*c.size])
			for k := 0; k < 3; k++ {
				if x == 0 {
					est[k] = prev[k]
				} else {
					est[k] = min(max(prev[x*3+k]+cur[(x-1)*3+k]-prev[(x-1)*3+k], 0), 255)
				}
				px[k] += byte(est[k])
				cur[x*3+k] = int(px[k])
			}
			o := dRow[x*4 : x*4+4]
			o[0], o[1], o[2], o[3] = px[0], px[1], px[2], 0xff
			c.quantize(o)
		}
		prev, cur = cur, prev
	}
}
