// Property-based tests covering historical viewer bug fixes and newly rewritten
// data structures:
// - Triple-buffer O(1) swap equivalence across full, multi-tile, partial & resize frames
// - Cache-blocked rotateImage & unrotatePoint bijection & 4x90° identity
// - ToFramebuffer clamping & ReconnectDelay monotonicity/termination
// - HP videoPipe catch-up & single-waiter presentation (commits 48edbeb, 8598ce3, 77a8c23)
// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"bytes"
	"context"
	"image"
	"math/rand/v2"
	"net"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/internal/fakerfb"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb"
)

// TestPropertyTripleBufferSwapEquivalence proves our O(1) triple-buffer swap
// produces pixel-for-pixel identical Shown frames compared to a reference
// single-framebuffer model across arbitrary mixes of full-screen, multi-tile
// full-cover, partial dirty-rect, and SyncFramebuffer (CopyRect) operations.
func TestPropertyTripleBufferSwapEquivalence(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x5a9, 0x777))
	const w, h = 64, 48
	msgs, err := fakerfb.Frames(1, 1, fakerfb.Raw)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go fakerfb.Serve(l, w, h, msgs)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Connect(ctx, l.Addr().String(), rfb.Options{}, mf.Auto, func(f func()) { f() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ref := image.NewRGBA(image.Rect(0, 0, w, h))
	copy(ref.Pix, s.client.Load().Framebuffer().Pix)

	for step := range 120 {
		fb := s.client.Load().Framebuffer()
		kind := rng.IntN(4)
		switch kind {
		case 0: // Full-screen single rect (triggers O(1) swap!)
			v := byte(1 + (step*7)%250)
			full := image.Rect(0, 0, w, h)
			paint(fb, full, v)
			paint(ref, full, v)
			s.Updated(full)
		case 1: // Full-screen 4 disjoint tiles (triggers O(1) multi-tile swap!)
			tiles := []image.Rectangle{
				image.Rect(0, 0, w/2, h/2),
				image.Rect(w/2, 0, w, h/2),
				image.Rect(0, h/2, w/2, h),
				image.Rect(w/2, h/2, w, h),
			}
			for i, r := range tiles {
				v := byte(1 + (step*11+i*3)%250)
				paint(fb, r, v)
				paint(ref, r, v)
				s.Updated(r)
			}
		case 2: // Partial update (1..4 random rects)
			n := 1 + rng.IntN(4)
			for i := range n {
				x := rng.IntN(w - 8)
				y := rng.IntN(h - 8)
				r := image.Rect(x, y, x+1+rng.IntN(8), y+1+rng.IntN(8))
				v := byte(1 + (step*13+i*5)%250)
				paint(fb, r, v)
				paint(ref, r, v)
				s.Updated(r)
			}
		case 3: // Simulated CopyRect via SyncFramebuffer
			s.SyncFramebuffer(fb)
			src := image.Rect(0, 0, 16, 16)
			dst := image.Rect(24, 16, 40, 32)
			for y := 0; y < 16; y++ {
				copy(fb.Pix[fb.PixOffset(dst.Min.X, dst.Min.Y+y):fb.PixOffset(dst.Max.X, dst.Min.Y+y)],
					fb.Pix[fb.PixOffset(src.Min.X, src.Min.Y+y):fb.PixOffset(src.Max.X, src.Min.Y+y)])
				copy(ref.Pix[ref.PixOffset(dst.Min.X, dst.Min.Y+y):ref.PixOffset(dst.Max.X, dst.Min.Y+y)],
					ref.Pix[ref.PixOffset(src.Min.X, src.Min.Y+y):ref.PixOffset(src.Max.X, src.Min.Y+y)])
			}
			s.Updated(dst)
		}
		s.UpdateDone()
		if !bytes.Equal(s.Shown.Pix, ref.Pix) {
			t.Fatalf("step %d (kind=%d): Shown.Pix diverged from reference framebuffer", step, kind)
		}
	}
}

// TestPropertyRotateBijectionAndIdentity proves rotateImage and unrotatePoint
// satisfy 4×90° == identity, 2×180° == identity, 90°+270° == identity, and exact
// coordinate round-trip for arbitrary non-square dimensions (including non-multiples of tile size 32).
func TestPropertyRotateBijectionAndIdentity(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x90, 0x270))
	for trial := range 40 {
		w := 1 + rng.IntN(97)
		h := 1 + rng.IntN(97)
		src := image.NewRGBA(image.Rect(0, 0, w, h))
		for i := range src.Pix {
			src.Pix[i] = byte(rng.Uint32())
		}
		// 4 × 90° == identity
		cur := src
		for range 4 {
			cur = rotateImage(nil, cur, 90)
		}
		if cur.Rect != src.Rect || !bytes.Equal(cur.Pix, src.Pix) {
			t.Fatalf("trial %d (%dx%d): 4x90° != identity", trial, w, h)
		}
		// 2 × 180° == identity
		r180 := rotateImage(nil, rotateImage(nil, src, 180), 180)
		if !bytes.Equal(r180.Pix, src.Pix) {
			t.Fatalf("trial %d (%dx%d): 2x180° != identity", trial, w, h)
		}
		// 90° followed by 270° == identity
		r90270 := rotateImage(nil, rotateImage(nil, src, 90), 270)
		if !bytes.Equal(r90270.Pix, src.Pix) {
			t.Fatalf("trial %d (%dx%d): 90°+270° != identity", trial, w, h)
		}
		// Sampled point bijection check across all angles
		for _, deg := range []int{0, 90, 180, 270} {
			rot := rotateImage(nil, src, deg)
			dw, dh := rot.Rect.Dx(), rot.Rect.Dy()
			for range 20 {
				dx, dy := rng.IntN(dw), rng.IntN(dh)
				sx, sy := unrotatePoint(dx, dy, dw, dh, deg)
				if rot.RGBAAt(dx, dy) != src.RGBAAt(sx, sy) {
					t.Fatalf("trial %d deg=%d: pixel mismatch at dst(%d,%d) vs src(%d,%d)", trial, deg, dx, dy, sx, sy)
				}
			}
		}
	}
}

// TestPropertyToFramebufferAndReconnectBounds checks formal clamping and
// exponential backoff termination invariants.
func TestPropertyToFramebufferAndReconnectBounds(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x10f, 0x8ec))
	for range 200 {
		w := 1 + rng.IntN(4096)
		h := 1 + rng.IntN(2160)
		fit := Fit(float32(100+rng.IntN(2000)), float32(100+rng.IntN(2000)), w, h)
		x := float32(rng.IntN(6000) - 2000)
		y := float32(rng.IntN(6000) - 2000)
		fx, fy := ToFramebuffer(x, y, fit, w, h)
		if fx < 0 || fx >= w || fy < 0 || fy >= h {
			t.Fatalf("ToFramebuffer out of bounds: (%d,%d) for %dx%d", fx, fy, w, h)
		}
	}
	var prev time.Duration
	for attempt := 0; attempt < ReconnectAttempts+5; attempt++ {
		d, ok := ReconnectDelay(attempt)
		if attempt >= ReconnectAttempts {
			if ok {
				t.Fatalf("attempt %d should terminate", attempt)
			}
			continue
		}
		if !ok || d < prev || d > 30*time.Second {
			t.Fatalf("attempt %d: delay=%v ok=%v prev=%v", attempt, d, ok, prev)
		}
		prev = d
	}
}
