// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"fmt"
	"image"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/rdp"
)

// fillPic sets every sample of pic: luma v, chroma v+1 and v+2.
func fillPic(pic *rdp.YUV420, v byte) {
	for i := range pic.Y {
		pic.Y[i] = v
	}
	for i := range pic.Cb {
		pic.Cb[i], pic.Cr[i] = v+1, v+2
	}
}

func newPic(w, h int) *rdp.YUV420 {
	cw, ch := (w+1)/2, (h+1)/2
	return &rdp.YUV420{Width: w, Height: h, YStride: w, CStride: cw,
		Y: make([]byte, w*h), Cb: make([]byte, cw*ch), Cr: make([]byte, cw*ch)}
}

// fakeBuffers is a pixel buffer allocator for tests: it counts references
// to each buffer and reports any use of one with none.
type fakeBuffers struct {
	mu       sync.Mutex
	next     uintptr
	refs     map[uintptr]int
	pics     map[uintptr]*rdp.YUV420
	failRead bool
	errs     []string
}

func newFakeBuffers() *fakeBuffers {
	return &fakeBuffers{refs: map[uintptr]int{}, pics: map[uintptr]*rdp.YUV420{}}
}

// picture returns a picture in a new buffer of pic.
func (f *fakeBuffers) picture(pic *rdp.YUV420) rdp.VideoPicture {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.refs[f.next], f.pics[f.next] = 1, pic
	return rdp.NewBufferPicture(rdp.PixelBuffer{Handle: f.next, Width: pic.Width, Height: pic.Height, Ops: f})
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
}

func (f *fakeBuffers) Release(h uintptr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.use(h, "Release")
	f.refs[h]--
}

func (f *fakeBuffers) ReadPlanes(h uintptr, _, _ int, dst *rdp.YUV420) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.use(h, "ReadPlanes")
	if f.failRead {
		return fmt.Errorf("read failed for buffer %d", h)
	}
	p := f.pics[h]
	dst.Width, dst.Height, dst.YStride, dst.CStride = p.Width, p.Height, p.YStride, p.CStride
	dst.Y = append(dst.Y[:0], p.Y...)
	dst.Cb = append(dst.Cb[:0], p.Cb...)
	dst.Cr = append(dst.Cr[:0], p.Cr...)
	return nil
}

// live returns how many references are held, failing on misuse.
func (f *fakeBuffers) live(t *testing.T) int {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.errs) > 0 {
		t.Fatalf("pixel buffers misused: %v", f.errs)
	}
	n := 0
	for _, r := range f.refs {
		n += r
	}
	return n
}

// videoFrame is one AVC444 frame as the client hands it over: a main and
// an aux picture in pixel buffers, luma over all of the desktop and chroma
// over a part, and the image they add up to. release drops the client's
// references.
func videoFrame(bufs *fakeBuffers, w, h int, v byte) (ups []rdp.VideoUpdate, img *rdp.VideoImage, release func()) {
	// The decoder's pictures are padded to whole macroblocks, as a real one's.
	mp, ap := newPic(w, 48), newPic(w, 48)
	fillPic(mp, v)
	fillPic(ap, v+3)
	main, aux := bufs.picture(mp), bufs.picture(ap)
	chroma := []image.Rectangle{image.Rect(0, 0, 16, 16)}
	ups = []rdp.VideoUpdate{{Mode: rdp.VideoAVC444v1, Main: main, Aux: aux, Luma: []image.Rectangle{image.Rect(0, 0, w, h)}, Chroma: chroma}}
	img = rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC444v1, main, aux, chroma)
	return ups, img, func() {
		main.Release()
		aux.Release()
		img.Release()
	}
}

// The read loop hands frames over while the UI goroutine draws them: each
// is drawn once, in order, its pictures held exactly until the UI is done
// with them (run with -race), and the last one kept for Snapshot until the
// session lets go of it.
func TestVideoFrameBufferOwnership(t *testing.T) {
	const w, h, frames = 64, 34, 200
	bufs := newFakeBuffers()
	ui := make(chan func(), 1)
	s := &Session{post: func(f func()) { ui <- f }, free: make(chan struct{}, 1), done: make(chan struct{})}
	s.free <- struct{}{}
	uiDone := make(chan error)
	go func() {
		// Checks one frame; after a failure the UI keeps drawing frames,
		// so the read loop does not block.
		n := 0
		check := func() error {
			p, err := s.lastVideo.Main.ReadPlanes()
			if err != nil {
				return err
			}
			if v := p.Y[0]; v != byte(n) {
				return fmt.Errorf("frame %d shown as the %dth", v, n)
			}
			n++
			if bw, bh := s.Screen.Size(); bw != w || bh != h || s.Shown != nil || !s.videoOn {
				return fmt.Errorf("screen %dx%d, Shown %v, video %v", bw, bh, s.Shown != nil, s.videoOn)
			}
			return nil
		}
		var err error
		for f := range ui {
			f()
			if err == nil {
				err = check()
			}
		}
		uiDone <- err
	}()
	for i := range frames {
		ups, img, release := videoFrame(bufs, w, h, byte(i))
		if !s.VideoFrame(ups, img) {
			t.Fatal("VideoFrame refused")
		}
		release()
	}
	<-s.free // the last frame is shown
	close(ui)
	if err := <-uiDone; err != nil {
		t.Fatal(err)
	}
	if s.Presented != frames {
		t.Fatalf("Presented = %d, want %d", s.Presented, frames)
	}
	if n := bufs.live(t); n != 2 {
		t.Fatalf("%d buffer references live, want the last frame's 2", n)
	}
	// The snapshot is the client's conversion of what the GPU shows.
	want, err := s.lastVideo.RGBA(nil)
	if err != nil {
		t.Fatal(err)
	}
	if snap := s.Snapshot(); snap == nil || !slices.Equal(snap.Pix, want.Pix) {
		t.Fatalf("Snapshot is not the last frame")
	}
	s.ReleaseVideo()
	if n := bufs.live(t); n != 0 {
		t.Fatalf("%d buffer references live after ReleaseVideo", n)
	}
	// A frame the UI draws after that lets go of its pictures at once.
	ups, img, release := videoFrame(bufs, w, h, 1)
	s.post = func(f func()) { f() }
	s.free <- struct{}{}
	s.VideoFrame(ups, img)
	release()
	if n := bufs.live(t); n != 0 || s.lastVideo != nil {
		t.Fatalf("%d buffer references live after a frame past ReleaseVideo", n)
	}
}

// A rotated display shows the frame converted to RGBA; turning it back
// draws the whole desktop as video again.
func TestVideoFrameRotation(t *testing.T) {
	const w, h = 48, 32
	bufs := newFakeBuffers()
	s := &Session{post: func(f func()) { f() }, free: make(chan struct{}, 1), done: make(chan struct{})}
	s.free <- struct{}{}
	s.rotation.Store(90)
	ups, img, release := videoFrame(bufs, w, h, 50)
	s.VideoFrame(ups, img)
	release()
	if s.Shown == nil || s.Shown.Rect.Dx() != h || s.Shown.Rect.Dy() != w || s.videoOn || s.lastVideo == nil {
		t.Fatalf("rotated: Shown %v, video %v", s.Shown != nil, s.videoOn)
	}
	s.SetRotation(0)
	if bw, bh := s.Screen.Size(); s.Shown != nil || !s.videoOn || bw != w || bh != h {
		t.Fatalf("turned back: Shown %v, video %v, screen %dx%d", s.Shown != nil, s.videoOn, bw, bh)
	}
	if snap := s.Snapshot(); snap == nil || snap.Rect.Dx() != w {
		t.Fatalf("Snapshot after rotation: %v", snap)
	}
	s.ReleaseVideo()
	if n := bufs.live(t); n != 0 {
		t.Fatalf("%d buffer references live", n)
	}
}

// A headless session wants the framebuffer: it refuses pictures.
func TestVideoFrameHeadlessRefuses(t *testing.T) {
	s := &Session{OnFrame: func(*image.RGBA, []image.Rectangle) {}}
	img := rdp.NewVideoImage(image.Pt(2, 2), rdp.VideoAVC420, rdp.NewPlanesPicture(newPic(2, 2)), rdp.VideoPicture{}, nil)
	if s.VideoFrame(img.Updates(), img) {
		t.Fatal("a headless session took a picture")
	}
}

// BenchmarkVideoFrame1080p is the viewer's CPU time for a 1920x1080 RDP
// AVC420 frame in memory: VideoFrame on the read loop plus UpdateVideo on
// the UI thread, which converts it on the CPU off macOS. With pixel
// buffers, on macOS, the GPU converts it.
func BenchmarkVideoFrame1080p(b *testing.B) {
	s := &Session{post: func(f func()) { f() }, free: make(chan struct{}, 1), done: make(chan struct{})}
	s.free <- struct{}{}
	pic := rdp.NewPlanesPicture(newPic(1920, 1088))
	img := rdp.NewVideoImage(image.Pt(1920, 1080), rdp.VideoAVC420, pic, rdp.VideoPicture{}, nil)
	ups := img.Updates()
	b.SetBytes(1920 * 1080)
	for range b.N {
		s.VideoFrame(ups, img)
	}
}

func TestVideoFramePipelining(t *testing.T) {
	const w, h = 64, 34
	bufs := newFakeBuffers()
	ui := make(chan func(), 4)
	stateChanges := 0
	s := &Session{
		post:      func(func()) { t.Fatal("default post used instead of postFrame") },
		free:      make(chan struct{}, 1),
		videoFree: make(chan struct{}, 2),
		done:      make(chan struct{}),
	}
	s.free <- struct{}{}
	s.videoFree <- struct{}{}
	s.videoFree <- struct{}{}
	s.SetFramePoster(func(f func()) { ui <- f }, func() { stateChanges++ })

	// Two frames pipeline without blocking even before the UI runs either.
	for i := range 2 {
		ups, img, release := videoFrame(bufs, w, h, byte(i))
		if !s.VideoFrame(ups, img) {
			t.Fatalf("VideoFrame %d refused", i)
		}
		release()
	}
	if len(ui) != 2 {
		t.Fatalf("queued %d frames, want 2", len(ui))
	}

	// Third frame blocks until the first UI frame completes.
	ups2, img2, release2 := videoFrame(bufs, w, h, 2)
	sent3 := make(chan struct{})
	go func() {
		s.VideoFrame(ups2, img2)
		release2()
		close(sent3)
	}()
	select {
	case <-sent3:
		t.Fatal("third VideoFrame did not wait on depth-2 pipeline")
	case <-time.After(30 * time.Millisecond):
	}

	// Drain frame 0; frame 2 unblocks.
	(<-ui)()
	select {
	case <-sent3:
	case <-time.After(time.Second):
		t.Fatal("third VideoFrame did not unblock after UI drained frame 0")
	}
	if stateChanges != 1 {
		t.Fatalf("stateChanges = %d after frame 0, want 1", stateChanges)
	}
	// Drain frames 1 and 2; size did not change, so stateChanges stays 1.
	(<-ui)()
	(<-ui)()
	if stateChanges != 1 || s.Presented != 3 {
		t.Fatalf("stateChanges=%d Presented=%d, want 1 and 3", stateChanges, s.Presented)
	}
	p, err := s.lastVideo.Main.ReadPlanes()
	if err != nil || p.Y[0] != 2 {
		t.Fatalf("last frame Y[0]=%d err=%v, want 2", p.Y[0], err)
	}
	s.ReleaseVideo()
	if n := bufs.live(t); n != 0 {
		t.Fatalf("%d buffer references live after ReleaseVideo", n)
	}
}

func TestPresentVideoUpdateYUVNonDarwin(t *testing.T) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		t.Skip("UpdateYUV fast path is Linux-only; macOS and Windows use UpdateVideo on GPU")
	}
	const w, h = 64, 32
	s := &Session{
		post:      func(f func()) { f() },
		free:      make(chan struct{}, 1),
		videoFree: make(chan struct{}, 2),
		done:      make(chan struct{}),
	}
	s.free <- struct{}{}
	s.videoFree <- struct{}{}
	s.videoFree <- struct{}{}

	// 1. Unpadded full-frame AVC420 hits UpdateYUV and sets videoOn = false.
	pic := newPic(w, h)
	fillPic(pic, 80)
	img := rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC420, rdp.NewPlanesPicture(pic), rdp.VideoPicture{}, nil)
	defer img.Release()
	s.VideoFrame(img.Updates(), img)
	if s.videoOn || s.Screen == nil {
		t.Fatalf("unpadded full-frame AVC420: videoOn=%v Screen=%v, want false/non-nil", s.videoOn, s.Screen != nil)
	}
	if bw, bh := s.Screen.Size(); bw != w || bh != h {
		t.Fatalf("Screen size = %dx%d, want %dx%d", bw, bh, w, h)
	}

	// 2. Macroblock-padded AVC420 falls back to UpdateVideo and sets videoOn = true.
	padded := newPic(w, 48)
	fillPic(padded, 120)
	imgPad := rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC420, rdp.NewPlanesPicture(padded), rdp.VideoPicture{}, nil)
	s.VideoFrame(imgPad.Updates(), imgPad)
	imgPad.Release()
	if !s.videoOn {
		t.Fatal("padded AVC420 did not fall back to UpdateVideo (videoOn=false)")
	}

	// 3. Unpadded full-frame AVC420 switches back cleanly to UpdateYUV (videoOn = false).
	s.VideoFrame(img.Updates(), img)
	if s.videoOn {
		t.Fatal("second unpadded AVC420 kept videoOn=true")
	}

	// 4. Switching from UpdateYUV to AVC444 seamlessly restarts UpdateVideo via !s.videoOn.
	bufs := newFakeBuffers()
	ups444, img444, rel444 := videoFrame(bufs, w, h, 33)
	s.VideoFrame(ups444, img444)
	rel444()
	if !s.videoOn {
		t.Fatal("AVC444 after UpdateYUV did not set videoOn=true")
	}
	s.ReleaseVideo()
	if n := bufs.live(t); n != 0 {
		t.Fatalf("%d buffer references live after ReleaseVideo", n)
	}
}

func TestPresentVideoFailedReadPlanesKeepsLastVideo(t *testing.T) {
	const w, h = 64, 32

	// Empty update list never drops the previously retained VideoImage (all OSes).
	// Use a macroblock-padded frame so videoOn=true on all OSes and presentVideo
	// preserves the passed ups slice rather than expanding img.Updates().
	{
		s := &Session{post: func(f func()) { f() }, free: make(chan struct{}, 1), done: make(chan struct{})}
		s.free <- struct{}{}
		pic0 := newPic(w, 48)
		fillPic(pic0, 42)
		img0 := rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC420, rdp.NewPlanesPicture(pic0), rdp.VideoPicture{}, nil)
		defer img0.Release()
		s.VideoFrame(img0.Updates(), img0)
		if s.lastVideo != img0 || !s.videoOn || s.Presented != 1 {
			t.Fatalf("after frame 0: lastVideo=%p videoOn=%v Presented=%d", s.lastVideo, s.videoOn, s.Presented)
		}
		pic1 := newPic(w, 48)
		img1 := rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC420, rdp.NewPlanesPicture(pic1), rdp.VideoPicture{}, nil)
		defer img1.Release()
		s.presentVideo([]rdp.VideoUpdate{{Mode: rdp.VideoAVC420, Main: img1.Main}}, img1.Retain())
		if s.lastVideo != img0 || s.Presented != 1 {
			t.Fatalf("empty Luma update displaced lastVideo: lastVideo=%p want %p, Presented=%d", s.lastVideo, img0, s.Presented)
		}
		s.ReleaseVideo()
	}

	if runtime.GOOS == "darwin" {
		t.Skip("ReadPlanes path in drawVideo is non-darwin for buffer pictures")
	}

	bufs := newFakeBuffers()
	s := &Session{post: func(f func()) { f() }, free: make(chan struct{}, 1), done: make(chan struct{})}
	s.free <- struct{}{}

	// Frame 0: unpadded full-frame AVC420 uses UpdateVideo (videoOn = true) on
	// Windows D3D11 GPU and UpdateYUV (videoOn = false) on Linux.
	wantVideoOn := runtime.GOOS == "windows"
	p0 := newPic(w, h)
	fillPic(p0, 10)
	m0 := bufs.picture(p0)
	img0 := rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC420, m0, rdp.VideoPicture{}, nil)
	s.VideoFrame(img0.Updates(), img0)
	m0.Release()
	img0.Release()
	if s.lastVideo != img0 || s.videoOn != wantVideoOn || s.Presented != 1 {
		t.Fatalf("after frame 0: lastVideo=%p videoOn=%v Presented=%d (want videoOn=%v)", s.lastVideo, s.videoOn, s.Presented, wantVideoOn)
	}
	if n := bufs.live(t); n != 1 {
		t.Fatalf("live refs after frame 0 = %d, want 1", n)
	}

	// Frame 1: ReadPlanes fails -> presentVideo must release img1 and keep img0 retained.
	p1 := newPic(w, h)
	fillPic(p1, 99)
	m1 := bufs.picture(p1)
	img1 := rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC420, m1, rdp.VideoPicture{}, nil)
	bufs.mu.Lock()
	bufs.failRead = true
	bufs.mu.Unlock()
	s.VideoFrame(img1.Updates(), img1)
	m1.Release()
	img1.Release()

	if s.lastVideo != img0 {
		t.Fatalf("failed ReadPlanes replaced lastVideo: got %p, want %p", s.lastVideo, img0)
	}
	if s.Presented != 1 || s.videoOn != wantVideoOn {
		t.Fatalf("failed ReadPlanes mutated state: Presented=%d videoOn=%v, want 1/%v", s.Presented, s.videoOn, wantVideoOn)
	}
	if n := bufs.live(t); n != 1 {
		t.Fatalf("live refs after failed ReadPlanes = %d, want 1 (frame 0 kept, frame 1 released)", n)
	}
	bufs.mu.Lock()
	bufs.failRead = false
	bufs.mu.Unlock()
	got, err := s.lastVideo.Main.ReadPlanes()
	if err != nil || got.Y[0] != 10 {
		t.Fatalf("retained frame 0 planes = (Y[0]=%d, err=%v), want 10", got.Y[0], err)
	}
	s.ReleaseVideo()
	if n := bufs.live(t); n != 0 {
		t.Fatalf("live refs after ReleaseVideo = %d, want 0", n)
	}
}

func TestPresentVideoWindowsUsesUpdateVideo(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows D3D11 UpdateVideo primary path test")
	}
	const w, h = 64, 32
	s := &Session{
		post:      func(f func()) { f() },
		free:      make(chan struct{}, 1),
		videoFree: make(chan struct{}, 2),
		done:      make(chan struct{}),
	}
	s.free <- struct{}{}
	s.videoFree <- struct{}{}
	s.videoFree <- struct{}{}

	// Unpadded full-frame AVC420 keeps videoOn = true (D3D11 GPU shader path).
	pic := newPic(w, h)
	fillPic(pic, 80)
	img := rdp.NewVideoImage(image.Pt(w, h), rdp.VideoAVC420, rdp.NewPlanesPicture(pic), rdp.VideoPicture{}, nil)
	defer img.Release()
	s.VideoFrame(img.Updates(), img)
	if !s.videoOn || s.Screen == nil {
		t.Fatalf("Windows full-frame AVC420: videoOn=%v Screen=%v, want true/non-nil", s.videoOn, s.Screen != nil)
	}

	// Partial AVC420 rect keeps videoOn = true.
	partial := []rdp.VideoUpdate{{Mode: rdp.VideoAVC420, Main: img.Main, Luma: []image.Rectangle{image.Rect(4, 4, 24, 20)}}}
	s.VideoFrame(partial, img)
	if !s.videoOn {
		t.Fatal("Windows partial AVC420 cleared videoOn")
	}

	// Switching to AVC444 stays on videoOn = true seamlessly.
	bufs := newFakeBuffers()
	ups444, img444, rel444 := videoFrame(bufs, w, h, 33)
	s.VideoFrame(ups444, img444)
	rel444()
	if !s.videoOn {
		t.Fatal("Windows AVC444 cleared videoOn")
	}
	s.ReleaseVideo()
	if n := bufs.live(t); n != 0 {
		t.Fatalf("%d buffer references live after ReleaseVideo", n)
	}
}
