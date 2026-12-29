// Derived from TigerVNC common/rfb/RawDecoder.cxx, CopyRectDecoder.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright 2014 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"image"
	"io"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

// Raw is the Raw encoding (0).
type Raw struct{ plain }

func (Raw) Decode(r io.Reader, rect image.Rectangle, pf *pixel.Format, fb *image.RGBA) error {
	if err := check(fb, rect); err != nil {
		return err
	}
	if rect.Empty() {
		return nil
	}
	c, err := newConv(pf)
	if err != nil {
		return err
	}
	w, h := rect.Dx(), rect.Dy()
	if c.fast && c.mode == modeNormal {
		if w*4 == fb.Stride {
			o := fb.PixOffset(rect.Min.X, rect.Min.Y)
			dst := fb.Pix[o : o+w*4*h]
			if _, err := io.ReadFull(r, dst); err != nil {
				return err
			}
			setOpaqueRGBA(dst)
			return nil
		}
		for y := rect.Min.Y; y < rect.Max.Y; y++ {
			o := fb.PixOffset(rect.Min.X, y)
			dst := fb.Pix[o : o+w*4]
			if _, err := io.ReadFull(r, dst); err != nil {
				return err
			}
			setOpaqueRGBA(dst)
		}
		return nil
	}
	var scratch []byte
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		o := fb.PixOffset(rect.Min.X, y)
		scratch, err = c.readNScratch(r, w, fb.Pix[o:o+w*4], scratch)
		if err != nil {
			return err
		}
	}
	return nil
}

// CopyRect is the CopyRect encoding (1).
type CopyRect struct{ plain }

func (CopyRect) Decode(r io.Reader, rect image.Rectangle, _ *pixel.Format, fb *image.RGBA) error {
	sx, err := readU16(r)
	if err != nil {
		return err
	}
	sy, err := readU16(r)
	if err != nil {
		return err
	}
	src := rect.Sub(rect.Min).Add(image.Pt(sx, sy))
	if err := check(fb, rect); err != nil {
		return err
	}
	if err := check(fb, src); err != nil {
		return err
	}
	w := rect.Dx() * 4
	tmp := make([]byte, w*rect.Dy())
	for y := 0; y < rect.Dy(); y++ {
		o := fb.PixOffset(src.Min.X, src.Min.Y+y)
		copy(tmp[y*w:], fb.Pix[o:o+w])
	}
	putRGBA(fb, rect, tmp)
	return nil
}
