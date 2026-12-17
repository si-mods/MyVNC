// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"image"
	"slices"
	"testing"
)

// videoHandler is a testHandler that also takes H.264 pictures
// (VideoFrameHandler), keeping a copy of each, and records Updated rects.
type videoHandler struct {
	*testHandler
	refuse bool
	calls  int
	frames []*YUV420
	rects  []image.Rectangle
}

func (h *videoHandler) Updated(r image.Rectangle) { h.rects = append(h.rects, r) }

func (h *videoHandler) VideoFrame(pic *YUV420, size image.Point) bool {
	h.calls++
	if h.refuse {
		return false
	}
	cp := *pic
	cp.Y, cp.Cb, cp.Cr = slices.Clone(pic.Y), slices.Clone(pic.Cb), slices.Clone(pic.Cr)
	h.frames = append(h.frames, &cp)
	return true
}

// newVideoTestClient maps one w x h surface over a w x h output, with an
// H.264 decoder that gives the pictures of srcs in turn.
func newVideoTestClient(t *testing.T, w, h int, srcs ...*yuv444) (*Client, *videoHandler, *fakeH264) {
	t.Helper()
	vh := &videoHandler{testHandler: newTestHandler()}
	c := &Client{handler: vh, fb: image.NewRGBA(image.Rect(0, 0, w, h))}
	c.resetGFX()
	dec := &fakeH264{}
	for _, s := range srcs {
		dec.pics = append(dec.pics, packMain(s))
	}
	c.gfx.video = newAVCDecoder(func() (H264Decoder, error) { return dec, nil })
	gfxSetup(t, c, w, h, w, h, 0, 0)
	return c, vh, dec
}

func avc420Frame(id uint32, rects ...image.Rectangle) [][]byte {
	data := avc420Meta(rects, make([]byte, len(rects)), []byte{0, 0, 0, 1, 0x65})
	return [][]byte{gfxStartFrame(id), gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 1, 1), data), gfxEndFrame(id)}
}

// wantFB fails unless the framebuffer shows src (as 4:2:0) in r.
func wantFB(t *testing.T, c *Client, src *yuv444, r image.Rectangle) {
	t.Helper()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if got := pixelAt(c.fb, x, y); got != src.want420(x, y) {
				t.Fatalf("fb(%d,%d) = %v, want %v", x, y, got, src.want420(x, y))
			}
		}
	}
}

// The fast path takes only frames whose whole output is AVC420 video: the
// first picture must cover the surface, other content on top of it sends
// frames back to RGBA until video covers that content again.
func TestGFXVideoFrameSelection(t *testing.T) {
	const w, h = 32, 32
	src := make([]*yuv444, 5)
	for i := range src {
		src[i] = randomYUV444(w, h, uint64(10+i))
	}
	c, vh, _ := newVideoTestClient(t, w, h, src...)
	full := image.Rect(0, 0, w, h)

	// The surface starts black, not video: a partial picture is converted.
	mustGFX(t, c, avc420Frame(1, image.Rect(0, 0, 16, 16))...)
	if vh.calls != 0 || vh.updateCount() != 1 {
		t.Fatalf("partial first picture: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
	wantFB(t, c, src[0], image.Rect(0, 0, 16, 16))

	// A picture covering the surface goes to the handler, unconverted.
	mustGFX(t, c, avc420Frame(2, full)...)
	if vh.calls != 1 || vh.updateCount() != 1 {
		t.Fatalf("full picture: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
	if got := vh.frames[0]; !slices.Equal(got.Y, packMain(src[1]).Y) || got.Width != w {
		t.Fatalf("VideoFrame got another picture")
	}
	if pixelAt(c.fb, 20, 20) == src[1].want420(20, 20) {
		t.Fatalf("the framebuffer was converted for a frame the handler showed")
	}

	// A SolidFill on top: the frame goes RGBA, the framebuffer catches up
	// with the whole last picture and the whole desktop is reported.
	vh.rects = nil
	mustGFX(t, c, gfxStartFrame(3),
		gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 1, 1), avc420Meta([]image.Rectangle{image.Rect(16, 16, 32, 32)}, []byte{0}, []byte{1})),
		gfxSolidFill(1, gfxRed, image.Rect(0, 0, 4, 4)),
		gfxEndFrame(3))
	if vh.calls != 1 || vh.updateCount() != 2 {
		t.Fatalf("mixed frame: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
	if len(vh.rects) == 0 || vh.rects[0] != full {
		t.Fatalf("mixed frame after video reported %v, want the whole desktop", vh.rects)
	}
	if c.fb.RGBAAt(1, 1) != gfxRed {
		t.Fatalf("fill missing")
	}
	wantFB(t, c, src[2], image.Rect(4, 0, w, h))

	// Video beside the fill: still RGBA, the fill stays.
	mustGFX(t, c, avc420Frame(4, image.Rect(16, 0, 32, 32))...)
	if vh.calls != 1 || c.fb.RGBAAt(1, 1) != gfxRed {
		t.Fatalf("video beside a fill: %d VideoFrame calls, fill %v", vh.calls, c.fb.RGBAAt(1, 1))
	}
	wantFB(t, c, src[3], image.Rect(16, 0, 32, 32))

	// Video over the fill's block: all video again.
	mustGFX(t, c, avc420Frame(5, image.Rect(0, 0, 16, 16))...)
	if vh.calls != 2 || vh.updateCount() != 3 {
		t.Fatalf("video over the fill: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
}

// After a frame the handler showed, commands that read the surface see that
// picture: SurfaceToCache caches it, CacheToSurface puts it back.
func TestGFXVideoFrameThenCache(t *testing.T) {
	const w, h = 32, 32
	src := randomYUV444(w, h, 21)
	c, vh, _ := newVideoTestClient(t, w, h, src)
	mustGFX(t, c, avc420Frame(1, image.Rect(0, 0, w, h))...)
	if vh.calls != 1 {
		t.Fatalf("VideoFrame calls = %d", vh.calls)
	}
	toCache := gfxTestPDU(gfxCmdSurfaceToCache, func(w *wireWriter) {
		w.u16le(1)
		w.u64le(1)
		w.u16le(3)
		gfxRect(w, 2, 2, 10, 10)
	})
	fromCache := gfxTestPDU(gfxCmdCacheToSurface, func(w *wireWriter) {
		w.u16le(3)
		w.u16le(1)
		w.u16le(1)
		w.u16le(20)
		w.u16le(20)
	})
	mustGFX(t, c, gfxStartFrame(2), toCache, fromCache, gfxEndFrame(2))
	e := c.gfx.cache[3]
	for y := range 8 {
		for x := range 8 {
			if got := [4]byte(e.pix[(y*8+x)*4:][:4]); got != src.want420(2+x, 2+y) {
				t.Fatalf("cache (%d,%d) = %v, want %v", x, y, got, src.want420(2+x, 2+y))
			}
			if got := pixelAt(c.fb, 20+x, 20+y); got != src.want420(2+x, 2+y) {
				t.Fatalf("fb(%d,%d) = %v, want the cached block", 20+x, 20+y, got)
			}
		}
	}
	wantFB(t, c, src, image.Rect(0, 0, w, 20))
	if vh.calls != 1 || vh.updateCount() != 1 {
		t.Fatalf("cache frame: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
}

// Only a lone, unscaled surface at the origin the size of the output goes
// to the handler.
func TestGFXVideoFrameNeedsSoleOutput(t *testing.T) {
	const w, h = 32, 32
	full := image.Rect(0, 0, w, h)
	c, vh, _ := newVideoTestClient(t, w, h, randomYUV444(w, h, 1))
	mustGFX(t, c, gfxCreateSurface(2, 8, 8, gfxPixelFormatARGB-1), gfxMapToOutput(2, 0, 0))
	mustGFX(t, c, avc420Frame(1, full)...)
	if vh.calls != 0 {
		t.Fatalf("two mapped surfaces: VideoFrame called")
	}

	c, vh, _ = newVideoTestClient(t, w, h, randomYUV444(w, h, 1))
	mustGFX(t, c, gfxMapToOutput(1, 4, 0))
	mustGFX(t, c, avc420Frame(1, full)...)
	if vh.calls != 0 {
		t.Fatalf("offset surface: VideoFrame called")
	}
}

// A handler that refuses gets the frame as RGBA, and no more calls.
func TestGFXVideoFrameRefused(t *testing.T) {
	const w, h = 32, 32
	src := []*yuv444{randomYUV444(w, h, 2), randomYUV444(w, h, 3)}
	c, vh, _ := newVideoTestClient(t, w, h, src...)
	vh.refuse = true
	mustGFX(t, c, avc420Frame(1, image.Rect(0, 0, w, h))...)
	if vh.calls != 1 || vh.updateCount() != 1 {
		t.Fatalf("refused: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
	wantFB(t, c, src[0], image.Rect(0, 0, w, h))
	mustGFX(t, c, avc420Frame(2, image.Rect(0, 0, w, h))...)
	if vh.calls != 1 || vh.updateCount() != 2 {
		t.Fatalf("after a refusal: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
	wantFB(t, c, src[1], image.Rect(0, 0, w, h))
}

// A failed decode, even one that scribbled on its output, leaves the last
// picture the handler showed for the framebuffer to catch up with.
func TestGFXVideoFrameDecodeFailureKeepsPicture(t *testing.T) {
	const w, h = 32, 32
	src := []*yuv444{randomYUV444(w, h, 4), randomYUV444(w, h, 5)}
	c, vh, dec := newVideoTestClient(t, w, h, src...)
	full := image.Rect(0, 0, w, h)
	mustGFX(t, c, avc420Frame(1, full)...)
	mustGFX(t, c, avc420Frame(2, full)...)
	dec.err, dec.scribble = errors.New("bad slice"), true
	mustGFX(t, c, avc420Frame(3, full)...)
	if vh.calls != 2 || c.GFXStats().DecodeErrors != 1 {
		t.Fatalf("%d VideoFrame calls, stats %+v", vh.calls, c.GFXStats())
	}
	mustGFX(t, c, gfxStartFrame(4), gfxSolidFill(1, gfxRed, image.Rect(0, 0, 1, 1)), gfxEndFrame(4))
	wantFB(t, c, src[1], image.Rect(1, 0, w, h))
}

// staticH264 gives the same mid-grey picture each time without copying, so
// a benchmark measures what the client does with it.
type staticH264 struct{ w, h int }

func (d staticH264) Decode(_ []byte, pic *YUV420) (bool, error) {
	if len(pic.Y) == 0 {
		*pic = *newPic(d.w, d.h)
		for _, p := range [][]byte{pic.Y, pic.Cb, pic.Cr} {
			for i := range p {
				p[i] = byte(i)
			}
		}
	}
	return true, nil
}

func (staticH264) Close() {}

// copyHandler is a VideoFrameHandler that copies each picture's planes, as
// viewer.Session does.
type copyHandler struct {
	*testHandler
	y, cb, cr []byte
}

func (h *copyHandler) VideoFrame(pic *YUV420, size image.Point) bool {
	h.y = append(h.y[:0], pic.Y[:size.Y*pic.YStride]...)
	n := (size.Y + 1) / 2 * pic.CStride
	h.cb = append(h.cb[:0], pic.Cb[:n]...)
	h.cr = append(h.cr[:0], pic.Cr[:n]...)
	return true
}

// BenchmarkAVC420Frame1080p is the client's CPU time for a 1920x1080 AVC420
// frame that updates the whole surface, decoding aside: converted to RGBA
// and composed into the framebuffer (rgba), or handed to a
// VideoFrameHandler that copies its planes (yuv).
func BenchmarkAVC420Frame1080p(b *testing.B) {
	for _, tc := range []struct {
		name string
		h    Handler
	}{
		{"rgba", newTestHandler()},
		{"yuv", &copyHandler{testHandler: newTestHandler()}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			const w, h = 1920, 1080
			c := &Client{handler: tc.h, fb: image.NewRGBA(image.Rect(0, 0, w, h))}
			c.resetGFX()
			c.gfx.video = newAVCDecoder(func() (H264Decoder, error) { return staticH264{w, 1088}, nil })
			msg := func(pdus ...[]byte) []byte { return gfxSegmented(pdus...) }
			if _, err := c.handleGFXMessage(msg(gfxResetGraphics(w, h), gfxCreateSurface(1, w, h, gfxPixelFormatARGB-1), gfxMapToOutput(1, 0, 0))); err != nil {
				b.Fatal(err)
			}
			frame := msg(avc420Frame(1, image.Rect(0, 0, w, h))...)
			b.SetBytes(w * h)
			b.ResetTimer()
			for range b.N {
				if _, err := c.handleGFXMessage(frame); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
