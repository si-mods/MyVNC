// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"bytes"
	"errors"
	"image"
	"os"
	"strings"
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

func scalarNV12ToRGBA(dst *image.RGBA, yp, uv []byte, pitch int, off image.Point, m yuv) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	for y := range h {
		sy := y + off.Y
		row := yp[sy*pitch:]
		crow := uv[sy/2*pitch:]
		out := dst.Pix[y*dst.Stride:]
		for x := range w {
			sx := x + off.X
			c := sx &^ 1
			r, g, b := m.rgb(row[sx], crow[c], crow[c+1])
			o := out[4*x : 4*x+4 : 4*x+4]
			o[0], o[1], o[2], o[3] = r, g, b, 0xff
		}
	}
}

func fillNV12Pattern(yp, uv []byte, pitch, totalH int) {
	edges := []byte{0, 1, 15, 16, 17, 127, 128, 129, 234, 235, 236, 254, 255}
	var s uint32 = 0x12345678
	next := func(i int) byte {
		s = s*1664525 + 1013904223
		if i%17 == 0 {
			return edges[(int(s>>16)+i)%len(edges)]
		}
		return byte(s >> 24)
	}
	for i := range yp {
		yp[i] = next(i)
	}
	for i := range uv {
		uv[i] = next(i + len(yp))
	}
	_ = pitch
	_ = totalH
}

func TestNV12ToRGBAMatchesScalar(t *testing.T) {
	sizes := []image.Point{
		{1, 1}, {2, 2}, {3, 3}, {5, 7}, {16, 12}, {17, 13}, {128, 72}, {129, 73}, {321, 181},
	}
	offs := []image.Point{
		{0, 0}, {1, 0}, {0, 1}, {1, 1}, {2, 2}, {3, 5},
	}
	combos := []struct{ bt709, full bool }{
		{false, false}, {false, true}, {true, false}, {true, true},
	}
	for _, sz := range sizes {
		for _, off := range offs {
			pitch := ((off.X + sz.X + 15) &^ 15) + 2
			totalH := off.Y + sz.Y + 4
			yp := make([]byte, pitch*totalH)
			uv := make([]byte, pitch*((totalH+1)/2))
			fillNV12Pattern(yp, uv, pitch, totalH)

			got := &image.RGBA{
				Pix:    make([]byte, (sz.Y+1)*(sz.X*4+16)),
				Stride: sz.X*4 + 16,
				Rect:   image.Rect(0, 0, sz.X, sz.Y),
			}
			want := &image.RGBA{
				Pix:    make([]byte, len(got.Pix)),
				Stride: got.Stride,
				Rect:   got.Rect,
			}
			for _, c := range combos {
				m := newYUV(c.bt709, c.full)
				clear(got.Pix)
				clear(want.Pix)
				nv12ToRGBA(got, yp, uv, pitch, off, m)
				scalarNV12ToRGBA(want, yp, uv, pitch, off, m)
				if !bytes.Equal(got.Pix, want.Pix) {
					t.Fatalf("size=%v off=%v bt709=%v full=%v: output differs from scalar reference", sz, off, c.bt709, c.full)
				}
			}
		}
	}
}

func BenchmarkNV12ToRGBA4K(b *testing.B) {
	const w, h = 3840, 2160
	const pitch = w
	yp := make([]byte, pitch*h)
	uv := make([]byte, pitch*(h/2))
	fillNV12Pattern(yp, uv, pitch, h)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	m := newYUV(true, false)
	b.SetBytes(w * h * 4)
	b.ResetTimer()
	for b.Loop() {
		nv12ToRGBA(dst, yp, uv, pitch, image.Point{}, m)
	}
}

func TestCopyNV12Direct(t *testing.T) {
	// Padded odd-sized picture: 5x3, yPitch=8, uvPitch=8.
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
			uv[y*uvPitch+2*x] = byte(100 + 10*y + x)
			uv[y*uvPitch+2*x+1] = byte(200 + 10*y + x)
		}
	}
	dst := &NV12{Y: make([]byte, 0, 64), UV: make([]byte, 0, 64)}
	keepY := &dst.Y[:1][0]
	keepUV := &dst.UV[:1][0]
	copyNV12Direct(dst, yp, yPitch, uv, uvPitch, w, h, true, true)
	if dst.Width != w || dst.Height != h || dst.YStride != w || dst.UVStride != 6 || !dst.BT709 || !dst.FullRange {
		t.Fatalf("metadata/geometry %+v", dst)
	}
	if &dst.Y[0] != keepY || &dst.UV[0] != keepUV {
		t.Fatalf("planes reallocated although large enough")
	}
	if wantY := []byte{0, 1, 2, 3, 4, 10, 11, 12, 13, 14, 20, 21, 22, 23, 24}; !bytes.Equal(dst.Y, wantY) {
		t.Fatalf("Y = %v, want %v", dst.Y, wantY)
	}
	if wantUV := []byte{100, 200, 101, 201, 102, 202, 110, 210, 111, 211, 112, 212}; !bytes.Equal(dst.UV, wantUV) {
		t.Fatalf("UV = %v, want %v", dst.UV, wantUV)
	}

	// Fast path when yPitch == w and uvPitch == (w+1)&^1.
	const fw, fh = 6, 4
	fyp := make([]byte, fw*fh)
	fuv := make([]byte, fw*(fh/2))
	for i := range fyp {
		fyp[i] = byte(i + 1)
	}
	for i := range fuv {
		fuv[i] = byte(200 - i)
	}
	copyNV12Direct(dst, fyp, fw, fuv, fw, fw, fh, false, false)
	if dst.Width != fw || dst.Height != fh || dst.YStride != fw || dst.UVStride != fw || dst.BT709 || dst.FullRange {
		t.Fatalf("fast path metadata %+v", dst)
	}
	if !bytes.Equal(dst.Y, fyp) || !bytes.Equal(dst.UV, fuv) {
		t.Fatalf("fast path data mismatch")
	}

	// Cropped area copy.
	const pitch, alignedH = 13, 12
	area := make([]byte, pitch*alignedH+pitch*alignedH/2)
	for y := range alignedH {
		for x := range 12 {
			area[y*pitch+x] = byte(16*y + x)
		}
	}
	uvAt := pitch * alignedH
	for y := range alignedH / 2 {
		for x := range 6 {
			area[uvAt+y*pitch+2*x] = byte(100 + 10*y + x)
			area[uvAt+y*pitch+2*x+1] = byte(200 + 10*y + x)
		}
	}
	vis := image.Rect(2, 2, 11, 9) // 9x7
	ayp, auv, err := nv12Planes(area, pitch, 10, vis)
	if err != nil {
		t.Fatal(err)
	}
	copyNV12AreaDirect(dst, ayp, auv, pitch, vis, true, false)
	if dst.Width != 9 || dst.Height != 7 || dst.YStride != 9 || dst.UVStride != 10 || !dst.BT709 || dst.FullRange {
		t.Fatalf("area metadata %+v", dst)
	}
	for y := range 7 {
		for x := range 9 {
			if got, want := dst.Y[y*9+x], byte(16*(y+2)+x+2); got != want {
				t.Fatalf("area Y(%d,%d)=%d, want %d", x, y, got, want)
			}
		}
	}
	for y := range 4 {
		for x := range 5 {
			if cb, cr := dst.UV[y*10+2*x], dst.UV[y*10+2*x+1]; cb != byte(100+10*(y+1)+x+1) || cr != byte(200+10*(y+1)+x+1) {
				t.Fatalf("area UV(%d,%d)=(%d,%d)", x, y, cb, cr)
			}
		}
	}
	copyNV12AreaDirect(dst, ayp, auv, pitch, image.Rectangle{}, false, true)
	if dst.Width != 0 || dst.Height != 0 || len(dst.Y) != 0 || len(dst.UV) != 0 {
		t.Fatalf("empty area: %+v", dst)
	}
}

type nv12Fake struct {
	fake
	notNV12 bool
}

func (f *nv12Fake) decodeNV12(au []byte, dst *NV12) (bool, error) {
	*f.log = append(*f.log, "decodeNV12 on "+f.where())
	if f.notNV12 {
		return false, ErrNotNV12
	}
	dst.Width, dst.Height, dst.YStride, dst.UVStride = 4, 2, 4, 4
	dst.BT709, dst.FullRange = true, true
	return len(au) > 0, nil
}

func TestDecodeNV12(t *testing.T) {
	withFakes(t, nil, "", "")
	d, err := NewDecoder(H264, Software)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DecodeNV12([]byte{0, 0, 1, 0x65}, &NV12{}); !errors.Is(err, ErrNoYUV) {
		t.Fatalf("DecodeNV12 on an RGBA backend: %v, want ErrNoYUV", err)
	}
	if _, err := d.DecodeNV12([]byte{0, 0, 1, 0x65}, nil); err == nil {
		t.Fatal("DecodeNV12 with nil dst succeeded")
	}
	d.Close()
	if _, err := d.DecodeNV12(nil, &NV12{}); !errors.Is(err, errClosed) {
		t.Fatalf("after Close: %v", err)
	}

	var log []string
	oldOpen, oldList := openBackend, gpuList
	t.Cleanup(func() { openBackend, gpuList = oldOpen, oldList })
	gpuList = func() []*GPU { return []*GPU{nvidia} }
	openBackend = func(_ Codec, g *GPU) (backend, error) {
		f := &nv12Fake{fake: fake{log: &log}}
		if g != nil {
			f.gpu = g.Name
		} else {
			f.notNV12 = true
		}
		log = append(log, "open "+f.where())
		return f, nil
	}
	d, err = NewDecoder(HEVC, Auto)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var pic NV12
	if ok, err := d.DecodeNV12([]byte{0, 0, 1, 0x26, 0x01}, &pic); !ok || err != nil || pic.Width != 4 || !pic.BT709 || !pic.FullRange {
		t.Fatalf("DecodeNV12: ok=%v err=%v pic=%+v", ok, err, pic)
	}
	// A 4:4:4 SPS in Auto mode moves from 4:2:0-only GPU to software and returns ErrNotNV12.
	pic.Fallback = image.NewRGBA(image.Rect(0, 0, 2, 2))
	if ok, err := d.DecodeNV12(sps444(t), &pic); ok || !errors.Is(err, ErrNotNV12) {
		t.Fatalf("DecodeNV12 4:4:4: ok=%v err=%v, want false, ErrNotNV12", ok, err)
	}
	if pic.Fallback != nil {
		t.Fatalf("DecodeNV12 did not clear stale Fallback before call")
	}
}

func TestNV12ToRGBA(t *testing.T) {
	if got := (*NV12)(nil).ToRGBA(nil); got != nil {
		t.Fatalf("nil NV12 ToRGBA = %v, want nil", got)
	}
	for _, bad := range []*NV12{
		{Width: 0, Height: 4},
		{Width: 4, Height: 0},
		{Width: -1, Height: 4},
		{Width: 4, Height: 2, YStride: 2, UVStride: 4, Y: make([]byte, 8), UV: make([]byte, 4)},
		{Width: 4, Height: 2, YStride: 4, UVStride: 2, Y: make([]byte, 8), UV: make([]byte, 4)},
		{Width: 4, Height: 2, YStride: 4, UVStride: 4, Y: make([]byte, 7), UV: make([]byte, 4)},
		{Width: 4, Height: 2, YStride: 4, UVStride: 4, Y: make([]byte, 8), UV: make([]byte, 3)},
	} {
		if got := bad.ToRGBA(nil); got != nil {
			t.Fatalf("invalid NV12 %+v ToRGBA = %v, want nil", bad, got)
		}
	}

	// Padded odd-sized NV12 (5x3, YStride=7, UVStride=8) across color combos.
	const w, h, yStride, uvStride = 5, 3, 7, 8
	yp := make([]byte, yStride*h)
	uv := make([]byte, uvStride*2)
	fillNV12Pattern(yp, uv, yStride, h)

	n := &NV12{
		Width: w, Height: h,
		YStride: yStride, UVStride: uvStride,
		Y: yp, UV: uv,
	}

	// Nil dst allocates a new image; mismatched dst also allocates a new image;
	// matching dst is reused in-place.
	for _, c := range []struct{ bt709, full bool }{
		{false, false}, {false, true}, {true, false}, {true, true},
	} {
		n.BT709, n.FullRange = c.bt709, c.full
		got := n.ToRGBA(nil)
		if got == nil || got.Rect != image.Rect(0, 0, w, h) {
			t.Fatalf("bt709=%v full=%v: ToRGBA(nil) rect=%v", c.bt709, c.full, got)
		}
		want := image.NewRGBA(image.Rect(0, 0, w, h))
		nv12PlanesToRGBA(want, yp, yStride, uv, uvStride, newYUV(c.bt709, c.full))
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("bt709=%v full=%v: ToRGBA differs from nv12PlanesToRGBA", c.bt709, c.full)
		}

		// Matching dst must be reused without reallocating Pix.
		reused := image.NewRGBA(image.Rect(0, 0, w, h))
		keepPix := &reused.Pix[0]
		gotReuse := n.ToRGBA(reused)
		if gotReuse != reused || &gotReuse.Pix[0] != keepPix {
			t.Fatalf("ToRGBA did not reuse matching dst")
		}
		if !bytes.Equal(gotReuse.Pix, want.Pix) {
			t.Fatalf("reused ToRGBA differs from nv12PlanesToRGBA")
		}

		// Mismatched dst must allocate a fresh image.
		wrong := image.NewRGBA(image.Rect(0, 0, w+1, h))
		gotWrong := n.ToRGBA(wrong)
		if gotWrong == wrong || gotWrong.Rect != image.Rect(0, 0, w, h) || !bytes.Equal(gotWrong.Pix, want.Pix) {
			t.Fatalf("ToRGBA with mismatched dst failed")
		}
	}
}

func TestIsHEVC444(t *testing.T) {
	red420, err := os.ReadFile("testdata/red420.h265")
	if err != nil {
		t.Fatal(err)
	}
	if isHEVC444(red420) {
		t.Fatal("red420.h265 detected as 4:4:4")
	}
	red444, err := os.ReadFile("testdata/red444.h265")
	if err != nil {
		t.Fatal(err)
	}
	if !isHEVC444(red444) {
		t.Fatal("red444.h265 not detected as 4:4:4")
	}
	units444 := split(HEVC, red444)
	if !isHEVC444(units444[0]) {
		t.Fatal("red444 keyframe unit not detected as 4:4:4")
	}
	if len(units444) > 1 && isHEVC444(units444[1]) {
		t.Fatal("P-frame without SPS detected as 4:4:4")
	}
	ard444, err := os.ReadFile("testdata/ard444.h265")
	if err != nil {
		t.Fatal(err)
	}
	if !isHEVC444(ard444) {
		t.Fatal("ard444.h265 not detected as 4:4:4")
	}
}

func extractHEVCSPS(t *testing.T, annexB []byte) []byte {
	t.Helper()
	for i := 0; i+3 < len(annexB); i++ {
		if annexB[i] == 0 && annexB[i+1] == 0 && annexB[i+2] == 1 {
			s := i + 3
			if (annexB[s]>>1)&0x3f == 33 {
				end := nextStartCode(annexB, s)
				return bytes.Clone(annexB[s:end])
			}
		}
	}
	t.Fatal("no HEVC SPS found in clip")
	return nil
}

func TestIsHEVC444BoundsAndVCLStop(t *testing.T) {
	red420, err := os.ReadFile("testdata/red420.h265")
	if err != nil {
		t.Fatal(err)
	}
	red444, err := os.ReadFile("testdata/red444.h265")
	if err != nil {
		t.Fatal(err)
	}
	sps420 := extractHEVCSPS(t, red420)
	sps444NAL := extractHEVCSPS(t, red444)

	// Large IDR payload containing emulation-prevention triplets (00 00 03 01).
	const idrSize = 256 * 1024
	idrPayload := make([]byte, idrSize)
	for i := 0; i+4 <= len(idrPayload); i += 4 {
		idrPayload[i], idrPayload[i+1], idrPayload[i+2], idrPayload[i+3] = 0x00, 0x00, 0x03, 0x01
	}

	// 1. VCL NAL before a 4:4:4 SPS stops scanning immediately with 0 allocations.
	pFrame := make([]byte, 0, 5+idrSize+4+len(sps444NAL))
	pFrame = append(pFrame, 0, 0, 1, 0x02, 0x01) // TRAIL_R (t=1 < 32)
	pFrame = append(pFrame, idrPayload...)
	pFrame = append(pFrame, 0, 0, 0, 1)
	pFrame = append(pFrame, sps444NAL...)
	if isHEVC444(pFrame) {
		t.Fatal("isHEVC444 did not stop at first VCL NAL (P-frame)")
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if isHEVC444(pFrame) {
			t.Fatal("unexpected 4:4:4")
		}
	}); allocs != 0 {
		t.Fatalf("P-frame VCL stop allocated %v times, want 0", allocs)
	}

	// IDR VCL NAL (t=19 < 32) before 4:4:4 SPS also stops scanning.
	idrFirst := append([]byte{0, 0, 1, 0x26, 0x01, 0xaa}, 0, 0, 0, 1)
	idrFirst = append(idrFirst, sps444NAL...)
	if isHEVC444(idrFirst) {
		t.Fatal("isHEVC444 did not stop at first VCL NAL (IDR)")
	}

	// 2. 4:2:0 SPS followed by PPS and 256 KiB IDR slice: SPS slice must be
	// bounded before PPS/IDR so newBits does not allocate/unescape idrPayload.
	au420 := make([]byte, 0, 4+len(sps420)+7+4+2+idrSize)
	au420 = append(au420, 0, 0, 0, 1)
	au420 = append(au420, sps420...)
	au420 = append(au420, 0, 0, 0, 1, 0x44, 0x01, 0xc0) // PPS (t=34)
	au420 = append(au420, 0, 0, 0, 1, 0x26, 0x01)       // IDR (t=19)
	au420 = append(au420, idrPayload...)
	if isHEVC444(au420) {
		t.Fatal("4:2:0 keyframe with trailing IDR detected as 4:4:4")
	}
	res420 := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if isHEVC444(au420) {
				b.Fatal("unexpected 4:4:4")
			}
		}
	})
	if got := res420.AllocedBytesPerOp(); got >= 1024 {
		t.Fatalf("isHEVC444 allocated %d bytes/op on 4:2:0 keyframe, want < 1024 (bounded SPS)", got)
	}

	// 3. 4:4:4 SPS followed by 3-byte start code + 256 KiB IDR slice: returns true
	// and stays bounded.
	au444 := make([]byte, 0, 3+len(sps444NAL)+6+3+2+idrSize)
	au444 = append(au444, 0, 0, 1)
	au444 = append(au444, sps444NAL...)
	au444 = append(au444, 0, 0, 1, 0x44, 0x01, 0xc0)
	au444 = append(au444, 0, 0, 1, 0x26, 0x01)
	au444 = append(au444, idrPayload...)
	if !isHEVC444(au444) {
		t.Fatal("4:4:4 keyframe with trailing IDR not detected")
	}
	res444 := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !isHEVC444(au444) {
				b.Fatal("expected 4:4:4")
			}
		}
	})
	if got := res444.AllocedBytesPerOp(); got >= 1024 {
		t.Fatalf("isHEVC444 allocated %d bytes/op on 4:4:4 keyframe, want < 1024 (bounded SPS)", got)
	}

	// 4. 4:4:4 SPS as the final NAL in au (no trailing start code).
	spsOnly := append([]byte{0, 0, 0, 1}, sps444NAL...)
	if !isHEVC444(spsOnly) {
		t.Fatal("4:4:4 SPS-only unit not detected")
	}
}

type stallNV12Fake struct {
	fake
	stall bool
	calls *int
}

func (f *stallNV12Fake) decodeNV12(au []byte, dst *NV12) (bool, error) {
	*f.calls++
	*f.log = append(*f.log, "decodeNV12 on "+f.where())
	if f.stall {
		return false, nil
	}
	dst.Width, dst.Height, dst.YStride, dst.UVStride = 4, 2, 4, 4
	dst.BT709, dst.FullRange = true, false
	return true, nil
}

func TestDecodeNV12StallFallsBack(t *testing.T) {
	var log []string
	var gpuCalls, cpuCalls int
	gpuStall := true
	oldOpen, oldList := openBackend, gpuList
	t.Cleanup(func() { openBackend, gpuList = oldOpen, oldList })
	gpuList = func() []*GPU { return []*GPU{nvidia} }
	openBackend = func(_ Codec, g *GPU) (backend, error) {
		f := &stallNV12Fake{fake: fake{log: &log}}
		if g != nil {
			f.gpu = g.Name
			f.stall = gpuStall
			f.calls = &gpuCalls
		} else {
			f.calls = &cpuCalls
		}
		log = append(log, "open "+f.where())
		return f, nil
	}

	d, err := NewDecoder(HEVC, Auto)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	slice := []byte{0, 0, 1, 0x26, 0x01} // HEVC IDR slice (picture == true)
	nonPic := []byte{0, 0, 1, 0x40, 0x01}
	var pic NV12

	// Non-picture units returning (false, nil) must not advance the stall counter.
	for range stallUnits + 2 {
		if ok, err := d.DecodeNV12(nonPic, &pic); ok || err != nil {
			t.Fatalf("non-picture DecodeNV12: ok=%v err=%v", ok, err)
		}
	}
	if d.Info().Decoding() != "hardware (NVIDIA)" {
		t.Fatalf("non-picture units triggered fallback: %+v", d.Info())
	}

	// Stall stallUnits-1 times, then produce 1 frame to verify d.empty resets on ok.
	for i := range stallUnits - 1 {
		if ok, err := d.DecodeNV12(slice, &pic); ok || err != nil {
			t.Fatalf("pre-reset stall %d: ok=%v err=%v", i, ok, err)
		}
	}
	d.do(func() { d.b.(*stallNV12Fake).stall = false })
	if ok, err := d.DecodeNV12(slice, &pic); !ok || err != nil {
		t.Fatalf("recovery frame: ok=%v err=%v", ok, err)
	}
	if d.Info().Decoding() != "hardware (NVIDIA)" {
		t.Fatalf("recovery did not stay on GPU: %+v", d.Info())
	}

	// Now stall stallUnits consecutive picture units: the stallUnits-th call must
	// move to software and retry on CPU, returning the decoded picture.
	d.do(func() { d.b.(*stallNV12Fake).stall = true })
	gpuCalls = 0
	for i := range stallUnits {
		ok, err := d.DecodeNV12(slice, &pic)
		wantOK := i == stallUnits-1
		if err != nil || ok != wantOK {
			t.Fatalf("stall %d: ok=%v err=%v, want ok=%v nil", i, ok, err, wantOK)
		}
	}
	if pic.Width != 4 || pic.Height != 2 {
		t.Fatalf("fallback picture size = %dx%d, want 4x2", pic.Width, pic.Height)
	}
	info := d.Info()
	if info.Decoding() != "software" || !strings.Contains(info.Fallback, "no pictures") {
		t.Fatalf("after stall fallback: decoding=%q fallback=%q", info.Decoding(), info.Fallback)
	}
	if gpuCalls != stallUnits || cpuCalls != 1 {
		t.Fatalf("calls gpu=%d cpu=%d, want %d and 1 (log=%v)", gpuCalls, cpuCalls, stallUnits, log)
	}
}
