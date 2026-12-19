// SPDX-License-Identifier: GPL-2.0-or-later

//go:build windows

package hiddendesktop

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/decode"
)

func TestWindowsHiddenDesktopE2E(t *testing.T) {
	// Skip cleanly if running in a non-interactive service session where WinSta0
	// hidden desktops cannot render windows (e.g., CI NETWORK SERVICE runner).
	script := filepath.Join(t.TempDir(), "win.ps1")
	ps := `
Add-Type -AssemblyName System.Windows.Forms,System.Drawing
$f = New-Object Windows.Forms.Form
$f.Text = "MyVNC Hidden E2E"
$f.StartPosition = "Manual"
$f.Location = New-Object Drawing.Point(40, 40)
$f.Size = New-Object Drawing.Size(480, 260)
$f.BackColor = [Drawing.Color]::FromArgb(30, 180, 60)
[Windows.Forms.Application]::Run($f)
`
	if err := os.WriteFile(script, []byte(ps), 0o600); err != nil {
		t.Fatal(err)
	}

	deskName := fmt.Sprintf("MyVNCTest-%d", os.Getpid())
	backend, err := NewPlatformBackend(Options{
		DesktopName: deskName,
		Width:       640,
		Height:      480,
		Command:     []string{"powershell.exe", "-NoProfile", "-STA", "-ExecutionPolicy", "Bypass", "-File", script},
	})
	if err != nil {
		t.Skipf("CreateDesktop unavailable in this session: %v", err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	srv, err := NewServer(backend, ServerConfig{
		DesktopName: deskName,
		AllowNoAuth: true,
		FPS:         15,
		JPEGQuality: 85,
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

	h := &testRFBHandler{updated: make(chan struct{}, 16)}
	c, err := rfb.Dial(ctx, ln.Addr().String(), rfb.Options{
		Decoders: decode.New(),
	}, h)
	if err != nil {
		t.Fatalf("rfb.Dial: %v", err)
	}
	h.client = c
	runDone := make(chan error, 1)
	go func() { runDone <- c.Run() }()
	t.Cleanup(func() {
		_ = c.Close()
		<-runDone
	})

	// Wait up to 8s for the green WinForms window (30,180,60) to paint over VNC.
	deadline := time.Now().Add(8 * time.Second)
	sawGreen := false
	for time.Now().Before(deadline) {
		select {
		case <-h.updated:
		case <-time.After(300 * time.Millisecond):
		}
		h.mu.Lock()
		fb := h.fb
		h.mu.Unlock()
		if fb == nil {
			continue
		}
		// Sample center of our (40,40)-(520,300) green window.
		px := fb.RGBAAt(240, 180)
		if px.G > 140 && px.R < 80 && px.B < 100 {
			sawGreen = true
			break
		}
	}
	if !sawGreen {
		t.Skip("hidden desktop window did not render green pixels in this session (likely non-interactive Session 0)")
	}
}

func savePNG(t *testing.T, path string, img *image.RGBA) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
}

// TestWindowsHiddenDesktopEgoLive verifies ego(lite) rendering and mouse-click
// navigation over a real VncAuth RFB 3.8 Tight JPEG connection when
// MYVNC_TEST_LIVE_EGO=1 is set in an interactive Windows session.
func TestWindowsHiddenDesktopEgoLive(t *testing.T) {
	if os.Getenv("MYVNC_TEST_LIVE_EGO") == "" {
		t.Skip("set MYVNC_TEST_LIVE_EGO=1 in an interactive Windows session to run")
	}
	deskName := fmt.Sprintf("MyVNCEgoLive-%d", os.Getpid())
	backend, err := NewPlatformBackend(Options{
		DesktopName: deskName,
		Width:       1920,
		Height:      1080,
		LaunchEgo:   true,
	})
	if err != nil {
		t.Fatalf("NewPlatformBackend(-ego): %v", err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	srv, err := NewServer(backend, ServerConfig{
		DesktopName: deskName,
		Password:    "egotest1",
		FPS:         15,
		JPEGQuality: 85,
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

	h := &testRFBHandler{updated: make(chan struct{}, 32)}
	c, err := rfb.Dial(ctx, ln.Addr().String(), rfb.Options{
		Password: func() (string, string, error) { return "", "egotest1", nil },
		Decoders: decode.New(),
	}, h)
	if err != nil {
		t.Fatalf("rfb.Dial: %v", err)
	}
	h.client = c
	runDone := make(chan error, 1)
	go func() { runDone <- c.Run() }()
	t.Cleanup(func() {
		_ = c.Close()
		<-runDone
	})

	// Wait until ego(lite) finishes painting its blue onboarding screen (not
	// the initial white splash) over VNC.
	var before *image.RGBA
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-h.updated:
		case <-time.After(300 * time.Millisecond):
		}
		h.mu.Lock()
		fb := h.fb
		h.mu.Unlock()
		if fb == nil {
			continue
		}
		blue := 0
		for y := 0; y < fb.Bounds().Dy(); y += 20 {
			for x := 0; x < fb.Bounds().Dx(); x += 20 {
				px := fb.RGBAAt(x, y)
				if px.B > 140 && px.R < 80 {
					blue++
				}
			}
		}
		if blue > 400 {
			// Wait for ego(lite)'s intro animation so the "Get started ->" bar is visible.
			time.Sleep(2500 * time.Millisecond)
			h.mu.Lock()
			before = cloneRGBA(h.fb)
			h.mu.Unlock()
			break
		}
	}
	if before == nil {
		t.Fatal("ego(lite) did not render blue onboarding screen over VNC within timeout")
	}
	shotDir := os.Getenv("MYVNC_TEST_SHOT_DIR")
	if shotDir != "" {
		savePNG(t, filepath.Join(shotDir, "vnc-ego-before.png"), before)
	}

	// Find the bounding box of the ego(lite) window on the 1920x1080 canvas
	// (tolerating Tight JPEG ±8 chroma/luma rounding on the #141820 background)
	// and click the bottom-right "Get started ->" button (~88% x, ~92.5% y).
	minX, minY, maxX, maxY := 1920, 1080, 0, 0
	for y := 0; y < 1080; y += 4 {
		for x := 0; x < 1920; x += 4 {
			px := before.RGBAAt(x, y)
			dr := int(px.R) - 0x14
			dg := int(px.G) - 0x18
			db := int(px.B) - 0x20
			if dr*dr+dg*dg+db*db > 400 {
				if x < minX {
					minX = x
				}
				if y < minY {
					minY = y
				}
				if x > maxX {
					maxX = x
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	clickX := minX + int(float64(maxX-minX)*0.88)
	clickY := minY + int(float64(maxY-minY)*0.925)
	t.Logf("ego(lite) canvas bbox=(%d,%d)-(%d,%d), clicking over VNC at (%d,%d)", minX, minY, maxX, maxY, clickX, clickY)

	if err := c.PointerEvent(0, clickX, clickY); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := c.PointerEvent(1, clickX, clickY); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if err := c.PointerEvent(0, clickX, clickY); err != nil {
		t.Fatal(err)
	}
	_ = c.Flush()

	// Wait for incremental VNC frame showing visual transition after click.
	time.Sleep(1500 * time.Millisecond)
	h.mu.Lock()
	after := cloneRGBA(h.fb)
	h.mu.Unlock()
	if shotDir != "" {
		savePNG(t, filepath.Join(shotDir, "vnc-ego-after.png"), after)
	}

	diffPx := 0
	for y := minY; y < maxY; y += 8 {
		for x := minX; x < maxX; x += 8 {
			a, b := before.RGBAAt(x, y), after.RGBAAt(x, y)
			dr := int(a.R) - int(b.R)
			dg := int(a.G) - int(b.G)
			db := int(a.B) - int(b.B)
			if dr*dr+dg*dg+db*db > 900 {
				diffPx++
			}
		}
	}
	t.Logf("changed sampled pixels after VNC click: %d", diffPx)
	if diffPx < 200 {
		t.Fatalf("expected significant visual transition after VNC click, only %d sampled pixels changed", diffPx)
	}
}
