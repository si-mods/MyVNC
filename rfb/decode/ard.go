// Derived from TigerVNC common/rfb/ARDZlibDecoder.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"sync"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

// ARDFormat selects the pixel layout of an ARD zlib rectangle.
type ARDFormat int

const (
	Halftone  ARDFormat = iota // 1 bit per pixel, MSB first, rows padded to bytes
	Gray16                     // 4 bit gray, high nibble first, rows padded to bytes
	Thousands                  // 16 bpp big-endian RGB555
)

const ardMaxCompressed = 64 << 20

var (
	// ard555LUT maps little-endian raw bytes of a big-endian RGB555 pixel
	// directly to a little-endian RGBA uint32 (zero shifts/divisions per pixel).
	ard555LUT      [65536]uint32
	ardGray16LUT   [256][2]uint32
	ardHalftoneLUT [256][8]uint32
	ardZlibPool    sync.Pool
)

func init() {
	for raw := 0; raw < 65536; raw++ {
		// Wire bytes are big-endian: byte0 = raw&0xff, byte1 = raw>>8.
		p := uint32(raw&0xff)<<8 | uint32(raw>>8)
		r := (p >> 10 & 31) * 255 / 31
		g := (p >> 5 & 31) * 255 / 31
		b := (p & 31) * 255 / 31
		ard555LUT[raw] = r | g<<8 | b<<16 | 0xff000000
	}
	for b := 0; b < 256; b++ {
		hi := uint32((b >> 4) * 17)
		lo := uint32((b & 15) * 17)
		ardGray16LUT[b][0] = hi | hi<<8 | hi<<16 | 0xff000000
		ardGray16LUT[b][1] = lo | lo<<8 | lo<<16 | 0xff000000
		for k := 0; k < 8; k++ {
			if b&(0x80>>k) != 0 {
				ardHalftoneLUT[b][k] = 0xffffffff
			} else {
				ardHalftoneLUT[b][k] = 0xff000000
			}
		}
	}
}

// ARDZlib decodes the ARD Halftone (1000), Gray16 (1001) and Thousands
// (1002) encodings: a u32 length followed by one independent zlib stream.
type ARDZlib struct{ Format ARDFormat }

func (d ARDZlib) Decode(r io.Reader, rect image.Rectangle, _ *pixel.Format, fb *image.RGBA) error {
	if err := check(fb, rect); err != nil {
		return err
	}
	n, err := readU32(r)
	if err != nil {
		return err
	}
	if n == 0 || n > ardMaxCompressed {
		return badFmt("ARD zlib invalid compressed length")
	}
	chunkBP, chunk := getPooledBytes(0)
	chunk, err = readChunk(r, int(n), chunk)
	defer func() { putPooledBytes(chunkBP, chunk) }()
	if err != nil {
		return err
	}
	w, h := rect.Dx(), rect.Dy()
	var rowBytes int
	switch d.Format {
	case Halftone:
		rowBytes = (w + 7) / 8
	case Gray16:
		rowBytes = (w + 1) / 2
	default:
		rowBytes = w * 2
	}
	if w*h == 0 {
		return badFmt("ARD zlib invalid rectangle")
	}
	dataBP, data := getPooledBytes(rowBytes * h)
	defer putPooledBytes(dataBP, data)

	var br bytes.Reader
	br.Reset(chunk)
	var zr io.ReadCloser
	if pooled := ardZlibPool.Get(); pooled != nil {
		zr = pooled.(io.ReadCloser)
		if err = zr.(zlib.Resetter).Reset(&br, nil); err != nil {
			ardZlibPool.Put(zr)
			return err
		}
	} else {
		zr, err = zlib.NewReader(&br)
		if err != nil {
			return err
		}
	}
	defer ardZlibPool.Put(zr)

	if _, err := io.ReadFull(zr, data); err != nil {
		return badFmt("ARD zlib decompression failed")
	}
	var extra [1]byte
	if k, _ := zr.Read(extra[:]); k != 0 {
		return errors.New("decode: ARD zlib decompression failed")
	}

	baseOff := fb.PixOffset(rect.Min.X, rect.Min.Y)
	stride := fb.Stride
	pix := fb.Pix
	switch d.Format {
	case Halftone:
		for y := 0; y < h; y++ {
			srow := data[y*rowBytes:]
			drow := pix[baseOff+y*stride : baseOff+y*stride+w*4]
			x := 0
			for ; x+8 <= w; x += 8 {
				px8 := &ardHalftoneLUT[srow[x>>3]]
				binary.LittleEndian.PutUint32(drow[x*4:], px8[0])
				binary.LittleEndian.PutUint32(drow[x*4+4:], px8[1])
				binary.LittleEndian.PutUint32(drow[x*4+8:], px8[2])
				binary.LittleEndian.PutUint32(drow[x*4+12:], px8[3])
				binary.LittleEndian.PutUint32(drow[x*4+16:], px8[4])
				binary.LittleEndian.PutUint32(drow[x*4+20:], px8[5])
				binary.LittleEndian.PutUint32(drow[x*4+24:], px8[6])
				binary.LittleEndian.PutUint32(drow[x*4+28:], px8[7])
			}
			if x < w {
				px8 := &ardHalftoneLUT[srow[x>>3]]
				for k := 0; x+k < w; k++ {
					binary.LittleEndian.PutUint32(drow[(x+k)*4:], px8[k])
				}
			}
		}
	case Gray16:
		for y := 0; y < h; y++ {
			srow := data[y*rowBytes:]
			drow := pix[baseOff+y*stride : baseOff+y*stride+w*4]
			x := 0
			for ; x+2 <= w; x += 2 {
				px2 := ardGray16LUT[srow[x>>1]]
				binary.LittleEndian.PutUint32(drow[x*4:], px2[0])
				binary.LittleEndian.PutUint32(drow[x*4+4:], px2[1])
			}
			if x < w {
				binary.LittleEndian.PutUint32(drow[x*4:], ardGray16LUT[srow[x>>1]][0])
			}
		}
	default: // Thousands (16bpp big-endian RGB555)
		for y := 0; y < h; y++ {
			srow := data[y*rowBytes : y*rowBytes+w*2]
			drow := pix[baseOff+y*stride : baseOff+y*stride+w*4]
			for x := 0; x < w; x++ {
				binary.LittleEndian.PutUint32(drow[x*4:], ard555LUT[binary.LittleEndian.Uint16(srow[x*2:])])
			}
		}
	}
	return nil
}
