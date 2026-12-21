// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/viewer"
)

type fakeMacHostHandle struct {
	ready    macHostReady
	stopped  chan struct{}
	stopOnce sync.Once
	wasStop  bool
	onCmd    func(cmd string) error
	cmds     []string
	mu       sync.Mutex
}

func newFakeMacHostHandle(r macHostReady) *fakeMacHostHandle {
	return &fakeMacHostHandle{
		ready:   r,
		stopped: make(chan struct{}),
	}
}

func (h *fakeMacHostHandle) Ready() macHostReady { return h.ready }
func (h *fakeMacHostHandle) Wait() error         { <-h.stopped; return nil }
func (h *fakeMacHostHandle) SendCommand(cmd string) error {
	h.mu.Lock()
	h.cmds = append(h.cmds, cmd)
	fn := h.onCmd
	h.mu.Unlock()
	if fn != nil {
		return fn(cmd)
	}
	return nil
}
func (h *fakeMacHostHandle) Stop() error {
	h.stopOnce.Do(func() {
		h.mu.Lock()
		h.wasStop = true
		h.mu.Unlock()
		close(h.stopped)
	})
	return nil
}

func TestSettingsMacHostLifecycleAndPermissions(t *testing.T) {
	a := newTestApp(t)
	a.mh.supported = true

	var (
		mu      sync.Mutex
		reqs    []macHostStartReq
		handles []*fakeMacHostHandle
		opened  []string
		srGrant bool
		axGrant bool
	)
	a.mh.openURL = func(u string) {
		mu.Lock()
		opened = append(opened, u)
		mu.Unlock()
	}
	a.mh.runner = func(ctx context.Context, req macHostStartReq) (macHostHandle, error) {
		mu.Lock()
		reqs = append(reqs, req)
		h := newFakeMacHostHandle(macHostReady{
			Event:           "ready",
			Port:            req.Port,
			Fingerprint:     "AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99",
			VirtualDisplay:  req.VirtualDisplay,
			Audio:           req.Audio,
			ScreenRecording: srGrant,
			Accessibility:   axGrant,
		})
		handles = append(handles, h)
		mu.Unlock()
		return h, nil
	}
	t.Cleanup(func() { a.stopMacHost() })

	a.tt.Resize(1040, 860)
	a.tt.Frame()

	// Navigate to Settings -> Share This Mac.
	for _, step := range []string{"Settings", "Share This Mac"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatalf("click %q: %v; texts=%q", step, err, a.tt.Texts())
		}
		a.tt.Frame()
	}

	// Flip Enable Mac Companion Host ON.
	r, ok := a.tt.Find("Enable Mac Companion Host")
	if !ok {
		t.Fatalf("missing Enable Mac Companion Host switch; texts=%q", a.tt.Texts())
	}
	a.tt.ClickAt(ui.Point{X: r.X + r.W + 20, Y: r.Y + r.H/2})
	a.tt.Frame()

	a.until("mac host running", func() bool { return a.mh.running && a.mh.port == 5910 })

	// Pairing token must be auto-generated in system secrets, never written to config.json.
	tok := a.macHostToken()
	if len(tok) != 8 {
		t.Fatalf("expected 8-char auto-generated pairing token, got %q", tok)
	}
	cfgPath := filepath.Join(a.dir, "config.json")
	saved, err := viewer.LoadConfig(cfgPath)
	if err != nil || !saved.MacHostEnabled {
		t.Fatalf("saved MacHostEnabled=%v err=%v", saved.MacHostEnabled, err)
	}

	// Missing permissions must display guidance buttons that open the exact macOS privacy panes.
	if err := a.tt.Click("Open Screen Recording"); err != nil {
		t.Fatalf("click Open Screen Recording: %v; texts=%q", err, a.tt.Texts())
	}
	a.tt.Frame()
	if err := a.tt.Click("Open Accessibility"); err != nil {
		t.Fatalf("click Open Accessibility: %v; texts=%q", err, a.tt.Texts())
	}
	a.tt.Frame()
	mu.Lock()
	gotOpened := append([]string(nil), opened...)
	mu.Unlock()
	if len(gotOpened) != 2 ||
		!strings.Contains(gotOpened[0], "Privacy_ScreenCapture") ||
		!strings.Contains(gotOpened[1], "Privacy_Accessibility") {
		t.Fatalf("opened privacy URLs = %v", gotOpened)
	}

	// Copy Address, Copy Pairing Code, and Copy Fingerprint write exact values to clipboard.
	if err := a.tt.Click("Copy Address"); err != nil {
		t.Fatalf("click Copy Address: %v", err)
	}
	a.tt.Frame()
	if got := a.svc.ReadClipboard(); !strings.HasPrefix(got, "mdp://") || !strings.HasSuffix(got, ":5910") {
		t.Fatalf("copied address = %q", got)
	}
	if err := a.tt.Click("Copy Pairing Code"); err != nil {
		t.Fatalf("click Copy Pairing Code: %v", err)
	}
	a.tt.Frame()
	if got := a.svc.ReadClipboard(); got != tok {
		t.Fatalf("copied token = %q, want %q", got, tok)
	}
	if err := a.tt.Click("Copy Fingerprint"); err != nil {
		t.Fatalf("click Copy Fingerprint: %v", err)
	}
	a.tt.Frame()
	if got := a.svc.ReadClipboard(); got != a.mh.fingerprint {
		t.Fatalf("copied fingerprint = %q, want %q", got, a.mh.fingerprint)
	}

	// Grant permissions and click Recheck -> warning card disappears after clean restart.
	mu.Lock()
	srGrant, axGrant = true, true
	mu.Unlock()
	if err := a.tt.Click("Recheck"); err != nil {
		t.Fatalf("click Recheck: %v", err)
	}
	a.tt.Frame()
	a.until("rechecked permissions granted", func() bool {
		return a.mh.running && a.mh.screenRecording && a.mh.accessibility
	})
	if strings.Contains(strings.Join(a.tt.Texts(), "|"), "Permissions required") {
		t.Fatalf("permission warning should disappear once granted")
	}

	// Regenerate rotates token and restarts host with the new token.
	if err := a.tt.Click("Regenerate"); err != nil {
		t.Fatalf("click Regenerate: %v", err)
	}
	a.tt.Frame()
	a.until("token rotated", func() bool {
		return a.mh.running && a.macHostToken() != tok
	})

	// Home view displays the running quick-access card.
	a.closeSettings()
	a.tt.Frame()
	homeTexts := strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(homeTexts, "Mac Companion is running") || !strings.Contains(homeTexts, "Copy Pairing Code") {
		t.Fatalf("home view missing mac host card; texts=%q", homeTexts)
	}

	// Turn OFF cleanly and ensure every spawned handle was stopped.
	a.settingsPage = "machost"
	a.openSettings()
	a.tt.Frame()
	r, ok = a.tt.Find("Enable Mac Companion Host")
	if !ok {
		t.Fatalf("missing switch on return; texts=%q", a.tt.Texts())
	}
	a.tt.ClickAt(ui.Point{X: r.X + r.W + 20, Y: r.Y + r.H/2})
	a.tt.Frame()
	if a.mh.running || a.cfg.MacHostEnabled {
		t.Fatalf("expected mac host stopped (running=%v cfg=%v)", a.mh.running, a.cfg.MacHostEnabled)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reqs) < 3 {
		t.Fatalf("expected >= 3 starts (initial, recheck, regenerate), got %d", len(reqs))
	}
	for i, h := range handles {
		h.mu.Lock()
		stopped := h.wasStop
		h.mu.Unlock()
		if !stopped {
			t.Errorf("handle[%d] was not stopped on restart/shutdown", i)
		}
	}
}

func TestMacHostRealBinaryHandshake(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := findMacHostBinary(); err != nil {
		t.Skipf("myvnc-host binary not built: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	perms, err := probeMacHostPermissions(ctx)
	if err != nil || !perms.Known {
		t.Fatalf("probeMacHostPermissions: perms=%+v err=%v", perms, err)
	}

	idDir := filepath.Join(t.TempDir(), "companion-tls")
	req := macHostStartReq{
		Port:           0,
		Token:          "PAIR7890",
		IdentityDir:    idDir,
		Codec:          "hevc",
		FPS:            60,
		VirtualDisplay: false, // keep headless CI/test free of display side effects
		Audio:          false,
	}

	h1, err := spawnMacHostProcess(ctx, req)
	if err != nil {
		t.Fatalf("spawnMacHostProcess #1: %v", err)
	}
	r1 := h1.Ready()
	if r1.Port <= 0 || r1.Fingerprint == "" {
		_ = h1.Stop()
		t.Fatalf("invalid ready status: %+v", r1)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", r1.Port)
	probe, err := companion.Probe(ctx, addr, companion.Options{
		ClientName:    "MyVNC-Test",
		LogicalWidth:  1280,
		LogicalHeight: 800,
		ScaleMilli:    1000,
		MaxFPS:        60,
	})
	if err != nil {
		_ = h1.Stop()
		t.Fatalf("companion.Probe(%s): %v", addr, err)
	}
	if probe.Welcome.Version != companion.ProtocolVersion {
		_ = h1.Stop()
		t.Fatalf("welcome version = %d, want %d", probe.Welcome.Version, companion.ProtocolVersion)
	}
	wantFP := strings.ToLower(strings.ReplaceAll(r1.Fingerprint, ":", ""))
	gotProbeFP := strings.ToLower(strings.ReplaceAll(probe.Fingerprint, ":", ""))
	if gotProbeFP != wantFP {
		_ = h1.Stop()
		t.Fatalf("probe fingerprint = %q, want %q", gotProbeFP, wantFP)
	}

	// Verify full TLS 1.3 + mutual HMAC-SHA256 authentication (or ErrScreenLocked
	// when the test Mac's screen is currently locked).
	client, err := companion.Dial(ctx, addr, companion.Options{
		Token:         req.Token,
		ClientName:    "MyVNC-Test",
		LogicalWidth:  1280,
		LogicalHeight: 800,
		ScaleMilli:    1000,
		MaxFPS:        60,
		VerifyCertificate: func(certs []*x509.Certificate, _ error) error {
			if len(certs) == 0 {
				return fmt.Errorf("missing peer certificate")
			}
			return nil
		},
	}, nil)
	if probe.Welcome.Caps&companion.CapScreenLocked != 0 {
		if !errors.Is(err, companion.ErrScreenLocked) {
			_ = h1.Stop()
			t.Fatalf("locked host Dial(%s) err = %v, want companion.ErrScreenLocked", addr, err)
		}
	} else {
		if err != nil {
			_ = h1.Stop()
			t.Fatalf("companion.Dial(%s): %v", addr, err)
		}
		_ = client.Close()
	}

	if err := h1.Stop(); err != nil {
		t.Fatalf("stop #1: %v", err)
	}

	// Restart with the same IdentityDir and verify stable TOFU fingerprint.
	h2, err := spawnMacHostProcess(ctx, req)
	if err != nil {
		t.Fatalf("spawnMacHostProcess #2: %v", err)
	}
	r2 := h2.Ready()
	_ = h2.Stop()
	if r2.Fingerprint != r1.Fingerprint {
		t.Fatalf("fingerprint changed across restart: %q -> %q", r1.Fingerprint, r2.Fingerprint)
	}
}

func TestSettingsMacHostYoseiControls(t *testing.T) {
	a := newTestApp(t)
	a.mh.supported = true

	var (
		mu             sync.Mutex
		reqs           []macHostStartReq
		installCount   int
		uninstallCount int
		activeOnEvent  func(macHostEvent)
		lastHandle     *fakeMacHostHandle
	)
	a.mh.installAgent = func(string) error {
		mu.Lock()
		installCount++
		mu.Unlock()
		return nil
	}
	a.mh.uninstallAgent = func() error {
		mu.Lock()
		uninstallCount++
		mu.Unlock()
		return nil
	}
	a.mh.runner = func(ctx context.Context, req macHostStartReq) (macHostHandle, error) {
		mu.Lock()
		reqs = append(reqs, req)
		activeOnEvent = req.OnEvent
		h := newFakeMacHostHandle(macHostReady{
			Event:           "ready",
			Port:            req.Port,
			Fingerprint:     "11:22:33:44:55:66:77:88",
			VirtualDisplay:  req.VirtualDisplay,
			Audio:           req.Audio,
			ScreenRecording: true,
			Accessibility:   true,
			ARDConflict:     true,
			LidAwake:        req.LidAwake,
			Curtain:         req.Curtain,
			AdaptiveFPS:     req.AdaptiveFPS,
		})
		h.onCmd = func(cmd string) error {
			switch cmd {
			case "generate_code":
				if req.OnEvent != nil {
					req.OnEvent(macHostEvent{
						Event:            "one_time_code",
						Code:             "482916",
						ExpiresAt:        time.Now().Add(2 * time.Minute).Unix(),
						RemainingSeconds: 120,
					})
				}
			case "reset_lockout":
				if req.OnEvent != nil {
					req.OnEvent(macHostEvent{
						Event:       "pairing_status",
						IsLockedOut: false,
					})
				}
			}
			return nil
		}
		lastHandle = h
		mu.Unlock()
		return h, nil
	}
	t.Cleanup(func() { a.stopMacHost() })

	// Tall test viewport so all Share This Mac cards are clickable without scrolling.
	a.tt.Resize(1040, 1800)
	a.tt.Frame()

	for _, step := range []string{"Settings", "Share This Mac"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatalf("click %q: %v; texts=%q", step, err, a.tt.Texts())
		}
		a.tt.Frame()
	}

	clickSwitch := func(label string) {
		t.Helper()
		r, ok := a.tt.Find(label)
		if !ok {
			t.Fatalf("missing switch %q; texts=%q", label, a.tt.Texts())
		}
		a.tt.ClickAt(ui.Point{X: r.X + r.W + 20, Y: r.Y + r.H/2})
		a.tt.Frame()
	}

	// Enable host and verify ARD conflict notice + ready permissions checklist appear.
	clickSwitch("Enable Mac Companion Host")
	a.until("mac host running", func() bool { return a.mh.running })
	a.tt.Frame()
	texts := strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(texts, "Apple Screen Sharing conflict detected") {
		t.Fatalf("expected ARD conflict badge/notice; texts=%q", texts)
	}
	if !strings.Contains(texts, "Permissions ready") {
		t.Fatalf("expected guided permissions ready checklist; texts=%q", texts)
	}

	// Generate 6-digit one-time pairing code via stdin command and verify UI display.
	if err := a.tt.Click("Generate 6-Digit Code"); err != nil {
		t.Fatalf("click Generate 6-Digit Code: %v", err)
	}
	a.until("one-time code shown", func() bool { return a.mh.oneTimeCode == "482916" })
	a.tt.Frame()
	texts = strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(texts, "482916") || !strings.Contains(texts, "Valid for 2 minutes") {
		t.Fatalf("one-time code display missing; texts=%q", texts)
	}

	// Simulate lockout event from helper, then click Reset Lockout.
	mu.Lock()
	evFn := activeOnEvent
	mu.Unlock()
	evFn(macHostEvent{Event: "pairing_status", IsLockedOut: true, ConsecutiveFailures: 10})
	a.until("pairing lockout displayed", func() bool { return a.mh.pairingLockedOut })
	a.tt.Frame()
	if err := a.tt.Click("Reset Lockout"); err != nil {
		t.Fatalf("click Reset Lockout: %v; texts=%q", err, a.tt.Texts())
	}
	a.until("pairing lockout cleared", func() bool { return !a.mh.pairingLockedOut })

	// Toggle Launch at login ON then OFF -> invokes LaunchAgent install/uninstall hooks.
	clickSwitch("Launch at login & keep running")
	if !a.cfg.MacHostLaunchAtLogin {
		t.Fatal("expected MacHostLaunchAtLogin=true")
	}
	clickSwitch("Launch at login & keep running")
	if a.cfg.MacHostLaunchAtLogin {
		t.Fatal("expected MacHostLaunchAtLogin=false")
	}
	mu.Lock()
	gotInst, gotUninst := installCount, uninstallCount
	mu.Unlock()
	if gotInst != 1 || gotUninst != 1 {
		t.Fatalf("LaunchAgent hooks: install=%d uninstall=%d, want 1/1", gotInst, gotUninst)
	}

	// Toggle LidAwake, Privacy Curtain, Lock on Disconnect, and Adaptive FPS (off).
	clickSwitch("Keep awake with lid closed")
	a.until("restarted with lid awake", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reqs) > 0 && reqs[len(reqs)-1].LidAwake
	})
	clickSwitch("Privacy curtain")
	a.until("restarted with curtain", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reqs) > 0 && reqs[len(reqs)-1].Curtain
	})
	clickSwitch("Lock Mac on disconnect")
	a.until("restarted with lock on disconnect", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reqs) > 0 && reqs[len(reqs)-1].LockOnDisconnect
	})
	clickSwitch("Adaptive FPS & crisp still frame")
	a.until("restarted with adaptive FPS disabled", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reqs) > 0 && !reqs[len(reqs)-1].AdaptiveFPS
	})

	// Verify config persisted cleanly to disk.
	saved, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !saved.MacHostLidAwake || !saved.MacHostCurtain || !saved.MacHostLockOnDisconnect || saved.EffectiveMacHostAdaptiveFPS() {
		t.Fatalf("saved config mismatch: lid=%v curtain=%v lock=%v adaptive=%v",
			saved.MacHostLidAwake, saved.MacHostCurtain, saved.MacHostLockOnDisconnect, saved.EffectiveMacHostAdaptiveFPS())
	}

	// Verify --background-host flag is accepted cleanly by CLI parsing.
	rest, bg := takeBackgroundHostArg([]string{"--background-host", "-verbose"})
	if !bg || len(rest) != 1 || rest[0] != "-verbose" {
		t.Fatalf("takeBackgroundHostArg = (%v, %v), want ([-verbose], true)", rest, bg)
	}
	if srv, err := a.parseArgs([]string{"--background-host"}); err != nil || srv != "" {
		t.Fatalf("parseArgs(--background-host) = (%q, %v), want (\"\", nil)", srv, err)
	}

	_ = lastHandle
}
