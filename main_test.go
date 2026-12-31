// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/ard"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/emulatemb"
	"github.com/si-mods/MyVNC/viewer/keymap"
	"github.com/si-mods/MyVNC/viewer/params"
)

// fakeServer speaks RFB 3.8 with one security type and sends one Raw
// update of a w×h red screen. got receives the client's VNC auth response.
func fakeServer(t *testing.T, secType byte, w, h int) (server string, got chan []byte) {
	t.Helper()
	return fakeServerWith(t, secType, w, h, func(r io.Reader) { io.Copy(io.Discard, r) })
}

// fakeServerWith is fakeServer whose rest reads what the client sends
// after the update.
func fakeServerWith(t *testing.T, secType byte, w, h int, rest func(io.Reader)) (server string, got chan []byte) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got = make(chan []byte, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		read := func(n int) []byte {
			b := make([]byte, n)
			if _, err := io.ReadFull(conn, b); err != nil {
				panic(err)
			}
			return b
		}
		defer func() { recover() }() // the client hung up
		conn.Write([]byte("RFB 003.008\n"))
		read(12)
		conn.Write([]byte{1, secType})
		read(1)
		if secType == 2 { // VNC auth: challenge, response
			conn.Write(make([]byte, 16))
			got <- read(16)
		}
		conn.Write([]byte{0, 0, 0, 0}) // SecurityResult OK
		read(1)                        // ClientInit

		var b bytes.Buffer
		binary.Write(&b, binary.BigEndian, []uint16{uint16(w), uint16(h)})
		b.Write([]byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
		binary.Write(&b, binary.BigEndian, uint32(4))
		b.WriteString("fake")
		conn.Write(b.Bytes())

		read(20) // SetPixelFormat
		hdr := read(4)
		read(4 * int(binary.BigEndian.Uint16(hdr[2:])))
		read(10) // FramebufferUpdateRequest

		b.Reset()
		b.Write([]byte{0, 0, 0, 1})
		binary.Write(&b, binary.BigEndian, []uint16{0, 0, uint16(w), uint16(h)})
		binary.Write(&b, binary.BigEndian, int32(0))
		for range w * h {
			b.Write([]byte{255, 0, 0, 0}) // pixel.RGBA: R first
		}
		conn.Write(b.Bytes())
		rest(conn)
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return "127.0.0.1::" + port, got
}

// testApp runs posts from the connection goroutines on the test's
// goroutine, as the main thread would.
type testApp struct {
	*app
	t      *testing.T
	tt     *testTester
	posted chan func()
}

// testTester is the tests' window. Its Frame first tells the view that
// the app's state changed (bump), as the window's handlers and posts do:
// the tests change the state directly.
//
// It is the window the user is in: opening Settings makes it theirs, and
// closing them, or toMain, the main one again.
type testTester struct {
	*ui.Tester
	a              *app
	main, settings *ui.Tester
	closed         *ui.Tester // goes in the next frame, not inside its own handler
	height         float32    // Resize's
}

func newTestTester(a *app) *testTester {
	t := &testTester{a: a, main: ui.NewTester(a.view, 800, 600)}
	t.Tester = t.main
	a.showSettings = func() {
		if t.settings == nil {
			t.settings = ui.NewTester(a.settingsWindow, settingsW, max(settingsH, t.height))
		}
		t.Tester = t.settings
	}
	a.hideSettings = func() { t.Tester, t.settings, t.closed = t.main, nil, t.settings }
	a.focusMain = func() { t.Tester = t.main }
	return t
}

func (t *testTester) Resize(w, h float32) {
	t.height = h
	t.Tester.Resize(w, h)
}

func (t *testTester) Frame() {
	if t.closed != nil {
		t.closed.Close()
		t.closed = nil
	}
	t.a.bump()
	t.main.Frame()
	if t.settings != nil {
		t.settings.Frame()
	}
}

// menuItems are the items of the menu the window draws (PopoverMenus).
func (t *testTester) menuItems() []ui.AccessInfo {
	var items []ui.AccessInfo
	for _, in := range t.AccessAll() {
		switch in.Role {
		case ui.RoleMenuItem, ui.RoleMenuItemCheckBox, ui.RoleMenuItemRadio:
			items = append(items, in)
		}
	}
	return items
}

// Menu returns the labels of the menu showing: the system's, or the one
// the window draws, as the app's menus are.
func (t *testTester) Menu() []string {
	if m := t.Tester.Menu(); m != nil {
		return m
	}
	var out []string
	for _, in := range t.menuItems() {
		out = append(out, in.Name)
	}
	return out
}

// ChooseMenuItem chooses the item labeled label of the menu showing.
func (t *testTester) ChooseMenuItem(label string) error {
	if t.SystemMenu() != nil {
		return t.Tester.ChooseMenuItem(label)
	}
	items := t.menuItems()
	if len(items) == 0 {
		return fmt.Errorf("no menu shows")
	}
	for _, in := range items {
		if in.Name == label {
			if in.Disabled {
				return fmt.Errorf("menu item %q is disabled", label)
			}
			b := in.Bounds
			t.ClickAt(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2})
			t.Frame()
			return nil
		}
	}
	return fmt.Errorf("no menu item %q", label)
}

func newTestApp(t *testing.T) *testApp {
	a := &testApp{app: newApp(t.TempDir()), t: t, posted: make(chan func(), 1000)}
	a.secrets = memSecrets{}
	a.post = func(f func()) { a.posted <- func() { f(); a.bump() } }
	a.postFrame = func(f func()) { a.posted <- func() { f(); a.bumpFrame() } }
	a.tt = newTestTester(a.app)
	a.tt.Frame()
	return a
}

// tab is the active tab, or an empty one while the home page shows, for
// reading.
func (a *testApp) tab() *tab {
	if a.active == nil {
		return &tab{}
	}
	return a.active
}

// until runs posted functions until cond holds.
func (a *testApp) until(what string, cond func() bool) {
	a.t.Helper()
	deadline := time.After(10 * time.Second) // only a failure's deadline
	for !cond() {
		select {
		case f := <-a.posted:
			f()
			a.tt.Frame()
		case <-deadline:
			a.t.Fatalf("timed out waiting for %s; texts %q", what, a.tt.Texts())
		}
	}
}

func (a *testApp) typeInto(label, text string) {
	a.t.Helper()
	if err := a.tt.Click(label); err != nil {
		a.t.Fatal(err)
	}
	a.tt.Type(text)
}

// add connects to server through "+ Add computer".
func (a *testApp) add(server string) {
	a.t.Helper()
	if err := a.tt.Click("Add computer"); err != nil {
		a.t.Fatal(err)
	}
	a.typeInto("Server", server)
	if err := a.tt.Click("Connect"); err != nil {
		a.t.Fatal(err)
	}
}

func TestConnectAndDisconnect(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	if w, h := a.tab().sess.Screen.Size(); w != 64 || h != 32 {
		t.Errorf("screen %dx%d", w, h)
	}
	if a.tab().name != "fake" || a.tab().title != "fake - MyVNC (None, unencrypted)" {
		t.Errorf("name %q, title %q", a.tab().name, a.tab().title)
	}
	// Session panel stays closed; the screen fills the window, whose middle is red.
	if a.tab().menuOpen || a.tt.HasText("Send Ctrl+Alt+Del") {
		t.Errorf("session panel shown before opening menu: %q", a.tt.Texts())
	}
	img := a.tt.Image()
	b := img.Bounds()
	if c := color.RGBAModel.Convert(img.At(b.Dx()/2, b.Dy()/2)).(color.RGBA); c.R < 200 || c.G > 50 || c.B > 50 {
		t.Errorf("middle of the window is %v, want red", c)
	}
	// The handle opens the panel, with the security level.
	if err := a.tt.Click("Session menu"); err != nil {
		t.Fatal(err)
	}
	if !a.tab().menuOpen || !a.tt.HasText("Unencrypted · None") || !a.tt.HasText("Send Ctrl+Alt+Del") {
		t.Fatalf("panel: texts %q", a.tt.Texts())
	}
	if err := a.tt.Click("Disconnect"); err != nil {
		t.Fatal(err)
	}
	if a.tab().sess != nil || !a.tt.HasText("Add computer") || !a.tt.HasText(server) || !a.tt.HasText("fake") {
		t.Errorf("after disconnect: session %v, texts %q", a.tab().sess, a.tt.Texts())
	}
	if a.cfg.Computers[server].Last.IsZero() || a.thumbs[server] == nil {
		t.Errorf("computer %+v, thumbnail %v", a.cfg.Computers[server], a.thumbs[server])
	}
	// One click on its card connects again (where nothing listens now).
	if err := a.tt.Click("fake"); err != nil {
		t.Fatal(err)
	}
	if !a.tab().connecting || !a.tt.HasText("Connecting…") || a.tab().target != server {
		t.Errorf("connecting %v, texts %q", a.tab().connecting, a.tt.Texts())
	}
	a.tt.Click("Cancel")
	a.until("the cancel", func() bool { return !a.tab().connecting })
}

func TestPasswordPromptAndLog(t *testing.T) {
	server, got := fakeServer(t, 2, 8, 8)
	a := newTestApp(t)
	lg, f, err := openLog(a.dir, slog.LevelDebug)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	a.log = lg
	a.add(server)
	// VNC auth: a warning first, over the connecting state.
	a.until("the warning", func() bool { return a.tab().warnOpen })
	if !a.tt.HasText("Unencrypted connection") || !a.tt.HasText("Authenticating…") {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	if err := a.tt.Click("Continue"); err != nil {
		t.Fatal(err)
	}
	a.until("the password prompt", func() bool { return a.tab().authOpen })
	a.tt.Type("secret") // the password input has the focus
	if err := a.tt.Click("Sign in"); err != nil {
		t.Fatal(err)
	}
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	if r := <-got; len(r) != 16 || bytes.Equal(r, make([]byte, 16)) {
		t.Errorf("auth response %x", r)
	}
	a.tt.Click("Session menu")
	if !a.tt.HasText("Unencrypted · VNC auth") {
		t.Errorf("texts %q", a.tt.Texts())
	}
	a.disconnect()
	if len(a.cfg.Unencrypted) != 0 {
		t.Errorf("continuing once remembered %q", a.cfg.Unencrypted)
	}
	log, err := os.ReadFile(filepath.Join(a.dir, "myvnc.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(log, []byte("name=VncAuth")) || !bytes.Contains(log, []byte(`security="VNC auth"`)) ||
		bytes.Contains(log, []byte("secret")) {
		t.Errorf("log:\n%s", log)
	}
}

func TestUnencryptedAlwaysAndCancel(t *testing.T) {
	server, _ := fakeServer(t, 2, 8, 8)
	a := newTestApp(t)
	a.add(server)
	a.until("the warning", func() bool { return a.tab().warnOpen })
	a.tt.Click("Don't connect")
	a.until("the error", func() bool { return !a.tab().connecting && a.tab().errText != "" })
	if a.tab().sess != nil || !strings.Contains(a.tab().errText, "not encrypted") || !a.tt.HasText(a.tab().errText) {
		t.Fatalf("error %q, texts %q", a.tab().errText, a.tt.Texts())
	}
	// The failed tab stays until closed.
	a.tt.Click("Close")
	if a.active != nil || len(a.tabs) != 0 {
		t.Errorf("tab not closed: %d tabs", len(a.tabs))
	}

	server, _ = fakeServer(t, 2, 8, 8)
	a.add(server)
	a.until("the warning", func() bool { return a.tab().warnOpen })
	a.tt.Click("Always for this server")
	a.until("the password prompt", func() bool { return a.tab().authOpen })
	addr, _ := viewer.Addr(server)
	if !slices.Contains(a.cfg.Unencrypted, addr) {
		t.Errorf("unencrypted %q", a.cfg.Unencrypted)
	}
	a.tt.Click("Cancel")
	a.until("the end", func() bool { return !a.tab().connecting })
}

func TestConnectError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listens there now
	a := newTestApp(t)
	a.add("127.0.0.1::" + strconv.Itoa(port))
	a.until("the error", func() bool { return a.tab().errText != "" && !a.tab().connecting })
	if a.tab().sess != nil || !a.tt.HasText(a.tab().errText) || !a.tt.HasText("Retry") {
		t.Errorf("texts %q", a.tt.Texts())
	}
	// Retry tries again in the same tab.
	tb := a.active
	if err := a.tt.Click("Retry"); err != nil {
		t.Fatal(err)
	}
	if a.active != tb || !tb.connecting || tb.errText != "" {
		t.Errorf("retry: connecting %v, error %q", tb.connecting, tb.errText)
	}
	a.until("the error again", func() bool { return tb.errText != "" && !tb.connecting })
	a.server = "[::1"
	a.connect()
	if a.errText != "An IPv6 address needs both brackets, as in [::1]." {
		t.Errorf("error %q", a.errText)
	}
}

func selfSigned(t *testing.T, cn string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestCertificatePrompt(t *testing.T) {
	a := newTestApp(t)
	cert := selfSigned(t, "server.test")
	verr := errors.New("x509: certificate signed by unknown authority")
	tb := a.newTab()
	verify := func(c *x509.Certificate) chan error {
		ch := make(chan error, 1)
		go func() { ch <- a.verifyCert(context.Background(), tb, "server.test:5900", c, verr) }()
		return ch
	}

	res := verify(cert)
	a.until("the prompt", func() bool { return a.tab().certOpen })
	fp := viewer.CertFingerprint(cert.Raw)
	if !a.tt.HasText("Unverified certificate") || !strings.Contains(a.tab().certMsg, fp) ||
		!strings.Contains(a.tab().certMsg, "CN=server.test") || !strings.Contains(a.tab().certMsg, "unknown authority") {
		t.Fatalf("message %q", a.tab().certMsg)
	}
	a.tt.Click("Reject")
	if err := <-res; err == nil {
		t.Error("rejected, but accepted")
	}

	res = verify(cert)
	a.until("the prompt", func() bool { return a.tab().certOpen })
	a.tt.Click("Accept once")
	if err := <-res; err != nil {
		t.Error(err)
	}

	res = verify(cert)
	a.until("the prompt", func() bool { return a.tab().certOpen })
	a.tt.Click("Always accept")
	if err := <-res; err != nil {
		t.Error(err)
	}
	// Remembered: no prompt; another certificate is refused.
	if err := <-verify(cert); err != nil {
		t.Error(err)
	}
	var mismatch *viewer.CertMismatchError
	if err := <-verify(selfSigned(t, "server.test")); !errors.As(err, &mismatch) {
		t.Errorf("another certificate: %v", err)
	}
}

func TestReconnect(t *testing.T) {
	server, _ := fakeServer(t, 1, 8, 8)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	s := a.tab().sess
	s.Close()
	a.disconnected(a.active, s, errors.New("connection reset"))
	a.tt.Frame()
	if !a.tab().rc.active || a.tab().rc.server != server || !a.tt.HasText("Disconnected: connection reset") {
		t.Fatalf("reconnect %+v, texts %q", a.tab().rc, a.tt.Texts())
	}
	if err := a.tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	if a.tab().rc.active || a.tab().rc.timer != nil {
		t.Errorf("not canceled: %+v", a.tab().rc)
	}
	// An authentication failure is not retried.
	a.active.rc = reconnect{active: true, attempt: 1, server: server}
	a.connected(a.active, nil, server, "", "", "", &rfb.AuthError{Reason: "no"})
	if a.tab().rc.active {
		t.Error("retrying an authentication failure")
	}
	// Giving up after the last attempt.
	a.active.rc = reconnect{active: true, attempt: viewer.ReconnectAttempts, server: server}
	a.scheduleReconnect(a.active)
	if a.tab().rc.active {
		t.Error("retrying forever")
	}
}

// usLayout is enough of a keyboard layout for the shortcut keys.
type usLayout struct{}

func (usLayout) ToUnicode(vk uint16, s *[256]byte) (rune, int) {
	if vk >= 'A' && vk <= 'Z' {
		return rune(vk + 'a' - 'A'), 1
	}
	return 0, 0
}
func (usLayout) VKToChar(vk uint16) uint32 { return uint32(vk) }
func (usLayout) VKToScan(vk uint16) uint16 { return 0 }
func (usLayout) ScanToVK(scan uint16) uint16 {
	switch scan {
	case 0x32:
		return 'M'
	case 0x02:
		return '1'
	case 0xe051:
		return keymap.VK_NEXT
	}
	return 0
}
func (usLayout) PrimaryLang() uint16 { return 0x09 }
func (usLayout) HasAltGr() bool      { return false }

func TestShortcutOpensMenu(t *testing.T) {
	server, _ := fakeServer(t, 1, 8, 8)
	a := newTestApp(t)
	a.kb = keymap.NewKeyboard(usLayout{})
	a.sc = keymap.NewShortcuts(a.kb, keymap.DefaultShortcutModifiers)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.keys([]keymap.Event{
		{Down: true, Code: 0x1d, KeySym: keymap.XK_Control_L},
		{Down: true, Code: 0x38, KeySym: keymap.XK_Alt_L},
		{Down: true, Code: 0x32, KeySym: 'm'},
	})
	a.tt.Frame()
	if !a.tab().menuOpen || !a.modal() || !a.tt.HasText("Send Ctrl+Alt+Del") {
		t.Errorf("menu %v, texts %q", a.tab().menuOpen, a.tt.Texts())
	}
	a.disconnect()
}

func TestStatsOverlay(t *testing.T) {
	server, _ := fakeServer(t, 1, 8, 8)
	a := newTestApp(t)
	a.cfg.Stats = true
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.tt.Advance(time.Second)
	a.tt.Advance(time.Second)
	if !a.tt.HasText("Encoding Raw") || !a.tt.HasText("Encrypted no") {
		t.Errorf("texts %q", a.tt.Texts())
	}
	a.disconnect()
}

func TestParseArgs(t *testing.T) {
	a := newTestApp(t)
	file := filepath.Join(t.TempDir(), "mac.tigervnc")
	os.WriteFile(file, []byte("TigerVNC Configuration file Version 1.0\nServerName=desktop:1\nViewOnly=1\nVideoDecoding=software\n"), 0o600)
	if s, err := a.parseArgs([]string{"-verbose", "-Shared", file}); err != nil || s != "desktop:1" ||
		!a.cfg.ViewOnly || !a.cfg.Shared || a.cfg.DecoderMode() != mf.Software {
		t.Errorf("file: %q %v, config %+v", s, err, a.cfg)
	}
	if s, err := a.parseArgs([]string{"-SecurityTypes", "VncAuth", "-ShortcutModifiers", "Ctrl,Shift", "host:2"}); err != nil ||
		s != "host:2" || !slices.Equal(a.secTypes, []uint32{rfb.SecTypeVncAuth}) || a.mods != keymap.ModControl|keymap.ModShift {
		t.Errorf("args: %q %v, %v %v", s, err, a.secTypes, a.mods)
	}
	// A URL is a server, not the path of a file, and parameters go with it.
	for _, url := range []string{"vnc://host:5901", "VNC://[fe80::1]:1", "ard://mac.local", "rdp://pc:3390"} {
		a.cfg.ViewOnly = false
		if s, err := a.parseArgs([]string{"-ViewOnly", url}); err != nil || s != url || !a.cfg.ViewOnly {
			t.Errorf("%s: %q %v, ViewOnly %v", url, s, err, a.cfg.ViewOnly)
		}
	}
	a.cfg.ViewOnly = false
	if _, err := a.parseArgs([]string{"ssh://host"}); err == nil || !strings.Contains(err.Error(), "unsupported scheme") {
		t.Errorf("ssh://: %v", err)
	}
	if _, err := a.parseArgs([]string{"-VideoDecoding=Hardware"}); err != nil || a.cfg.VideoDecoding != "Hardware" {
		t.Errorf("-VideoDecoding: %v, %q", err, a.cfg.VideoDecoding)
	}
	if _, err := a.parseArgs([]string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "Extra argument") {
		t.Errorf("two servers: %v", err)
	}
	if _, err := a.parseArgs([]string{"-h"}); !errors.Is(err, params.ErrHelp) {
		t.Errorf("-h: %v", err)
	}
	for _, want := range []string{"EmulateMiddleButton", "-verbose", "MYVNC_LOG=debug", "--mcp", "--serve-hidden"} {
		if !strings.Contains(usage(), want) {
			t.Errorf("the usage text lacks %q:\n%s", want, usage())
		}
	}
}

func TestHomeCards(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Servers = []string{"192.0.2.10", "desktop:1", "198.51.100.2", "legacy", "[fe80::1%eth0]"}
	a.cfg.Computers["192.0.2.10"] = viewer.Computer{Name: "desktop", Last: time.Date(2026, 10, 1, 9, 30, 0, 0, time.Local)}
	a.cfg.Computers["198.51.100.2"] = viewer.Computer{Never: true}
	a.cfg.Computers["legacy"] = viewer.Computer{} // a v0.0.1 config: no time kept
	a.tt.Frame()
	has := func(s string) bool { return slices.Contains(a.tt.Texts(), s) }
	// The remembered name leads, the address follows; its initial is the avatar's.
	if !has("desktop") || !has("192.0.2.10") || !has("D") {
		t.Errorf("named card: texts %q", a.tt.Texts())
	}
	for _, digits := range []string{"19", "12", "10", "FE"} {
		if has(digits) {
			t.Errorf("an IP address gave the avatar %q: texts %q", digits, a.tt.Texts())
		}
	}
	// Only the host that failed every time is "Never connected".
	n := 0
	for _, s := range a.tt.Texts() {
		if s == "Never connected" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d cards say never connected: texts %q", n, a.tt.Texts())
	}
	// A failed connection of a host with no past marks it, a canceled or
	// successful one does not.
	a.cfg.AddServer("new") // as connectTo does
	a.connected(a.newTab(), nil, "new", "", "", "", errors.New("refused"))
	if !a.cfg.Computers["new"].Never {
		t.Error("a first failure not noted")
	}
	a.connected(a.newTab(), nil, "legacy", "", "", "", nil)
	if a.cfg.Computers["legacy"].Never {
		t.Error("a canceled try marked a computer never connected")
	}
}

func magenta(t *testing.T, a *testApp, x, y int) bool {
	t.Helper()
	c := color.RGBAModel.Convert(a.tt.Image().At(x, y)).(color.RGBA)
	return c.R > 200 && c.G < 60 && c.B > 200
}

// The remote cursor follows the local pointer by itself: moving the mouse
// with no framebuffer update moves the sprite, and the moves reach the
// server at most once a frame.
func TestLocalCursorAndPointerPacing(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32) // shown 12.5 times, 800×400 at y 78 of the screen, below the title bar
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i := 0; i < len(img.Pix); i += 4 {
		copy(img.Pix[i:], []byte{255, 0, 255, 255})
	}
	a.tab().sess.CursorImage, a.tab().sess.Hotspot = ui.NewBitmap(img), image.Pt(0, 0) // 25×25 DIPs
	type move struct {
		x, y int
		mask uint16
	}
	var sent []move
	a.active.emb = emulatemb.New(false, func(x, y int, m uint16) { sent = append(sent, move{x, y, m}) })

	a.tt.MoveTo(ui.Point{X: 100, Y: 200})
	if !magenta(t, a, 110, 210) || magenta(t, a, 30, 30) {
		t.Fatal("the cursor is not at the pointer")
	}
	if a.tt.Cursor() != style.CursorNone {
		t.Errorf("system cursor %v over the remote image", a.tt.Cursor())
	}
	// No update from the server, the pointer moves: so does the sprite.
	a.tt.MoveTo(ui.Point{X: 300, Y: 350})
	if !magenta(t, a, 310, 360) || magenta(t, a, 110, 210) {
		t.Error("the cursor did not follow the pointer")
	}
	// Over the bars around the image there is none; the system one shows.
	a.tt.MoveTo(ui.Point{X: 300, Y: 50})
	if magenta(t, a, 310, 60) || a.tt.Cursor() == style.CursorNone {
		t.Errorf("cursor over the bar: sprite %v, system %v", magenta(t, a, 310, 60), a.tt.Cursor())
	}

	// A burst of moves between two frames is one move, the last.
	sent = nil
	for i := range 20 {
		a.pointer(a.active, ptrEvent{Kind: ptrMove, X: float32(100 + i*10), Y: 178})
	}
	if len(sent) != 0 {
		t.Fatalf("moves sent before the frame: %v", sent)
	}
	a.tt.Frame()
	if want := (move{23, 8, 0}); len(sent) != 1 || sent[0].x != want.x || sent[0].y != want.y {
		t.Fatalf("sent %v, want one move to %v", sent, want)
	}
	a.tt.Frame()
	if len(sent) != 1 {
		t.Errorf("a frame without a move sent %v", sent)
	}
	// Buttons go at once, in order, and take the move waiting with them.
	sent = nil
	a.pointer(a.active, ptrEvent{Kind: ptrMove, X: 50, Y: 150})
	a.tt.Press(ui.Point{X: 60, Y: 160}, 0)
	a.tt.MoveTo(ui.Point{X: 70, Y: 170})
	a.tt.Release(ui.Point{X: 70, Y: 170})
	var masks []uint16
	for _, m := range sent {
		masks = append(masks, m.mask)
	}
	if !slices.Equal(masks, []uint16{1, 1, 0}) || sent[0].x != 4 {
		t.Errorf("press, drag, release sent %v", sent)
	}
	a.disconnect()
}

// oakley2 is the 1024-bit MODP group a Mac's ARD DH sends.
const oakley2 = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E088A67CC74020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7EDEE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381FFFFFFFFFFFFFFFF"

// fakeARD is a Mac at ARD DH that, once update is closed, sends one update
// with an 8x8 Raw rectangle and the ARD session key (1103), and then
// reads whatever comes.
func fakeARD(t *testing.T, update chan struct{}) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		defer func() { recover() }() // the client hung up
		read := func(n int) []byte {
			b := make([]byte, n)
			if _, err := io.ReadFull(conn, b); err != nil {
				panic(err)
			}
			return b
		}
		be := binary.BigEndian
		conn.Write([]byte("RFB 003.889\n"))
		read(12)
		conn.Write([]byte{1, byte(rfb.SecTypeDH)})
		read(1)
		p, _ := new(big.Int).SetString(oakley2, 16)
		x := big.NewInt(0x123456789)
		A := new(big.Int).Exp(big.NewInt(2), x, p)
		conn.Write(slices.Concat([]byte{0, 2, 0, 128}, p.FillBytes(make([]byte, 128)), A.FillBytes(make([]byte, 128))))
		read(128)
		B := new(big.Int).SetBytes(read(128))
		key := md5.Sum(new(big.Int).Exp(B, x, p).FillBytes(make([]byte, 128)))
		conn.Write([]byte{0, 0, 0, 0})
		read(1)
		name := append(make([]byte, 22), "\x00Mac"...)
		init := be.AppendUint16(be.AppendUint16(nil, 8), 8)
		init = append(init, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0)
		conn.Write(append(be.AppendUint32(init, uint32(len(name))), name...))
		go io.Copy(io.Discard, conn)
		<-update
		var b bytes.Buffer
		b.Write([]byte{0, 0, 0, 2})
		binary.Write(&b, be, []uint16{0, 0, 8, 8})
		binary.Write(&b, be, int32(0))
		b.Write(make([]byte, 8*8*4))
		binary.Write(&b, be, []uint16{0, 0, 0, 0})
		binary.Write(&b, be, int32(rfb.PseudoEncodingARDSessionEncryption))
		ek, eiv := ard.EncryptBlock(key, [16]byte{1}), ard.EncryptBlock(key, [16]byte{2})
		b.Write(slices.Concat([]byte{0, 0, 0, 1}, ek[:], eiv[:]))
		conn.Write(b.Bytes())
		time.Sleep(time.Minute) // the test ends first
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return "127.0.0.1::" + port
}

// TestTitleFollowsARDEncryption (#36): the title says unencrypted until
// ARD session encryption starts after the first update, and encrypted
// from then on.
func TestTitleFollowsARDEncryption(t *testing.T) {
	update := make(chan struct{})
	server := fakeARD(t, update)
	a := newTestApp(t)
	a.add(server)
	a.until("the password prompt", func() bool { return a.tab().authOpen })
	a.tt.Type("secret")
	if err := a.tt.Click("Sign in"); err != nil {
		t.Fatal(err)
	}
	// The desktop name, which also sets the title, comes before the update.
	a.until("the desktop name", func() bool { return a.tab().sess != nil && a.tab().name == "Mac" })
	if !strings.HasSuffix(a.tab().title, "(ARD DH, unencrypted)") {
		t.Errorf("title before the switch %q", a.tab().title)
	}
	close(update)
	a.until("the encrypted title", func() bool { return strings.HasSuffix(a.tab().title, "(ARD DH, encrypted)") })
	a.disconnect()
}

// In High Performance the HUD counts the media stream's pictures, not the
// framebuffer's, and drops the RFB encoding lines; Standard is unchanged
// (TestStatsOverlay).
func TestStatsOverlayHighPerformance(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Stats = true
	a.add(ardServer(t))
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	if !a.tt.HasText("Encoding Raw") {
		t.Fatalf("standard texts %q", a.tt.Texts())
	}
	a.tt.Advance(time.Second)
	a.tt.Advance(time.Second)
	a.tab().sess.ShowMedia(image.NewRGBA(image.Rect(0, 0, 64, 32)), "HEVC 4:4:4 64×32", mf.Info{})
	a.until("the media picture", func() bool { return a.tab().sess.Media != "" })
	a.tt.Advance(time.Second)
	if a.tt.HasText("FPS 0") || !a.tt.HasText("Dropped 0/s") || a.tt.HasText("Encoding Raw") || a.tt.HasText("Asked") {
		t.Errorf("texts %q", a.tt.Texts())
	}
	a.disconnect()
}

// An address MyVNC cannot dial is refused before anything is saved or
// dialled, with the reason in the banner.
func TestConnectAddressRefused(t *testing.T) {
	a := newTestApp(t)
	for _, in := range []string{"ssh://192.0.2.10", "vnc://", "rdp://host:99999", "host/path"} {
		a.server = in
		a.connect()
		if a.tab().connecting || a.errText == "" {
			t.Fatalf("%q: connecting %v, error %q", in, a.tab().connecting, a.errText)
		}
		if slices.Contains(a.cfg.Servers, in) {
			t.Errorf("%q was saved", in)
		}
	}
}

// "+ Add computer" keeps its form open on an address MyVNC cannot dial, says
// why, and saves nothing.
func TestAddComputerRefusesBadAddress(t *testing.T) {
	a := newTestApp(t)
	a.add("ssh://192.0.2.10")
	a.tt.Frame()
	if !a.addOpen {
		t.Error("the form closed on a bad address")
	}
	if !strings.Contains(a.errText, "Start the address with vnc://") || !a.tt.HasText(a.errText) {
		t.Errorf("error %q, texts %q", a.errText, a.tt.Texts())
	}
	if a.tab().sess != nil || a.tab().connecting || slices.Contains(a.cfg.Servers, "ssh://192.0.2.10") {
		t.Errorf("sess %v, connecting %v, saved %v", a.tab().sess, a.tab().connecting, a.cfg.Servers)
	}
}

// The protocol select and the host field make the address: VNC stays bare,
// the others get their scheme, and a typed scheme wins.
func TestAddAddress(t *testing.T) {
	for _, tc := range []struct {
		proto viewer.Scheme
		field string
		want  string
	}{
		{viewer.SchemeVNC, "192.168.2.8", "192.168.2.8"},
		{viewer.SchemeARD, "mac-mini.local", "ard://mac-mini.local"},
		{viewer.SchemeRDP, "192.0.2.20", "rdp://192.0.2.20"},
		{viewer.SchemeRDP, "  rdp://pc:3390  ", "rdp://pc:3390"},
		{viewer.SchemeARD, "vnc://pc", "vnc://pc"},
		{viewer.SchemeVNC, "", ""},
	} {
		if got := addAddress(tc.proto, tc.field); got != tc.want {
			t.Errorf("addAddress(%q, %q) = %q; want %q", tc.proto, tc.field, got, tc.want)
		}
	}
}

// Choosing a protocol in "+ Add computer" and typing a host connects to the
// address the two make.
func TestAddComputerProtocol(t *testing.T) {
	a := newTestApp(t)
	if err := a.tt.Click("Add computer"); err != nil {
		t.Fatal(err)
	}
	a.typeInto("Server", "192.0.2.20")
	if err := a.tt.Click("VNC"); err != nil { // the select's trigger
		t.Fatal(err)
	}
	if err := a.tt.Click("Remote Desktop"); err != nil {
		t.Fatalf("%v; texts %q", err, a.tt.Texts())
	}
	if a.proto != viewer.SchemeRDP {
		t.Errorf("protocol %q", a.proto)
	}
	// An address that cannot be dialled keeps the form open.
	a.typeInto("Server", " not a host")
	if err := a.tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	if !a.addOpen || !strings.Contains(a.errText, "not a valid host name") {
		t.Errorf("open %v, error %q", a.addOpen, a.errText)
	}
}

// Right-clicking a card opens the popover menu (Connect, Edit…, Remove computer),
// removing forgets the saved connection with an Undo toast, and clicking Undo
// restores it.
func TestRemoveServer(t *testing.T) {
	a := newTestApp(t)
	a.cfg.AddServer("192.0.2.10")
	a.cfg.Computers["192.0.2.10"] = viewer.Computer{Name: "pc", Last: time.Now()}
	a.tt.Frame()
	if !a.tt.HasText("pc") {
		t.Fatalf("card missing: %q", a.tt.Texts())
	}
	if err := a.tt.RightClick("pc"); err != nil {
		t.Fatal(err)
	}
	got := a.tt.Menu()
	for _, want := range []string{"Connect", "Edit…", "Remove computer"} {
		if !slices.Contains(got, want) {
			t.Fatalf("context menu %q missing %q", got, want)
		}
	}
	if err := a.tt.ChooseMenuItem("Remove computer"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if slices.Contains(a.cfg.Servers, "192.0.2.10") {
		t.Errorf("server still saved: %v", a.cfg.Servers)
	}
	if _, ok := a.cfg.Computers["192.0.2.10"]; ok {
		t.Error("computer metadata still saved")
	}
	if !a.tt.HasText("Removed pc") || !a.tt.HasText("Undo") {
		t.Fatalf("missing undo toast: %q", a.tt.Texts())
	}
	// Clicking Undo restores the removed server and shows confirmation toast.
	if err := a.tt.Click("Undo"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !slices.Contains(a.cfg.Servers, "192.0.2.10") || a.cfg.Computers["192.0.2.10"].Name != "pc" {
		t.Fatalf("undo did not restore server: servers=%v meta=%+v", a.cfg.Servers, a.cfg.Computers["192.0.2.10"])
	}
	if !a.tt.HasText("Restored pc") {
		t.Errorf("missing restored toast: %q", a.tt.Texts())
	}
}

// Removing the first of multiple cards must not mutate the iterated slice in
// place (which would skip the second card and render a ghost "" card), must
// detach/restore open tab server links on undo, and re-adding before Undo must
// not clobber metadata or delete the new thumbnail.
func TestRemoveFirstOfMultipleServersNoGhostCard(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Servers = []string{"first.local:5900", "second.local:5900", "third.local:5900"}
	a.cfg.Computers["first.local:5900"] = viewer.Computer{Alias: "First"}
	a.cfg.Computers["second.local:5900"] = viewer.Computer{Alias: "Second"}
	a.cfg.Computers["third.local:5900"] = viewer.Computer{Alias: "Third"}
	tb := a.newTab()
	tb.server = "first.local:5900"
	a.activate(nil) // show Home tab
	a.tt.Frame()

	if err := a.tt.RightClick("First"); err != nil {
		t.Fatal(err)
	}
	if err := a.tt.ChooseMenuItem("Remove computer"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if _, ghost := a.thumbs[""]; ghost {
		t.Fatal("ghost empty-key thumbnail cached during in-place slice mutation")
	}
	if tb.server != "" {
		t.Fatalf("open tab server link not cleared on remove: %q", tb.server)
	}
	if !a.tt.HasText("Second") || !a.tt.HasText("Third") {
		t.Fatalf("subsequent cards skipped after removing first card: texts=%q", a.tt.Texts())
	}
	// Undo restores the tab's server link and entry position.
	if err := a.tt.Click("Undo"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if tb.server != "first.local:5900" || len(a.cfg.Servers) != 3 || a.cfg.Servers[0] != "first.local:5900" {
		t.Fatalf("undo did not restore link/order: tab=%q servers=%v", tb.server, a.cfg.Servers)
	}

	// Remove again, then re-add first.local:5900 with a fresh thumbnail;
	// clicking Undo must not clobber or delete it.
	if err := a.tt.RightClick("First"); err != nil {
		t.Fatal(err)
	}
	if err := a.tt.ChooseMenuItem("Remove computer"); err != nil {
		t.Fatal(err)
	}
	a.cfg.AddServer("first.local:5900")
	a.cfg.Computers["first.local:5900"] = viewer.Computer{Alias: "First Readded"}
	thumbPath := viewer.ThumbnailPath(a.dir, "first.local:5900")
	if err := viewer.SaveThumbnail(thumbPath, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Undo"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.cfg.Computers["first.local:5900"].Alias != "First Readded" {
		t.Errorf("stale Undo overwrote re-added entry: %+v", a.cfg.Computers["first.local:5900"])
	}
	if _, err := os.Stat(thumbPath); err != nil {
		t.Errorf("toast OnClose deleted thumbnail of re-added server: %v", err)
	}
}

func TestHomeEmptyStateSearchAndBadges(t *testing.T) {
	a := newTestApp(t)
	a.tt.Frame()
	// Empty Home renders calm empty state and opens Add dialog from CTA.
	if !a.tt.HasText("No computers saved yet") || !a.tt.HasText("Add your first computer") {
		t.Fatalf("empty home state missing: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Add your first computer"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.addOpen || !a.tt.HasText("Applies to all saved computers on this device.") {
		t.Fatalf("Add dialog did not open with remember-password hint: open=%v texts=%q", a.addOpen, a.tt.Texts())
	}
	// Blank submit shows inline validation error.
	if err := a.tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.addOpen || a.addErr == "" || !a.tt.HasText("Enter a server address to connect.") {
		t.Fatalf("blank submit missing inline error: open=%v addErr=%q texts=%q", a.addOpen, a.addErr, a.tt.Texts())
	}
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if a.addOpen || a.addErr != "" {
		t.Fatalf("Escape did not close/clear Add dialog: open=%v err=%q", a.addOpen, a.addErr)
	}

	// Populate library with VNC, ARD, and RDP entries and verify protocol badges & search.
	a.cfg.AddServer("rdp://winbox.local")
	a.cfg.Computers["rdp://winbox.local"] = viewer.Computer{Alias: "Windows Box"}
	a.cfg.AddServer("ard://macbook.local")
	a.cfg.Computers["ard://macbook.local"] = viewer.Computer{Name: "MacBook Pro"}
	a.cfg.AddServer("studio.local:5900")
	a.cfg.Computers["studio.local:5900"] = viewer.Computer{Name: "Studio Mac"}
	a.tt.Frame()
	for _, want := range []string{"VNC", "ARD", "RDP", "Studio Mac", "MacBook Pro", "Windows Box"} {
		if !a.tt.HasText(want) {
			t.Fatalf("home cards missing %q: %q", want, a.tt.Texts())
		}
	}

	// Search filtering and calm empty-search recovery.
	a.searchQuery = "windows"
	a.tt.Frame()
	if !a.tt.HasText("Windows Box") || a.tt.HasText("Studio Mac") {
		t.Fatalf("search did not filter cards: %q", a.tt.Texts())
	}
	a.searchQuery = "nonexistent-host"
	a.tt.Frame()
	if !a.tt.HasText("No computers match") || !a.tt.HasText("Clear search") {
		t.Fatalf("empty search state missing: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Clear search"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.searchQuery != "" || !a.tt.HasText("Studio Mac") {
		t.Fatalf("clear search failed: query=%q texts=%q", a.searchQuery, a.tt.Texts())
	}
}

// Leaving the search field with Escape keeps the focus in it: the home
// screen's shortcuts must work from there.
func TestHomeShortcutsFromSearch(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  ui.Key
		open func(a *testApp) bool
	}{
		{"add", ui.KeyN, func(a *testApp) bool { return a.addOpen }},
		{"settings", ui.KeyComma, func(a *testApp) bool { return a.settingsOpen }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			a.cfg.AddServer("studio.local:5900")
			a.tt.Frame()
			a.tt.Key(ui.Cmd, ui.KeyF)
			a.tt.Frame()
			a.tt.Key(0, ui.KeyEscape)
			a.tt.Frame()
			a.tt.Key(ui.Cmd, tc.key)
			a.tt.Frame()
			if !tc.open(a) {
				t.Fatal("the shortcut did nothing after Escape in the search field")
			}
		})
	}
}

func TestHomeShortcuts(t *testing.T) {
	a := newTestApp(t)
	a.cfg.AddServer("studio.local:5900")
	a.tt.Frame()

	// Cmd+N opens Add dialog.
	a.tt.Key(ui.Cmd, ui.KeyN)
	a.tt.Frame()
	if !a.addOpen {
		t.Fatal("Cmd+N did not open Add dialog")
	}
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()

	// Cmd+, opens Settings.
	a.tt.Key(ui.Cmd, ui.KeyComma)
	a.tt.Frame()
	if !a.settingsOpen {
		t.Fatal("Cmd+, did not open Settings")
	}
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if a.settingsOpen {
		t.Fatal("Escape did not close Settings")
	}

	// Cmd+F focuses search field.
	a.tt.Key(ui.Cmd, ui.KeyF)
	a.tt.Frame()
	a.tt.Type("studio")
	a.tt.Frame()
	if a.searchQuery != "studio" {
		t.Errorf("Cmd+F did not focus search field: query=%q", a.searchQuery)
	}
}

func TestAuthPromptShowsServerContext(t *testing.T) {
	server, _ := fakeServer(t, 2, 8, 8)
	a := newTestApp(t)
	a.add(server)
	a.until("the warning", func() bool { return a.tab().warnOpen })
	if err := a.tt.Click("Continue"); err != nil {
		t.Fatal(err)
	}
	a.until("the password prompt", func() bool { return a.tab().authOpen })
	if !a.tt.HasText("Sign in to " + server) {
		t.Fatalf("auth prompt missing target server context: %q", a.tt.Texts())
	}
	if a.tt.HasText("Username") {
		t.Errorf("VNC auth prompt should hide Username: %q", a.tt.Texts())
	}
	a.tt.Key(0, ui.KeyEscape)
	a.until("auth canceled", func() bool { return !a.tab().connecting && !a.tab().authOpen })
}

// A toast takes the pointer over all of it: a click on its text does not
// reach the card under it, and the pointer resting there keeps it.
func TestToastTakesThePointer(t *testing.T) {
	a := newTestApp(t)
	// Enough computers for a card to be under the toast.
	for i := range 9 {
		a.cfg.AddServer(fmt.Sprintf("192.0.2.%d", i+1))
	}
	a.tt.Frame()
	a.removeServerWithUndo("192.0.2.1")
	a.tt.Advance(time.Second)
	r, ok := a.tt.Find("Removed 192.0.2.1")
	if !ok {
		t.Fatalf("no toast: %q", a.tt.Texts())
	}
	a.tt.ClickAt(ui.Point{X: r.X + 20, Y: r.Y + 6}) // over a card
	if len(a.tabs) != 0 {
		t.Fatalf("a click on the toast's text opened %q", a.active.target)
	}
	a.tt.Advance(10 * time.Second)
	if !a.tt.HasText("Undo") {
		t.Error("the toast went with the pointer on its text")
	}
	a.tt.MoveTo(ui.Point{X: 2, Y: 300})
	a.tt.Advance(10 * time.Second)
	if a.tt.HasText("Undo") {
		t.Error("the toast stayed after the pointer left it")
	}
}

// What failed stays longer than what went well, and is read out at once.
func TestErrorToast(t *testing.T) {
	a := newTestApp(t)
	a.notify("Copied")
	a.notifyError("It failed")
	a.tt.Frame()
	if _, ok := a.tt.AccessByRole(ui.RoleStatus, "Copied"); !ok {
		t.Error("the message is not a status")
	}
	if _, ok := a.tt.AccessByRole(ui.RoleAlert, "It failed"); !ok {
		t.Error("the error is not an alert")
	}
	a.tt.Advance(8 * time.Second)
	if a.tt.HasText("Copied") || !a.tt.HasText("It failed") {
		t.Errorf("after 8 s: %q", a.tt.Texts())
	}
	a.tt.Advance(4 * time.Second)
	if a.tt.HasText("It failed") {
		t.Error("the error stays")
	}
}

// The app's own texts grow with the desktop's text size, as the stock
// widgets' do, and the dialogs keep their buttons within the window.
func TestTextScale(t *testing.T) {
	a := newTestApp(t)
	height := func(text string) float32 {
		t.Helper()
		r, ok := a.tt.Find(text)
		if !ok {
			t.Fatalf("no %q in %q", text, a.tt.Texts())
		}
		return r.H
	}
	a.tt.Click("Settings")
	const hint = "Dynamic resolution manages scaling automatically."
	a.tt.Resize(1600, 900)
	was, item := height(hint), height("Clipboard")
	a.tt.SetPreferences(ui.Preferences{TextScale: 2.25})
	a.tt.Frame()
	if h := height(hint); h < 2*was {
		t.Errorf("the hint is %v high at 225%% text, %v at 100%%", h, was)
	}
	if h := height("Clipboard"); h <= item {
		t.Errorf("the sidebar's item stays %v high", h)
	}
	a.closeSettings()
	a.tt.Frame()
	for _, scale := range []float32{1, 1.5, 2.25} {
		a.tt.SetPreferences(ui.Preferences{TextScale: scale})
		a.tt.Resize(420, 480) // the least the window can be
		a.openAddDialog()
		a.tt.Frame()
		a.tt.Advance(time.Second)
		if err := a.tt.Click("Cancel"); err != nil {
			t.Errorf("at %v× text: %v", scale, err)
		}
		if a.addOpen {
			t.Errorf("at %v× text: Cancel is out of reach", scale)
			a.addOpen = false
		}
		a.tt.Frame()
		a.tt.Advance(time.Second)
	}
}

func TestTransferBlockedToasts(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	// Non-ARD server: dropping files shows non-blocking toast instead of failing silently.
	a.dropFiles([]string{"/tmp/report.pdf"})
	a.tt.Frame()
	if _, ok := a.tt.AccessByRole(ui.RoleAlert, "This computer does not support file transfers."); !ok {
		t.Fatalf("missing transfer unavailable error toast: %q", a.tt.Texts())
	}

	// Download on non-ARD server also notifies instead of failing silently.
	a.active.dlPath = "/Users/me/report.pdf"
	a.startDownload(a.active)
	a.tt.Frame()
	if !a.tt.HasText("This computer does not support file transfers.") {
		t.Fatalf("missing download unavailable toast: %q", a.tt.Texts())
	}
	a.disconnect()
}

func TestWheelSteps(t *testing.T) {
	a := &app{wheelNow: func() time.Time { return time.Time{} }} // never accelerating
	tb := &tab{}
	count := func(ev ptrEvent, bit uint16) int {
		n := 0
		for _, b := range a.wheel(tb, ev) {
			if b == bit {
				n++
			}
		}
		return n
	}
	cases := []struct {
		ev   ptrEvent
		bit  uint16
		want int
	}{
		{ptrEvent{DY: -99}, 8, 3},  // one Windows notch up -> three clicks
		{ptrEvent{DY: 99}, 16, 3},  // and down
		{ptrEvent{DY: -33}, 8, 1},  // one line
		{ptrEvent{DY: -198}, 8, 6}, // fast wheel
		{ptrEvent{DX: 66}, 64, 2},  // horizontal
	}
	for _, c := range cases {
		if got := count(c.ev, c.bit); got != c.want {
			t.Errorf("wheel(%+v) bit %d = %d, want %d", c.ev, c.bit, got, c.want)
		}
		if all := a.wheel(tb, c.ev); len(all) != c.want { // nothing on the other axis
			t.Errorf("wheel(%+v) = %v, want only bit %d", c.ev, all, c.bit)
		}
	}
	// A touchpad accumulates the same distance across small events: four
	// 8-DIP steps are 32, one more reaches the 33-DIP line.
	for range 4 {
		if n := count(ptrEvent{DY: -8, Precise: true}, 8); n != 0 {
			t.Fatalf("precise partial step sent %d", n)
		}
	}
	if n := count(ptrEvent{DY: -1, Precise: true}, 8); n != 1 {
		t.Errorf("precise accumulator did not reach one click: %d", n)
	}
}

func TestWheelLinesSetting(t *testing.T) {
	a := &app{cfg: viewer.Config{WheelLines: 6}, wheelNow: func() time.Time { return time.Time{} }}
	tb := &tab{}
	n := 0
	for _, b := range a.wheel(tb, ptrEvent{DY: -99}) { // one notch of a system set to three lines
		if b == 8 {
			n++
		}
	}
	if n != 6 {
		t.Errorf("WheelLines 6: one notch = %d clicks, want 6", n)
	}
	// A touchpad crossing is a sixth of a notch: 33 DIPs is two clicks.
	n = 0
	for _, b := range a.wheel(tb, ptrEvent{DY: -33, Precise: true}) {
		if b == 8 {
			n++
		}
	}
	if n != 2 {
		t.Errorf("WheelLines 6: 33 precise DIPs = %d clicks, want 2", n)
	}
}

func TestWheelAcceleration(t *testing.T) {
	now := time.Unix(0, 0)
	a := &app{wheelNow: func() time.Time { return now }}
	tb := &tab{}
	steps := func() int {
		n := 0
		for _, b := range a.wheel(tb, ptrEvent{DY: -99}) {
			if b == 8 {
				n++
			}
		}
		return n
	}
	if n := steps(); n != 3 {
		t.Fatalf("first stroke = %d clicks, want 3", n)
	}
	now = now.Add(100 * time.Millisecond)
	if n := steps(); n != 4 {
		t.Errorf("second stroke = %d clicks, want 4", n)
	}
	for i, want := range []int{5, 7, 8, 9} {
		now = now.Add(100 * time.Millisecond)
		if n := steps(); n != want {
			t.Errorf("stroke %d = %d clicks, want %d", i+3, n, want)
		}
	}
	now = now.Add(10 * time.Second) // an idle wheel resets
	if n := steps(); n != 3 {
		t.Errorf("stroke after idle = %d clicks, want 3", n)
	}
}

func TestWheelMacDistance(t *testing.T) {
	a := &app{}
	tb := &tab{}
	if x, y := a.macScroll(tb, ptrEvent{DY: -99}); x != 0 || y != 30 {
		t.Fatalf("one notch up at system speed: (%d,%d)", x, y)
	}
	for _, lines := range []int{1, 3, 6, 15} {
		a.cfg.WheelLines = lines
		for range 100 {
			if x, y := a.macScroll(tb, ptrEvent{DY: 99}); x != 0 || y != -10*lines {
				t.Fatalf("%d lines down: (%d,%d)", lines, x, y)
			}
		}
		if x, y := a.macScroll(tb, ptrEvent{DX: -99}); x != 10*lines || y != 0 {
			t.Fatalf("%d lines left: (%d,%d)", lines, x, y)
		}
	}
}

func TestWheelMacPrecise(t *testing.T) {
	a, tb := &app{}, &tab{}
	var sumX, sumY int
	for range 33 {
		x, y := a.macScroll(tb, ptrEvent{DX: 1, DY: -2, Precise: true})
		sumX, sumY = sumX+x, sumY+y
	}
	if sumX != -10 || sumY != 20 {
		t.Fatalf("fractional motion lost: (%d,%d)", sumX, sumY)
	}
}

func TestWheelPacing(t *testing.T) {
	s := &viewer.Session{}
	var sent []uint16
	a := &app{cfg: viewer.Config{}, wheelNow: func() time.Time { return time.Time{} },
		log: slog.New(slog.DiscardHandler)}
	tb := &tab{sess: s, emb: emulatemb.New(false, func(x, y int, m uint16) { sent = append(sent, m) })}
	tb.wheelPend = []uint16{8, 8, 8}
	f := ui.Rect{W: 100, H: 100}
	a.flushPointer(tb, f, 100, 100)
	if len(sent) != 2 || sent[0] != 8 || sent[1] != 0 {
		t.Fatalf("first frame sent %v, want one pair of click 8", sent)
	}
	a.flushPointer(tb, f, 100, 100)
	a.flushPointer(tb, f, 100, 100)
	if len(sent) != 6 {
		t.Fatalf("three frames sent %d events, want 6", len(sent))
	}
	if len(tb.wheelPend) != 0 {
		t.Errorf("%d clicks still pending", len(tb.wheelPend))
	}
	// View-only drops what waits instead of sending it.
	tb.wheelPend = []uint16{8}
	a.cfg.ViewOnly = true
	a.flushPointer(tb, f, 100, 100)
	if len(tb.wheelPend) != 0 || len(sent) != 6 {
		t.Errorf("view-only flush sent %v", sent)
	}
}

// The home view shows the running version beside the title.
func TestHomeShowsVersion(t *testing.T) {
	a := newTestApp(t)
	a.version = "1.2.3"
	a.tt.Frame()
	if !a.tt.HasText("v1.2.3") {
		t.Errorf("no version on the home view; texts %q", a.tt.Texts())
	}
}

func TestAddDialogCancelDismissClearsErrorAndPassword(t *testing.T) {
	a := newTestApp(t)
	a.openAddDialog()
	a.pass = "topsecret"
	a.tt.Frame()

	// Blank submit keeps dialog open, hides duplicate Home banner, and typing clears both errors.
	if err := a.tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.addOpen || a.addErr == "" || a.errText != a.addErr {
		t.Fatalf("blank submit state: open=%v addErr=%q errText=%q", a.addOpen, a.addErr, a.errText)
	}
	if a.tt.HasText("Dismiss") {
		t.Fatalf("home error banner leaked behind open Add dialog: texts=%q", a.tt.Texts())
	}
	a.typeInto("Server", "host.local")
	a.tt.Frame()
	if a.addErr != "" || a.errText != "" {
		t.Fatalf("typing into Server did not clear addErr/errText: addErr=%q errText=%q", a.addErr, a.errText)
	}

	// Cancel clears password and inline/home validation error.
	a.server = ""
	a.pass = "secret-cancel"
	a.tt.Frame()
	if err := a.tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.addOpen || a.pass != "" || a.addErr != "" || a.errText != "" {
		t.Fatalf("Cancel did not clear Add dialog state: open=%v pass=%q addErr=%q errText=%q", a.addOpen, a.pass, a.addErr, a.errText)
	}

	// Escape dismiss clears password and validation error too.
	a.openAddDialog()
	a.pass = "secret-esc"
	a.tt.Frame()
	if err := a.tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if a.addOpen || a.pass != "" || a.addErr != "" || a.errText != "" {
		t.Fatalf("Escape did not clear Add dialog state: open=%v pass=%q addErr=%q errText=%q", a.addOpen, a.pass, a.addErr, a.errText)
	}
}

func TestRemoveAndUndoInvalidatesCredRows(t *testing.T) {
	a := newTestApp(t)
	const srv = "192.0.2.55"
	a.cfg.AddServer(srv)
	a.cfg.Computers[srv] = viewer.Computer{Alias: "Lab Box"}
	a.refreshCreds()
	if a.credRows == nil {
		t.Fatal("expected populated credRows")
	}
	a.tt.Frame()

	if err := a.tt.RightClick("Lab Box"); err != nil {
		t.Fatal(err)
	}
	if err := a.tt.ChooseMenuItem("Remove computer"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.credRows != nil {
		t.Fatalf("credRows not invalidated after Remove: %+v", a.credRows)
	}

	a.refreshCreds()
	if a.credRows == nil {
		t.Fatal("expected repopulated credRows before Undo")
	}
	if err := a.tt.Click("Undo"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.credRows != nil {
		t.Fatalf("credRows not invalidated after Undo: %+v", a.credRows)
	}
}
