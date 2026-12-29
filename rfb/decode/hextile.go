// Derived from TigerVNC common/rfb/HextileDecoder.cxx, hextileConstants.h.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright 2014-2022 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"image"
	"io"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

const (
	hextileRaw              = 1
	hextileBgSpecified      = 2
	hextileFgSpecified      = 4
	hextileAnySubrects      = 8
	hextileSubrectsColoured = 16
)

// Hextile is the Hextile encoding (5).
type Hextile struct{ plain }

func (Hextile) Decode(r io.Reader, rect image.Rectangle, pf *pixel.Format, fb *image.RGBA) error {
	if err := check(fb, rect); err != nil {
		return err
	}
	c, err := newConv(pf)
	if err != nil {
		return err
	}
	var bg, fg [4]byte
	bg[3], fg[3] = 0xff, 0xff
	var buf [16 * 16 * 4]byte
	var raw [16 * 16 * 4]byte
	var hdr [1]byte
	readByte := func() (byte, error) {
		if br, ok := r.(io.ByteReader); ok {
			return br.ReadByte()
		}
		_, err := io.ReadFull(r, hdr[:])
		return hdr[0], err
	}
	for ty := rect.Min.Y; ty < rect.Max.Y; ty += 16 {
		th := min(16, rect.Max.Y-ty)
		for tx := rect.Min.X; tx < rect.Max.X; tx += 16 {
			tw := min(16, rect.Max.X-tx)
			t := image.Rect(tx, ty, tx+tw, ty+th)
			tt, err := readByte()
			if err != nil {
				return err
			}
			if tt&hextileRaw != 0 {
				if _, err := c.readNScratch(r, tw*th, buf[:tw*th*4], raw[:0]); err != nil {
					return err
				}
				putRGBA(fb, t, buf[:tw*th*4])
				continue
			}
			if tt&hextileBgSpecified != 0 {
				if bg, err = c.read(r); err != nil {
					return err
				}
			}
			fill(fb, t, bg)
			if tt&hextileFgSpecified != 0 {
				if fg, err = c.read(r); err != nil {
					return err
				}
			}
			if tt&hextileAnySubrects == 0 {
				continue
			}
			n, err := readByte()
			if err != nil {
				return err
			}
			coloured := tt&hextileSubrectsColoured != 0
			subSize := 2
			if coloured {
				subSize += c.size
			}
			need := int(n) * subSize
			var subBuf []byte
			if need <= len(raw) {
				subBuf = raw[:need]
			} else {
				subBuf = make([]byte, need)
			}
			if _, err := io.ReadFull(r, subBuf); err != nil {
				return err
			}
			off := 0
			for i := 0; i < int(n); i++ {
				if coloured {
					c.put(fg[:], subBuf[off:off+c.size])
					off += c.size
				}
				xy, wh := subBuf[off], subBuf[off+1]
				off += 2
				x, y, w, h := int(xy>>4), int(xy&15), int(wh>>4)+1, int(wh&15)+1
				if x+w > 16 || y+h > 16 {
					return badFmt("invalid Hextile coordinates")
				}
				sub := image.Rect(tx+x, ty+y, tx+x+w, ty+y+h)
				if !sub.In(t) {
					// C++ writes past a clipped edge tile; clip instead.
					sub = sub.Intersect(t)
				}
				fill(fb, sub, fg)
			}
		}
	}
	return nil
}
