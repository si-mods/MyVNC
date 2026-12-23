// SPDX-License-Identifier: GPL-2.0-or-later

package mcpserver

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/viewer"
)

const testCode = "123456"

// fakeMac is a Mac Companion host with a red 128x72 screen, which reports
// the client's input as "ptr KIND BUTTONS X Y", "key SYM DOWN", "scroll DY",
// "display WxH" and "cut TEXT".
type fakeMac struct{ ev chan string }

func (f fakeMac) OnConfigureDisplay(c *companion.ServerConn, d companion.ConfigureDisplay) {
	f.ev <- fmt.Sprintf("display %dx%d", d.LogicalW, d.LogicalH)
	c.SendDisplayChanged(companion.DisplayChanged{PixelW: 128, PixelH: 72, ScaleMilli: 1000, RefreshHz: 30, Virtual: true})
}
func (f fakeMac) OnPointer(_ *companion.ServerConn, e companion.PointerEvent) {
	f.ev <- fmt.Sprintf("ptr %d %d %.0f %.0f", e.Kind, e.Buttons, e.X*127, e.Y*71)
}
func (f fakeMac) OnScroll(_ *companion.ServerConn, e companion.ScrollEvent) {
	f.ev <- fmt.Sprintf("scroll %.0f", e.DY)
}
func (f fakeMac) OnKey(_ *companion.ServerConn, e companion.KeyEvent) {
	f.ev <- fmt.Sprintf("key %#x %v", e.KeySym, e.Down)
}
func (f fakeMac) OnClipboard(_ *companion.ServerConn, s string)                { f.ev <- "cut " + s }
func (fakeMac) OnGatherWindows(*companion.ServerConn, companion.GatherWindows) {}
func (fakeMac) OnTouch(*companion.ServerConn, []companion.TouchContact)        {}
func (fakeMac) OnRequestKeyframe(*companion.ServerConn)                        {}
func (fakeMac) OnFeedback(*companion.ServerConn, companion.Feedback)           {}
func (fakeMac) OnAudio(*companion.ServerConn, companion.AudioFrame)            {}

func serveMac(t *testing.T) (port int, fingerprint string, der []byte, ev chan string) {
	t.Helper()
	clip, err := os.ReadFile("../mf/testdata/red420.h264")
	if err != nil {
		t.Fatal(err)
	}
	cert, fp, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	ev = make(chan string, 1000)
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
		Token:     testCode,
		Handler:   fakeMac{ev},
		Welcome: companion.Welcome{
			Caps:   companion.CapH264 | companion.CapVirtualDisplay | companion.CapClipboard,
			PixelW: 128, PixelH: 72, ScaleMilli: 1000, RefreshHz: 30, HostName: "FakeMac",
		},
		OnConnect: func(c *companion.ServerConn, h companion.Hello) {
			ev <- fmt.Sprintf("hello %dx%d", h.LogicalW, h.LogicalH)
			c.SendClipboard("from the Mac")
			go func() { // the clip is 3 pictures; then the screen stops
				for i := range 10 {
					if c.SendVideoFrame(companion.VideoFrame{
						PTSUs: uint64(i+1) * 33000, Codec: companion.CodecH264, Flags: companion.VideoFlagKeyframe,
						Width: 128, Height: 72, Data: clip,
					}) != nil {
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
			}()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return l.Addr().(*net.TCPAddr).Port, fp, cert.Certificate[0], ev
}

func TestMDPEndToEnd(t *testing.T) {
	d, err := mf.NewDecoder(mf.H264, mf.Auto)
	if errors.Is(err, mf.ErrNoDecoder) {
		t.Skip("no H.264 decoder here")
	}
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	t.Setenv("MYVNC_MCP_PAIRING_CODE", testCode)
	port, fp, _, ev := serveMac(t)
	cs := mcpClient(t, false)
	res := mustOK(t, cs, "connect", map[string]any{"host": "127.0.0.1", "port": port, "protocol": "mdp", "cert_sha256": fp})
	if s := resText(res); !strings.Contains(s, "connected: 128x72, MDP") || !strings.Contains(s, "encrypted=true") {
		t.Fatalf("connect: %s", s)
	}
	expect(t, ev, "hello 1920x1080")

	res = mustOK(t, cs, "screenshot", map[string]any{"scale": 1, "format": "png"})
	img, err := png.Decode(bytes.NewReader(res.Content[0].(*mcp.ImageContent).Data))
	if err != nil || img.Bounds().Dx() != 128 || img.Bounds().Dy() != 72 {
		t.Fatalf("screenshot: %v %v", img, err)
	}
	if r, g, b, _ := img.At(64, 36).RGBA(); r>>8 < 200 || g>>8 > 60 || b>>8 > 60 {
		t.Errorf("pixel is %d %d %d, want red", r>>8, g>>8, b>>8)
	}
	if s := resText(mustOK(t, cs, "status", nil)); !strings.Contains(s, `"server_name":"FakeMac"`) || !strings.Contains(s, "H.264") {
		t.Errorf("status: %s", s)
	}
	if s := resText(mustOK(t, cs, "clipboard_get", nil)); !strings.Contains(s, "from the Mac") || !strings.Contains(s, `"stale":false`) {
		t.Errorf("clipboard_get: %s", s)
	}

	mustOK(t, cs, "click", map[string]any{"x": 10, "y": 20, "button": "right"})
	expect(t, ev, "ptr 0 0 10 20", "ptr 1 2 10 20", "ptr 2 0 10 20")
	mustOK(t, cs, "drag", map[string]any{"x1": 1, "y1": 2, "x2": 90, "y2": 10})
	expect(t, ev, "ptr 1 1 1 2", "ptr 0 1 90 10", "ptr 2 0 90 10")
	mustOK(t, cs, "scroll", map[string]any{"x": 5, "y": 5, "dy": 1})
	expect(t, ev, "ptr 0 0 5 5", "scroll -36")
	mustOK(t, cs, "key", map[string]any{"combo": "cmd+a"})
	expect(t, ev, "key 0xffeb true", "key 0x61 true", "key 0x61 false", "key 0xffeb false")
	mustOK(t, cs, "clipboard_set", map[string]any{"text": "hello"})
	expect(t, ev, "cut hello")
	if s := resText(mustOK(t, cs, "clipboard_get", nil)); !strings.Contains(s, "hello") {
		t.Errorf("clipboard_get after set: %s", s)
	}
	start := time.Now()
	if s := resText(mustOK(t, cs, "set_display", map[string]any{"width": 1280, "height": 720})); !strings.Contains(s, "128x72") {
		t.Errorf("set_display: %s", s)
	}
	expect(t, ev, "display 1280x720")
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("set_display on a still screen took %v", d)
	}
	if res := call(t, cs, "upload", map[string]any{"local_path": "x"}); !res.IsError || !strings.Contains(resText(res), "not_supported") {
		t.Errorf("upload: %s", resText(res))
	}
	mustOK(t, cs, "disconnect", nil)
}

// The Mac drops input without the Accessibility permission: no tool may
// report ok for it.
func TestMDPInputBlocked(t *testing.T) {
	c := newConn()
	c.mdp, c.noInput = true, true
	c.onFrame(image.NewRGBA(image.Rect(0, 0, 10, 10)), nil)
	a := &agent{cur: c}
	for _, tool := range []string{"click", "move", "drag", "scroll", "type_text", "key"} {
		if _, err := a.input(t.Context(), tool); err == nil || !strings.HasPrefix(err.Error(), "input_blocked: ") {
			t.Errorf("%s: %v", tool, err)
		}
	}
	for _, tool := range []string{"clipboard_set", "set_display"} {
		if _, err := a.input(t.Context(), tool); err != nil {
			t.Errorf("%s: %v", tool, err)
		}
	}
}

func TestMDPRefusals(t *testing.T) {
	port, fp, _, _ := serveMac(t)
	cs := mcpClient(t, false)
	base := map[string]any{"host": "127.0.0.1", "port": port, "protocol": "mdp"}
	try := func(want string, extra map[string]any) {
		t.Helper()
		args := map[string]any{}
		for _, m := range []map[string]any{base, extra} {
			for k, v := range m {
				args[k] = v
			}
		}
		res := call(t, cs, "connect", args)
		if s := resText(res); !res.IsError || !strings.HasPrefix(s, want) || strings.Contains(s, testCode) {
			t.Errorf("connect %v: %q, want %s", extra, s, want)
		}
	}
	t.Setenv("MYVNC_MCP_PAIRING_CODE", "")
	t.Setenv("MYVNC_MCP_PASSWORD", testCode) // never sent to a Companion
	try("pairing_code_missing", nil)
	t.Setenv("MYVNC_MCP_PAIRING_CODE", testCode)
	try("certificate_unknown", nil)
	try("certificate_mismatch", map[string]any{"cert_sha256": strings.Repeat("0", 64)})
	try("invalid_argument", map[string]any{"security": "ard"})
	try("invalid_argument", map[string]any{"virtual_display": false})
	try("invalid_argument", map[string]any{"protocol": "rdp"})
	t.Setenv("MYVNC_MCP_PAIRING_CODE", "999999")
	try("auth_failed", map[string]any{"cert_sha256": fp})
}

func TestTrustCert(t *testing.T) {
	_, fp, der, _ := serveMac(t)
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	known := &viewer.KnownHosts{Path: filepath.Join(t.TempDir(), "known_hosts.json")}
	const addr = "mac:5910"
	if err := trustCert(known, addr, "")(cert); err == nil || !strings.Contains(err.Error(), fp) {
		t.Errorf("unknown certificate: %v", err)
	}
	if err := trustCert(nil, addr, strings.ToLower(strings.ReplaceAll(fp, ":", "")))(cert); err != nil {
		t.Errorf("pinned: %v", err)
	}
	if err := known.AddCert(addr, der); err != nil {
		t.Fatal(err)
	}
	if err := trustCert(known, addr, "")(cert); err != nil {
		t.Errorf("trusted in the window: %v", err)
	}
	if err := known.AddCert(addr, []byte("another")); err != nil {
		t.Fatal(err)
	}
	if err := trustCert(known, addr, "")(cert); err == nil || !strings.HasPrefix(err.Error(), "certificate_mismatch") {
		t.Errorf("changed certificate: %v", err)
	}
}

// A display answer comes before pictures of the new size: the wait must not
// take the old picture for the new one.
func TestWaitSize(t *testing.T) {
	c := newConn()
	c.onFrame(image.NewRGBA(image.Rect(0, 0, 10, 10)), nil)
	c.laidAt = image.Pt(20, 10)
	done := make(chan struct{})
	go func() { c.waitSize(5 * time.Second); close(done) }()
	c.onFrame(image.NewRGBA(image.Rect(0, 0, 10, 10)), nil)
	select {
	case <-done:
		t.Fatal("an old picture ended the wait")
	case <-time.After(50 * time.Millisecond):
	}
	c.onFrame(image.NewRGBA(image.Rect(0, 0, 20, 10)), nil)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the new size did not end the wait")
	}
}
