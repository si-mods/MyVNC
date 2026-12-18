// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"fmt"
	"image"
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
