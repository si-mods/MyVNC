// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"fmt"
	"image"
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

// The read loop reuses the decoder's picture and the session's two buffers
// while the UI goroutine shows them: the picture a bitmap holds must never
// change under it (run with -race), nor show two frames at once.
func TestVideoFrameBufferOwnership(t *testing.T) {
	const w, h, frames = 64, 34, 300
	ui := make(chan func(), 1)
	s := &Session{post: func(f func()) { ui <- f }, free: make(chan struct{}, 1), done: make(chan struct{})}
	s.free <- struct{}{}
	uiDone := make(chan error)
	go func() {
		// Checks one frame; after a failure the UI keeps showing frames,
		// so the read loop does not block.
		n := 0
		check := func() error {
			p := s.lastYUV
			v := p.Y[0]
			if v != byte(n) {
				return fmt.Errorf("frame %d shown as the %dth", v, n)
			}
			n++
			for _, y := range p.Y {
				if y != v {
					return fmt.Errorf("frame %d torn: luma %d", v, y)
				}
			}
			for i := range p.Cb {
				if p.Cb[i] != v+1 || p.Cr[i] != v+2 {
					return fmt.Errorf("frame %d torn: chroma %d %d", v, p.Cb[i], p.Cr[i])
				}
			}
			if bw, bh := s.Screen.Size(); bw != w || bh != h || s.Shown != nil {
				return fmt.Errorf("screen %dx%d, Shown %v", bw, bh, s.Shown != nil)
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
	// The decoder's picture is padded to whole macroblocks, as a real one.
	pic := newPic(w, 48)
	for i := range frames {
		fillPic(pic, byte(i))
		if !s.VideoFrame(pic, image.Pt(w, h)) {
			t.Fatal("VideoFrame refused")
		}
	}
	<-s.free // the last frame is shown
	close(ui)
	if err := <-uiDone; err != nil {
		t.Fatal(err)
	}
	if s.Presented != frames {
		t.Fatalf("Presented = %d, want %d", s.Presented, frames)
	}
	// Mid grey, chroma near neutral: the snapshot converts it.
	fillPic(s.lastYUV, 128)
	if px := s.Snapshot().RGBAAt(5, 5); px.A != 0xFF || px.R < 125 || px.R > 131 {
		t.Fatalf("Snapshot pixel %v", px)
	}
}

// A headless session wants the framebuffer: it refuses pictures.
func TestVideoFrameHeadlessRefuses(t *testing.T) {
	s := &Session{OnFrame: func(*image.RGBA, []image.Rectangle) {}}
	if s.VideoFrame(newPic(2, 2), image.Pt(2, 2)) {
		t.Fatal("a headless session took a picture")
	}
}

// BenchmarkVideoFrame1080p is the viewer's CPU time for a 1920x1080 RDP
// H.264 picture: VideoFrame's copy on the read loop plus UpdateYUV on the
// UI thread (its chroma interleaved); the GPU converts it.
func BenchmarkVideoFrame1080p(b *testing.B) {
	s := &Session{post: func(f func()) { f() }, free: make(chan struct{}, 1), done: make(chan struct{})}
	s.free <- struct{}{}
	pic := newPic(1920, 1088)
	b.SetBytes(1920 * 1080)
	for range b.N {
		s.VideoFrame(pic, image.Pt(1920, 1080))
	}
}
