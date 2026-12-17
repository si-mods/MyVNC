// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"errors"
	"testing"
)

// bufferFake is a fake backend that also gives pixel buffers.
type bufferFake struct {
	fake
	n uintptr
}

func (f *bufferFake) DecodeBuffer([]byte) (PixelBuffer, bool, error) {
	f.n++
	return PixelBuffer{Ref: f.n, Width: 16, Height: 16}, true, nil
}

// DecodeBuffer hands a backend's buffer over from the decoder's thread,
// and says ErrNoPixelBuffer for a backend without.
func TestDecodeBuffer(t *testing.T) {
	log := withFakes(t, nil, "", "")
	d, err := NewDecoder(H264, Software)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.DecodeBuffer([]byte{0, 0, 1, 0x65}); ok || !errors.Is(err, ErrNoPixelBuffer) {
		t.Fatalf("a backend without pixel buffers: %v, %v", ok, err)
	}
	d.Close()
	if _, _, err := d.DecodeBuffer(nil); !errors.Is(err, errClosed) {
		t.Fatalf("closed: %v", err)
	}
	openBackend = func(Codec, *GPU) (backend, error) { return &bufferFake{fake: fake{log: log}}, nil }
	d, err = NewDecoder(H264, Software)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for i := range 2 {
		b, ok, err := d.DecodeBuffer([]byte{0, 0, 1, 0x65})
		if !ok || err != nil || b.Ref != uintptr(i+1) || b.Width != 16 {
			t.Fatalf("buffer %d: %+v, %v, %v", i, b, ok, err)
		}
	}
	if !PixelBuffers {
		if err := ReadPixelBuffer(PixelBuffer{Ref: 1}, &YUV420{}); !errors.Is(err, ErrNoPixelBuffer) {
			t.Fatalf("ReadPixelBuffer without pixel buffers: %v", err)
		}
	}
}
