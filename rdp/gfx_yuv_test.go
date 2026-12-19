// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// videoHandler is a testHandler that also takes H.264 (VideoFrameHandler),
// keeping each frame's updates and image, retained, and records Updated
// rects.
type videoHandler struct {
	*testHandler
	refuse bool
	calls  int
	frames [][]VideoUpdate
	imgs   []*VideoImage
	rects  []image.Rectangle
}

func (h *videoHandler) Updated(r image.Rectangle) { h.rects = append(h.rects, r) }

func (h *videoHandler) VideoFrame(updates []VideoUpdate, img *VideoImage) bool {
	h.calls++
	if h.refuse {
		return false
	}
	h.frames = append(h.frames, retainUpdates(updates))
	h.imgs = append(h.imgs, img.Retain())
	return true
}

// last returns the updates of the last frame.
func (h *videoHandler) last() []VideoUpdate { return h.frames[len(h.frames)-1] }

// release drops what the handler kept.
func (h *videoHandler) release() {
	for _, f := range h.frames {
		releaseUpdatesOf(f)
	}
	for _, img := range h.imgs {
		img.Release()
	}
	h.frames, h.imgs = nil, nil
}

func retainUpdates(updates []VideoUpdate) []VideoUpdate {
	kept := slices.Clone(updates)
	for i := range kept {
		kept[i].Main = kept[i].Main.Retain()
		if !kept[i].Aux.IsZero() {
			kept[i].Aux = kept[i].Aux.Retain()
		}
	}
	return kept
}

func releaseUpdatesOf(updates []VideoUpdate) {
	for _, u := range updates {
		u.Main.Release()
		if !u.Aux.IsZero() {
			u.Aux.Release()
		}
	}
}

// newVideoTestClient maps one w x h surface over a w x h output, with an
// H.264 decoder that gives the pictures of srcs in turn.
func newVideoTestClient(t *testing.T, w, h int, srcs ...*yuv444) (*Client, *videoHandler, *fakeH264) {
	t.Helper()
	dec := &fakeH264{}
	for _, s := range srcs {
		dec.pics = append(dec.pics, packMain(s))
	}
	c, vh := newVideoClient(t, w, h, func() (H264Decoder, error) { return dec, nil })
	return c, vh, dec
}

// newVideoClient maps one w x h surface over a w x h output, with H.264
// decoders from open, and a videoHandler.
func newVideoClient(t testing.TB, w, h int, open func() (H264Decoder, error)) (*Client, *videoHandler) {
	t.Helper()
	vh := &videoHandler{testHandler: newTestHandler()}
	c := &Client{handler: vh, fb: image.NewRGBA(image.Rect(0, 0, w, h))}
	c.resetGFX()
	c.gfx.video = newAVCDecoder(open)
	if _, err := c.handleGFXMessage(gfxSegmented(gfxCapsConfirm(gfxCapVersion107, 0), gfxResetGraphics(w, h),
		gfxCreateSurface(1, w, h, gfxPixelFormatARGB-1), gfxMapToOutput(1, 0, 0))); err != nil {
		t.Fatal(err)
	}
	return c, vh
}

func avc420Frame(id uint32, rects ...image.Rectangle) [][]byte {
	data := avc420Meta(rects, make([]byte, len(rects)), []byte{0, 0, 0, 1, 0x65})
	return [][]byte{gfxStartFrame(id), gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 1, 1), data), gfxEndFrame(id)}
}

// avc444Data is an RFX_AVC444(V2)_BITMAP_STREAM with LC lc.
func avc444Data(lc uint8, luma, chroma []image.Rectangle) []byte {
	sub := func(rects []image.Rectangle) []byte {
		return avc420Meta(rects, make([]byte, len(rects)), []byte{0, 0, 0, 1, 0x65})
	}
	var first, rest []byte
	switch lc {
	case 0:
		first, rest = sub(luma), sub(chroma)
	case 1:
		first = sub(luma)
	case 2:
		rest = sub(chroma)
	}
	w := newWireWriter(4 + len(first) + len(rest))
	w.u32le(uint32(len(first)) | uint32(lc)<<30)
	w.bytes(first)
	w.bytes(rest)
	return w.data
}

func avc444Cmd(codec uint16, lc uint8, luma, chroma []image.Rectangle) []byte {
	return gfxWireToSurface1(1, codec, image.Rect(0, 0, 1, 1), avc444Data(lc, luma, chroma))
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
	defer vh.release()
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
	u := vh.last()
	if len(u) != 1 || u[0].Mode != VideoAVC420 || !slices.Equal(u[0].Luma, []image.Rectangle{full}) || len(u[0].Chroma) != 0 {
		t.Fatalf("full picture: updates %+v", u)
	}
	if got := u[0].Main.Planes(); !slices.Equal(got.Y, packMain(src[1]).Y) || got.Width != w {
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

	// Video over the fill's block: all video again, and the handler,
	// which showed RGBA since, gets the whole desktop.
	mustGFX(t, c, avc420Frame(5, image.Rect(0, 0, 16, 16))...)
	if vh.calls != 2 || vh.updateCount() != 3 {
		t.Fatalf("video over the fill: %d VideoFrame calls, %d UpdateDone", vh.calls, vh.updateCount())
	}
	if u := vh.last(); len(u) != 1 || !slices.Equal(u[0].Luma, []image.Rectangle{full}) {
		t.Fatalf("back to video: updates %+v, want the whole desktop", u)
	}

	// From then on, only what each frame updates.
	c.gfx.video.(*avcDecoder).surfaces[1].dec.(*fakeH264).pics = []*YUV420{packMain(src[0])}
	mustGFX(t, c, avc420Frame(6, image.Rect(8, 8, 24, 24))...)
	if u := vh.last(); vh.calls != 3 || len(u) != 1 || !slices.Equal(u[0].Luma, []image.Rectangle{image.Rect(8, 8, 24, 24)}) {
		t.Fatalf("next frame: %d calls, updates %+v", vh.calls, vh.last())
	}
}

// After a frame the handler showed, commands that read the surface see that
// picture: SurfaceToCache caches it, CacheToSurface puts it back.
func TestGFXVideoFrameThenCache(t *testing.T) {
	const w, h = 32, 32
	src := randomYUV444(w, h, 21)
	c, vh, _ := newVideoTestClient(t, w, h, src)
	defer vh.release()
	mustGFX(t, c, avc420Frame(1, image.Rect(0, 0, w, h))...)
	if vh.calls != 1 {
		t.Fatalf("VideoFrame calls = %d", vh.calls)
	}
	toCache := gfxSurfaceToCachePDU(3, image.Rect(2, 2, 10, 10))
	fromCache := gfxCacheToSurfacePDU(3, image.Pt(20, 20))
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

func gfxSurfaceToCachePDU(slot uint16, r image.Rectangle) []byte {
	return gfxTestPDU(gfxCmdSurfaceToCache, func(w *wireWriter) {
		w.u16le(1)
		w.u64le(1)
		w.u16le(slot)
		gfxRect(w, r.Min.X, r.Min.Y, r.Max.X, r.Max.Y)
	})
}

func gfxCacheToSurfacePDU(slot uint16, at image.Point) []byte {
	return gfxTestPDU(gfxCmdCacheToSurface, func(w *wireWriter) {
		w.u16le(slot)
		w.u16le(1)
		w.u16le(1)
		w.u16le(uint16(at.X))
		w.u16le(uint16(at.Y))
	})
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
	defer vh.release()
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

// desktop is a test server's screen: each change replaces a region of it
// with new content, as an H.264 encoder's pictures only change where the
// server sends rects.
type desktop struct {
	src  *yuv444
	seed uint64
}

func (d *desktop) change(r image.Rectangle) {
	d.seed++
	next := randomYUV444(d.src.w, d.src.h, d.seed)
	cp := *d.src
	cp.y, cp.u, cp.v = slices.Clone(d.src.y), slices.Clone(d.src.u), slices.Clone(d.src.v)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := y*cp.w + x
			cp.y[i], cp.u[i], cp.v[i] = next.y[i], next.u[i], next.v[i]
		}
	}
	d.src = &cp
}

// avcStep is one frame of an AVC444 stream: the desktop changes in
// change, then an update of LC lc sends luma and chroma rects.
type avcStep struct {
	change       image.Rectangle
	lc           uint8
	luma, chroma []image.Rectangle
	fill         bool // a SolidFill after the update, in the same frame
}

// avc444Steps is a stream that goes to the handler, falls back on an
// unaligned update and a fill, and comes back.
func avc444Steps(w, h int) []avcStep {
	full := []image.Rectangle{image.Rect(0, 0, w, h)}
	tl, br, tr := image.Rect(0, 0, 16, 16), image.Rect(16, 16, 32, 32), image.Rect(16, 0, 32, 16)
	odd := image.Rect(5, 3, 27, 30)
	return []avcStep{
		{change: full[0], lc: 0, luma: full, chroma: full},
		{change: tl, lc: 1, luma: []image.Rectangle{tl}},
		{lc: 2, chroma: []image.Rectangle{tl}},
		{change: br, lc: 0, luma: []image.Rectangle{br}, chroma: []image.Rectangle{br}},
		{change: tr, lc: 1, luma: []image.Rectangle{tr}},
		{change: odd, lc: 0, luma: []image.Rectangle{odd}, chroma: []image.Rectangle{odd}},
		{lc: 0, luma: full, chroma: full},
		{change: tl, lc: 1, luma: []image.Rectangle{tl}, fill: true},
		{lc: 0, luma: full, chroma: full},
		{change: br, lc: 2, chroma: []image.Rectangle{br}},
	}
}

// pictures returns the pictures the encoder sends for s, in decode order.
func (s avcStep) pictures(d *desktop, v2 bool) []*YUV420 {
	aux := packAuxV1
	if v2 {
		aux = packAuxV2
	}
	var pics []*YUV420
	if s.lc != 2 {
		pics = append(pics, packMain(d.src))
	}
	if s.lc != 1 {
		pics = append(pics, aux(d.src))
	}
	return pics
}

func (s avcStep) frame(id uint32, codec uint16) [][]byte {
	pdus := [][]byte{gfxStartFrame(id), avc444Cmd(codec, s.lc, s.luma, s.chroma)}
	if s.fill {
		pdus = append(pdus, gfxSolidFill(1, gfxRed, image.Rect(30, 30, 32, 32)))
	}
	return append(pdus, gfxEndFrame(id))
}

// AVC444 and AVC444v2 take the fast path as AVC420 does: the handler gets
// luma and chroma rects in decode order, a chroma-only update the last main
// picture again, and the client converts nothing.
func TestGFXVideoFrameAVC444(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprint("v2=", v2), func(t *testing.T) {
			const w, h = 32, 32
			codec, mode := gfxCodecAVC444, VideoAVC444v1
			if v2 {
				codec, mode = gfxCodecAVC444v2, VideoAVC444v2
			}
			d := &desktop{src: randomYUV444(w, h, 100)}
			dec := &fakeH264{}
			c, vh := newVideoClient(t, w, h, func() (H264Decoder, error) { return dec, nil })
			defer vh.release()
			steps := avc444Steps(w, h)[:5]
			black := pixelAt(c.fb, 1, 1)
			for i, s := range steps {
				d.change(s.change)
				dec.pics = append(dec.pics, s.pictures(d, v2)...)
				mustGFX(t, c, s.frame(uint32(i+1), codec)...)
				if vh.calls != i+1 || vh.updateCount() != 0 {
					t.Fatalf("step %d: %d VideoFrame calls, %d UpdateDone", i, vh.calls, vh.updateCount())
				}
				u := vh.last()
				if len(u) != 1 || u[0].Mode != mode {
					t.Fatalf("step %d: updates %+v", i, u)
				}
				if i > 0 && (!slices.Equal(u[0].Luma, s.luma) || !slices.Equal(u[0].Chroma, s.chroma)) {
					t.Fatalf("step %d: luma %v chroma %v, want %v %v", i, u[0].Luma, u[0].Chroma, s.luma, s.chroma)
				}
				if (len(s.chroma) == 0) != u[0].Aux.IsZero() {
					t.Fatalf("step %d: aux %v with chroma %v", i, !u[0].Aux.IsZero(), s.chroma)
				}
				if got := u[0].Main.Planes(); !slices.Equal(got.Y, packMain(d.src).Y) {
					t.Fatalf("step %d: another main picture", i)
				}
			}
			// The chroma-only update (step 2) combined step 1's main.
			if vh.frames[2][0].Main.p != vh.frames[1][0].Main.p {
				t.Fatalf("a chroma-only update has a main picture of its own")
			}
			if pixelAt(c.fb, 1, 1) != black {
				t.Fatalf("the framebuffer was converted for frames the handler showed")
			}
			// What the handler showed adds up to the desktop: 4:4:4 where
			// chroma came last, 4:2:0 in the luma-only block.
			img, err := vh.imgs[len(vh.imgs)-1].RGBA(nil)
			if err != nil {
				t.Fatal(err)
			}
			for y := range h {
				for x := range w {
					want := d.src.want444(x, y)
					if image.Pt(x, y).In(image.Rect(16, 0, 32, 16)) {
						want = d.src.want420(x, y)
					}
					if got := pixelAt(img, x, y); got != want {
						t.Fatalf("VideoImage (%d,%d) = %v, want %v", x, y, got, want)
					}
				}
			}
		})
	}
}

// The fast path falls back to the same pixels the RGBA path has: a client
// whose handler shows H.264 and one that converts it all agree after every
// fallback, and on what SurfaceToCache reads.
func TestGFXVideoFallbackMatchesCPU(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprint("v2=", v2), func(t *testing.T) {
			const w, h = 32, 32
			codec := gfxCodecAVC444
			if v2 {
				codec = gfxCodecAVC444v2
			}
			d := &desktop{src: randomYUV444(w, h, 200)}
			fast, cpu := &fakeH264{}, &fakeH264{}
			cf, vh := newVideoClient(t, w, h, func() (H264Decoder, error) { return fast, nil })
			defer vh.release()
			cc, _ := newGFXTestClient(w, h)
			cc.gfx.video = newAVCDecoder(func() (H264Decoder, error) { return cpu, nil })
			gfxSetup(t, cc, w, h, w, h, 0, 0)
			fastFrames := 0
			for i, s := range avc444Steps(w, h) {
				d.change(s.change)
				pics := s.pictures(d, v2)
				fast.pics = append(fast.pics, pics...)
				cpu.pics = append(cpu.pics, pics...)
				calls := vh.calls
				mustGFX(t, cf, s.frame(uint32(i+1), codec)...)
				mustGFX(t, cc, s.frame(uint32(i+1), codec)...)
				want := cc.gfx.surfaces[1].pix
				if vh.calls > calls {
					fastFrames++
					img, err := vh.imgs[len(vh.imgs)-1].RGBA(nil)
					if err != nil {
						t.Fatal(err)
					}
					if j := firstDiff(img.Pix, want); j >= 0 {
						t.Fatalf("step %d: the handler's desktop differs from the CPU's at (%d,%d)", i, j/4%w, j/4/w)
					}
					continue
				}
				if j := firstDiff(cf.fb.Pix, cc.fb.Pix); j >= 0 {
					t.Fatalf("step %d, after a fallback: framebuffers differ at (%d,%d)", i, j/4%w, j/4/w)
				}
			}
			if fastFrames < 5 || fastFrames == len(avc444Steps(w, h)) {
				t.Fatalf("%d of %d frames went to the handler", fastFrames, len(avc444Steps(w, h)))
			}
			if !cf.gfx.surfaces[1].lagging {
				t.Fatalf("the last frame did not go to the handler")
			}
			for _, c := range []*Client{cf, cc} {
				mustGFX(t, c, gfxStartFrame(100), gfxSurfaceToCachePDU(7, image.Rect(3, 3, 29, 29)), gfxCacheToSurfacePDU(7, image.Pt(0, 0)), gfxEndFrame(100))
			}
			if !slices.Equal(cf.gfx.cache[7].pix, cc.gfx.cache[7].pix) {
				t.Fatalf("SurfaceToCache read other pixels than the CPU path's")
			}
			if j := firstDiff(cf.fb.Pix, cc.fb.Pix); j >= 0 {
				t.Fatalf("after the cache frame: framebuffers differ at (%d,%d)", j/4%w, j/4/w)
			}
		})
	}
}

func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) != len(b) {
		return min(len(a), len(b))
	}
	return -1
}

// fakeBuffers is a pixel buffer allocator for tests: it counts references
// to each buffer and reports any use of one with none.
type fakeBuffers struct {
	mu       sync.Mutex
	next     uintptr
	refs     map[uintptr]int
	pics     map[uintptr]*YUV420
	allocs   int
	retains  int
	releases int
	reads    int
	errs     []string
}

func newFakeBuffers() *fakeBuffers {
	return &fakeBuffers{refs: map[uintptr]int{}, pics: map[uintptr]*YUV420{}}
}

// alloc returns a new buffer of pic, one reference the caller's.
func (f *fakeBuffers) alloc(pic *YUV420) PixelBuffer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.refs[f.next], f.pics[f.next] = 1, pic
	f.allocs++
	return PixelBuffer{Handle: f.next, Width: pic.Width, Height: pic.Height, Ops: f}
}

func (f *fakeBuffers) use(h uintptr, what string) {
	if f.refs[h] <= 0 {
		f.errs = append(f.errs, fmt.Sprintf("%s of buffer %d, released", what, h))
	}
}

func (f *fakeBuffers) Retain(h uintptr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.use(h, "Retain")
	f.refs[h]++
	f.retains++
}

func (f *fakeBuffers) Release(h uintptr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.use(h, "Release")
	f.refs[h]--
	f.releases++
}

func (f *fakeBuffers) ReadPlanes(h uintptr, w, hh int, dst *YUV420) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.use(h, "ReadPlanes")
	f.reads++
	p := f.pics[h]
	if p.Width != w || p.Height != hh {
		f.errs = append(f.errs, fmt.Sprintf("ReadPlanes of buffer %d as %dx%d", h, w, hh))
	}
	dst.Width, dst.Height, dst.YStride, dst.CStride = p.Width, p.Height, p.YStride, p.CStride
	dst.Y = append(dst.Y[:0], p.Y...)
	dst.Cb = append(dst.Cb[:0], p.Cb...)
	dst.Cr = append(dst.Cr[:0], p.Cr...)
	return nil
}

// check fails on uses of released buffers and on buffers still referenced
// but held.
func (f *fakeBuffers) check(t *testing.T, held int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.errs) > 0 {
		t.Fatalf("pixel buffers misused: %v", f.errs)
	}
	live := 0
	for h, n := range f.refs {
		if n < 0 {
			t.Fatalf("buffer %d released %d times too often", h, -n)
		}
		live += n
	}
	if live != held || f.allocs+f.retains-f.releases != held {
		t.Fatalf("%d references live (%d allocs, %d retains, %d releases), want %d", live, f.allocs, f.retains, f.releases, held)
	}
}

func (f *fakeBuffers) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// fakeBufferH264 is an H264BufferDecoder over fakeH264's pictures.
type fakeBufferH264 struct {
	*fakeH264
	bufs *fakeBuffers
}

func (f fakeBufferH264) DecodeBuffer(au []byte) (PixelBuffer, bool, error) {
	var pic YUV420
	ok, err := f.Decode(au, &pic)
	if err != nil || !ok {
		return PixelBuffer{}, false, err
	}
	return f.bufs.alloc(&pic), true, nil
}

// asyncHandler is a videoHandler that lets go of each frame on another
// goroutine, as a UI does, after converting its image there once in a
// while, as a snapshot does.
type asyncHandler struct {
	*testHandler
	frames   chan func()
	done     chan struct{}
	snapshot atomic.Bool
	calls    int
}

func newAsyncHandler() *asyncHandler {
	h := &asyncHandler{testHandler: newTestHandler(), frames: make(chan func(), 4), done: make(chan struct{})}
	go func() {
		for f := range h.frames {
			f()
		}
		close(h.done)
	}()
	return h
}

func (h *asyncHandler) VideoFrame(updates []VideoUpdate, img *VideoImage) bool {
	h.calls++
	kept, img := retainUpdates(updates), img.Retain()
	snap := h.snapshot.Load()
	h.frames <- func() {
		if snap {
			if _, err := img.RGBA(nil); err != nil {
				panic(err)
			}
		}
		for _, u := range kept {
			if b := u.Main.PixelBuffer(); b.Handle == 0 {
				panic("a picture of a buffer decoder in memory")
			}
		}
		releaseUpdatesOf(kept)
		img.Release()
	}
	return true
}

// Pictures in pixel buffers are retained exactly as long as someone holds
// them, through fast frames, fallbacks, decode errors, resizes and resets,
// with the handler letting go of them on another goroutine (run with
// -race); the client reads their planes back only when it falls back.
func TestGFXVideoPixelBufferOwnership(t *testing.T) {
	const w, h = 32, 32
	bufs := newFakeBuffers()
	dec, opened := &fakeH264{}, 0 // one queue of pictures for the surface's decoders
	open := func() (H264Decoder, error) {
		opened++
		return fakeBufferH264{dec, bufs}, nil
	}
	ah := newAsyncHandler()
	c := &Client{handler: ah, fb: image.NewRGBA(image.Rect(0, 0, w, h))}
	c.resetGFX()
	c.gfx.video = newAVCDecoder(open)
	gfxSetup(t, c, w, h, w, h, 0, 0)
	d := &desktop{src: randomYUV444(w, h, 300)}
	frameID := uint32(0)
	run := func(s avcStep) {
		t.Helper()
		d.change(s.change)
		dec.pics = append(dec.pics, s.pictures(d, true)...)
		frameID++
		mustGFX(t, c, s.frame(frameID, gfxCodecAVC444v2)...)
	}
	steps := avc444Steps(w, h)
	for _, s := range steps[:5] {
		run(s)
	}
	if ah.calls != 5 || bufs.readCount() != 0 {
		t.Fatalf("pure video: %d VideoFrame calls, %d planes read back; want 5, none", ah.calls, bufs.readCount())
	}
	ah.snapshot.Store(true)
	for _, s := range steps[5:] {
		run(s)
	}
	if bufs.readCount() == 0 {
		t.Fatalf("fallbacks read no planes back")
	}
	// A failed decode, then a surface command reading the pixels.
	dec.err = errors.New("bad slice")
	run(avcStep{lc: 0, luma: steps[0].luma, chroma: steps[0].chroma})
	dec.err, dec.pics = nil, nil
	frameID++
	mustGFX(t, c, gfxStartFrame(frameID), gfxSurfaceToCachePDU(1, image.Rect(0, 0, 8, 8)), gfxEndFrame(frameID))
	// The surface again at another size: a new decoder.
	mustGFX(t, c, gfxCreateSurface(1, w, h-16, gfxPixelFormatARGB-1), gfxMapToOutput(1, 0, 0))
	run(avcStep{change: image.Rect(0, 0, w, h-16), lc: 0, luma: []image.Rectangle{image.Rect(0, 0, w, h-16)}, chroma: []image.Rectangle{image.Rect(0, 0, w, h-16)}})
	mustGFX(t, c, gfxResetGraphics(w, h), gfxCreateSurface(1, w, h, gfxPixelFormatARGB-1), gfxMapToOutput(1, 0, 0))
	run(steps[0])
	run(steps[1])
	close(ah.frames)
	<-ah.done
	// The client holds the surface's last main and aux pictures.
	bufs.check(t, 2)
	c.releaseGFX()
	bufs.check(t, 0)
	if opened != 3 {
		t.Fatalf("%d decoders opened, want 3", opened)
	}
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

// staticBufferH264 is a staticH264 in pixel buffers that count nothing.
type staticBufferH264 struct{ staticH264 }

type nopBuffers struct{ pic *YUV420 }

func (nopBuffers) Retain(uintptr)  {}
func (nopBuffers) Release(uintptr) {}
func (b nopBuffers) ReadPlanes(_ uintptr, _, _ int, dst *YUV420) error {
	*dst = *b.pic
	return nil
}

var benchPic = newPic(1920, 1088)

func (d staticBufferH264) DecodeBuffer([]byte) (PixelBuffer, bool, error) {
	return PixelBuffer{Handle: 1, Width: d.w, Height: d.h, Ops: nopBuffers{benchPic}}, true, nil
}

// nopVideoHandler takes H.264 and keeps nothing.
type nopVideoHandler struct{ *testHandler }

func (nopVideoHandler) VideoFrame([]VideoUpdate, *VideoImage) bool { return true }

// BenchmarkAVC420Frame1080p is the client's CPU time for a 1920x1080 AVC420
// frame that updates the whole surface, decoding aside: converted to RGBA
// and composed into the framebuffer (rgba), or handed to a
// VideoFrameHandler as it is (video).
func BenchmarkAVC420Frame1080p(b *testing.B) {
	benchmarkFrame1080p(b, avc420Frame(1, image.Rect(0, 0, 1920, 1080)))
}

// BenchmarkAVC444Frame1080p is BenchmarkAVC420Frame1080p for an AVC444v2
// frame of both subframes over the whole surface: the rgba case combines
// the pictures into 4:4:4 on the CPU.
func BenchmarkAVC444Frame1080p(b *testing.B) {
	full := []image.Rectangle{image.Rect(0, 0, 1920, 1080)}
	benchmarkFrame1080p(b, avcStep{lc: 0, luma: full, chroma: full}.frame(1, gfxCodecAVC444v2))
}

func benchmarkFrame1080p(b *testing.B, frame [][]byte) {
	for _, tc := range []struct {
		name string
		h    Handler
		dec  H264Decoder
	}{
		{"rgba", newTestHandler(), staticH264{1920, 1088}},
		{"video-planes", nopVideoHandler{newTestHandler()}, staticH264{1920, 1088}},
		{"video-buffers", nopVideoHandler{newTestHandler()}, staticBufferH264{staticH264{1920, 1088}}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			const w, h = 1920, 1080
			c := &Client{handler: tc.h, fb: image.NewRGBA(image.Rect(0, 0, w, h))}
			c.resetGFX()
			c.gfx.video = newAVCDecoder(func() (H264Decoder, error) { return tc.dec, nil })
			msg := func(pdus ...[]byte) []byte { return gfxSegmented(pdus...) }
			if _, err := c.handleGFXMessage(msg(gfxResetGraphics(w, h), gfxCreateSurface(1, w, h, gfxPixelFormatARGB-1), gfxMapToOutput(1, 0, 0))); err != nil {
				b.Fatal(err)
			}
			m := msg(frame...)
			b.SetBytes(w * h)
			b.ResetTimer()
			for range b.N {
				if _, err := c.handleGFXMessage(m); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestGFXLazyPixAllocation(t *testing.T) {
	const w, h = 64, 64
	d := &desktop{src: randomYUV444(w, h, 42)}
	dec := &fakeH264{}
	c, vh := newVideoClient(t, w, h, func() (H264Decoder, error) { return dec, nil })
	defer vh.release()

	s := c.gfx.surfaces[1]
	if s.pix != nil {
		t.Fatalf("newGFXSurface eagerly allocated pix (%d bytes)", len(s.pix))
	}

	// MapSurfaceToOutput followed by EndFrame before any H.264 picture arrives
	// composes black without allocating s.pix.
	mustGFX(t, c, gfxStartFrame(1), gfxEndFrame(1))
	if s.pix != nil {
		t.Fatalf("composeSurfaceRect allocated s.pix on blank surface")
	}
	if got := c.fb.RGBAAt(10, 10); got != (color.RGBA{0, 0, 0, 0xFF}) {
		t.Fatalf("blank fb(10,10) = %v, want opaque black", got)
	}

	// Pure H.264 frames on the VideoFrameHandler fast path keep s.pix == nil.
	full := []image.Rectangle{image.Rect(0, 0, w, h)}
	dec.pics = append(dec.pics, packMain(d.src))
	mustGFX(t, c, avc420Frame(2, full...)...)
	d.change(full[0])
	dec.pics = append(dec.pics, packMain(d.src), packAuxV2(d.src))
	mustGFX(t, c, avcStep{lc: 0, luma: full, chroma: full}.frame(3, gfxCodecAVC444v2)...)
	if vh.calls != 2 || s.pix != nil {
		t.Fatalf("pure VideoFrame path: calls=%d s.pix!=nil=%v", vh.calls, s.pix != nil)
	}

	// Reading/malformed ClearCodec on a fresh unallocated surface keeps pix == nil.
	mustGFX(t, c, gfxCreateSurface(2, 32, 32, gfxPixelFormatARGB-1))
	s2 := c.gfx.surfaces[2]
	mustGFX(t, c, gfxStartFrame(4),
		gfxTestPDU(gfxCmdSurfaceToCache, func(wr *wireWriter) {
			wr.u16le(2)
			wr.u64le(1)
			wr.u16le(9)
			gfxRect(wr, 0, 0, 4, 4)
		}),
		gfxWireToSurface1(2, gfxCodecClearCodec, image.Rect(0, 0, 4, 4), []byte{0, 1, 2}),
		gfxEndFrame(4))
	if s2.pix != nil {
		t.Fatalf("read-only / malformed ClearCodec allocated s2.pix")
	}

	// CPU fallback on surface 1 (partial SolidFill) lazily allocates s.pix and syncs video.
	mustGFX(t, c, gfxStartFrame(5), gfxSolidFill(1, gfxRed, image.Rect(0, 0, 4, 4)), gfxEndFrame(5))
	if s.pix == nil || len(s.pix) != w*h*4 {
		t.Fatalf("CPU fallback s.pix len = %d, want %d", len(s.pix), w*h*4)
	}
	if got := c.fb.RGBAAt(1, 1); got != gfxRed {
		t.Fatalf("fallback fill = %v, want red", got)
	}
	if got := pixelAt(c.fb, 20, 20); got != d.src.want444(20, 20) {
		t.Fatalf("synced fallback pixel(20,20) = %v, want %v", got, d.src.want444(20, 20))
	}

	// Scaled surface with pix == nil composes opaque black without panicking.
	mustGFX(t, c, gfxTestPDU(gfxCmdMapSurfaceToScaledOut, func(wr *wireWriter) {
		wr.u16le(2)
		wr.u16le(0)
		wr.u32le(0)
		wr.u32le(0)
		wr.u32le(64)
		wr.u32le(64)
	}), gfxStartFrame(6), gfxEndFrame(6))
	if s2.pix != nil {
		t.Fatalf("scaled compose allocated s2.pix")
	}
}

func refYUV420ToRGBA(dst *image.RGBA, pic *YUV420, r image.Rectangle) {
	r = r.Intersect(dst.Rect).Intersect(image.Rect(0, 0, pic.Width, pic.Height))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			yv := int(pic.Y[y*pic.YStride+x])
			u := int(pic.Cb[(y/2)*pic.CStride+x/2])
			v := int(pic.Cr[(y/2)*pic.CStride+x/2])
			px := refRGB(yv, u, v)
			copy(dst.Pix[dst.PixOffset(x, y):][:4], px[:])
		}
	}
}

func refYUV444ToRGBA(dst *image.RGBA, main, aux *YUV420, r image.Rectangle, v2 bool) {
	r = r.Intersect(dst.Rect).
		Intersect(image.Rect(0, 0, main.Width, main.Height)).
		Intersect(image.Rect(0, 0, aux.Width, aux.Height))
	if r.Empty() {
		return
	}
	halfW, quarterW := aux.Width/2, aux.Width/4
	for by := r.Min.Y / 2; by*2 < r.Max.Y; by++ {
		for bx := r.Min.X / 2; bx*2 < r.Max.X; bx++ {
			var u, v [4]int32
			mu := int32(main.Cb[by*main.CStride+bx])
			mv := int32(main.Cr[by*main.CStride+bx])
			ok := true
			if !v2 {
				ok = bx < (aux.Width+1)/2 && by < (aux.Height+1)/2
				ur := (by>>3)*16 + by&7
				vr := ur + 8
				if ok && vr < aux.Height && 2*bx+1 < aux.Width {
					u[1] = int32(aux.Cb[by*aux.CStride+bx])
					v[1] = int32(aux.Cr[by*aux.CStride+bx])
					u[2] = int32(aux.Y[ur*aux.YStride+2*bx])
					u[3] = int32(aux.Y[ur*aux.YStride+2*bx+1])
					v[2] = int32(aux.Y[vr*aux.YStride+2*bx])
					v[3] = int32(aux.Y[vr*aux.YStride+2*bx+1])
				} else {
					ok = false
				}
			} else {
				ok = 2*by+1 < aux.Height && bx < quarterW*2
				if ok {
					y0 := aux.Y[2*by*aux.YStride:]
					y1 := aux.Y[(2*by+1)*aux.YStride:]
					u[1], v[1] = int32(y0[bx]), int32(y0[halfW+bx])
					u[3], v[3] = int32(y1[bx]), int32(y1[halfW+bx])
					plane := aux.Cb
					if bx&1 == 1 {
						plane = aux.Cr
					}
					c := plane[by*aux.CStride:]
					u[2], v[2] = int32(c[bx/2]), int32(c[quarterW+bx/2])
				}
			}
			if ok {
				u[0] = unfilterChroma(mu, u[1], u[2], u[3])
				v[0] = unfilterChroma(mv, v[1], v[2], v[3])
			} else {
				u = [4]int32{mu, mu, mu, mu}
				v = [4]int32{mv, mv, mv, mv}
			}
			for i := range 4 {
				x, y := 2*bx+(i&1), 2*by+(i>>1)
				if !(image.Point{x, y}).In(r) {
					continue
				}
				px := refRGB(int(main.Y[y*main.YStride+x]), int(u[i]), int(v[i]))
				copy(dst.Pix[dst.PixOffset(x, y):][:4], px[:])
			}
		}
	}
}

func makePaddedPic(w, h, yPad, cPad int, seed byte) *YUV420 {
	cw, ch := (w+1)/2, (h+1)/2
	yStride, cStride := w+yPad, cw+cPad
	p := &YUV420{
		Width: w, Height: h, YStride: yStride, CStride: cStride,
		Y:  make([]byte, h*yStride),
		Cb: make([]byte, ch*cStride),
		Cr: make([]byte, ch*cStride),
	}
	for i := range p.Y {
		p.Y[i] = byte(i*17 + int(seed))
	}
	for i := range p.Cb {
		p.Cb[i] = byte(i*31 + int(seed)*3)
	}
	for i := range p.Cr {
		p.Cr[i] = byte(i*47 + int(seed)*7)
	}
	return p
}

func TestYUVParallelBitIdentical(t *testing.T) {
	const w, h = 645, 263
	main := makePaddedPic(w, h, 19, 11, 5)
	auxFull := makePaddedPic(w, h, 13, 9, 23)
	auxOdd := makePaddedPic(w-3, h-5, 7, 5, 41)

	rects := []struct {
		name    string
		dstRect image.Rectangle
		r       image.Rectangle
		aux     *YUV420
	}{
		{"full-parallel", image.Rect(0, 0, w, h), image.Rect(0, 0, w, h), auxFull},
		{"odd-cropped-parallel", image.Rect(0, 0, w, h), image.Rect(3, 5, 641, 259), auxOdd},
		{"clamped-oversize", image.Rect(7, 9, w-4, h-3), image.Rect(-10, -5, w+20, h+20), auxOdd},
		{"single-odd-col", image.Rect(0, 0, w, h), image.Rect(5, 3, 6, 200), auxFull},
		{"small-serial", image.Rect(0, 0, w, h), image.Rect(5, 7, 45, 31), auxOdd},
	}

	for _, tc := range rects {
		t.Run("420/"+tc.name, func(t *testing.T) {
			got := image.NewRGBA(tc.dstRect)
			want := image.NewRGBA(tc.dstRect)
			yuv420ToRGBA(got, main, tc.r)
			refYUV420ToRGBA(want, main, tc.r)
			if !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("yuv420ToRGBA mismatch at byte %d", firstDiff(got.Pix, want.Pix))
			}
		})
		for _, v2 := range []bool{false, true} {
			t.Run(fmt.Sprintf("444-v2=%v/%s", v2, tc.name), func(t *testing.T) {
				got := image.NewRGBA(tc.dstRect)
				want := image.NewRGBA(tc.dstRect)
				yuv444ToRGBA(got, main, tc.aux, tc.r, v2)
				refYUV444ToRGBA(want, main, tc.aux, tc.r, v2)
				if !bytes.Equal(got.Pix, want.Pix) {
					t.Fatalf("yuv444ToRGBA mismatch at byte %d", firstDiff(got.Pix, want.Pix))
				}
			})
		}
	}
}

func BenchmarkYUV420ToRGBA4K(b *testing.B) {
	const w, h = 3840, 2160
	pic := makePaddedPic(w, h, 0, 0, 9)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	r := dst.Rect
	b.SetBytes(w * h)
	b.ReportAllocs()
	for b.Loop() {
		yuv420ToRGBA(dst, pic, r)
	}
}

func BenchmarkYUV444ToRGBA4K(b *testing.B) {
	const w, h = 3840, 2160
	main := makePaddedPic(w, h, 0, 0, 9)
	aux := makePaddedPic(w, h, 0, 0, 17)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	r := dst.Rect
	for _, v2 := range []bool{false, true} {
		b.Run(fmt.Sprintf("v2=%v", v2), func(b *testing.B) {
			b.SetBytes(w * h)
			b.ReportAllocs()
			for b.Loop() {
				yuv444ToRGBA(dst, main, aux, r, v2)
			}
		})
	}
}

func TestGFXMarkBlocksMixedInvariant(t *testing.T) {
	check := func(t *testing.T, s *gfxSurface, step string) {
		t.Helper()
		want := bytes.Count(s.video, []byte{blockOther})
		if s.mixed != want {
			t.Fatalf("%s: s.mixed = %d, want %d (video=%v)", step, s.mixed, want, s.video)
		}
	}

	for _, size := range []image.Point{{64, 64}, {50, 42}, {128, 64}} {
		t.Run(fmt.Sprintf("%dx%d", size.X, size.Y), func(t *testing.T) {
			s := newGFXSurface(size.X, size.Y, gfxPixelFormatARGB-1)
			check(t, s, "initial")
			full := image.Rect(0, 0, size.X, size.Y)

			ops := []struct {
				name   string
				dirty  bool
				luma   []image.Rectangle
				chroma []image.Rectangle
				v2     bool
			}{
				{"full-luma", false, []image.Rectangle{full}, nil, false},
				{"dirty-16x16", true, []image.Rectangle{image.Rect(0, 0, 16, 16)}, nil, false},
				{"dirty-16x16-repeat", true, []image.Rectangle{image.Rect(0, 0, 16, 16)}, nil, false},
				{"dirty-32x32-overlap", true, []image.Rectangle{image.Rect(0, 0, 32, 32)}, nil, false},
				{"dirty-unaligned", true, []image.Rectangle{image.Rect(5, 3, 27, 30)}, nil, false},
				{"dirty-edge-clipped", true, []image.Rectangle{image.Rect(size.X-16, size.Y-16, size.X+10, size.Y+10)}, nil, false},
				{"partial-luma-overlap", false, []image.Rectangle{image.Rect(16, 0, 48, 32), image.Rect(10, 10, 38, 38)}, nil, false},
				{"partial-chroma-v1", false, nil, []image.Rectangle{image.Rect(0, 0, 32, 32)}, false},
				{"dirty-over-chroma", true, []image.Rectangle{image.Rect(16, 16, 32, 32)}, nil, false},
				{"dirty-over-chroma-repeat", true, []image.Rectangle{image.Rect(16, 16, 32, 32)}, nil, false},
				{"chroma-v2-switch", false, nil, []image.Rectangle{image.Rect(32, 0, 64, 32)}, true},
				{"dirty-64x64", true, []image.Rectangle{image.Rect(0, 0, 64, 64)}, nil, false},
				{"dirty-full", true, []image.Rectangle{full}, nil, false},
				{"dirty-full-repeat", true, []image.Rectangle{full}, nil, false},
				{"full-luma-restore", false, []image.Rectangle{full}, nil, false},
				{"full-chroma-restore", false, nil, []image.Rectangle{full}, true},
				{"dirty-partial-edge", true, []image.Rectangle{image.Rect(size.X-10, 0, size.X, 16)}, nil, false},
				{"dirty-full-after-partial", true, []image.Rectangle{full}, nil, false},
			}
			for _, op := range ops {
				if op.dirty {
					s.markDirty(op.luma[0])
				} else {
					next, mixed := s.markVideo(op.luma, op.chroma, op.v2)
					s.commitVideo(next, mixed, len(op.chroma) > 0, op.v2)
				}
				check(t, s, op.name)
			}
		})
	}
}

func solidYUV444(w, h int, y, u, v byte) *yuv444 {
	return &yuv444{
		w: w,
		h: h,
		y: bytes.Repeat([]byte{y}, w*h),
		u: bytes.Repeat([]byte{u}, w*h),
		v: bytes.Repeat([]byte{v}, w*h),
	}
}

func TestGFXNonH264WholeBlockDoesNotRevertToStaleVideo(t *testing.T) {
	const w, h = 128, 64
	srcA := solidYUV444(w, h, 40, 200, 80)   // old window
	srcC := solidYUV444(w, h, 200, 128, 128) // subsequent partial H.264 update
	colorB := color.RGBA{0x10, 0x80, 0xF0, 0xFF}
	wantB := [4]byte{colorB.R, colorB.G, colorB.B, colorB.A}
	if srcA.want420(0, 0) == wantB || srcC.want420(0, 0) == wantB || srcA.want420(0, 0) == srcC.want420(0, 0) {
		t.Fatalf("test colors are not distinct")
	}

	c, vh, _ := newVideoTestClient(t, w, h, srcA, srcC)
	defer vh.release()
	s := c.gfx.surfaces[1]
	full := image.Rect(0, 0, w, h)
	strip := image.Rect(16, 16, 48, 48)
	partial := image.Rect(64, 0, 128, 64)

	// 1. Full-screen H.264 frame (color A = old window) enters VideoFrame fast path.
	mustGFX(t, c, avc420Frame(1, full)...)
	if vh.calls != 1 || !s.shown || s.mixed != 0 {
		t.Fatalf("after full video: calls=%d shown=%v mixed=%d", vh.calls, s.shown, s.mixed)
	}

	// 2. 16-aligned SolidFill (color B = revealed wallpaper strip) must raise mixed > 0.
	mustGFX(t, c, gfxStartFrame(2), gfxSolidFill(1, colorB, strip), gfxEndFrame(2))
	wantMixed := bytes.Count(s.video, []byte{blockOther})
	if s.shown || s.mixed != wantMixed || s.mixed != 4 {
		t.Fatalf("after SolidFill: shown=%v mixed=%d want=%d (4)", s.shown, s.mixed, wantMixed)
	}
	for y := strip.Min.Y; y < strip.Max.Y; y++ {
		for x := strip.Min.X; x < strip.Max.X; x++ {
			if got := pixelAt(c.fb, x, y); got != wantB {
				t.Fatalf("after SolidFill fb(%d,%d) = %v, want %v", x, y, got, wantB)
			}
		}
	}

	// 3. Partial H.264 update elsewhere must stay on RGBA path and preserve color B.
	mustGFX(t, c, avc420Frame(3, partial)...)
	if vh.calls != 1 || s.shown {
		t.Fatalf("partial video after SolidFill wrongly used VideoFrame: calls=%d shown=%v", vh.calls, s.shown)
	}
	if s.mixed != 4 || s.mixed != bytes.Count(s.video, []byte{blockOther}) {
		t.Fatalf("after partial video: mixed=%d, want 4", s.mixed)
	}
	for y := strip.Min.Y; y < strip.Max.Y; y++ {
		for x := strip.Min.X; x < strip.Max.X; x++ {
			if got := pixelAt(c.fb, x, y); got != wantB {
				t.Fatalf("strip reverted at (%d,%d) = %v, want %v (stale A=%v)", x, y, got, wantB, srcA.want420(x, y))
			}
		}
	}
	wantFB(t, c, srcC, partial)

	// 4. Repeated overlapping 16-aligned SolidFills must never drive mixed negative or to 0.
	for i, r := range []image.Rectangle{strip, strip, image.Rect(16, 16, 32, 32), image.Rect(0, 0, 64, 32)} {
		mustGFX(t, c, gfxStartFrame(uint32(4+i)), gfxSolidFill(1, colorB, r), gfxEndFrame(uint32(4+i)))
		want := bytes.Count(s.video, []byte{blockOther})
		if s.mixed <= 0 || s.mixed != want {
			t.Fatalf("repeat fill %d %v: mixed=%d, want=%d (> 0)", i, r, s.mixed, want)
		}
	}

	// 5. Full-screen H.264 frame restores mixed == 0 and cleanly re-enters VideoFrame.
	dec := c.gfx.video.(*avcDecoder).surfaces[1].dec.(*fakeH264)
	dec.pics = append(dec.pics, packMain(srcC))
	mustGFX(t, c, avc420Frame(10, full)...)
	if vh.calls != 2 || !s.shown || s.mixed != 0 {
		t.Fatalf("after full video restore: calls=%d shown=%v mixed=%d", vh.calls, s.shown, s.mixed)
	}
}

type scriptedH264Step struct {
	pic *YUV420
	ok  bool
	err error
}

type scriptedH264 struct {
	steps []scriptedH264Step
	idx   int
}

func (d *scriptedH264) Decode(_ []byte, pic *YUV420) (bool, error) {
	if d.idx >= len(d.steps) {
		return false, nil
	}
	st := d.steps[d.idx]
	d.idx++
	if st.err != nil || !st.ok {
		return false, st.err
	}
	p := st.pic
	pic.Width, pic.Height, pic.YStride, pic.CStride = p.Width, p.Height, p.YStride, p.CStride
	pic.Y = append(pic.Y[:0], p.Y...)
	pic.Cb = append(pic.Cb[:0], p.Cb...)
	pic.Cr = append(pic.Cr[:0], p.Cr...)
	return true, nil
}

func (*scriptedH264) Close() {}

type scriptedBufferH264 struct {
	*scriptedH264
	bufs *fakeBuffers
}

func (d scriptedBufferH264) DecodeBuffer(au []byte) (PixelBuffer, bool, error) {
	var pic YUV420
	ok, err := d.Decode(au, &pic)
	if err != nil || !ok {
		return PixelBuffer{}, false, err
	}
	return d.bufs.alloc(&pic), true, nil
}

func TestAVCDecoderLC0ChromaFailurePreservesMain(t *testing.T) {
	const w, h = 32, 32
	main1 := packMain(solidYUV444(w, h, 30, 128, 128))
	aux1 := packAuxV2(solidYUV444(w, h, 30, 140, 110))
	main2 := packMain(solidYUV444(w, h, 90, 128, 128))
	main3 := packMain(solidYUV444(w, h, 150, 128, 128))
	errChroma := errors.New("chroma decode failed")
	frame := gfxAVC444Frame{lc: 0}
	frame.luma.bitstream = []byte{0, 0, 0, 1, 0x65}
	frame.chroma.bitstream = []byte{0, 0, 0, 1, 0x65}

	for _, useBuffers := range []bool{false, true} {
		name := "planes"
		if useBuffers {
			name = "buffers"
		}
		t.Run(name, func(t *testing.T) {
			var bufs *fakeBuffers
			dec := &scriptedH264{
				steps: []scriptedH264Step{
					{pic: main1, ok: true},
					{pic: aux1, ok: true},
					{pic: main2, ok: true},
					{err: errChroma},
					{pic: main3, ok: true},
					{ok: false},
				},
			}
			d := newAVCDecoder(func() (H264Decoder, error) {
				if useBuffers {
					bufs = newFakeBuffers()
					return scriptedBufferH264{dec, bufs}, nil
				}
				return dec, nil
			})

			ok, err := d.Decode(1, image.Pt(w, h), frame)
			if !ok || err != nil {
				t.Fatalf("initial lc=0 decode: ok=%v err=%v", ok, err)
			}
			prevMain, prevAux := d.Pictures(1)
			if prevMain == nil || prevAux == nil {
				t.Fatalf("initial pictures nil: main=%v aux=%v", prevMain, prevAux)
			}
			if useBuffers {
				bufs.check(t, 2)
			}

			// Chroma error must preserve previous main and aux without leaking main2.
			ok, err = d.Decode(1, image.Pt(w, h), frame)
			if ok || !errors.Is(err, errChroma) {
				t.Fatalf("chroma error decode: ok=%v err=%v, want false, %v", ok, err, errChroma)
			}
			gotMain, gotAux := d.Pictures(1)
			if gotMain != prevMain || gotAux != prevAux {
				t.Fatalf("chroma error mutated pictures: got (%p,%p), want (%p,%p)", gotMain, gotAux, prevMain, prevAux)
			}
			if !useBuffers && !bytes.Equal(gotMain.yuv.Y, main1.Y) {
				t.Fatalf("chroma error overwrote main picture planes")
			}
			if useBuffers {
				bufs.check(t, 2)
			}

			// Chroma returning nil must also preserve previous main and aux without leaking main3.
			ok, err = d.Decode(1, image.Pt(w, h), frame)
			if ok || !errors.Is(err, errNoPicture) {
				t.Fatalf("chroma nil decode: ok=%v err=%v, want false, %v", ok, err, errNoPicture)
			}
			gotMain, gotAux = d.Pictures(1)
			if gotMain != prevMain || gotAux != prevAux {
				t.Fatalf("chroma nil mutated pictures: got (%p,%p), want (%p,%p)", gotMain, gotAux, prevMain, prevAux)
			}
			if !useBuffers && !bytes.Equal(gotMain.yuv.Y, main1.Y) {
				t.Fatalf("chroma nil overwrote main picture planes")
			}
			if useBuffers {
				bufs.check(t, 2)
			}

			d.DeleteSurface(1)
			if useBuffers {
				bufs.check(t, 0)
			}
		})
	}
}
