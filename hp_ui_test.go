// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
)

// ardServer is a Mac without security that sends one Raw 64×32 update and
// then reads everything: enough for a session that negotiates High
// Performance, which waits for an encryption it never gets.
func ardServer(t *testing.T) string {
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
		conn.Write([]byte("RFB 003.889\n"))
		io.ReadFull(conn, make([]byte, 12))
		conn.Write([]byte{1, 1})
		io.ReadFull(conn, make([]byte, 1))
		conn.Write([]byte{0, 0, 0, 0})
		io.ReadFull(conn, make([]byte, 1))
		var b bytes.Buffer
		name := append(make([]byte, 22), "\x00Mac"...)
		binary.Write(&b, binary.BigEndian, []uint16{64, 32})
		b.Write([]byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
		binary.Write(&b, binary.BigEndian, uint32(len(name)))
		b.Write(name)
		b.Write([]byte{0, 0, 0, 1})
		binary.Write(&b, binary.BigEndian, []uint16{0, 0, 64, 32})
		binary.Write(&b, binary.BigEndian, int32(0))
		b.Write(bytes.Repeat([]byte{255, 0, 0, 0}, 64*32))
		conn.Write(b.Bytes())
		io.Copy(io.Discard, conn)
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return "127.0.0.1::" + port
}

// A fallback shows a dismissible banner and the mode, and the panel offers
// a retry, which takes the banner away.
func TestHighPerformanceFallbackBanner(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Stats = true
	a.add(ardServer(t))
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	if !a.tab().sess.HighPerformance() || !a.tt.HasText("Mode Standard") {
		t.Fatalf("High Performance %v, texts %q", a.tab().sess.HighPerformance(), a.tt.Texts())
	}
	nat := "High Performance media did not arrive. A router with NAT between this PC and the Mac is likely blocking it " +
		"(the Mac sends UDP 5900/5901 to the address it sees); an SSH tunnel cannot carry it either. " +
		"High Performance needs a direct UDP path. Using Standard mode."
	a.tab().sess.OnMediaFallback(rfb.ErrMediaNotArrived) // as the session's rfb.HighPerformance.OnFallback does
	a.tt.Frame()
	if !a.tt.HasText(nat) {
		t.Fatalf("no banner: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Dismiss"); err != nil {
		t.Fatal(err)
	}
	if a.tt.HasText(nat) {
		t.Error("banner after Dismiss")
	}

	a.tab().sess.OnMediaFallback(rfb.ErrMediaOtherViewer)
	a.tt.Frame()
	if err := a.tt.Click("Session menu"); err != nil {
		t.Fatal(err)
	}
	if !a.tt.HasText("Mode Standard") || !a.tt.HasText("Retry High Performance") ||
		!a.tt.HasText("High Performance unavailable: another viewer is using this Mac's High Performance stream. Using Standard mode.") {
		t.Fatalf("panel: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Retry High Performance"); err != nil {
		t.Fatal(err)
	}
	if a.tab().hpFailed || a.tab().hpNote != "" || a.tt.HasText("Retry High Performance") {
		t.Errorf("after retry: failed %v, note %q", a.tab().hpFailed, a.tab().hpNote)
	}
	a.disconnect()
}

func TestMediaText(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&rfb.MediaRefusedError{Type: 2, Code: 7}, "High Performance unavailable: the Mac refused the media stream (error type 2, sub-code 7). Using Standard mode."},
		{&viewer.NoDecoderError{Codec: 100, Err: errors.New("x")}, "High Performance unavailable: this PC has no HEVC decoder (for HEVC, install the HEVC Video Extensions). Using Standard mode."},
		{fmt.Errorf("rfb: binding the media ports failed: %w", errors.New("in use")), "High Performance unavailable: binding the media ports failed: in use. Using Standard mode."},
	} {
		if got := mediaText(c.err); got != c.want {
			t.Errorf("mediaText(%v) = %q", c.err, got)
		}
	}
	testLocale = "zh-Hans"
	defer func() { testLocale = "en" }()
	if got := mediaText(rfb.ErrMediaNotArrived); got != "没有收到高性能媒体流。这台电脑和 Mac 之间可能有做了 NAT 的路由器挡住了它（Mac 会把 UDP 5900/5901 发往它看到的地址）；SSH 隧道也无法承载它。高性能模式需要直连 UDP 通路。已切换到标准模式。" {
		t.Errorf("zh-Hans: %q", got)
	}
}

// A reconnect after the decoder asked for 30 fps keeps asking, and the
// HUD says so.
func TestReconnectKeepsFrameRateLimit(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Stats, a.cfg.HighPerformance = true, true
	server := ardServer(t)
	tb := a.newTab()
	tb.rc = reconnect{active: true, server: server, limit30: true}
	a.connectTo(tb, server, true)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	if !a.tab().sess.Stats().MediaFrameRate30 {
		t.Fatal("the reconnected session asks for 60 fps")
	}
	a.tt.Advance(time.Second)
	a.tab().sess.ShowMedia(image.NewRGBA(image.Rect(0, 0, 64, 32)), "HEVC 4:4:4 64×32", mf.Info{})
	a.until("the media picture", func() bool { return a.tab().sess.Media != "" })
	a.tt.Advance(time.Second)
	a.tt.Advance(time.Second)
	if !a.tt.HasText("Decoder-limited: asking the Mac for 30 fps") {
		t.Errorf("texts %q", a.tt.Texts())
	}
	a.disconnect()
}

type dispReq struct {
	w, h, density int
}

// ardDisplayConfigServer speaks RFB 3.889 with command bitmap advertising 0x1d
// (SetDisplayConfiguration), recording every 0x1d request sent by the client.
func ardDisplayConfigServer(t *testing.T) (server string, reqs chan dispReq) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	reqs = make(chan dispReq, 16)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		defer func() { recover() }()
		read := func(n int) []byte {
			b := make([]byte, n)
			if _, err := io.ReadFull(conn, b); err != nil {
				panic(err)
			}
			return b
		}
		conn.Write([]byte("RFB 003.889\n"))
		read(12)
		conn.Write([]byte{1, 1})
		read(1)
		conn.Write([]byte{0, 0, 0, 0})
		read(1)
		var b bytes.Buffer
		name := make([]byte, 22)
		name[6+3] = 0x04 // advertise 0x1d SetDisplayConfiguration
		name = append(name, "\x00Mac"...)
		binary.Write(&b, binary.BigEndian, []uint16{64, 32})
		b.Write([]byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
		binary.Write(&b, binary.BigEndian, uint32(len(name)))
		b.Write(name)
		conn.Write(b.Bytes())

		for first := true; ; {
			msg := read(1)[0]
			switch msg {
			case 0: // SetPixelFormat
				read(19)
			case 2: // SetEncodings
				hdr := read(3)
				n := int(binary.BigEndian.Uint16(hdr[1:]))
				read(4 * n)
			case 3: // FramebufferUpdateRequest
				inc := read(9)[0]
				b.Reset()
				if first {
					first = false
					b.Write([]byte{0, 0, 0, 2})
					binary.Write(&b, binary.BigEndian, []uint16{0, 0, 0, 0})
					binary.Write(&b, binary.BigEndian, rfb.PseudoEncodingARDDisplayInfo2)
					binary.Write(&b, binary.BigEndian, uint16(0))
					binary.Write(&b, binary.BigEndian, []uint16{0, 0, 64, 32})
					binary.Write(&b, binary.BigEndian, int32(0))
					b.Write(bytes.Repeat([]byte{0, 128, 255, 0}, 64*32))
					conn.Write(b.Bytes())
				} else if inc == 0 {
					b.Write([]byte{0, 0, 0, 0})
					conn.Write(b.Bytes())
				}
			case 4: // KeyEvent
				read(7)
			case 5: // PointerEvent
				read(5)
			case 6: // ClientCutText
				l := int(binary.BigEndian.Uint32(read(7)[3:]))
				read(l)
			case 0x09: // ardAutoFBUpdate
				read(15)
			case 0x0a: // ardSetMode
				read(3)
			case 0x0d: // ardSetDisplay
				read(7)
			case 0x12: // ardSetEncryption
				op := read(3)
				if op[2] == 1 {
					read(8)
				} else {
					read(4)
				}
			case 0x15: // ardAutoPasteboard
				read(7)
			case 0x1d: // SetDisplayConfiguration
				hdr := read(3)
				body := read(int(binary.BigEndian.Uint16(hdr[1:])))
				pw := int(binary.BigEndian.Uint32(body[8+0x9c:]))
				ph := int(binary.BigEndian.Uint32(body[8+0xa0:]))
				tw := int(binary.BigEndian.Uint32(body[8+0xa4:]))
				density := 1
				if tw > 0 {
					density = pw / tw
				}
				reqs <- dispReq{pw, ph, density}
			case 0x21: // ardViewerInfo
				hdr := read(3)
				read(int(binary.BigEndian.Uint16(hdr[1:])))
			case 150: // EnableContinuousUpdates
				read(9)
			case 248: // ClientFence
				read(int(read(8)[7]))
			default:
				panic(fmt.Sprintf("unexpected client message %#x", msg))
			}
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return "127.0.0.1::" + port, reqs
}

func TestARDOpeningDisplaySizeNoRedundantResize(t *testing.T) {
	server, reqs := ardDisplayConfigServer(t)
	a := newTestApp(t)
	a.tt.SetScale(1.5) // 800×(600-titleH) DIPs at 1.5x -> 1200×834 pixels, density 2
	a.tt.Frame()
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	select {
	case got := <-reqs:
		want := dispReq{1200, 834, 2}
		if got != want {
			t.Fatalf("opening SetDisplayConfiguration = %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for opening SetDisplayConfiguration")
	}

	// followWindow on the first frame(s) must not send a second SetDisplayConfiguration
	// for the same canvas size and density.
	a.tt.Advance(500 * time.Millisecond)
	a.tt.Frame()
	select {
	case extra := <-reqs:
		t.Fatalf("unexpected redundant SetDisplayConfiguration after connect: %+v", extra)
	case <-time.After(100 * time.Millisecond):
	}

	// A real window resize after settling still triggers SetDisplayConfiguration.
	a.tt.Advance(time.Second)
	a.tt.Resize(1000, 700)
	a.tt.Frame()
	a.tt.Advance(viewer.ResizeDebounce + 50*time.Millisecond)
	a.tt.Frame()
	select {
	case got := <-reqs:
		want := dispReq{1500, 984, 2} // 1000×656 at 1.5x, density 2 -> 1500×984
		if got != want {
			t.Fatalf("after resize SetDisplayConfiguration = %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SetDisplayConfiguration after resize")
	}
	a.disconnect()
}

func TestInitialDisplaySizeAndDynamicOff(t *testing.T) {
	a := newApp(t.TempDir())
	// Fallback default 1024×(720-titleH) at scale 1.
	if sz, den := a.initialDisplaySize(viewer.DefaultConfig()); sz != image.Pt(1024, 720-titleH) || den != 1 {
		t.Fatalf("default fallback = (%v, %d), want (%v, 1)", sz, den, image.Pt(1024, 720-titleH))
	}
	// Active screenRect takes priority over winSize and uses FullScreen/scale.
	a.winSize = ui.Size{Width: 900, Height: 600}
	a.screenRect = ui.Rect{W: 1280, H: 720}
	a.pxScale = 2
	if sz, den := a.initialDisplaySize(viewer.DefaultConfig()); sz != image.Pt(2560, 1440) || den != 2 {
		t.Fatalf("screenRect 2x = (%v, %d), want (2560,1440, 2)", sz, den)
	}
	// FullScreen does not subtract titleH when falling back to winSize, and clamps to MaxARDDisplay.
	a.screenRect = ui.Rect{}
	a.winSize = ui.Size{Width: 2560, Height: 1440}
	fsCfg := viewer.DefaultConfig()
	fsCfg.FullScreen = true
	if sz, den := a.initialDisplaySize(fsCfg); sz != viewer.MaxARDDisplay || den != 2 {
		t.Fatalf("fullscreen 5K clamp = (%v, %d), want (%v, 2)", sz, den, viewer.MaxARDDisplay)
	}

	// With DynamicResolution=false, connecting leaves HighPerformance.Size zero (uses ServerInit 64×32).
	server, reqs := ardDisplayConfigServer(t)
	appTest := newTestApp(t)
	appTest.cfg.DynamicResolution = false
	appTest.add(server)
	appTest.until("the first frame", func() bool { return appTest.tab().sess != nil && appTest.tab().sess.Screen != nil })
	select {
	case got := <-reqs:
		if got != (dispReq{64, 32, 1}) {
			t.Fatalf("DynamicResolution=false SetDisplayConfiguration = %+v, want {64 32 1}", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SetDisplayConfiguration with DynamicResolution=false")
	}
	appTest.disconnect()
}
