// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"image"
	"math/rand/v2"
	"testing"
)

// fakeH264 stands in for a platform H.264 decoder: each Decode hands out the
// next queued picture, copied into the caller's planes as a real one does.
type fakeH264 struct {
	pics     []*YUV420
	err      error
	scribble bool // a failing Decode overwrites the caller's luma first
	decoded  int
	closed   bool
}

func (f *fakeH264) Decode(au []byte, pic *YUV420) (bool, error) {
	f.decoded++
	if f.err != nil {
		if f.scribble {
			for i := range pic.Y {
				pic.Y[i] = 0xEE
			}
		}
		return false, f.err
	}
	if len(f.pics) == 0 {
		return false, nil
	}
	p := f.pics[0]
	f.pics = f.pics[1:]
	pic.Width, pic.Height, pic.YStride, pic.CStride = p.Width, p.Height, p.YStride, p.CStride
	pic.Y = append(pic.Y[:0], p.Y...)
	pic.Cb = append(pic.Cb[:0], p.Cb...)
	pic.Cr = append(pic.Cr[:0], p.Cr...)
	return true, nil
}

func (f *fakeH264) Close() { f.closed = true }

// yuv444 is a test source frame: three full-size planes.
type yuv444 struct {
	w, h    int
	y, u, v []byte
}

func randomYUV444(w, h int, seed uint64) *yuv444 {
	r := rand.New(rand.NewPCG(seed, 1))
	f := &yuv444{w: w, h: h, y: make([]byte, w*h), u: make([]byte, w*h), v: make([]byte, w*h)}
	for _, p := range [][]byte{f.y, f.u, f.v} {
		for i := range p {
			p[i] = byte(r.IntN(256))
		}
	}
	return f
}

func newPic(w, h int) *YUV420 {
	cw, ch := (w+1)/2, (h+1)/2
	return &YUV420{Width: w, Height: h, YStride: w, CStride: cw,
		Y: make([]byte, w*h), Cb: make([]byte, cw*ch), Cr: make([]byte, cw*ch)}
}

func (f *yuv444) at(p []byte, x, y int) byte { return p[y*f.w+x] }

func (f *yuv444) avg(p []byte, x, y int) byte {
	return byte((int(f.at(p, x, y)) + int(f.at(p, x+1, y)) + int(f.at(p, x, y+1)) + int(f.at(p, x+1, y+1))) / 4)
}

// packMain is the encoder's main view ([MS-RDPEGFX] 3.3.8.3.2 B1-B3): luma
// as is, chroma as 2x2 averages.
func packMain(f *yuv444) *YUV420 {
	m := newPic(f.w, f.h)
	copy(m.Y, f.y)
	for y := 0; y < f.h/2; y++ {
		for x := 0; x < f.w/2; x++ {
			m.Cb[y*m.CStride+x] = f.avg(f.u, 2*x, 2*y)
			m.Cr[y*m.CStride+x] = f.avg(f.v, 2*x, 2*y)
		}
	}
	return m
}

// packAuxV1 is the YUV444 auxiliary view, B4-B7 of [MS-RDPEGFX] 3.3.8.3.2.
func packAuxV1(f *yuv444) *YUV420 {
	a := newPic(f.w, f.h)
	for mb := 0; mb < f.h/16; mb++ {
		for y := range 8 {
			for x := range f.w {
				a.Y[(16*mb+y)*a.YStride+x] = f.at(f.u, x, 16*mb+2*y+1)   // B4
				a.Y[(16*mb+8+y)*a.YStride+x] = f.at(f.v, x, 16*mb+2*y+1) // B5
			}
		}
	}
	for y := 0; y < f.h/2; y++ {
		for x := 0; x < f.w/2; x++ {
			a.Cb[y*a.CStride+x] = f.at(f.u, 2*x+1, 2*y) // B6
			a.Cr[y*a.CStride+x] = f.at(f.v, 2*x+1, 2*y) // B7
		}
	}
	return a
}

// packAuxV2 is the YUV444v2 auxiliary view, B4-B9 of [MS-RDPEGFX] 3.3.8.3.3.
func packAuxV2(f *yuv444) *YUV420 {
	a := newPic(f.w, f.h)
	hw, qw := f.w/2, f.w/4
	for y := range f.h {
		for x := range hw {
			a.Y[y*a.YStride+x] = f.at(f.u, 2*x+1, y)    // B4
			a.Y[y*a.YStride+hw+x] = f.at(f.v, 2*x+1, y) // B5
		}
	}
	for y := 0; y < f.h/2; y++ {
		for x := range qw {
			a.Cb[y*a.CStride+x] = f.at(f.u, 4*x, 2*y+1)      // B6
			a.Cb[y*a.CStride+qw+x] = f.at(f.v, 4*x, 2*y+1)   // B7
			a.Cr[y*a.CStride+x] = f.at(f.u, 4*x+2, 2*y+1)    // B8
			a.Cr[y*a.CStride+qw+x] = f.at(f.v, 4*x+2, 2*y+1) // B9
		}
	}
	return a
}

// refRGB is the spec's reverse transform ([MS-RDPEGFX] 3.3.8.3.1), written
// out separately from yuvPixel.
func refRGB(y, u, v int) [4]byte {
	c := func(n int) byte { return byte(max(0, min(255, n>>8))) }
	return [4]byte{
		c(256*y + 403*(v-128)),
		c(256*y - 48*(u-128) - 120*(v-128)),
		c(256*y + 475*(u-128)),
		0xFF,
	}
}

// want444 is the pixel the decoder should give at (x, y): source chroma,
// except at even/even positions, where the reverse filter with its
// threshold of 30 works from the 2x2 average.
func (f *yuv444) want444(x, y int) [4]byte {
	ch := func(p []byte) int {
		if x%2 == 1 || y%2 == 1 {
			return int(f.at(p, x, y))
		}
		avg := int(f.avg(p, x, y))
		rec := max(0, min(255, 4*avg-int(f.at(p, x+1, y))-int(f.at(p, x, y+1))-int(f.at(p, x+1, y+1))))
		if rec-avg > 30 || avg-rec > 30 {
			return rec
		}
		return avg
	}
	return refRGB(int(f.at(f.y, x, y)), ch(f.u), ch(f.v))
}

func (f *yuv444) want420(x, y int) [4]byte {
	return refRGB(int(f.at(f.y, x, y)), int(f.avg(f.u, x&^1, y&^1)), int(f.avg(f.v, x&^1, y&^1)))
}

func pixelAt(img *image.RGBA, x, y int) [4]byte {
	return [4]byte(img.Pix[img.PixOffset(x, y):][:4])
}

func TestYUVPixelSpecMatrix(t *testing.T) {
	for _, c := range []struct {
		y, u, v int32
		want    [4]byte
	}{
		{255, 128, 128, [4]byte{255, 255, 255, 255}},
		{0, 128, 128, [4]byte{0, 0, 0, 255}},
		{128, 128, 255, [4]byte{255, 68, 128, 255}}, // red-ish: R clamps, G = (32768-120*127)>>8
		{128, 0, 128, [4]byte{128, 152, 0, 255}},    // B = (32768-475*128)>>8 clamps
		{16, 128, 128, [4]byte{16, 16, 16, 255}},    // full range: no 16-235 expansion
		{100, 90, 170, [4]byte{166, 87, 29, 255}},   // (25600+403*42)>>8, (25600+48*38-120*42)>>8, (25600-475*38)>>8
	} {
		var o [4]byte
		yuvPixel(o[:], c.y, c.u, c.v)
		if o != c.want || o != refRGB(int(c.y), int(c.u), int(c.v)) {
			t.Errorf("yuvPixel(%d,%d,%d) = %v, want %v", c.y, c.u, c.v, o, c.want)
		}
	}
}

// convertAVC decodes f as surface 1 with d and converts its rects into
// out, as the client's RGBA path does.
func convertAVC(d *avcDecoder, out *image.RGBA, f gfxAVC444Frame, mode VideoMode) error {
	ok, err := d.Decode(1, out.Rect.Size(), f)
	if err != nil || !ok {
		if err == nil {
			err = errNoPicture
		}
		return err
	}
	main, aux := d.Pictures(1)
	var luma, chroma []image.Rectangle
	if f.lc != 2 {
		luma = f.luma.rects
	}
	if f.lc != 1 {
		chroma = f.chroma.rects
	}
	return drawVideo(out, mode, main, aux, luma, chroma)
}

func avc420Of(bitstream []byte, rects ...image.Rectangle) gfxAVC444Frame {
	return gfxAVC444Frame{lc: 1, luma: gfxAVC420Stream{rects: rects, bitstream: bitstream}}
}

// The decoder pads pictures to whole macroblocks: the output is cropped to
// the surface and only region rects are converted.
func TestAVC420CropsToSurfaceAndRects(t *testing.T) {
	src := randomYUV444(32, 32, 1)
	dec := &fakeH264{pics: []*YUV420{packMain(src)}}
	d := newAVCDecoder(func() (H264Decoder, error) { return dec, nil })
	rects := []image.Rectangle{image.Rect(3, 5, 17, 11), image.Rect(20, 20, 40, 40)}
	out := image.NewRGBA(image.Rect(0, 0, 30, 26))
	if err := convertAVC(d, out, avc420Of([]byte{1}, rects...), VideoAVC420); err != nil {
		t.Fatalf("AVC420: %v", err)
	}
	for y := range 26 {
		for x := range 30 {
			p := image.Pt(x, y)
			in := p.In(rects[0]) || p.In(rects[1])
			got := pixelAt(out, x, y)
			if in && got != src.want420(x, y) {
				t.Fatalf("(%d,%d) = %v, want %v", x, y, got, src.want420(x, y))
			}
			if !in && got != ([4]byte{}) {
				t.Fatalf("(%d,%d) outside the rects was written: %v", x, y, got)
			}
		}
	}
}

func testAVC444Recombine(t *testing.T, v2 bool) {
	const w, h = 32, 32
	src := randomYUV444(w, h, 7)
	aux, mode := packAuxV1(src), VideoAVC444v1
	if v2 {
		aux, mode = packAuxV2(src), VideoAVC444v2
	}
	dec := &fakeH264{pics: []*YUV420{packMain(src), aux}}
	d := newAVCDecoder(func() (H264Decoder, error) { return dec, nil })
	all := []image.Rectangle{image.Rect(0, 0, w, h)}
	// The luma rect converts as 4:2:0, the chroma rect, odd-aligned and
	// overlapping it, as 4:4:4.
	chroma := image.Rect(5, 3, 27, 30)
	f := gfxAVC444Frame{v2: v2, lc: 0,
		luma:   gfxAVC420Stream{rects: all, bitstream: []byte{1}},
		chroma: gfxAVC420Stream{rects: []image.Rectangle{chroma}, bitstream: []byte{2}}}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	if err := convertAVC(d, out, f, mode); err != nil {
		t.Fatalf("AVC444: %v", err)
	}
	if dec.decoded != 2 {
		t.Fatalf("%d subframes decoded, want both through one decoder", dec.decoded)
	}
	filtered := 0
	for y := range h {
		for x := range w {
			want := src.want420(x, y)
			if image.Pt(x, y).In(chroma) {
				want = src.want444(x, y)
				if want != src.want420(x, y) {
					filtered++
				}
			}
			if got := pixelAt(out, x, y); got != want {
				t.Fatalf("(%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}
	if filtered == 0 {
		t.Fatalf("4:4:4 output equals 4:2:0 everywhere: the aux view was not used")
	}
}

func TestAVC444Recombine(t *testing.T)   { testAVC444Recombine(t, false) }
func TestAVC444v2Recombine(t *testing.T) { testAVC444Recombine(t, true) }

// LC=1 then LC=2: a luma-only frame shows 4:2:0, and the chroma-only frame
// after it combines with that stored main view.
func TestAVC444SplitSubframes(t *testing.T) {
	const w, h = 32, 16
	src := randomYUV444(w, h, 3)
	dec := &fakeH264{pics: []*YUV420{packMain(src), packAuxV2(src)}}
	d := newAVCDecoder(func() (H264Decoder, error) { return dec, nil })
	all := []image.Rectangle{image.Rect(0, 0, w, h)}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	err := convertAVC(d, out, gfxAVC444Frame{v2: true, lc: 1, luma: gfxAVC420Stream{rects: all}}, VideoAVC444v2)
	if err != nil || pixelAt(out, 2, 2) != src.want420(2, 2) {
		t.Fatalf("LC=1: %v, (2,2) = %v, want %v", err, pixelAt(out, 2, 2), src.want420(2, 2))
	}
	if err := convertAVC(d, out, gfxAVC444Frame{v2: true, lc: 2, chroma: gfxAVC420Stream{rects: all}}, VideoAVC444v2); err != nil {
		t.Fatalf("LC=2: %v", err)
	}
	for y := range h {
		for x := range w {
			if got := pixelAt(out, x, y); got != src.want444(x, y) {
				t.Fatalf("LC=2 (%d,%d) = %v, want %v", x, y, got, src.want444(x, y))
			}
		}
	}

	// A chroma subframe with no main view to combine with is skipped.
	dec2 := &fakeH264{pics: []*YUV420{packAuxV2(src)}}
	d2 := newAVCDecoder(func() (H264Decoder, error) { return dec2, nil })
	if _, err := d2.Decode(1, image.Pt(w, h), gfxAVC444Frame{v2: true, lc: 2, chroma: gfxAVC420Stream{rects: all}}); !errors.Is(err, errNoPicture) {
		t.Fatalf("LC=2 without a main view: %v, want errNoPicture", err)
	}
}

// One decoder per surface, opened on the first H.264 update, reopened on a
// new size, closed with the surface.
func TestAVCDecoderPerSurfaceLifecycle(t *testing.T) {
	var opened []*fakeH264
	d := newAVCDecoder(func() (H264Decoder, error) {
		f := &fakeH264{}
		opened = append(opened, f)
		return f, nil
	})
	sz := image.Pt(16, 16)
	for _, id := range []uint16{1, 2, 1} {
		if _, err := d.Decode(id, sz, avc420Of([]byte{1})); err != nil {
			t.Fatalf("surface %d: %v", id, err)
		}
	}
	if len(opened) != 2 || opened[0].decoded != 2 || opened[1].decoded != 1 {
		t.Fatalf("decoders opened %d, want 2 (one per surface)", len(opened))
	}
	if _, err := d.Decode(1, image.Pt(32, 16), avc420Of([]byte{1})); err != nil {
		t.Fatal(err)
	}
	if len(opened) != 3 || !opened[0].closed || opened[1].closed {
		t.Fatalf("resize: opened %d, first closed %v", len(opened), opened[0].closed)
	}
	d.DeleteSurface(2)
	d.DeleteSurface(2)
	if !opened[1].closed || len(d.surfaces) != 1 {
		t.Fatalf("DeleteSurface left %d surfaces", len(d.surfaces))
	}

	failing := newAVCDecoder(func() (H264Decoder, error) { return nil, errors.New("no decoder") })
	if _, err := failing.Decode(1, sz, avc420Of(nil)); err == nil {
		t.Fatalf("an open failure was not reported")
	}
}

// Through the client: a decode failure skips the update and keeps the
// session; ResetGraphics and a new pipeline close the surfaces' decoders.
func TestGFXDecodeErrorSkipsUpdate(t *testing.T) {
	c, _ := newGFXTestClient(16, 16)
	gfxSetup(t, c, 16, 16, 16, 16, 0, 0)
	var opened []*fakeH264
	c.gfx.video = newAVCDecoder(func() (H264Decoder, error) {
		f := &fakeH264{err: errors.New("bad slice")}
		opened = append(opened, f)
		return f, nil
	})
	data := avc420Meta([]image.Rectangle{image.Rect(0, 0, 8, 8)}, []byte{22}, []byte{0, 0, 0, 1, 0x65})
	replies := mustGFX(t, c, gfxStartFrame(1), gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 16, 16), data), gfxEndFrame(1))
	if st := c.GFXStats(); st.DecodeErrors != 1 || st.Frames != 1 || len(replies) != 1 {
		t.Fatalf("stats %+v, %d replies; want 1 decode error and the frame acknowledged", st, len(replies))
	}
	mustGFX(t, c, gfxResetGraphics(16, 16))
	if len(opened) != 1 || !opened[0].closed {
		t.Fatalf("ResetGraphics did not close the surface decoder")
	}
}

func TestSetH264Decoder(t *testing.T) {
	saved := newGFXVideoDecoder
	t.Cleanup(func() { newGFXVideoDecoder = saved })
	SetH264Decoder(func() (H264Decoder, error) { return &fakeH264{}, nil })
	if newGFXVideoDecoder == nil || earlyCaps()&earlyCapSupportDynVCGFX == 0 {
		t.Fatalf("SetH264Decoder did not offer the graphics pipeline")
	}
	if _, ok := newGFXVideoDecoder().(*avcDecoder); !ok {
		t.Fatalf("video decoder is %T", newGFXVideoDecoder())
	}
	SetH264Decoder(nil)
	if newGFXVideoDecoder != nil {
		t.Fatalf("SetH264Decoder(nil) left the decoder on")
	}
}
