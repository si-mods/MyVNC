// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"image"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

type testCompanionServer struct {
	addr    string
	port    int
	certDER []byte
	srv     *companion.Server
	mu      sync.Mutex
	gathers []companion.GatherWindows
	touches [][]companion.TouchContact
}

func (h *testCompanionServer) OnConfigureDisplay(*companion.ServerConn, companion.ConfigureDisplay) {}
func (h *testCompanionServer) OnGatherWindows(conn *companion.ServerConn, req companion.GatherWindows) {
	h.mu.Lock()
	h.gathers = append(h.gathers, req)
	h.mu.Unlock()
	if req.Restore {
		_ = conn.SendGatherResult(companion.GatherResult{Restored: 2, Status: companion.GatherOK})
	} else {
		_ = conn.SendGatherResult(companion.GatherResult{Moved: 2, Status: companion.GatherOK})
	}
}
func (h *testCompanionServer) OnPointer(*companion.ServerConn, companion.PointerEvent) {}
func (h *testCompanionServer) OnScroll(*companion.ServerConn, companion.ScrollEvent)   {}
func (h *testCompanionServer) OnKey(*companion.ServerConn, companion.KeyEvent)         {}
func (h *testCompanionServer) OnTouch(_ *companion.ServerConn, c []companion.TouchContact) {
	h.mu.Lock()
	h.touches = append(h.touches, c)
	h.mu.Unlock()
}
func (h *testCompanionServer) OnClipboard(*companion.ServerConn, string)            {}
func (h *testCompanionServer) OnRequestKeyframe(*companion.ServerConn)              {}
func (h *testCompanionServer) OnFeedback(*companion.ServerConn, companion.Feedback) {}
func (h *testCompanionServer) OnAudio(*companion.ServerConn, companion.AudioFrame)  {}

func startTestCompanionServer(t *testing.T, token string) *testCompanionServer {
	t.Helper()
	return startTestCompanionServerCaps(t, token, 0)
}

// startTestCompanionServerCaps is startTestCompanionServer with extra capabilities.
func startTestCompanionServerCaps(t *testing.T, token string, extra companion.Caps) *testCompanionServer {
	t.Helper()
	cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := &testCompanionServer{certDER: cert.Certificate[0]}
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig: companion.ServerTLSConfig(cert),
		Token:     token,
		Welcome: companion.Welcome{
			Caps: companion.CapH264 | companion.CapHEVC | companion.Cap120Hz |
				companion.CapVirtualDisplay | companion.CapWindowGather | companion.CapCoreHIDTouch | extra,
			PixelW:    1280,
			PixelH:    800,
			RefreshHz: 120,
			HostName:  "StudioMac",
		},
		Handler: h,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	h.addr = ln.Addr().String()
	_, p, _ := net.SplitHostPort(h.addr)
	h.port, _ = strconv.Atoi(p)
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
	return h
}

func TestCompanionAutoUpgradeAndUIActions(t *testing.T) {
	vncSrv, _ := fakeServer(t, 1, 64, 32)
	cs := startTestCompanionServer(t, "pair-ok")

	a := newTestApp(t)
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.cfg.Remember = true
	if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
		t.Fatal(err)
	}
	a.saveCredential(cs.addr, credCompanion, credential{Pass: "pair-ok"})
	a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
		return &companion.ProbeInfo{Welcome: companion.Welcome{HostName: "StudioMac", RefreshHz: 120}}, nil
	}

	a.server = vncSrv
	a.connect()
	a.until("companion session connected", func() bool { return a.tab() != nil && a.tab().sess != nil })
	tb := a.tab()
	if !tb.sess.IsCompanion() {
		t.Fatal("expected auto-upgrade to Companion session")
	}
	if level, kind := tb.security(); level != viewer.LevelSecure || kind != "MDP · TLS 1.3" {
		t.Errorf("security() = (%q, %q), want (secure, MDP · TLS 1.3)", level, kind)
	}
	if !strings.Contains(tb.mediaMode(), "Companion · 120 Hz") {
		t.Errorf("mediaMode() = %q, want Companion · 120 Hz", tb.mediaMode())
	}

	// Present a first frame so sessionView replaces connectingView.
	tb.sess.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	a.tt.Frame()

	// Open session panel: check CoreHID Touch badge and Gather windows button.
	a.openMenu()
	a.tt.Frame()
	if !a.tt.HasText("CoreHID Touch") || !a.tt.HasText("Gather windows") {
		t.Fatalf("session panel missing Companion controls: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Gather windows"); err != nil {
		t.Fatal(err)
	}
	a.until("gather windows acknowledged", func() bool { return tb.sess.CompanionGathered() })
	a.until("gather result handled", func() bool { return !tb.gatherAsked })
	// The host gathers on every connect too; neither is announced.
	a.handleGatherResult(tb, companion.GatherResult{Moved: 1, Status: companion.GatherOK})
	a.handleGatherResult(tb, companion.GatherResult{Status: companion.GatherNoPermission})
	a.tt.Frame()
	const denied = "Accessibility permission is required"
	if texts := strings.Join(a.tt.Texts(), "|"); strings.Contains(texts, denied) || strings.Contains(texts, "virtual display") {
		t.Errorf("an automatic gather was announced: %q", texts)
	}
	tb.gatherAsked = true
	a.handleGatherResult(tb, companion.GatherResult{Status: companion.GatherNoPermission})
	a.tt.Frame()
	if texts := strings.Join(a.tt.Texts(), "|"); !strings.Contains(texts, denied) {
		t.Errorf("a failed request was not announced: %q", texts)
	}
	a.openMenu()
	a.tt.Frame()
	if !a.tt.HasText("Restore windows") {
		t.Errorf("expected button to switch to Restore windows; texts %q", a.tt.Texts())
	}

	a.disconnect()
}

func TestCompanionAutoFallbackOnProbeFailure(t *testing.T) {
	vncSrv, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.cfg.CompanionMode = "auto"
	var probed atomic.Int32
	a.companionProbe = func(context.Context, string, companion.Options) (*companion.ProbeInfo, error) {
		probed.Add(1)
		return nil, errors.New("connection refused")
	}

	a.server = vncSrv
	a.connect()
	a.until("fallback RFB first frame", func() bool { return a.tab() != nil && a.tab().sess != nil && a.tab().sess.Screen != nil })
	if probed.Load() != 1 {
		t.Errorf("probe calls = %d, want 1", probed.Load())
	}
	if a.tab().sess.IsCompanion() {
		t.Error("expected fallback to RFB session")
	}
	a.disconnect()
}

func TestCompanionAutoFallbackOnTokenCancel(t *testing.T) {
	vncSrv, _ := fakeServer(t, 1, 64, 32)
	cs := startTestCompanionServer(t, "pair-ok")
	a := newTestApp(t)
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.companionProbe = func(context.Context, string, companion.Options) (*companion.ProbeInfo, error) {
		return &companion.ProbeInfo{Welcome: companion.Welcome{HostName: "StudioMac", RefreshHz: 120}}, nil
	}

	a.server = vncSrv
	a.connect()
	a.until("pairing token prompt", func() bool { return a.tab() != nil && a.tab().authOpen })
	tb := a.tab()
	if tb.authUserNeeded {
		t.Error("pairing token prompt should not ask for username")
	}
	a.tt.Frame()
	if !a.tt.HasText("To find the code, open Settings → Share This Mac in MyVNC on the Mac.") {
		t.Errorf("missing companion token prompt text: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	a.until("fallback RFB after token cancel", func() bool { return tb.sess != nil && tb.sess.Screen != nil })
	if tb.sess.IsCompanion() {
		t.Error("expected fallback to RFB after canceling companion token prompt")
	}
	a.disconnect()
}

func TestCompanionOffSkipsProbe(t *testing.T) {
	vncSrv, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.cfg.CompanionMode = "off"
	var probed atomic.Int32
	a.companionProbe = func(context.Context, string, companion.Options) (*companion.ProbeInfo, error) {
		probed.Add(1)
		return &companion.ProbeInfo{}, nil
	}

	a.server = vncSrv
	a.connect()
	a.until("RFB first frame", func() bool { return a.tab() != nil && a.tab().sess != nil && a.tab().sess.Screen != nil })
	if probed.Load() != 0 {
		t.Errorf("probe called %d times when CompanionMode=off", probed.Load())
	}
	a.disconnect()
}

func TestCompanionOnlyFailsOnProbeFailure(t *testing.T) {
	vncSrv, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.cfg.CompanionMode = "only"
	a.companionProbe = func(context.Context, string, companion.Options) (*companion.ProbeInfo, error) {
		return nil, errors.New("unreachable")
	}

	a.server = vncSrv
	a.connect()
	a.until("companion-only probe failed", func() bool { return a.tab() != nil && a.tab().failed() })
	if a.tab().sess != nil {
		t.Fatal("companion-only mode must not fall back to VNC/ARD")
	}
	if !strings.Contains(a.tab().errText, "unreachable") {
		t.Errorf("errText = %q, want unreachable", a.tab().errText)
	}
}

func TestCompanionDirectSchemeAndTouchForwarding(t *testing.T) {
	cs := startTestCompanionServer(t, "direct-tok")
	a := newTestApp(t)
	a.cfg.Remember = true
	a.server = "mdp://" + cs.addr
	a.connect()

	tb := a.active
	a.until("token prompt", func() bool { return tb.authOpen })
	a.tt.Frame()
	if tb.authUserNeeded {
		t.Error("mdp:// token prompt should not request username")
	}
	a.typeInto("Pairing code", "direct-tok")
	if err := a.tt.Click("OK"); err != nil {
		t.Fatal(err)
	}
	a.until("cert prompt", func() bool { return tb.certOpen })
	a.tt.Frame()
	if err := a.tt.Click("Always accept"); err != nil {
		t.Fatal(err)
	}
	a.until("direct companion connected", func() bool { return tb.sess != nil })
	if !tb.sess.IsCompanion() {
		t.Fatal("expected Companion session")
	}
	if rec, ok := a.loadCredential(cs.addr, credCompanion); !ok || rec.Pass != "direct-tok" {
		t.Errorf("stored companion token = (%+v, %v), want direct-tok", rec, ok)
	}

	// Verify Home badge renders MDP for mdp:// saved server.
	a.activate(nil)
	a.tt.Frame()
	if !a.tt.HasText("MDP") {
		t.Errorf("home card missing MDP badge for mdp:// server: %q", a.tt.Texts())
	}

	// Switch back and test CoreHID touch forwarding.
	tb.sess.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	a.activate(tb)
	a.tt.Frame()
	a.screenRect = tb.screen.Bounds()
	if a.screenRect.W <= 0 || a.screenRect.H <= 0 {
		t.Fatal("screenRect empty")
	}
	cx := a.screenRect.X + a.screenRect.W/2
	cy := a.screenRect.Y + a.screenRect.H/2
	if !a.touchEvent(win32.Touch{ID: 5, Phase: win32.TouchDown, X: cx, Y: cy}) ||
		!a.touchEvent(win32.Touch{ID: 5, Phase: win32.TouchMove, X: cx + 10, Y: cy}) ||
		!a.touchEvent(win32.Touch{ID: 5, Phase: win32.TouchUp, X: cx + 10, Y: cy}) {
		t.Fatal("CoreHID touch event not consumed")
	}
	// SendTouch writes asynchronously via the session writer goroutine, so poll
	// rather than blocking in a.until (which only wakes on UI posts).
	deadline := time.Now().Add(3 * time.Second)
	for {
		cs.mu.Lock()
		n := len(cs.touches)
		cs.mu.Unlock()
		if n == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for server received touch events; got %d, want 3", n)
		}
		select {
		case f := <-a.posted:
			f()
			a.tt.Frame()
		case <-time.After(5 * time.Millisecond):
		}
	}
	cs.mu.Lock()
	if cs.touches[0][0].Phase != companion.TouchBegan ||
		cs.touches[1][0].Phase != companion.TouchMoved ||
		cs.touches[2][0].Phase != companion.TouchEnded {
		t.Errorf("unexpected touch phases: %+v", cs.touches)
	}
	cs.mu.Unlock()
	a.disconnect()
}

func TestCompanionCredentialIsolationAndUsernamePreserved(t *testing.T) {
	vncSrv, _ := fakeServer(t, 2, 64, 32)
	cs := startTestCompanionServer(t, "comp-tok")

	a := newTestApp(t)
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.cfg.Remember = false
	if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
		t.Fatal(err)
	}
	server := vncSrv
	a.cfg.AddServer(server)
	comp := a.cfg.Computers[server]
	comp.Username = "alice"
	a.cfg.Computers[server] = comp
	a.companionProbe = func(context.Context, string, companion.Options) (*companion.ProbeInfo, error) {
		return &companion.ProbeInfo{Welcome: companion.Welcome{HostName: "StudioMac", RefreshHz: 120}}, nil
	}

	// openWithUser seeds t.pass with the ARD password; prepareCompanion must NOT leak it.
	a.openWithUser(server, "alice", "ard-pass")
	tb := a.active
	if got := a.prepareCompanion(tb, a.cfg).tokenPref; got != "" {
		t.Fatalf("prepareCompanion tokenPref = %q, want empty (must not read t.pass)", got)
	}

	// Because t.pass was not sent as the Companion token, the pairing token prompt opens cleanly.
	a.until("companion token prompt", func() bool { return tb.authOpen })
	a.tt.Frame()
	a.typeInto("Pairing code", "comp-tok")
	if err := a.tt.Click("OK"); err != nil {
		t.Fatal(err)
	}
	a.until("companion connected", func() bool { return tb.sess != nil && tb.sess.IsCompanion() })

	if tb.user != "alice" {
		t.Errorf("tb.user = %q, want alice after Companion auto-upgrade", tb.user)
	}
	if tb.pass != "ard-pass" {
		t.Errorf("tb.pass = %q, want ard-pass preserved", tb.pass)
	}
	if tb.compToken != "comp-tok" {
		t.Errorf("tb.compToken = %q, want comp-tok", tb.compToken)
	}
	if got := a.cfg.Computers[server].Username; got != "alice" {
		t.Errorf("config Username = %q, want alice preserved after Companion auto-upgrade", got)
	}

	// Open panel, then drop session via endSession and render a frame (regression for Finding #1).
	tb.sess.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	a.tt.Frame()
	a.openMenu()
	a.tt.Frame()
	tb.sess.Close()
	a.endSession(tb)
	a.tt.Frame()

	// Falling back to RFB on reconnect must read t.pass, never t.compToken.
	target, err := viewer.ParseURL(server)
	if err != nil {
		t.Fatal(err)
	}
	if rfbP := a.prepareRFB(tb, target, server, true); rfbP.pass != "ard-pass" || rfbP.user != "alice" {
		t.Errorf("prepareRFB after Companion session = (user=%q, pass=%q), want (alice, ard-pass)", rfbP.user, rfbP.pass)
	}
	tb.pass = ""
	if rfbP := a.prepareRFB(tb, target, server, true); rfbP.pass != "" {
		t.Errorf("prepareRFB leaked compToken %q as RFB password", rfbP.pass)
	}

	// companion.ErrAuthFailed clears compToken without wiping t.pass.
	tb.pass = "ard-pass"
	a.connected(tb, nil, server, cs.addr, "", "", companion.ErrAuthFailed)
	if tb.compToken != "" || tb.pass != "ard-pass" {
		t.Errorf("after companion.ErrAuthFailed: compToken=%q pass=%q, want (\"\", \"ard-pass\")", tb.compToken, tb.pass)
	}
}

func TestForgetRemovesAutoUpgradedCompanionToken(t *testing.T) {
	a := newTestApp(t)
	a.cfg.CompanionPort = 5919
	server := "ard://127.0.0.1:5900"
	a.cfg.AddServer(server)
	compAddr := net.JoinHostPort("127.0.0.1", "5919")
	a.saveCredential("127.0.0.1:5900", credAccount, credential{User: "alice", Pass: "ard-pass"})
	a.saveCredential(compAddr, credCompanion, credential{Pass: "comp-tok"})

	a.forgetAllPasswords()
	if _, ok := a.loadCredential("127.0.0.1:5900", credAccount); ok {
		t.Error("expected ARD credential to be forgotten")
	}
	if _, ok := a.loadCredential(compAddr, credCompanion); ok {
		t.Error("expected auto-upgraded Companion token to be forgotten")
	}
}

func TestCompanionLockedBridgesToARDAndAutoUpgrades(t *testing.T) {
	vncAddr, _ := fakeServer(t, 1, 64, 32)
	vncTarget, err := viewer.ParseURL(vncAddr)
	if err != nil {
		t.Fatal(err)
	}

	cs := startTestCompanionServer(t, "unlock-tok")
	a := newTestApp(t)
	a.cfg.Remember = true
	a.companionARDPort = vncTarget.Port
	a.companionUnlockInterval = 40 * time.Millisecond

	server := "mdp://127.0.0.1:" + strconv.Itoa(cs.port)
	a.cfg.AddServer(server)
	// Simulate an earlier failed attempt leaving Never=true and empty Name.
	c0 := a.cfg.Computers[server]
	c0.Never = true
	a.cfg.Computers[server] = c0
	a.saveCredential(cs.addr, credCompanion, credential{Pass: "unlock-tok"})
	if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
		t.Fatal(err)
	}

	var locked atomic.Bool
	locked.Store(true)
	a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
		info, err := companion.Probe(ctx, addr, opt)
		if err != nil {
			return nil, err
		}
		if locked.Load() {
			info.Welcome.Caps |= companion.CapScreenLocked
		}
		return info, nil
	}

	a.open(server)
	a.until("bridged to VNC/ARD while locked", func() bool {
		return a.active != nil && a.active.sess != nil && !a.active.sess.IsCompanion()
	})

	// Simulate user unlocking the Mac on the bridged VNC/ARD session.
	locked.Store(false)

	a.until("auto-upgraded to Mac Companion after unlock", func() bool {
		return a.active != nil && a.active.sess != nil && a.active.sess.IsCompanion()
	})
	if a.active.errText != "" {
		t.Fatalf("unexpected errText after unlock upgrade: %q", a.active.errText)
	}
	comp := a.cfg.Computers[server]
	if comp.Never {
		t.Errorf("expected Never=false after successful connection")
	}
	if comp.Name != "StudioMac" {
		t.Errorf("saved companion Name = %q, want StudioMac", comp.Name)
	}
}

func TestCompanionLockedWithoutARDShowsClearError(t *testing.T) {
	// Grab and immediately close a local port so ARD dial is deterministically refused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, deadPortStr, _ := net.SplitHostPort(ln.Addr().String())
	deadPort, _ := strconv.Atoi(deadPortStr)
	_ = ln.Close()

	cs := startTestCompanionServer(t, "unlock-tok")
	a := newTestApp(t)
	a.companionARDPort = deadPort
	a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
		info, err := companion.Probe(ctx, addr, opt)
		if err != nil {
			return nil, err
		}
		info.Welcome.Caps |= companion.CapScreenLocked
		return info, nil
	}

	server := "mdp://127.0.0.1:" + strconv.Itoa(cs.port)
	a.open(server)
	a.until("clear screen-locked error shown", func() bool {
		return a.active != nil && !a.active.connecting && a.active.errText != ""
	})
	if a.active.errText != locales.CompanionScreenLockedNoARD() {
		t.Fatalf("errText = %q, want %q", a.active.errText, locales.CompanionScreenLockedNoARD())
	}
}

func TestExistingARDSessionPromptsAndUpgradesToMDP(t *testing.T) {
	vncAddr, _ := fakeServer(t, 1, 64, 32)
	cs := startTestCompanionServer(t, "upgrade-tok")

	a := newTestApp(t)
	a.cfg.Remember = true
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.companionOfferInterval = 40 * time.Millisecond
	a.saveCredential(cs.addr, credCompanion, credential{Pass: "upgrade-tok"})
	if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
		t.Fatal(err)
	}

	var mdpReady atomic.Bool
	a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
		if !mdpReady.Load() {
			return nil, errors.New("mdp host not running yet")
		}
		return companion.Probe(ctx, addr, opt)
	}

	a.tt.Resize(1040, 820)
	a.tt.Frame()

	// Connect over VNC/ARD while MDP is not running yet.
	a.open(vncAddr)
	a.until("initial VNC/ARD session connected", func() bool {
		return a.active != nil && a.active.sess != nil && !a.active.sess.IsCompanion()
	})

	// Now MDP becomes available on the Mac mid-session.
	mdpReady.Store(true)
	a.until("in-session MDP upgrade prompt shown", func() bool {
		return a.active != nil && a.active.mdpOfferAddr == cs.addr
	})
	a.tt.Frame()

	texts := strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(texts, "A smoother connection is available") || !strings.Contains(texts, "Switch to MDP") {
		t.Fatalf("missing in-session MDP upgrade banner; texts=%q", texts)
	}

	if strings.Contains(texts, "pairing code") {
		t.Errorf("banner asks for a pairing code that is already saved; texts=%q", texts)
	}

	// Click "Switch to MDP" and verify the same tab switches to MDP seamlessly.
	if err := a.tt.Click("Switch to MDP"); err != nil {
		t.Fatalf("click Switch to MDP: %v", err)
	}
	a.tt.Frame()
	a.until("tab upgraded to live MDP session", func() bool {
		return a.active != nil && a.active.sess != nil && a.active.sess.IsCompanion()
	})
	if level, kind := a.active.security(); level != viewer.LevelSecure || kind != "MDP · TLS 1.3" {
		t.Fatalf("after upgrade security() = (%q, %q), want (secure, MDP · TLS 1.3)", level, kind)
	}
}

// TestFailedMDPSwitchReturnsToPreviousConnection covers a switch that fails
// and one the user cancels: the tab goes back to VNC/ARD, not to an error.
func TestFailedMDPSwitchReturnsToPreviousConnection(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%v", cancel), func(t *testing.T) {
			vncAddr, _ := fakeServer(t, 1, 64, 32)
			cs := startTestCompanionServer(t, "switch-tok")
			a := newTestApp(t)
			a.cfg.CompanionMode = "auto"
			a.cfg.CompanionPort = cs.port
			a.companionOfferInterval = 40 * time.Millisecond
			if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
				t.Fatal(err)
			}
			var ready atomic.Bool
			a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
				if !ready.Load() {
					return nil, errors.New("mdp host not running yet")
				}
				return companion.Probe(ctx, addr, opt)
			}
			a.tt.Resize(1040, 820)
			a.open(vncAddr)
			a.until("VNC session", func() bool { return a.active != nil && a.active.sess != nil })
			ready.Store(true)
			tb := a.active
			a.until("offer", func() bool { return tb.mdpOfferAddr != "" })
			a.tt.Frame()
			if texts := strings.Join(a.tt.Texts(), "|"); !strings.Contains(texts, "You need the Mac's pairing code") {
				t.Errorf("banner does not say a pairing code is needed; texts=%q", texts)
			}

			// The fake server takes one connection; the way back needs another.
			back, _ := fakeServer(t, 1, 64, 32)
			target, err := viewer.ParseURL(back)
			if err != nil {
				t.Fatal(err)
			}
			tb.mdpOfferTarget = target
			a.upgradeTabToMDP(tb)
			a.until("pairing prompt", func() bool { return tb.authOpen })
			if !tb.authPairing || !tb.mdpSwitching {
				t.Errorf("authPairing=%v mdpSwitching=%v, want both", tb.authPairing, tb.mdpSwitching)
			}
			a.tt.Frame()
			if texts := strings.Join(a.tt.Texts(), "|"); !strings.Contains(texts, "Switching to MDP") || !strings.Contains(texts, "Pair with this Mac") {
				t.Errorf("switching view: texts=%q", texts)
			}
			if cancel {
				tb.cancel()
			} else {
				tb.authReply <- creds{pass: "wrong", ok: true}
				tb.authReply = nil
			}
			a.until("back on VNC", func() bool { return tb.sess != nil })
			if tb.sess.IsCompanion() || tb.mdpSwitching || tb.errText != "" || !tb.mdpOfferDismiss {
				t.Errorf("companion=%v switching=%v errText=%q dismissed=%v", tb.sess.IsCompanion(), tb.mdpSwitching, tb.errText, tb.mdpOfferDismiss)
			}
		})
	}
}

// TestLockedHostWithDirectUnlockStaysOnMDP: such a host serves its lock
// screen, so the user signs in there without a detour over Screen Sharing.
func TestLockedHostWithDirectUnlockStaysOnMDP(t *testing.T) {
	vncAddr, _ := fakeServer(t, 1, 64, 32)
	cs := startTestCompanionServerCaps(t, "direct-tok", companion.CapScreenLocked|companion.CapDirectUnlock)
	a := newTestApp(t)
	a.cfg.Remember = true
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.saveCredential(cs.addr, credCompanion, credential{Pass: "direct-tok"})
	if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
		t.Fatal(err)
	}
	a.open(vncAddr)
	a.until("session", func() bool { return a.active != nil && a.active.sess != nil })
	if !a.active.sess.IsCompanion() || a.active.lockedBridge {
		t.Fatalf("companion=%v lockedBridge=%v, want MDP without a bridge", a.active.sess.IsCompanion(), a.active.lockedBridge)
	}
}

func TestWireGuardLatencyMDPUpgradeOfferUsesGenerousProbeTimeout(t *testing.T) {
	vncAddr, _ := fakeServer(t, 1, 64, 32)
	cs := startTestCompanionServer(t, "wg-tok")

	a := newTestApp(t)
	a.cfg.Remember = true
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.companionOfferInterval = 50 * time.Millisecond

	var calls atomic.Int32
	a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
		n := calls.Add(1)
		if n == 1 {
			// Initial probe fails (e.g. host not started yet); session connects over ARD.
			return nil, errors.New("initial probe unavailable")
		}
		// Simulate a 350ms WireGuard/VPN TLS handshake that previously blew past the 250ms timeout.
		select {
		case <-time.After(350 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return companion.Probe(ctx, addr, opt)
	}

	a.open(vncAddr)
	a.until("initial ARD session connected", func() bool {
		return a.active != nil && a.active.sess != nil && !a.active.sess.IsCompanion()
	})
	a.until("in-session MDP upgrade offer appears despite 350ms VPN probe latency", func() bool {
		return a.active != nil && a.active.mdpOfferAddr == cs.addr
	})
}

func TestBridgeLockedToARDDisablesHighPerformanceVirtualDisplayAndGuardsBounce(t *testing.T) {
	vncAddr, _ := fakeServer(t, 1, 64, 32)
	vncTarget, err := viewer.ParseURL(vncAddr)
	if err != nil {
		t.Fatal(err)
	}
	cs := startTestCompanionServer(t, "guard-tok")

	a := newTestApp(t)
	a.cfg.Remember = true
	a.cfg.HighPerformance = true
	a.cfg.DynamicResolution = true
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.companionARDPort = vncTarget.Port
	a.companionUnlockInterval = 25 * time.Millisecond
	a.companionOfferInterval = 50 * time.Millisecond
	a.saveCredential(cs.addr, credCompanion, credential{Pass: "guard-tok"})
	if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
		t.Fatal(err)
	}

	var locked atomic.Bool
	locked.Store(true)
	a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
		info, err := companion.Probe(ctx, addr, opt)
		if err != nil {
			return nil, err
		}
		if locked.Load() {
			info.Welcome.Caps |= companion.CapScreenLocked
		}
		return info, nil
	}

	a.open("mdp://127.0.0.1:" + strconv.Itoa(cs.port))
	a.until("bridged to Standard ARD while locked", func() bool {
		return a.active != nil && a.active.sess != nil && !a.active.sess.IsCompanion() && a.active.lockedBridge
	})

	// Unlock -> stable unlock upgrades to MDP.
	locked.Store(false)
	a.until("auto-upgraded to MDP after stable unlock", func() bool {
		return a.active != nil && a.active.sess != nil && a.active.sess.IsCompanion()
	})
	if a.active.mdpAutoUpgradedAt.IsZero() {
		t.Fatal("expected mdpAutoUpgradedAt to be recorded after auto-upgrade")
	}

	// Simulate the Mac unexpectedly re-locking right after auto-upgrade and
	// reconnecting: bounce guard must pause auto-upgrade so the tab stays calmly
	// on ARD instead of endlessly looping ARD <-> MDP.
	vncAddr2, _ := fakeServer(t, 1, 64, 32)
	vncTarget2, err := viewer.ParseURL(vncAddr2)
	if err != nil {
		t.Fatal(err)
	}
	a.companionARDPort = vncTarget2.Port
	locked.Store(true)
	tabRef := a.active
	old := tabRef.sess
	a.endSession(tabRef)
	old.Close()
	a.connectTo(tabRef, "mdp://127.0.0.1:"+strconv.Itoa(cs.port), true)

	a.until("fell back to ARD with auto-upgrade paused", func() bool {
		return tabRef.sess != nil && !tabRef.sess.IsCompanion() && tabRef.mdpAutoUpgradePaused
	})

	// Even when the Mac unlocks again, auto-upgrade stays paused (no surprise
	// hijack); instead, the manual MDP upgrade offer banner becomes available.
	locked.Store(false)
	a.until("manual upgrade offer shown instead of auto-bouncing", func() bool {
		return tabRef.mdpOfferAddr == cs.addr
	})
	if tabRef.sess == nil || tabRef.sess.IsCompanion() {
		t.Fatal("expected tab to stay calmly on ARD while auto-upgrade is paused")
	}
}

func startTestCompanionTakeoverServer(t *testing.T, token string) *testCompanionServer {
	t.Helper()
	cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := &testCompanionServer{certDER: cert.Certificate[0]}
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig:     companion.ServerTLSConfig(cert),
		Token:         token,
		SingleSession: true,
		Welcome: companion.Welcome{
			Caps:      companion.CapH264 | companion.CapHEVC | companion.CapSessionTakeover,
			PixelW:    1280,
			PixelH:    800,
			RefreshHz: 120,
			HostName:  "StudioMac",
		},
		Handler: h,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	h.addr = ln.Addr().String()
	_, p, err := net.SplitHostPort(h.addr)
	if err != nil {
		t.Fatal(err)
	}
	h.port, err = strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
	return h
}

func TestCompanionTakenOverShowsUseHereWithoutAutoReconnect(t *testing.T) {
	cs := startTestCompanionTakeoverServer(t, "takeover-tok")
	addr := cs.addr

	a := newTestApp(t)
	a.cfg.Remember = true
	a.cfg.Reconnect = true
	if err := a.known.AddCert(addr, cs.certDER); err != nil {
		t.Fatal(err)
	}
	a.saveCredential(addr, credCompanion, credential{Pass: "takeover-tok"})

	a.open("mdp://" + addr)
	a.until("initial companion connected", func() bool {
		return a.active != nil && a.active.sess != nil && a.active.sess.IsCompanion()
	})
	tb := a.active
	tb.sess.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	a.tt.Frame()

	// Another authenticated device connects and takes over the session.
	other, err := companion.Dial(context.Background(), addr, companion.Options{
		ClientName: "MacBook-Pro",
		Token:      "takeover-tok",
		VerifyCertificate: func([]*x509.Certificate, error) error {
			return nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("second device dial: %v", err)
	}
	defer other.Close()

	a.until("session taken over state shown", func() bool {
		return tb.sess == nil && tb.takenOverBy == "MacBook-Pro"
	})
	if tb.rc.active {
		t.Fatal("taken-over session must NOT start auto-reconnect")
	}
	a.tt.Frame()
	texts := strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(texts, "Taken over by MacBook-Pro") || !strings.Contains(texts, "Use Here") {
		t.Fatalf("missing taken-over overlay copy; texts=%q", texts)
	}

	// Clicking "Use Here" takes control back without auto-reconnect interference.
	if err := a.tt.Click("Use Here"); err != nil {
		t.Fatalf("click Use Here: %v", err)
	}
	a.tt.Frame()
	a.until("reclaimed session via Use Here", func() bool {
		return tb.sess != nil && tb.sess.IsCompanion() && tb.takenOverBy == ""
	})
	a.disconnect()
}

func TestCompanionARDConflictNoticeShown(t *testing.T) {
	cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := &testCompanionServer{certDER: cert.Certificate[0]}
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig: companion.ServerTLSConfig(cert),
		Token:     "conflict-tok",
		Welcome: companion.Welcome{
			Caps:      companion.CapH264 | companion.CapHEVC | companion.CapARDConflict,
			PixelW:    1280,
			PixelH:    800,
			RefreshHz: 60,
			HostName:  "StudioMac",
		},
		Handler: h,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })

	a := newTestApp(t)
	a.cfg.Remember = true
	if err := a.known.AddCert(addr, cert.Certificate[0]); err != nil {
		t.Fatal(err)
	}
	a.saveCredential(addr, credCompanion, credential{Pass: "conflict-tok"})

	a.open("mdp://" + addr)
	a.until("companion connected with ARD conflict cap", func() bool {
		return a.active != nil && a.active.sess != nil && a.active.sess.IsCompanion()
	})
	tb := a.active
	if tb.ardConflictNote != locales.MdpArdConflictNotice() {
		t.Fatalf("ardConflictNote = %q, want %q", tb.ardConflictNote, locales.MdpArdConflictNotice())
	}

	tb.sess.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	a.tt.Frame()
	if !strings.Contains(strings.Join(a.tt.Texts(), "|"), locales.MdpArdConflictNotice()) {
		t.Fatalf("session view missing ARD conflict notice; texts=%q", a.tt.Texts())
	}
	if err := a.tt.Click("Dismiss"); err != nil {
		t.Fatalf("click Dismiss: %v", err)
	}
	a.tt.Frame()
	if tb.ardConflictNote != "" {
		t.Fatalf("expected ardConflictNote cleared after Dismiss, got %q", tb.ardConflictNote)
	}
	a.disconnect()
}

func TestCompanionPairingCooldownAndLockoutError(t *testing.T) {
	startRejectingServer := func(reason string) (string, []byte) {
		cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		tlsCfg := companion.ServerTLSConfig(cert)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		go func() {
			for {
				raw, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					tc := tls.Server(c, tlsCfg)
					if err := tc.Handshake(); err != nil {
						return
					}
					br := bufio.NewReader(tc)
					if _, err := companion.ReadFrame(br); err != nil {
						return
					}
					wp, _ := companion.MarshalWelcome(companion.Welcome{
						Version:  companion.ProtocolVersion,
						HostName: "StudioMac",
					})
					_ = companion.WriteFrame(tc, companion.MsgWelcome, 0, wp)
					if _, err := companion.ReadFrame(br); err != nil {
						return
					}
					rp, _ := companion.MarshalAuthResult(companion.AuthResult{
						OK:     false,
						Reason: reason,
					})
					_ = companion.WriteFrame(tc, companion.MsgAuthResult, 0, rp)
				}(raw)
			}
		}()
		return ln.Addr().String(), cert.Certificate[0]
	}

	// 1. Pairing cooldown surfaces localized cooldown message without re-prompting.
	cdAddr, cdCert := startRejectingServer("pairing_cooldown: retry in 30s")
	a := newTestApp(t)
	a.cfg.Remember = true
	if err := a.known.AddCert(cdAddr, cdCert); err != nil {
		t.Fatal(err)
	}
	a.saveCredential(cdAddr, credCompanion, credential{Pass: "wrong-code"})
	a.open("mdp://" + cdAddr)
	a.until("pairing cooldown error shown", func() bool {
		return a.active != nil && a.active.failed() && a.active.errText != ""
	})
	if a.active.authOpen {
		t.Fatal("pairing cooldown must not re-open password prompt")
	}
	if a.active.errKind != errKindAuth {
		t.Errorf("cooldown errKind = %v, want errKindAuth", a.active.errKind)
	}
	if !strings.Contains(a.active.errText, "retry in 30s") {
		t.Errorf("cooldown errText = %q, want detail 'retry in 30s'", a.active.errText)
	}

	// 2. Pairing lockout surfaces localized lockout message without re-prompting.
	lkAddr, lkCert := startRejectingServer("pairing_locked: too many failed attempts")
	if err := a.known.AddCert(lkAddr, lkCert); err != nil {
		t.Fatal(err)
	}
	a.saveCredential(lkAddr, credCompanion, credential{Pass: "wrong-code"})
	a.open("mdp://" + lkAddr)
	a.until("pairing lockout error shown", func() bool {
		return a.active != nil && a.active.failed() && a.active.errText != ""
	})
	if a.active.authOpen {
		t.Fatal("pairing lockout must not re-open password prompt")
	}
	if a.active.errKind != errKindAuth {
		t.Errorf("lockout errKind = %v, want errKindAuth", a.active.errKind)
	}
	if a.active.errText != locales.CompanionPairingLocked() {
		t.Errorf("lockout errText = %q, want %q", a.active.errText, locales.CompanionPairingLocked())
	}
}

func TestExplicitARDDoesNotPromptCompanionPairing(t *testing.T) {
	for _, mode := range []string{"auto", "only"} {
		t.Run("mode="+mode, func(t *testing.T) {
			update := make(chan struct{})
			ardAddr := fakeARD(t, update)
			cs := startTestCompanionServer(t, "pair-ok")

			a := newTestApp(t)
			a.cfg.CompanionMode = mode
			a.cfg.CompanionPort = cs.port
			a.cfg.Remember = false
			a.companionOfferInterval = 40 * time.Millisecond
			if err := a.known.AddCert(cs.addr, cs.certDER); err != nil {
				t.Fatal(err)
			}

			var probed atomic.Int32
			a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
				probed.Add(1)
				return companion.Probe(ctx, addr, opt)
			}

			server := "ard://" + ardAddr
			a.open(server)
			a.until("ARD auth prompt", func() bool { return a.active != nil && a.active.authOpen })
			tb := a.active
			if tb.authPairing {
				t.Fatal("explicit ard:// opened Mac Companion pairing prompt instead of ARD auth")
			}
			if !tb.authUserNeeded {
				t.Fatal("ARD DH auth prompt should ask for username and password")
			}
			if got := probed.Load(); got != 0 {
				t.Fatalf("explicit ard:// probed Mac Companion %d time(s) before ARD connected", got)
			}

			a.tt.Frame()
			a.typeInto("Username", "alice")
			a.typeInto("Password", "secret")
			if err := a.tt.Click("OK"); err != nil {
				t.Fatal(err)
			}
			a.until("ARD session connected", func() bool { return tb.sess != nil && tb.name == "Mac" })
			close(update)

			if tb.sess.IsCompanion() {
				t.Fatal("explicit ard:// must stay on ARD instead of auto-hijacking to MDP")
			}

			// In-session upgrade offer still works calmly once ARD is live.
			a.until("in-session MDP upgrade offer shown", func() bool { return tb.mdpOfferAddr == cs.addr })
			a.disconnect()
		})
	}
}

func TestExplicitARDUpgradedToMDPReclaimsMDPOnUseHere(t *testing.T) {
	update := make(chan struct{})
	ardAddr := fakeARD(t, update)
	cs := startTestCompanionTakeoverServer(t, "switch-tok")
	compAddr := cs.addr

	a := newTestApp(t)
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.cfg.Remember = true
	a.companionOfferInterval = 40 * time.Millisecond
	if err := a.known.AddCert(compAddr, cs.certDER); err != nil {
		t.Fatal(err)
	}
	a.saveCredential(compAddr, credCompanion, credential{Pass: "switch-tok"})

	a.openWithUser("ard://"+ardAddr, "alice", "secret")
	tb := a.active
	a.until("ARD session connected", func() bool { return tb.sess != nil && tb.name == "Mac" })
	close(update)
	if tb.sess.IsCompanion() {
		t.Fatal("expected initial ARD session")
	}

	a.until("MDP upgrade offer shown", func() bool { return tb.mdpOfferAddr == compAddr })
	a.upgradeTabToMDP(tb)
	a.until("upgraded to MDP", func() bool { return tb.sess != nil && tb.sess.IsCompanion() })
	if tb.user != "alice" || tb.pass != "secret" {
		t.Fatalf("ARD credentials lost on upgrade: user=%q pass=%q", tb.user, tb.pass)
	}

	// Another device takes over the upgraded MDP session; "Use Here" must reclaim MDP.
	other, err := companion.Dial(context.Background(), compAddr, companion.Options{
		ClientName: "MacBook-Pro",
		Token:      "switch-tok",
		VerifyCertificate: func([]*x509.Certificate, error) error {
			return nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("second device dial: %v", err)
	}
	defer other.Close()

	a.until("taken over shown", func() bool { return tb.sess == nil && tb.takenOverBy == "MacBook-Pro" })
	a.tt.Frame()
	if err := a.tt.Click("Use Here"); err != nil {
		t.Fatalf("click Use Here: %v", err)
	}
	a.until("reclaimed MDP via Use Here", func() bool {
		return tb.sess != nil && tb.sess.IsCompanion() && tb.takenOverBy == ""
	})

	// If CompanionMode is later switched off, reconnecting this explicit ard:// tab returns to ARD.
	update2 := make(chan struct{})
	ardAddr2 := fakeARD(t, update2)
	tb.target = "ard://" + ardAddr2
	a.cfg.CompanionMode = "off"
	old := tb.sess
	a.endSession(tb)
	old.Close()
	a.connectTo(tb, tb.target, true)
	a.until("reconnected over ARD with CompanionMode=off", func() bool { return tb.sess != nil && tb.name == "Mac" })
	close(update2)
	if tb.sess.IsCompanion() || tb.mdpUpgradedAddr != "" {
		t.Fatalf("expected ARD reconnect with CompanionMode=off: companion=%v upgradedAddr=%q", tb.sess.IsCompanion(), tb.mdpUpgradedAddr)
	}
	a.disconnect()
}

func TestExplicitVNCDoesNotHijackToCompanion(t *testing.T) {
	vncSrv, _ := fakeServer(t, 2, 64, 32)
	cs := startTestCompanionServer(t, "pair-ok")

	a := newTestApp(t)
	a.cfg.CompanionMode = "auto"
	a.cfg.CompanionPort = cs.port
	a.companionOfferInterval = 40 * time.Millisecond

	var probed atomic.Int32
	a.companionProbe = func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error) {
		probed.Add(1)
		return companion.Probe(ctx, addr, opt)
	}

	a.open("vnc://" + vncSrv)
	a.until("VNC unencrypted warning", func() bool { return a.active != nil && a.active.warnOpen })
	tb := a.active
	if got := probed.Load(); got != 0 {
		t.Fatalf("explicit vnc:// probed Companion %d time(s) before VNC connected", got)
	}
	a.tt.Frame()
	if err := a.tt.Click("Continue"); err != nil {
		t.Fatal(err)
	}
	a.until("VNC auth prompt", func() bool { return tb.authOpen })
	if tb.authPairing {
		t.Fatal("explicit vnc:// opened Companion pairing prompt instead of VNC password prompt")
	}
	if got := probed.Load(); got != 0 {
		t.Fatalf("explicit vnc:// probed Companion %d time(s) before VNC connected", got)
	}

	a.tt.Frame()
	a.tt.Type("secret")
	if err := a.tt.Click("OK"); err != nil {
		t.Fatal(err)
	}
	a.until("explicit vnc:// first frame", func() bool {
		return tb.sess != nil && tb.sess.Screen != nil
	})
	if tb.sess.IsCompanion() {
		t.Fatal("explicit vnc:// must not auto-hijack to Companion")
	}
	a.disconnect()
}
