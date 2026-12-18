// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"bytes"
	"image"
	"testing"
)

func TestCopyNV12(t *testing.T) {
	// A 5x3 picture in pitched planes, as CoreVideo pads rows.
	const w, h, yPitch, uvPitch = 5, 3, 8, 8
	yp := make([]byte, yPitch*h)
	uv := make([]byte, uvPitch*2)
	for y := range h {
		for x := range w {
			yp[y*yPitch+x] = byte(10*y + x)
		}
	}
	for y := range 2 {
		for x := range 3 {
			uv[y*uvPitch+2*x] = byte(100 + 10*y + x)   // Cb
			uv[y*uvPitch+2*x+1] = byte(200 + 10*y + x) // Cr
		}
	}
	dst := &YUV420{Y: make([]byte, 0, 64)}
	keep := &dst.Y[:1][0]
	copyNV12(dst, yp, yPitch, uv, uvPitch, w, h)
	if dst.Width != w || dst.Height != h || dst.YStride != w || dst.CStride != 3 {
		t.Fatalf("geometry %+v", dst)
	}
	if &dst.Y[0] != keep {
		t.Fatalf("Y plane reallocated although large enough")
	}
	if !bytes.Equal(dst.Y, []byte{0, 1, 2, 3, 4, 10, 11, 12, 13, 14, 20, 21, 22, 23, 24}) {
		t.Fatalf("Y = %v", dst.Y)
	}
	if !bytes.Equal(dst.Cb, []byte{100, 101, 102, 110, 111, 112}) || !bytes.Equal(dst.Cr, []byte{200, 201, 202, 210, 211, 212}) {
		t.Fatalf("Cb = %v, Cr = %v", dst.Cb, dst.Cr)
	}
}

func TestNV12Area(t *testing.T) {
	// A 9x7 area at (2, 2) of a 12x10 picture whose Y plane the decoder
	// aligned to 12 rows, in rows of 13 bytes: Y = 16*row+col, Cb and Cr
	// 100 and 200 plus 10*row+col of the chroma sample.
	const pitch, frameH, alignedH = 13, 10, 12
	data := make([]byte, pitch*alignedH+pitch*alignedH/2)
	for y := range alignedH {
		for x := range 12 {
			data[y*pitch+x] = byte(16*y + x)
		}
	}
	uvAt := pitch * alignedH
	for y := range alignedH / 2 {
		for x := range 6 {
			data[uvAt+y*pitch+2*x] = byte(100 + 10*y + x)
			data[uvAt+y*pitch+2*x+1] = byte(200 + 10*y + x)
		}
	}
	vis := image.Rect(2, 2, 11, 9)
	yp, uv, err := nv12Planes(data, pitch, frameH, vis)
	if err != nil {
		t.Fatal(err)
	}
	if len(yp) != pitch*alignedH {
		t.Fatalf("Y plane of %d bytes, want %d", len(yp), pitch*alignedH)
	}
	dst := &YUV420{Y: make([]byte, 0, 256), Cb: make([]byte, 0, 64), Cr: make([]byte, 0, 64)}
	keep := &dst.Y[:1][0]
	copyNV12Area(dst, yp, uv, pitch, vis)
	if dst.Width != 9 || dst.Height != 7 || dst.YStride != 9 || dst.CStride != 5 || len(dst.Cb) != 20 {
		t.Fatalf("geometry %dx%d strides %d, %d, chroma %d", dst.Width, dst.Height, dst.YStride, dst.CStride, len(dst.Cb))
	}
	if &dst.Y[0] != keep {
		t.Fatalf("Y plane reallocated although large enough")
	}
	for y := range 7 {
		for x := range 9 {
			if got, want := dst.Y[y*9+x], byte(16*(y+2)+x+2); got != want {
				t.Fatalf("Y(%d,%d) = %d, want %d", x, y, got, want)
			}
		}
	}
	for y := range 4 {
		for x := range 5 {
			if got, want := dst.Cb[y*5+x], byte(100+10*(y+1)+x+1); got != want {
				t.Fatalf("Cb(%d,%d) = %d, want %d", x, y, got, want)
			}
			if got, want := dst.Cr[y*5+x], byte(200+10*(y+1)+x+1); got != want {
				t.Fatalf("Cr(%d,%d) = %d, want %d", x, y, got, want)
			}
		}
	}
	// Without the aligned rows the planes split at frameH; a buffer too
	// short for vis is refused.
	short := data[:pitch*frameH+pitch*frameH/2]
	if yp, _, err := nv12Planes(short, pitch, frameH, vis); err != nil || len(yp) != pitch*frameH {
		t.Fatalf("unaligned: %d bytes, %v", len(yp), err)
	}
	if _, _, err := nv12Planes(data[:pitch*frameH+pitch*3], pitch, frameH, vis); err == nil {
		t.Fatal("a buffer without the chroma rows vis needs is accepted")
	}
}

// bitWriter builds an RBSP for SPS tests.
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) u(n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>i&1) << (7 - w.n%8)
		w.n++
	}
}

func (w *bitWriter) ue(v uint32) {
	v++
	n := 0
	for x := v; x > 1; x >>= 1 {
		n++
	}
	w.u(n, 0)
	w.u(n+1, v)
}

// sps writes an H.264 SPS with a 1920x1080 picture, a crop and a VUI that
// signals full range or not; high adds High-profile fields with scaling
// lists.
func testSPS(high, signal, full bool) []byte {
	w := &bitWriter{}
	w.u(8, 0x67)
	if high {
		w.u(8, 100)
	} else {
		w.u(8, 66)
	}
	w.u(16, 0x0028)
	w.ue(0)
	if high {
		w.ue(1) // 4:2:0
		w.ue(0)
		w.ue(0)
		w.u(1, 0)
		w.u(1, 1) // seq_scaling_matrix_present_flag
		for i := range 8 {
			if i == 0 {
				w.u(1, 1) // one 4x4 list: deltas 0 then -8 ends it
				w.ue(0)
				w.ue(16) // se(-8): nextScale 0
			} else {
				w.u(1, 0)
			}
		}
	}
	w.ue(0)
	w.ue(1) // pic_order_cnt_type 1
	w.u(1, 0)
	w.ue(1)
	w.ue(2)
	w.ue(2) // two offsets
	w.ue(3)
	w.ue(4)
	w.ue(1)
	w.u(1, 0)
	w.ue(119)
	w.ue(67)
	w.u(1, 1)
	w.u(1, 1)
	w.u(1, 1) // cropping
	w.ue(0)
	w.ue(0)
	w.ue(0)
	w.ue(4)
	w.u(1, 1) // VUI
	w.u(1, 1)
	w.u(8, 255)
	w.u(32, 0x00010001) // Extended_SAR
	w.u(1, 0)
	if !signal {
		w.u(1, 0)
		return w.b
	}
	w.u(1, 1)
	w.u(3, 5)
	if full {
		w.u(1, 1)
	} else {
		w.u(1, 0)
	}
	w.u(1, 0)
	return w.b
}

func TestH264FullRange(t *testing.T) {
	for _, c := range []struct{ high, signal, full bool }{
		{false, true, true}, {false, true, false}, {false, false, false},
		{true, true, true}, {true, true, false},
	} {
		if got := h264FullRange(testSPS(c.high, c.signal, c.full)); got != c.full {
			t.Errorf("%+v: full range %v", c, got)
		}
	}
	if h264FullRange([]byte{0x67}) {
		t.Errorf("truncated SPS reads as full range")
	}
}

// yuvFake is a backend that also gives 4:2:0 pictures, as VideoToolbox.
type yuvFake struct{ fake }

func (f *yuvFake) DecodeYUV(au []byte, dst *YUV420) (bool, error) {
	dst.Width, dst.Height = 2, 2
	return len(au) > 0, nil
}

func TestDecodeYUV(t *testing.T) {
	// A backend without DecodeYUV gives RGBA only.
	withFakes(t, nil, "", "")
	d, err := NewDecoder(H264, Software)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DecodeYUV([]byte{0, 0, 1, 0x65}, &YUV420{}); err != ErrNoYUV {
		t.Fatalf("DecodeYUV on an RGBA backend: %v, want ErrNoYUV", err)
	}
	d.Close()

	var log []string
	openBackend = func(Codec, *GPU) (backend, error) { return &yuvFake{fake{log: &log}}, nil }
	d, err = NewDecoder(H264, Software)
	if err != nil {
		t.Fatal(err)
	}
	var pic YUV420
	if ok, err := d.DecodeYUV([]byte{0, 0, 1, 0x65}, &pic); !ok || err != nil || pic.Width != 2 {
		t.Fatalf("DecodeYUV: %v, %v, %+v", ok, err, pic)
	}
	d.Close()
	if _, err := d.DecodeYUV(nil, &pic); err != errClosed {
		t.Fatalf("after Close: %v", err)
	}
}
