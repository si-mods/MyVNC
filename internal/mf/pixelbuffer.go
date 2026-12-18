// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"errors"
	"image"
)

// PixelBuffer is one reference to a decoded 4:2:0 picture a decoder left in
// a buffer of its own: on macOS a CVPixelBufferRef in NV12 ('420f' or
// '420v') backed by an IOSurface, which the GPU reads where it is. Width
// and Height are the buffer's (CVPixelBufferGetWidth and Height). Its
// holder releases it with ReleasePixelBuffer.
//
// Fallback is populated when DecodeBuffer decoded a non-4:2:0 picture and
// returned ErrNotNV12, so the caller can display Fallback without
// re-feeding the access unit into Decode.
type PixelBuffer struct {
	Ref              uintptr
	Width, Height    int
	BT709, FullRange bool
	Fallback         *image.RGBA
}

// ErrNoPixelBuffer means the decoder hands its pictures over only in
// memory: only VideoToolbox's decoders give pixel buffers (PixelBuffers).
var ErrNoPixelBuffer = errors.New("mf: this decoder gives no pixel buffers")

// bufferBackend is a backend that also hands pictures over in its buffers.
type bufferBackend interface {
	// DecodeBuffer feeds au and returns its picture's buffer, retained;
	// false when no picture came out.
	DecodeBuffer(au []byte) (PixelBuffer, bool, error)
}

// DecodeBuffer feeds one whole access unit (Annex B) and returns its
// picture where the decoder left it, 4:2:0 as decoded, without a copy: a
// reference the caller owns and releases with ReleasePixelBuffer. The
// decoder reuses a buffer only once nobody holds it. It reports false
// when no picture came out, and ErrNoPixelBuffer where the backend cannot.
// A decoder used so gives no RGBA pictures, and there is no fallback to
// software on a GPU error here: the caller sees the error.
func (d *Decoder) DecodeBuffer(au []byte) (PixelBuffer, bool, error) {
	var b PixelBuffer
	var ok bool
	var err error
	if !d.do(func() {
		bb, can := d.b.(bufferBackend)
		if !can {
			err = ErrNoPixelBuffer
			return
		}
		b, ok, err = bb.DecodeBuffer(au)
	}) {
		return PixelBuffer{}, false, errClosed
	}
	return b, ok, err
}
