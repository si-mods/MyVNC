// Derived from TigerVNC common/rfb/TightDecoder.cxx, ZRLEDecoder.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2000-2003 Constantin Kaplinsky.  All Rights Reserved.
// Copyright 2004-2005 Cendio AB.
// Copyright 2009-2022 Pierre Ossman for Cendio AB
// Copyright (C) 2011 D. R. Commander.  All Rights Reserved.
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"bytes"
	"compress/flate"
	"errors"
	"io"
)

const zWindow = 32768

// zstream is one zlib stream that continues across rectangles. Each
// rectangle's compressed bytes end on a Z_SYNC_FLUSH boundary, so a fresh
// flate reader primed with the last 32 KiB of output resumes the stream
// exactly (Go's flate reader cannot be re-fed new input once it has seen EOF).
type zstream struct {
	hist    []byte
	started bool
	fr      io.ReadCloser // reused via flate.Resetter; avoids a new decompressor per rect
	src     bytes.Reader
	out     []byte // reusable flat decompression buffer
}

func (z *zstream) reset() { z.hist, z.started = z.hist[:0], false }

func (z *zstream) prepare(chunk []byte) error {
	if !z.started {
		if len(chunk) < 2 || chunk[0]&0x0f != 8 || (uint(chunk[0])<<8|uint(chunk[1]))%31 != 0 || chunk[1]&0x20 != 0 {
			return errors.New("decode: bad zlib header")
		}
		chunk, z.started = chunk[2:], true
	}
	z.src.Reset(chunk)
	if z.fr == nil {
		z.fr = flate.NewReaderDict(&z.src, z.hist)
		return nil
	}
	return z.fr.(flate.Resetter).Reset(&z.src, z.hist)
}

func (z *zstream) pushHist(p []byte) {
	if len(p) >= zWindow {
		if cap(z.hist) < zWindow {
			z.hist = make([]byte, zWindow)
		} else {
			z.hist = z.hist[:zWindow]
		}
		copy(z.hist, p[len(p)-zWindow:])
		return
	}
	z.hist = append(z.hist, p...)
	if len(z.hist) > 2*zWindow {
		copy(z.hist, z.hist[len(z.hist)-zWindow:])
		z.hist = z.hist[:zWindow]
	}
}

// inflateExact decompresses chunk into dst (exact length) and drains any
// trailing sync-flush bytes while keeping the 32 KiB sliding dictionary in step.
func (z *zstream) inflateExact(chunk, dst []byte) error {
	if err := z.prepare(chunk); err != nil {
		return err
	}
	if _, err := io.ReadFull(z.fr, dst); err != nil {
		return err
	}
	z.pushHist(dst)
	var drain [256]byte
	for {
		n, err := z.fr.Read(drain[:])
		if n > 0 {
			z.pushHist(drain[:n])
		}
		if err != nil {
			break
		}
	}
	return nil
}

// inflateAll decompresses the entire Z_SYNC_FLUSH chunk into z.out (reused
// across rectangles) and updates the 32 KiB sliding dictionary in a single pass.
func (z *zstream) inflateAll(chunk []byte) ([]byte, error) {
	if err := z.prepare(chunk); err != nil {
		return nil, err
	}
	out := z.out[:0]
	if cap(out) < 4096 {
		out = make([]byte, 0, max(4096, len(chunk)*4))
	}
	for {
		if len(out) == cap(out) {
			grown := make([]byte, len(out), cap(out)*2)
			copy(grown, out)
			out = grown
		}
		n, err := z.fr.Read(out[len(out):cap(out)])
		out = out[:len(out)+n]
		if err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				break
			}
			z.out = out[:0]
			return nil, err
		}
	}
	z.out = out
	z.pushHist(out)
	return out, nil
}
