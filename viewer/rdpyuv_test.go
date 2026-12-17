// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"fmt"
	"image"
	"slices"
	"sync"
	"testing"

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
	mu   sync.Mutex
	next uintptr
	refs map[uintptr]int
	pics map[uintptr]*rdp.YUV420
	errs []string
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
