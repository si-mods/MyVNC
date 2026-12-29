// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"errors"
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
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

	// Regenerate asks, then rotates the stored password and restarts cleanly.
	for range 2 {
		if err := a.tt.Click("Regenerate"); err != nil {
			t.Fatalf("click Regenerate: %v", err)
		}
		a.tt.Frame()
	}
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

	a.stopHiddenDesktop() // waits for its end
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

// openHiddenDesktopPage starts a fake hidden desktop and opens its page.
// starts counts the desktops made.
func openHiddenDesktopPage(t *testing.T) (a *testApp, starts func() int) {
	t.Helper()
	a = newTestApp(t)
	a.hd.supported = true
	a.cfg.HiddenDesktopPort = 0
	a.cfg.HiddenDesktopEnabled = true
	var mu sync.Mutex
	n := 0
	a.hd.factory = func(hiddendesktop.Options) (hiddendesktop.Backend, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		return &guiFakeHiddenBackend{w: 320, h: 240}, nil
	}
	t.Cleanup(a.stopHiddenDesktop)
	a.tt.Resize(1000, 1400)
	a.startHiddenDesktop()
	a.until("running", func() bool { return a.hd.running })
	a.settingsPage = "hidden"
	a.openSettings()
	a.tt.Frame()
	return a, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func (a *testApp) click(labels ...string) {
	a.t.Helper()
	for _, l := range labels {
		if err := a.tt.Click(l); err != nil {
			a.t.Fatal(err)
		}
		a.tt.Frame()
	}
}

// A changed setting must not end the programs in the running desktop: it
// waits until the user restarts it.
func TestHiddenDesktopSettingsWaitForARestart(t *testing.T) {
	a, starts := openHiddenDesktopPage(t)
	if a.tt.HasText("Restart Now") {
		t.Fatal("a restart is offered with nothing changed")
	}
	addr := a.hiddenDisplayAddr()
	a.click("Resolution", "1280x800", "Allow remote connections")
	if n := starts(); n != 1 || !a.hd.running {
		t.Fatalf("%d starts, running %v after changing settings", n, a.hd.running)
	}
	if a.cfg.HiddenDesktopResolution != "1280x800" || !a.cfg.HiddenDesktopLAN {
		t.Fatalf("not saved: %+v", a.hiddenDesktopSettings())
	}
	if got := a.hiddenDisplayAddr(); got != addr {
		t.Errorf("address %q before the restart, want %q", got, addr)
	}
	a.click("Restart Now")
	a.until("restarted", func() bool { return a.hd.running && starts() == 2 })
	if a.tt.HasText("Restart Now") {
		t.Error("a restart is still offered")
	}
}

// failingSecrets is a credential store that takes nothing new.
type failingSecrets struct{ memSecrets }

func (failingSecrets) Set(string, []byte, ...mygo.SecretOptions) error {
	return errors.New("store locked")
}

func TestHiddenDesktopRegenerateAsksAndSurvivesAFailure(t *testing.T) {
	a, starts := openHiddenDesktopPage(t)
	pass := a.hiddenPassword()
	a.click("Regenerate", "Cancel")
	if a.hiddenPassword() != pass || starts() != 1 {
		t.Fatal("Cancel changed the password")
	}
	a.secrets = failingSecrets{memSecrets{}}
	a.click("Regenerate", "Regenerate")
	if a.hiddenPassword() != pass || starts() != 1 || !a.hd.running {
		t.Error("a password that was not saved is in use")
	}
	if !a.tt.HasText("Open Preview") || !a.tt.HasText("Could not save the new password. The old one still works.") {
		t.Errorf("texts %q", a.tt.Texts())
	}
}

func TestPortFieldKeepsAWrongPortAndSaysWhy(t *testing.T) {
	a, starts := openHiddenDesktopPage(t)
	a.cfg.HiddenDesktopPort = 5901
	a.openSettings()
	a.tt.Frame()
	const wrong = "Enter a port from 1024 to 65535."
	retype := func(port string) {
		a.tt.Key(0, ui.KeyEnd)
		for range 5 {
			a.tt.Key(0, ui.KeyBackspace)
		}
		a.tt.Type(port)
	}
	a.click("Port")
	retype("80")
	a.click("Apply")
	if a.hd.portIn.text != "80" || a.cfg.HiddenDesktopPort != 5901 || !a.tt.HasText(wrong) {
		t.Fatalf("field %q, port %d, texts %q", a.hd.portIn.text, a.cfg.HiddenDesktopPort, a.tt.Texts())
	}
	a.click("Port")
	a.tt.Type("0")
	a.tt.Frame()
	if a.tt.HasText(wrong) {
		t.Error("the error stays while the port is edited")
	}
	// The first Escape puts the port back, the next leaves the settings.
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if !a.settingsOpen || a.hd.portIn.text != "5901" {
		t.Fatalf("after Escape: open %v, field %q", a.settingsOpen, a.hd.portIn.text)
	}
	retype("6000")
	a.closeSettings()
	a.tt.Frame()
	if a.settingsOpen || a.cfg.HiddenDesktopPort != 6000 || starts() != 1 {
		t.Errorf("after Back: open %v, port %d, %d starts", a.settingsOpen, a.cfg.HiddenDesktopPort, starts())
	}
}

// slowHiddenBackend takes a while to end.
type slowHiddenBackend struct{ guiFakeHiddenBackend }

func (b *slowHiddenBackend) Close() error {
	time.Sleep(700 * time.Millisecond)
	return nil
}

func TestHiddenDesktopStopDoesNotHoldTheWindow(t *testing.T) {
	a := newTestApp(t)
	a.hd.supported = true
	a.cfg.HiddenDesktopPort = 0
	a.hd.factory = func(hiddendesktop.Options) (hiddendesktop.Backend, error) {
		return &slowHiddenBackend{guiFakeHiddenBackend{w: 320, h: 240}}, nil
	}
	t.Cleanup(a.stopHiddenDesktop)
	a.startHiddenDesktop()
	a.until("running", func() bool { return a.hd.running })
	start := time.Now()
	a.startHiddenDesktop()
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Errorf("the window was held for %v", d)
	}
	a.until("running again", func() bool { return a.hd.running })
}
