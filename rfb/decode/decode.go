// Derived from TigerVNC common/rfb.
// SPDX-License-Identifier: GPL-2.0-or-later

// Package decode implements the RFB rectangle decoders.
package decode

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/pixel"
)

// Encoding numbers.
const (
	EncRaw          = 0
	EncCopyRect     = 1
	EncRRE          = 2
	EncHextile      = 5
	EncTight        = 7
	EncZRLE         = 16
	EncARDHalftone  = 1000
	EncARDGray16    = 1001
	EncARDThousands = 1002
	EncMVS          = 1011
)

// New is NewMode(mf.Auto).
func New() map[int32]pixel.Decoder { return NewMode(mf.Auto) }

// NewMode returns fresh decoder instances keyed by encoding number, H.264
// only where it decodes (H264Available), on the GPU or the CPU as m says.
func NewMode(mode mf.Mode) map[int32]pixel.Decoder {
	m := map[int32]pixel.Decoder{
		EncRaw:          Raw{},
		EncCopyRect:     CopyRect{},
		EncRRE:          RRE{},
		EncHextile:      Hextile{},
		EncTight:        &Tight{},
		EncZRLE:         &ZRLE{},
		EncARDHalftone:  ARDZlib{Format: Halftone},
		EncARDGray16:    ARDZlib{Format: Gray16},
		EncARDThousands: ARDZlib{Format: Thousands},
		EncMVS:          NewMVS(),
	}
	if H264Available() {
		m[EncH264] = &H264{Mode: mode}
	}
	if AV1Available() {
		m[EncAV1] = &AV1{Mode: mode}
	}
	return m
}

var errRect = errors.New("decode: rectangle outside framebuffer")

func check(fb *image.RGBA, r image.Rectangle) error {
	if r.Empty() {
		return nil
	}
	if !r.In(fb.Rect) {
		return errRect
	}
	return nil
}

func fill(fb *image.RGBA, r image.Rectangle, c [4]byte) {
	r = r.Intersect(fb.Rect)
	if r.Empty() {
		return
	}
	rowBytes := r.Dx() * 4
	o0 := fb.PixOffset(r.Min.X, r.Min.Y)
	row0 := fb.Pix[o0 : o0+rowBytes]
	row0[0], row0[1], row0[2], row0[3] = c[0], c[1], c[2], c[3]
	for filled := 4; filled < rowBytes; filled <<= 1 {
		copy(row0[filled:], row0[:filled])
	}
	if r.Dy() == 1 {
		return
	}
	// Contiguous full-width fill: double-copy across rows as well.
	if rowBytes == fb.Stride {
		total := r.Dy() * rowBytes
		area := fb.Pix[o0 : o0+total]
		for filled := rowBytes; filled < total; filled <<= 1 {
			copy(area[filled:], area[:filled])
		}
		return
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		o := fb.PixOffset(r.Min.X, y)
		copy(fb.Pix[o:o+rowBytes], row0)
	}
}

// putRGBA copies a tightly packed w*h RGBA tile into fb at r.
func putRGBA(fb *image.RGBA, r image.Rectangle, buf []byte) {
	w := r.Dx() * 4
	if w == 0 || r.Dy() == 0 {
		return
	}
	if w == fb.Stride {
		o := fb.PixOffset(r.Min.X, r.Min.Y)
		copy(fb.Pix[o:o+w*r.Dy()], buf[:w*r.Dy()])
		return
	}
	for y := 0; y < r.Dy(); y++ {
		o := fb.PixOffset(r.Min.X, r.Min.Y+y)
		copy(fb.Pix[o:o+w], buf[y*w:(y+1)*w])
	}
}

func readU8(r io.Reader) (byte, error) {
	if br, ok := r.(io.ByteReader); ok { // avoids a heap-allocated buffer per byte
		return br.ReadByte()
	}
	var b [1]byte
	_, err := io.ReadFull(r, b[:])
	return b[0], err
}

func readU16(r io.Reader) (int, error) {
	var b [2]byte
	_, err := io.ReadFull(r, b[:])
	return int(b[0])<<8 | int(b[1]), err
}

func readU32(r io.Reader) (uint32, error) {
	var b [4]byte
	_, err := io.ReadFull(r, b[:])
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]), err
}

func badFmt(what string) error { return fmt.Errorf("decode: %s", what) }

// readChunk reads exactly n bytes from r reusing buf when n <= 1 MiB. For
// larger declared lengths it grows only as bytes arrive, so a malformed
// length prefix cannot allocate gigabytes before hitting EOF.
func readChunk(r io.Reader, n int, buf []byte) ([]byte, error) {
	if n < 0 {
		return buf[:0], badFmt("negative length")
	}
	if n <= 1<<20 || n <= cap(buf) {
		if cap(buf) < n {
			buf = make([]byte, n)
		} else {
			buf = buf[:n]
		}
		_, err := io.ReadFull(r, buf)
		return buf, err
	}
	b := bytes.NewBuffer(buf[:0])
	_, err := io.CopyN(b, r, int64(n))
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return b.Bytes(), err
}
