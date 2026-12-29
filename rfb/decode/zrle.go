// Derived from TigerVNC common/rfb/ZRLEDecoder.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright 2009-2022 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"encoding/binary"
	"image"
	"io"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

// ZRLE is the ZRLE encoding (16). It keeps one zlib stream.
type ZRLE struct {
	plain
	zs    zstream
	chunk []byte
}

func (z *ZRLE) Decode(r io.Reader, rect image.Rectangle, pf *pixel.Format, fb *image.RGBA) error {
	if err := check(fb, rect); err != nil {
		return err
	}
	c, err := newZRLEConv(pf)
	if err != nil {
		return err
	}
	n, err := readU32(r)
	if err != nil {
		return err
	}
	z.chunk, err = readChunk(r, int(n), z.chunk)
	if err != nil {
		return err
	}
	data, err := z.zs.inflateAll(z.chunk)
	if err != nil {
		return err
	}
	return zrleTiles(data, c, rect, fb)
}

func zrleTiles(data []byte, c *conv, rect image.Rectangle, fb *image.RGBA) error {
	var pal [128]uint32
	var palB [128][4]byte
	pos := 0
	nData := len(data)
	psz := c.size
	stride := fb.Stride
	pix := fb.Pix

	for ty := rect.Min.Y; ty < rect.Max.Y; ty += 64 {
		th := min(64, rect.Max.Y-ty)
		for tx := rect.Min.X; tx < rect.Max.X; tx += 64 {
			tw := min(64, rect.Max.X-tx)
			t := image.Rect(tx, ty, tx+tw, ty+th)
			area := tw * th
			if pos >= nData {
				return io.ErrUnexpectedEOF
			}
			mode := data[pos]
			pos++
			rle := mode&128 != 0
			palSize := int(mode & 127)
			if palSize > 0 {
				need := palSize * psz
				if pos+need > nData {
					return io.ErrUnexpectedEOF
				}
				for i := 0; i < palSize; i++ {
					u := c.pixelU32(data[pos : pos+psz])
					pal[i] = u
					binary.LittleEndian.PutUint32(palB[i][:], u)
					pos += psz
				}
			}
			if palSize == 1 {
				fill(fb, t, palB[0])
				continue
			}
			baseOff := fb.PixOffset(tx, ty)
			switch {
			case !rle && palSize == 0:
				need := area * psz
				if pos+need > nData {
					return io.ErrUnexpectedEOF
				}
				rowWire := tw * psz
				for y := 0; y < th; y++ {
					o := baseOff + y*stride
					c.convert(data[pos:pos+rowWire], tw, pix[o:o+tw*4])
					pos += rowWire
				}
			case !rle:
				switch {
				case palSize > 16:
					if pos+area > nData {
						return io.ErrUnexpectedEOF
					}
					for y := 0; y < th; y++ {
						row := pix[baseOff+y*stride : baseOff+y*stride+tw*4]
						for x := 0; x < tw; x++ {
							idx := int(data[pos] & 127)
							pos++
							if idx >= palSize {
								return badFmt("bad ZRLE palette index")
							}
							binary.LittleEndian.PutUint32(row[x*4:], pal[idx])
						}
					}
				case palSize > 4:
					rowBytes := (tw + 1) / 2
					if pos+rowBytes*th > nData {
						return io.ErrUnexpectedEOF
					}
					for y := 0; y < th; y++ {
						row := pix[baseOff+y*stride : baseOff+y*stride+tw*4]
						x := 0
						for ; x+1 < tw; x += 2 {
							b := data[pos]
							pos++
							i0, i1 := int(b>>4), int(b&15)
							if i0 >= palSize || i1 >= palSize {
								return badFmt("bad ZRLE palette index")
							}
							binary.LittleEndian.PutUint32(row[x*4:], pal[i0])
							binary.LittleEndian.PutUint32(row[x*4+4:], pal[i1])
						}
						if x < tw {
							i0 := int(data[pos] >> 4)
							pos++
							if i0 >= palSize {
								return badFmt("bad ZRLE palette index")
							}
							binary.LittleEndian.PutUint32(row[x*4:], pal[i0])
						}
					}
				case palSize > 2:
					rowBytes := (tw + 3) / 4
					if pos+rowBytes*th > nData {
						return io.ErrUnexpectedEOF
					}
					for y := 0; y < th; y++ {
						row := pix[baseOff+y*stride : baseOff+y*stride+tw*4]
						var b byte
						nbits := 0
						for x := 0; x < tw; x++ {
							if nbits == 0 {
								b = data[pos]
								pos++
								nbits = 8
							}
							nbits -= 2
							idx := int(b>>nbits) & 3
							if idx >= palSize {
								return badFmt("bad ZRLE palette index")
							}
							binary.LittleEndian.PutUint32(row[x*4:], pal[idx])
						}
					}
				default: // palSize == 2 (1 bpp)
					rowBytes := (tw + 7) / 8
					if pos+rowBytes*th > nData {
						return io.ErrUnexpectedEOF
					}
					p0, p1 := pal[0], pal[1]
					for y := 0; y < th; y++ {
						row := pix[baseOff+y*stride : baseOff+y*stride+tw*4]
						x := 0
						for ; x+8 <= tw; x += 8 {
							b := data[pos]
							pos++
							for k := 0; k < 8; k++ {
								if b&(0x80>>k) != 0 {
									binary.LittleEndian.PutUint32(row[(x+k)*4:], p1)
								} else {
									binary.LittleEndian.PutUint32(row[(x+k)*4:], p0)
								}
							}
						}
						if x < tw {
							b := data[pos]
							pos++
							for k := 0; x+k < tw; k++ {
								if b&(0x80>>k) != 0 {
									binary.LittleEndian.PutUint32(row[(x+k)*4:], p1)
								} else {
									binary.LittleEndian.PutUint32(row[(x+k)*4:], p0)
								}
							}
						}
					}
				}
			default: // RLE (plain or palette)
				x, y := 0, 0
				row := pix[baseOff : baseOff+tw*4]
				for rem := area; rem > 0; {
					var px uint32
					run := 1
					if palSize == 0 {
						if pos+psz > nData {
							return io.ErrUnexpectedEOF
						}
						px = c.pixelU32(data[pos : pos+psz])
						pos += psz
					} else {
						if pos >= nData {
							return io.ErrUnexpectedEOF
						}
						idx := data[pos]
						pos++
						if int(idx&127) >= palSize {
							return badFmt("bad ZRLE palette index")
						}
						px = pal[idx&127]
						if idx&128 == 0 {
							goto emit
						}
					}
					for {
						if pos >= nData {
							return io.ErrUnexpectedEOF
						}
						b := data[pos]
						pos++
						run += int(b)
						if b != 255 {
							break
						}
					}
				emit:
					if run > rem {
						return badFmt("failed to decode ZRLE rectangle")
					}
					rem -= run
					for run > 0 {
						n := min(run, tw-x)
						for end := x + n; x < end; x++ {
							binary.LittleEndian.PutUint32(row[x*4:], px)
						}
						run -= n
						if x == tw {
							x = 0
							y++
							if y < th {
								row = pix[baseOff+y*stride : baseOff+y*stride+tw*4]
							}
						}
					}
				}
			}
		}
	}
	return nil
}
