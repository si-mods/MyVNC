// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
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

	// The home view stays free of host status; it lives in Settings.
	a.closeSettings()
	a.tt.Frame()
	homeTexts := strings.Join(a.tt.Texts(), "|")
	if !a.mh.running || strings.Contains(homeTexts, "Mac Companion is running") || strings.Contains(homeTexts, "Copy Pairing Code") {
		t.Fatalf("home view shows mac host status (running=%v); texts=%q", a.mh.running, homeTexts)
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
	if probe.Welcome.Caps.LockBlocked() {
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

	h1Wait := make(chan error, 1)
	go func() { h1Wait <- h1.Wait() }()
	if err := h1.Stop(); err != nil {
		t.Fatalf("stop #1: %v", err)
	}
	select {
	case <-h1Wait:
	case <-time.After(5 * time.Second):
		t.Fatal("h1.Wait() deadlocked concurrently with h1.Stop()")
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

	// Toggle LidAwake, Privacy Curtain (off), Lock on Disconnect, and Adaptive FPS (off).
	clickSwitch("Keep awake with lid closed")
	a.until("restarted with lid awake", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reqs) > 0 && reqs[len(reqs)-1].LidAwake
	})
	clickSwitch("Privacy curtain")
	a.until("restarted without curtain", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reqs) > 0 && !reqs[len(reqs)-1].Curtain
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
	if !saved.MacHostLidAwake || saved.EffectiveMacHostCurtain() || !saved.MacHostLockOnDisconnect || saved.EffectiveMacHostAdaptiveFPS() {
		t.Fatalf("saved config mismatch: lid=%v curtain=%v lock=%v adaptive=%v",
			saved.MacHostLidAwake, saved.EffectiveMacHostCurtain(), saved.MacHostLockOnDisconnect, saved.EffectiveMacHostAdaptiveFPS())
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

const macHostHelperEnv = "MYVNC_TEST_MACHOST_HELPER_MODE"

// TestMacHostHelperProcess acts as a lightweight subprocess stand-in for
// myvnc-host so realMacHostProcess lifecycle and shutdown contracts are
// exercised against real OS processes on every platform.
func TestMacHostHelperProcess(t *testing.T) {
	mode := os.Getenv(macHostHelperEnv)
	if mode == "" {
		return
	}
	switch mode {
	case "graceful":
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		fmt.Println(`{"event":"ready","port":5910,"fingerprint":"AA:BB:CC:DD"}`)
		stdinEOF := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			close(stdinEOF)
		}()
		select {
		case <-stdinEOF:
		case <-sigCh:
		}
		os.Exit(0)
	case "ignore_term":
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
		fmt.Println(`{"event":"ready","port":5910,"fingerprint":"AA:BB:CC:DD"}`)
		time.Sleep(time.Hour)
	case "stall_before_ready":
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
		time.Sleep(time.Hour)
	case "exit_before_ready":
		fmt.Fprintln(os.Stderr, "simulated helper startup failure")
		os.Exit(1)
	default:
		os.Exit(2)
	}
}

func macHostHelperCommand(mode string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestMacHostHelperProcess$")
	cmd.Env = append(os.Environ(), macHostHelperEnv+"="+mode)
	return cmd
}

func TestRealMacHostProcessConcurrentWaitAndStop(t *testing.T) {
	for iter := range 10 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		h, err := spawnMacHostCommand(ctx, macHostHelperCommand("graceful"), macHostStartReq{}, 250*time.Millisecond)
		cancel()
		if err != nil {
			t.Fatalf("iter %d: spawnMacHostCommand: %v", iter, err)
		}

		// Mirror startMacHost: multiple goroutines wait while Stop runs concurrently.
		done := make(chan struct{})
		go func() {
			defer close(done)
			var wg sync.WaitGroup
			for range 3 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = h.Wait()
				}()
			}
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = h.Stop()
				}()
			}
			wg.Wait()
		}()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("iter %d: realMacHostProcess deadlocked during concurrent Wait and Stop", iter)
		}
	}
}

// A start in the background shows no window: the host's start, good or bad,
// must confirm an update, or a later crash would undo it.
func TestMacHostStartConfirmsAnUpdate(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"running", nil}, {"failed", errors.New("port in use")}} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			a.mh.supported = true
			a.cfg.MacHostEnabled = true
			confirmed := 0
			a.confirmStart = func() { confirmed++ }
			release := make(chan struct{})
			a.mh.runner = func(_ context.Context, req macHostStartReq) (macHostHandle, error) {
				<-release
				if tc.err != nil {
					return nil, tc.err
				}
				return newFakeMacHostHandle(macHostReady{Event: "ready", Port: req.Port}), nil
			}
			t.Cleanup(func() { a.stopMacHost() })
			a.startMacHost()
			a.tt.Frame()
			if confirmed != 0 {
				t.Fatal("confirmed before the host started")
			}
			close(release)
			a.until("settled", func() bool { return !a.mh.starting })
			if confirmed != 1 {
				t.Fatalf("confirmed %d times, want once", confirmed)
			}
		})
	}
}

func TestMacHostStartsAgainAfterACrash(t *testing.T) {
	a := newTestApp(t)
	a.mh.supported = true
	a.mh.retryUnit = 5 * time.Millisecond
	a.cfg.MacHostEnabled = true
	var mu sync.Mutex
	var handles []*fakeMacHostHandle
	starts, failNext := 0, 0
	a.mh.runner = func(_ context.Context, req macHostStartReq) (macHostHandle, error) {
		mu.Lock()
		defer mu.Unlock()
		starts++
		if failNext > 0 {
			failNext--
			return nil, errors.New("port in use")
		}
		h := newFakeMacHostHandle(macHostReady{Event: "ready", Port: req.Port})
		handles = append(handles, h)
		return h, nil
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return starts }
	crash := func() { mu.Lock(); h := handles[len(handles)-1]; mu.Unlock(); close(h.stopped) }
	t.Cleanup(func() { a.stopMacHost() })

	a.startMacHost()
	a.until("running", func() bool { return a.mh.running })
	mu.Lock()
	failNext = 2 // the port is still held for a moment
	mu.Unlock()
	crash()
	a.until("running again", func() bool { return a.mh.running && count() == 4 })
	if !a.cfg.MacHostEnabled || a.mh.crashes != 3 {
		t.Fatalf("enabled %v, crashes %d", a.cfg.MacHostEnabled, a.mh.crashes)
	}

	// Switched off while it waits: stays off.
	a.mh.retryUnit = 30 * time.Millisecond
	a.mh.crashes = 0
	crash()
	a.until("ended", func() bool { return !a.mh.running })
	a.cfg.MacHostEnabled = false
	a.stopMacHost()
	time.Sleep(100 * time.Millisecond)
	a.tt.Frame()
	if n := count(); n != 4 {
		t.Fatalf("%d starts after it was switched off", n)
	}
}

func TestAppStopMacHostWithRealProcessNoDeadlock(t *testing.T) {
	a := newTestApp(t)
	a.mh.supported = true
	a.mh.runner = func(ctx context.Context, req macHostStartReq) (macHostHandle, error) {
		return spawnMacHostCommand(ctx, macHostHelperCommand("graceful"), req, 250*time.Millisecond)
	}

	// Repeatedly start, restart, and stop with a real subprocess to verify the
	// win.OnClosed -> stopMacHost path never deadlocks.
	for iter := range 5 {
		a.startMacHost()
		a.until("real helper running", func() bool { return a.mh.running && a.mh.port == 5910 })

		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			a.stopMacHost()
		}()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Fatalf("iter %d: a.stopMacHost() deadlocked with realMacHostProcess", iter)
		}
		if a.mh.running || a.mh.starting {
			t.Fatalf("iter %d: expected stopped state, running=%v starting=%v", iter, a.mh.running, a.mh.starting)
		}
	}
}

func TestRealMacHostProcessForceKillsStubbornChild(t *testing.T) {
	t.Run("stop escalates to SIGKILL", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h, err := spawnMacHostCommand(ctx, macHostHelperCommand("ignore_term"), macHostStartReq{}, 100*time.Millisecond)
		if err != nil {
			t.Fatalf("spawnMacHostCommand: %v", err)
		}
		waitDone := make(chan error, 1)
		go func() { waitDone <- h.Wait() }()

		stopDone := make(chan error, 1)
		go func() { stopDone <- h.Stop() }()

		select {
		case err := <-stopDone:
			if err != nil {
				t.Fatalf("Stop: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Stop timed out on child ignoring SIGTERM")
		}
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			t.Fatal("Wait did not unblock after force-kill")
		}
	})

	t.Run("startup cancel escalates to SIGKILL", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(80*time.Millisecond, cancel)

		start := time.Now()
		_, err := spawnMacHostCommand(ctx, macHostHelperCommand("stall_before_ready"), macHostStartReq{}, 100*time.Millisecond)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("startup cancel took too long: %v", d)
		}
	})

	t.Run("exit before ready returns stderr message", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := spawnMacHostCommand(ctx, macHostHelperCommand("exit_before_ready"), macHostStartReq{}, 100*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "simulated helper startup failure") {
			t.Fatalf("err = %v, want stderr message", err)
		}
	})
}
