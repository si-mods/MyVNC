// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/hiddendesktop"
	"github.com/si-mods/MyVNC/viewer"
)

type guiFakeHiddenBackend struct {
	mu     sync.Mutex
	w, h   int
	closed bool
}

func (b *guiFakeHiddenBackend) Size() (int, int) { return b.w, b.h }

func (b *guiFakeHiddenBackend) Capture() (*image.RGBA, error) {
	img := image.NewRGBA(image.Rect(0, 0, b.w, b.h))
	c := color.RGBA{R: 30, G: 160, B: 80, A: 255}
	for y := 0; y < b.h; y++ {
		for x := 0; x < b.w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img, nil
}

func (b *guiFakeHiddenBackend) PointerEvent(int, int, uint8) {}
func (b *guiFakeHiddenBackend) KeyEvent(uint32, bool)        {}
func (b *guiFakeHiddenBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return nil
}

func TestSettingsHiddenDesktopLifecycleAndPreview(t *testing.T) {
	a := newTestApp(t)
	a.hd.supported = true
	a.cfg.HiddenDesktopPort = 0 // ephemeral port for deterministic parallel test runs
	a.cfg.SecureOnly = true     // local preview must still work even when SecureOnly is enabled

	var (
		mu       sync.Mutex
		backends []*guiFakeHiddenBackend
	)
	a.hd.factory = func(opts hiddendesktop.Options) (hiddendesktop.Backend, error) {
		b := &guiFakeHiddenBackend{w: 320, h: 240}
		mu.Lock()
		backends = append(backends, b)
		mu.Unlock()
		return b, nil
	}
	t.Cleanup(func() { a.stopHiddenDesktop() })

	a.tt.Resize(1000, 820)
	a.tt.Frame()

	// Navigate to Settings -> Hidden Desktop.
	for _, step := range []string{"Settings", "Hidden Desktop"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatalf("click %q: %v; texts=%q", step, err, a.tt.Texts())
		}
		a.tt.Frame()
	}

	// Flip the Enable Hidden Desktop switch ON.
	r, ok := a.tt.Find("Enable Hidden Desktop")
	if !ok {
		t.Fatalf("missing Enable Hidden Desktop switch; texts=%q", a.tt.Texts())
	}
	a.tt.ClickAt(ui.Point{X: r.X + r.W + 20, Y: r.Y + r.H/2})
	a.tt.Frame()

	a.until("hidden desktop server running", func() bool { return a.hd.running && a.hd.port > 0 })

	// Password must be auto-generated in secrets, never written to config.json.
	pass := a.hiddenPassword()
	if len(pass) != 8 {
		t.Fatalf("expected 8-char auto-generated password in secrets, got %q", pass)
	}
	cfgPath := filepath.Join(a.dir, "config.json")
	saved, err := viewer.LoadConfig(cfgPath)
	if err != nil || !saved.HiddenDesktopEnabled {
		t.Fatalf("saved HiddenDesktopEnabled=%v err=%v", saved.HiddenDesktopEnabled, err)
	}

	// Copy Address and Copy Password actions write exact values to clipboard.
	if err := a.tt.Click("Copy Address"); err != nil {
		t.Fatalf("click Copy Address: %v", err)
	}
	a.tt.Frame()
	if got := a.svc.ReadClipboard(); !strings.HasPrefix(got, "vnc://127.0.0.1:") {
		t.Fatalf("copied address = %q, want vnc://127.0.0.1:<port>", got)
	}
	if err := a.tt.Click("Copy Password"); err != nil {
		t.Fatalf("click Copy Password: %v", err)
	}
	a.tt.Frame()
	if got := a.svc.ReadClipboard(); got != pass {
		t.Fatalf("copied password = %q, want %q", got, pass)
	}

	// Regenerate rotates the stored password and restarts cleanly.
	if err := a.tt.Click("Regenerate"); err != nil {
		t.Fatalf("click Regenerate: %v", err)
	}
	a.tt.Frame()
	a.until("restarted after password regeneration", func() bool {
		return a.hd.running && a.hiddenPassword() != pass
	})
	if a.hiddenPassword() == "" || a.hiddenPassword() == pass {
		t.Fatalf("password did not rotate: %q", a.hiddenPassword())
	}

	// Home view shows the running quick-access card even with 0 saved computers.
	a.closeSettings()
	a.tt.Frame()
	homeTexts := strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(homeTexts, "Hidden Desktop is running") || !strings.Contains(homeTexts, "Open Preview") {
		t.Fatalf("home view missing hidden desktop quick-access card; texts=%q", homeTexts)
	}

	// Open Preview opens a live local VNC tab without any unencrypted warning or auth prompt,
	// and does not pollute saved computers.
	if err := a.tt.Click("Open Preview"); err != nil {
		t.Fatalf("click Open Preview: %v", err)
	}
	a.tt.Frame()
	a.until("preview tab connected to hidden desktop", func() bool {
		return a.active != nil && a.active.sess != nil && a.active.localHidden
	})
	if a.active.warnOpen || a.active.authOpen {
		t.Fatalf("local preview should not show warn/auth dialogs (warn=%v auth=%v)", a.active.warnOpen, a.active.authOpen)
	}
	if len(a.cfg.Servers) != 0 {
		t.Fatalf("local preview should not add loopback target to saved Servers, got %v", a.cfg.Servers)
	}

	// Disconnect preview tab, return to Settings -> Hidden Desktop, and turn OFF.
	a.disconnect()
	a.tt.Frame()
	a.settingsPage = "hidden"
	a.openSettings()
	a.tt.Frame()
	r, ok = a.tt.Find("Enable Hidden Desktop")
	if !ok {
		t.Fatalf("missing switch on return; texts=%q", a.tt.Texts())
	}
	a.tt.ClickAt(ui.Point{X: r.X + r.W + 20, Y: r.Y + r.H/2})
	a.tt.Frame()
	if a.hd.running || a.cfg.HiddenDesktopEnabled {
		t.Fatalf("expected hidden desktop stopped (running=%v cfg=%v)", a.hd.running, a.cfg.HiddenDesktopEnabled)
	}

	mu.Lock()
	defer mu.Unlock()
	for i, b := range backends {
		b.mu.Lock()
		closed := b.closed
		b.mu.Unlock()
		if !closed {
			t.Errorf("backend[%d] was not closed on stop/restart", i)
		}
	}
}
