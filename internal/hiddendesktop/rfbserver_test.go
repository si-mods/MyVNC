// SPDX-License-Identifier: GPL-2.0-or-later

package hiddendesktop

import (
	"context"
	"errors"
	"image"
	"image/color"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/decode"
)

type fakeBackend struct {
	mu     sync.Mutex
	img    *image.RGBA
	ptrs   []ptrEv
	keys   []keyEv
	ptrCh  chan ptrEv
	keyCh  chan keyEv
	closed bool
}

type ptrEv struct {
	x, y int
	mask uint8
}

type keyEv struct {
	sym  uint32
	down bool
}

func newFakeBackend(w, h int, fill color.RGBA) *fakeBackend {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fillRect(img, img.Bounds(), fill)
	return &fakeBackend{
		img:   img,
		ptrCh: make(chan ptrEv, 16),
		keyCh: make(chan keyEv, 16),
	}
}

func fillRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func (f *fakeBackend) Size() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.img.Bounds().Dx(), f.img.Bounds().Dy()
}

func (f *fakeBackend) Capture() (*image.RGBA, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneRGBA(f.img), nil
}

func (f *fakeBackend) Paint(r image.Rectangle, c color.RGBA) {
	f.mu.Lock()
	fillRect(f.img, r, c)
	f.mu.Unlock()
}

func (f *fakeBackend) PointerEvent(x, y int, mask uint8) {
	ev := ptrEv{x: x, y: y, mask: mask}
	f.mu.Lock()
	f.ptrs = append(f.ptrs, ev)
	f.mu.Unlock()
	select {
	case f.ptrCh <- ev:
	default:
	}
}

func (f *fakeBackend) KeyEvent(sym uint32, down bool) {
	ev := keyEv{sym: sym, down: down}
	f.mu.Lock()
	f.keys = append(f.keys, ev)
	f.mu.Unlock()
	select {
	case f.keyCh <- ev:
	default:
	}
}

func (f *fakeBackend) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

type testRFBHandler struct {
	mu      sync.Mutex
	rects   []image.Rectangle
	fb      *image.RGBA
	updated chan struct{}
	client  *rfb.Client
}

func (h *testRFBHandler) Resize(w, h2 int) {}
func (h *testRFBHandler) Updated(r image.Rectangle) {
	h.mu.Lock()
	h.rects = append(h.rects, r)
	h.mu.Unlock()
}
func (h *testRFBHandler) UpdateDone() {
	h.mu.Lock()
	if h.client != nil && h.client.Framebuffer() != nil {
		h.fb = cloneRGBA(h.client.Framebuffer())
	}
	h.mu.Unlock()
	select {
	case h.updated <- struct{}{}:
	default:
	}
}
func (h *testRFBHandler) Bell()                           {}
func (h *testRFBHandler) Clipboard(string)                {}
func (h *testRFBHandler) Cursor(*image.RGBA, image.Point) {}
func (h *testRFBHandler) Name(string)                     {}

func TestRFBServerWithRealMyVNCClient(t *testing.T) {
	fb := newFakeBackend(320, 240, color.RGBA{R: 20, G: 40, B: 200, A: 255})
	srv, err := NewServer(fb, ServerConfig{
		DesktopName: "Test-Hidden",
		Password:    "pass1234",
		FPS:         30,
		JPEGQuality: 90,
	})
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-srvDone
	})

	addr := ln.Addr().String()

	// 1. Wrong password must fail VncAuth.
	hBad := &testRFBHandler{updated: make(chan struct{}, 4)}
	_, err = rfb.Dial(ctx, addr, rfb.Options{
		Password: func() (string, string, error) { return "", "wrongpw!", nil },
		Decoders: decode.New(),
	}, hBad)
	if err == nil {
		t.Fatal("expected wrong password to be rejected")
	}
	var authErr *rfb.AuthError
	if !errors.As(err, &authErr) {
		t.Fatalf("expected *rfb.AuthError, got %T: %v", err, err)
	}

	// 2. Valid password connects cleanly using MyVNC's real RFB client (Tight + Raw).
	h := &testRFBHandler{updated: make(chan struct{}, 16)}
	c, err := rfb.Dial(ctx, addr, rfb.Options{
		Password: func() (string, string, error) { return "", "pass1234", nil },
		Decoders: decode.New(),
	}, h)
	if err != nil {
		t.Fatalf("rfb.Dial with valid password: %v", err)
	}
	h.client = c
	runDone := make(chan error, 1)
	go func() { runDone <- c.Run() }()
	t.Cleanup(func() {
		_ = c.Close()
		<-runDone
	})

	// Wait for initial full-frame update.
	select {
	case <-h.updated:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial frame")
	}
	h.mu.Lock()
	gotPx := h.fb.RGBAAt(10, 10)
	h.rects = nil
	h.mu.Unlock()
	if gotPx.B < 180 || gotPx.R > 40 {
		t.Fatalf("initial pixel (10,10) = %+v, expected blue-ish (20,40,200)", gotPx)
	}

	// 3. Paint a green patch in the top-left tile and confirm incremental dirty update arrives.
	fb.Paint(image.Rect(0, 0, 64, 64), color.RGBA{R: 20, G: 220, B: 30, A: 255})
	select {
	case <-h.updated:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for incremental dirty update")
	}
	h.mu.Lock()
	gotGreen := h.fb.RGBAAt(32, 32)
	gotStillBlue := h.fb.RGBAAt(250, 180)
	dirtyRects := append([]image.Rectangle(nil), h.rects...)
	h.mu.Unlock()
	if gotGreen.G < 180 || gotGreen.B > 60 {
		t.Fatalf("updated pixel (32,32) = %+v, expected green-ish", gotGreen)
	}
	if gotStillBlue.B < 180 {
		t.Fatalf("untouched pixel (250,180) = %+v, expected blue-ish", gotStillBlue)
	}
	// Only the changed 128x128 tile should have been sent, not the entire 320x240 frame.
	for _, r := range dirtyRects {
		if r.Dx() == 320 && r.Dy() == 240 {
			t.Fatalf("expected incremental tile update, got full frame rect %v", r)
		}
	}

	// 4. Verify PointerEvent, KeyEvent, and isolated ClipboardText.
	if err := c.PointerEvent(1, 123, 88); err != nil {
		t.Fatalf("PointerEvent: %v", err)
	}
	select {
	case ev := <-fb.ptrCh:
		if ev.x != 123 || ev.y != 88 || ev.mask != 1 {
			t.Fatalf("got pointer event %+v, want (123,88,1)", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pointer event")
	}

	if err := c.KeyEvent('A', true); err != nil {
		t.Fatalf("KeyEvent: %v", err)
	}
	select {
	case ev := <-fb.keyCh:
		if ev.sym != 'A' || !ev.down {
			t.Fatalf("got key event %+v, want ('A',true)", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for key event")
	}

	if err := c.ClipboardText("isolated-clip"); err != nil {
		t.Fatalf("ClipboardText: %v", err)
	}
	if err := c.Flush(); err != nil {
		t.Fatalf("Flush after ClipboardText: %v", err)
	}
}

func TestServerTrackConnRejectsAfterCloseAllConns(t *testing.T) {
	srv, err := NewServer(newFakeBackend(64, 64, color.RGBA{A: 255}), ServerConfig{AllowNoAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	c1, s1 := net.Pipe()
	defer c1.Close()
	defer s1.Close()
	c2, s2 := net.Pipe()
	defer c2.Close()
	defer s2.Close()

	if !srv.trackConn(s1, true) {
		t.Fatal("expected trackConn before close to succeed")
	}
	srv.closeAllConns()
	if srv.trackConn(s2, true) {
		t.Fatal("expected trackConn after closeAllConns to be rejected")
	}
	// s1 must have been closed by closeAllConns.
	buf := make([]byte, 1)
	if _, err := c1.Read(buf); err == nil {
		t.Fatal("expected c1 to observe EOF/closed after closeAllConns")
	}
}
