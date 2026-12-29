// SPDX-License-Identifier: GPL-2.0-or-later

package rfb

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"os"
	"sync"
	"testing"

	"image"
	"time"

	"github.com/si-mods/MyVNC/rfb/ard"
	"github.com/si-mods/MyVNC/rfb/ard/media"
	"github.com/si-mods/MyVNC/rfb/pixel"
)

func freeUDPPort(t *testing.T) uint16 {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return uint16(c.LocalAddr().(*net.UDPAddr).Port)
}

// recvEncodings reads one SetEncodings.
func (s *fakeServer) recvEncodings() []int32 {
	s.t.Helper()
	hdr := s.recv(4)
	if hdr[0] != msgSetEncodings {
		s.t.Fatalf("SetEncodings header %x", hdr)
	}
	encs := make([]int32, binary.BigEndian.Uint16(hdr[2:]))
	binary.Read(bytes.NewReader(s.recv(4*len(encs))), binary.BigEndian, encs)
	return encs
}

func mediaRect(body []byte) []any {
	return []any{uint16(0), uint16(0), uint16(0), uint16(0), EncodingARDProMode, uint16(len(body)), body}
}

// hpSession runs an ARD session with hp against a fake Mac over TCP up to
// the second SetEncodings, the one with 1010 first.
func hpSession(t *testing.T, hp *HighPerformance, tweak ...func(*Options)) (*Client, *fakeServer) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	h := &testHandler{ev: make(chan event, 64)}
	opt := Options{
		Username:        "alice",
		Password:        func() (string, string, error) { return "", "pw", nil },
		Decoders:        map[int32]pixel.Decoder{EncodingRaw: rawDecoder{}},
		HighPerformance: hp,
	}
	for _, f := range tweak {
		f(&opt)
	}
	type res struct {
		c   *Client
		err error
	}
	done := make(chan res, 1)
	go func() {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			done <- res{nil, err}
			return
		}
		c, err := NewClient(context.Background(), conn, "127.0.0.1", opt, h)
		done <- res{c, err}
	}()
	srv, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	srv.SetDeadline(time.Now().Add(10 * time.Second))
	s := &fakeServer{t: t, conn: srv, r: srv, w: srv}

	s.send("RFB 003.889\n")
	s.expect([]byte("RFB 003.889\n"))
	s.send([]byte{1, byte(SecTypeDH)})
	s.expect([]byte{byte(SecTypeDH)})
	p, _ := new(big.Int).SetString(oakley2, 16)
	a := big.NewInt(0x123456789)
	A := new(big.Int).Exp(big.NewInt(2), a, p)
	s.send(uint16(2), uint16(128), p.FillBytes(make([]byte, 128)), A.FillBytes(make([]byte, 128)))
	s.recv(128)
	B := new(big.Int).SetBytes(s.recv(128))
	key := md5.Sum(new(big.Int).Exp(B, a, p).FillBytes(make([]byte, 128)))
	s.send(uint32(0))
	s.expect([]byte{0xc1})
	name := make([]byte, 22)
	name[6+3] = 0x04 // the command bitmap lists 0x1d
	s.send(serverInit(64, 32, append(name, "\x00Mac"...)))

	s.expect(ardViewerInfo())
	s.expect(ardSetMode(1))
	s.expect(ardSetDisplay())
	s.expect(ardAutoPasteboard(true))
	s.expect(ardSetEncryption(false))
	cfg := s.recv(4)
	if cfg[0] != 0x1d || binary.BigEndian.Uint16(cfg[2:]) != 8+0xb8 {
		t.Fatalf("SetDisplayConfiguration header %x", cfg)
	}
	if body := s.recv(8 + 0xb8); binary.BigEndian.Uint32(body[8+0x9c:]) != 64 || binary.BigEndian.Uint32(body[8+0xa0:]) != 32 {
		t.Errorf("virtual display mode %x", body[8+0x9c:8+0xa4])
	}
	for _, e := range s.recvInit() {
		if e == EncodingARDProMode {
			t.Error("1010 in the first SetEncodings")
		}
	}
	s.expect(framebufferUpdateRequest(false, 64, 32))
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	c := r.c
	t.Cleanup(func() { c.Close() })
	go c.Run()

	// The first update: a layout and the session key.
	sessKey, sessIV := [16]byte{1}, [16]byte{2}
	ek, eiv := ard.EncryptBlock(key, sessKey), ard.EncryptBlock(key, sessIV)
	s.send([]byte{msgFramebufferUpdate, 0}, uint16(2),
		uint16(0), uint16(0), uint16(0), uint16(0), PseudoEncodingARDDisplayInfo2, uint16(0),
		uint16(0), uint16(0), uint16(0), uint16(0), PseudoEncodingARDSessionEncryption, uint32(1), ek[:], eiv[:])
	s.expect(ardAutoFBUpdate(true, 64, 32))
	s.expect(framebufferUpdateRequest(true, 64, 32))
	s.expect(ardSetEncryption(true))
	s.r = ard.NewReader(s.r, sessKey, sessIV)
	s.w = ard.NewWriter(s.w, sessKey, sessIV)
	if encs := s.recvEncodings(); encs[0] != EncodingARDProMode {
		t.Fatalf("second SetEncodings %v", encs)
	}

	return c, s
}

// TestHighPerformanceSequence drives the RFB side of High Performance
// against a fake Mac over TCP: 0x1d before SetPixelFormat, no 1010 in the
// first list, the 1010-first list only once encrypted and laid out, the
// ports bound before the one offer, no requests after the answer, and the
// fallback on a kind 3 error.
func TestHighPerformanceSequence(t *testing.T) {
	replies := make(chan media.Reply, 8)
	fallback := make(chan error, 1)
	c, s := hpSession(t, &HighPerformance{
		OnReply:    func(r media.Reply) { replies <- r },
		OnFallback: func(err error) { fallback <- err },
	})

	// Kind 1: the ports. They are bound, then the offer goes out.
	ap, vp := freeUDPPort(t), freeUDPPort(t)
	ports := make([]byte, 36)
	copy(ports, []byte{0, 1, 0, 1, 0, 0, 0, 0, byte(ap >> 8), byte(ap), 0, 0, 0, 1, byte(vp >> 8), byte(vp), 0, 0, 0, 1})
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	hdr := s.recv(4)
	if hdr[0] != 0x1c {
		t.Fatalf("offer header %x", hdr)
	}
	offer := s.recv(int(binary.BigEndian.Uint16(hdr[2:])))
	if binary.BigEndian.Uint16(offer) != 3 || binary.BigEndian.Uint32(offer[2:]) != media.DefaultFlags {
		t.Errorf("offer version/flags %x", offer[:6])
	}
	if rp := <-replies; rp.Kind != media.ReplyPorts || rp.AudioPort != ap || rp.VideoPort != vp {
		t.Errorf("reply %+v", rp)
	}
	st := c.MediaStream()
	if st == nil {
		t.Fatal("no media stream after the ports")
	}

	// The ports again while the offer is out, as a Mac repeats them: no
	// second offer, before the answer or after it; a second offer as the
	// capture starts can fail it.
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	<-replies
	if c.MediaStream() != st {
		t.Error("the stream was rebound for the same ports")
	}

	// Kind 2: the answer. From here no FramebufferUpdateRequest, one pixel armed.
	answer := append([]byte{0, 2, 0, 1, 0, 0, 0, 0}, make([]byte, 10)...)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(answer)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1)) // sent as the answer's update began
	<-replies
	s.send([]byte{msgFramebufferUpdate, 0}, uint16(0))
	s.expect(ardAutoFBUpdate(true, 1, 1))
	keyErr := make(chan error, 1)
	go func() { keyErr <- c.KeyEvent(0x61, true) }()
	s.expect([]byte{msgKeyEvent, 1, 0, 0, 0, 0, 0, 0x61}) // not a request
	<-keyErr

	// Kind 3: refused. Back to Standard: the plain list and a full request.
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect([]byte{0, 3, 0, 1, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 7})...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	if encs := s.recvEncodings(); encs[0] == EncodingARDProMode {
		t.Errorf("fallback SetEncodings %v", encs)
	}
	s.expect(ardAutoFBUpdate(true, 64, 32))
	s.expect(framebufferUpdateRequest(false, 64, 32))
	if reason := <-fallback; !errors.As(reason, new(*MediaRefusedError)) || c.MediaStream() != nil {
		t.Errorf("fallback %v, stream %v", reason, c.MediaStream())
	}
}

// expectOffer reads one 0x1c offer.
func (s *fakeServer) expectOffer() {
	s.t.Helper()
	hdr := s.recv(4)
	if hdr[0] != 0x1c {
		s.t.Fatalf("offer header %x", hdr)
	}
	s.recv(int(binary.BigEndian.Uint16(hdr[2:])))
}

// TestHighPerformanceNoMedia: an answer without RTP falls back after the
// timeout, pixels resuming at once; a retry asks for the stream again and
// makes one offer on the ports named again.
func TestHighPerformanceNoMedia(t *testing.T) {
	fallback := make(chan error, 2)
	c, s := hpSession(t, &HighPerformance{
		MediaTimeout: 100 * time.Millisecond,
		OnFallback:   func(err error) { fallback <- err },
	})
	ports := make([]byte, 36)
	ap, vp := freeUDPPort(t), freeUDPPort(t)
	copy(ports, []byte{0, 1, 0, 1, 0, 0, 0, 0, byte(ap >> 8), byte(ap), 0, 0, 0, 1, byte(vp >> 8), byte(vp), 0, 0, 0, 1})
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	s.expectOffer()
	answer := append([]byte{0, 2, 0, 1, 0, 0, 0, 0}, make([]byte, 10)...)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(answer)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))

	// No RTP: Standard again, with the whole desktop armed and asked for.
	if encs := s.recvEncodings(); encs[0] == EncodingARDProMode {
		t.Errorf("fallback SetEncodings %v", encs)
	}
	s.expect(ardAutoFBUpdate(true, 64, 32))
	s.expect(framebufferUpdateRequest(false, 64, 32))
	if err := <-fallback; !errors.Is(err, ErrMediaNotArrived) {
		t.Errorf("fallback %v", err)
	}
	s.send([]byte{msgFramebufferUpdate, 0}, uint16(0))
	s.expect(ardAutoFBUpdate(true, 64, 32))
	s.expect(framebufferUpdateRequest(true, 64, 32))

	// Retry: 1010 first again, then one offer on the ports.
	go c.RetryHighPerformance()
	if encs := s.recvEncodings(); encs[0] != EncodingARDProMode {
		t.Fatalf("retry SetEncodings %v", encs)
	}
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	s.expectOffer()
	if c.MediaStream() == nil {
		t.Error("no stream after the retry's ports")
	}
	if err := c.RetryHighPerformance(); err != nil {
		t.Errorf("retry while on: %v", err)
	}
}

// recvOffer reads one 0x1c offer, whole.
func (s *fakeServer) recvOffer() []byte {
	s.t.Helper()
	hdr := s.recv(4)
	if hdr[0] != 0x1c {
		s.t.Fatalf("offer header %x", hdr)
	}
	return append(hdr, s.recv(int(binary.BigEndian.Uint16(hdr[2:])))...)
}

// portsBody is a kind 1 reply naming two free UDP ports.
func portsBody(t *testing.T) []byte {
	ports := make([]byte, 36)
	ap, vp := freeUDPPort(t), freeUDPPort(t)
	copy(ports, []byte{0, 1, 0, 1, 0, 0, 0, 0, byte(ap >> 8), byte(ap), 0, 0, 0, 1, byte(vp >> 8), byte(vp), 0, 0, 0, 1})
	return ports
}

// TestHighPerformanceDisplayChange changes the display of a streaming
// session as the Mac answers it, with a 1105 layout and its ports in one
// update: the framebuffer takes the new size and one offer of that size
// goes out.
func TestHighPerformanceDisplayChange(t *testing.T) {
	c, s := hpSession(t, &HighPerformance{})
	ports := portsBody(t)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	if got := s.recvOffer(); !bytes.Equal(got, c.hp.secrets.Offer(media.Params{Width: 64, Height: 32})) {
		t.Error("the first offer is not of the 64x32 desktop")
	}
	answer := append([]byte{0, 2, 0, 1, 0, 0, 0, 0}, make([]byte, 10)...)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(answer)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))

	// Streaming, the change goes at once.
	call(t, s, func() error { return c.SetDisplayConfiguration(40, 20, 2) }, ardAutoFBUpdate(true, 1, 1))
	if d := s.recv(4 + 8 + 0xb8)[4+8:]; binary.BigEndian.Uint32(d[0x9c:]) != 80 {
		t.Errorf("mode %x", d[0x9c:0xac])
	}
	upd := append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(2)}, layout2(40, 20, 80, 40)[2:]...)
	s.send(append(upd, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	if got := s.recvOffer(); !bytes.Equal(got, c.hp.secrets.Offer(media.Params{Width: 80, Height: 40})) {
		t.Error("the offer after the change is not of the 80x40 display")
	}

	// Its answer brings no other offer.
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(answer)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	s.send([]byte{msgFramebufferUpdate, 0}, uint16(0))
	s.expect(ardAutoFBUpdate(true, 1, 1))
	call(t, s, func() error { return c.KeyEvent(0x61, true) }, []byte{msgKeyEvent, 1, 0, 0, 0, 0, 0, 0x61})
}

// TestHighPerformanceOfferNotHeld: a display change the Mac does not answer
// holds the offer back for displayOfferHold only; the offer has the size asked,
// and the layout that comes after it brings no other.
func TestHighPerformanceOfferNotHeld(t *testing.T) {
	hold, offerHold := displayHold, displayOfferHold
	displayHold, displayOfferHold = 100*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { displayHold, displayOfferHold = hold, offerHold })
	c, s := hpSession(t, &HighPerformance{})
	sent := time.Now() // the hold timer starts inside the call
	call(t, s, func() error { return c.SetDisplayConfiguration(40, 20, 2) }, ardAutoFBUpdate(true, 1, 1))
	s.recv(4 + 8 + 0xb8)
	ports := portsBody(t)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	if got := s.recvOffer(); !bytes.Equal(got, c.hp.secrets.Offer(media.Params{Width: 80, Height: 40})) {
		t.Error("the offer is not of the 80x40 display asked")
	}
	if d := time.Since(sent); d < displayOfferHold || d > displayOfferHold+time.Second {
		t.Errorf("offered %v after the change", d)
	}

	// The layout comes late, with the ports again, then the answer.
	upd := append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(2)}, layout2(40, 20, 80, 40)[2:]...)
	s.send(append(upd, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	answer := append([]byte{0, 2, 0, 1, 0, 0, 0, 0}, make([]byte, 10)...)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(answer)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	s.send([]byte{msgFramebufferUpdate, 0}, uint16(0))
	s.expect(ardAutoFBUpdate(true, 1, 1))
	call(t, s, func() error { return c.KeyEvent(0x61, true) }, []byte{msgKeyEvent, 1, 0, 0, 0, 0, 0, 0x61})
}

func TestNegotiatedTiles(t *testing.T) {
	// Boundaries: within the level-5.1 budget one tile, above it four;
	// an unknown surface is four (AppleMediaNegotiation.swift:148-156).
	for _, tt := range []struct {
		samples, want int
	}{
		{0, 4},
		{-1, 4},
		{1, 1},
		{level51MaxLumaSamples, 1},
		{level51MaxLumaSamples + 1, 4},
	} {
		if got := negotiatedTiles(tt.samples); got != tt.want {
			t.Errorf("negotiatedTiles(%d) = %d, want %d", tt.samples, got, tt.want)
		}
	}
}

func TestNegotiatedTilesEnv(t *testing.T) {
	old, had := os.LookupEnv("MYVNC_TILES_PER_FRAME")
	defer func() {
		if had {
			os.Setenv("MYVNC_TILES_PER_FRAME", old)
		} else {
			os.Unsetenv("MYVNC_TILES_PER_FRAME")
		}
	}()
	for _, tt := range []struct {
		env  string
		want int
	}{
		{"1", 1}, {"2", 2}, {"3", 3}, {"4", 4},
		{"0", 1}, {"5", 1}, {"-1", 1}, {"", 1}, {"two", 1}, {"2.5", 1},
	} {
		os.Setenv("MYVNC_TILES_PER_FRAME", tt.env)
		if got := negotiatedTiles(1); got != tt.want {
			t.Errorf("negotiatedTiles(1) with MYVNC_TILES_PER_FRAME=%q = %d, want %d", tt.env, got, tt.want)
		}
	}
}

func TestHPTilesExplicitWins(t *testing.T) {
	// The user's explicit Offer.Tiles is kept even where the area would
	// pick differently.
	c := &Client{opt: Options{HighPerformance: &HighPerformance{
		Size:  image.Pt(2000, 1200), // 2.4M samples, area picks 1
		Offer: media.Params{Tiles: 4},
	}}, appleARD: true, log: slog.New(slog.DiscardHandler)}
	c.hpInit()
	if c.hp == nil || c.hp.tiles != 4 {
		t.Fatalf("hpInit: tiles = %v, want 4", c.hp)
	}
}

func TestHPTilesAuto(t *testing.T) {
	// Without explicit Tiles the area picks: 3840x2160 (the dynamic
	// maximum, a 4K virtual display) is 8.3M samples, one tile; the
	// 5120x2880 ask clamps to it. Two displays sum their areas
	// (TransportSession.swift:3185-3190): 2 x 4K is over the budget,
	// four tiles.
	for _, tt := range []struct {
		w, h, want int
	}{
		{3840, 2160, 1},
		{5120, 2880, 1}, // clamped to 3840x2160 by hpInit
		{1920, 1080, 1},
	} {
		c := &Client{opt: Options{HighPerformance: &HighPerformance{
			Size: image.Pt(tt.w, tt.h),
		}}, appleARD: true, ardCommands: [16]byte{0x1d >> 3: 0x80 >> (0x1d & 7)}, log: slog.New(slog.DiscardHandler)}
		c.hpInit()
		if c.hp == nil || c.hp.tiles != tt.want {
			t.Fatalf("hpInit %dx%d: tiles = %v, want %d", tt.w, tt.h, c.hp, tt.want)
		}
	}
	// Two displays: the areas sum (TransportSession.swift:3185-3190).
	c := &Client{opt: Options{HighPerformance: &HighPerformance{
		Displays: TwoVirtual(image.Pt(1280, 800)), // 2 x 1.024M
	}}, appleARD: true, ardCommands: [16]byte{0x1d >> 3: 0x80 >> (0x1d & 7)}, log: slog.New(slog.DiscardHandler)}
	c.hpInit()
	if c.hp == nil || c.hp.tiles != 1 {
		t.Fatalf("hpInit two displays: tiles = %v, want 1", c.hp)
	}
}

func TestHPTilesMirrorAndNoDisplayConfig(t *testing.T) {
	ardWith1D := [16]byte{0x1d >> 3: 0x80 >> (0x1d & 7)}
	for _, tt := range []struct {
		name     string
		mirror   bool
		cmds     [16]byte
		w, h     int
		explicit int
		want     int
	}{
		{"mirror 5K", true, ardWith1D, 5120, 2880, 0, 4},
		{"mirror 4K", true, ardWith1D, 3840, 2160, 0, 1},
		{"mirror explicit wins", true, ardWith1D, 5120, 2880, 1, 1},
		{"no-0x1d 5K", false, [16]byte{}, 5120, 2880, 0, 4},
		{"no-0x1d 4K", false, [16]byte{}, 3840, 2160, 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{
				opt: Options{HighPerformance: &HighPerformance{
					Mirror: tt.mirror,
					Offer:  media.Params{Tiles: tt.explicit},
				}},
				appleARD:    true,
				ardCommands: tt.cmds,
				width:       tt.w,
				height:      tt.h,
				log:         slog.New(slog.DiscardHandler),
			}
			msgs := c.hpInit()
			if msgs != nil {
				t.Fatalf("hpInit returned display config messages %d, want nil", len(msgs))
			}
			if c.hp == nil || c.hp.tiles != tt.want {
				t.Fatalf("tiles = %v, want %d", c.hp, tt.want)
			}
		})
	}
}

// TestHighPerformanceAVCMessage1: the Mac's AVC media message 1 (the
// 0x000003f2 pseudo-rectangle inside encoding 1010, rootshell
// TransportSession.swift:5243) names its UDP ports and drives the same
// offer flow as a kind-1 reply: the ports are bound and the offer goes
// out. A non-offer AVC message type does nothing.
func TestHighPerformanceAVCMessage1(t *testing.T) {
	replies := make(chan media.Reply, 4)
	c, s := hpSession(t, &HighPerformance{
		OnReply: func(r media.Reply) { replies <- r },
	})

	ap, vp := freeUDPPort(t), freeUDPPort(t)
	body := make([]byte, 36)
	copy(body, []byte{0, 1, // version 1
		0, 1, // message type 1 (the offer)
		0, 0, 0, 0,
		byte(ap >> 8), byte(ap), 0, 0, 0, 1,
		byte(vp >> 8), byte(vp), 0, 0, 0, 1})
	// mediaRect supplies the rect's u16 length; the data is the marker,
	// the body length and the body — readRect re-prefixes the length and
	// hpReply sees the whole thing.
	payload := append([]byte{0x00, 0x00, 0x03, 0xf2}, binary.BigEndian.AppendUint16(nil, uint16(len(body)))...)
	payload = append(payload, body...)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(payload)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	if r := <-replies; r.Kind != media.ReplyPorts || r.AudioPort != ap || r.VideoPort != vp {
		t.Fatalf("AVC message 1 parsed as %+v", r)
	}
	// OnReply fires inside hpReply before hpListen has stored the stream,
	// so the stream may need a moment to appear.
	deadline := time.Now().Add(2 * time.Second)
	for c.MediaStream() == nil {
		if time.Now().After(deadline) {
			t.Fatal("no media stream after AVC message 1")
		}
		time.Sleep(time.Millisecond)
	}
	s.expectOffer()

	// A non-offer AVC message type does nothing and does not fall back.
	other := append([]byte{0x00, 0x00, 0x03, 0xf2}, binary.BigEndian.AppendUint16(nil, 8)...)
	other = append(other, 0, 1, 0, 7, 0, 0, 0, 0)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(other)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
}

func TestHPInitHonorsOpeningSize(t *testing.T) {
	ardWith1D := [16]byte{0x1d >> 3: 0x80 >> (0x1d & 7)}
	c := &Client{
		opt: Options{HighPerformance: &HighPerformance{
			Size:    image.Pt(2561, 1441), // aligns to even pixels at density 2
			Density: 2,
		}},
		appleARD:    true,
		ardCommands: ardWith1D,
		width:       5120,
		height:      2880, // > level 5.1; would pick 4 tiles if Size were ignored
		log:         slog.New(slog.DiscardHandler),
	}
	msgs := c.hpInit()
	if len(msgs) != 1 {
		t.Fatalf("hpInit returned %d messages, want 1", len(msgs))
	}
	if c.disp.mode != [3]int{2560, 1440, 2} {
		t.Fatalf("disp.mode = %v, want [2560 1440 2]", c.disp.mode)
	}
	if c.hp == nil || c.hp.tiles != 1 {
		t.Fatalf("hp.tiles = %v, want 1 (computed from cfg.Size, not ServerInit)", c.hp)
	}
	msg := msgs[0]
	if msg[0] != 0x1d || len(msg) < 4+8+0xb8 {
		t.Fatalf("unexpected 0x1d message len=%d type=%#x", len(msg), msg[0])
	}
	body := msg[4:]
	pw := binary.BigEndian.Uint32(body[8+0x9c:])
	ph := binary.BigEndian.Uint32(body[8+0xa0:])
	tw := binary.BigEndian.Uint32(body[8+0xa4:])
	th := binary.BigEndian.Uint32(body[8+0xa8:])
	if pw != 2560 || ph != 1440 || tw != 1280 || th != 720 {
		t.Fatalf("mode px=%dx%d pt=%dx%d, want 2560x1440 / 1280x720", pw, ph, tw, th)
	}
}

func TestPreferH264(t *testing.T) {
	noHP := &Client{log: slog.New(slog.DiscardHandler)}
	if err := noHP.PreferH264(); !errors.Is(err, ErrNoHighPerformance) {
		t.Fatalf("noHP.PreferH264() = %v, want ErrNoHighPerformance", err)
	}

	c, s := hpSession(t, &HighPerformance{})
	ports := portsBody(t)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	if got := s.recvOffer(); !bytes.Equal(got, c.hp.secrets.Offer(media.Params{Width: 64, Height: 32})) {
		t.Fatal("initial offer was not default codecs")
	}

	errCh := make(chan error, 1)
	go func() { errCh <- c.PreferH264() }()

	if encs := s.recvEncodings(); encs[0] == EncodingARDProMode {
		t.Fatalf("teardown SetEncodings unexpectedly had 1010 first: %v", encs)
	}
	if encs := s.recvEncodings(); encs[0] != EncodingARDProMode {
		t.Fatalf("renegotiate SetEncodings did not put 1010 first: %v", encs)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("PreferH264() error: %v", err)
	}
	if c.MediaStream() != nil {
		t.Fatal("expected old MediaStream closed during renegotiation")
	}

	ports2 := portsBody(t)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports2)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	wantH264 := c.hp.secrets.Offer(media.Params{Width: 64, Height: 32, Codecs: []media.Codec{media.H264}})
	if got := s.recvOffer(); !bytes.Equal(got, wantH264) {
		t.Fatal("renegotiated offer is not H.264-only")
	}

	// Second call is a no-op once already H.264-only.
	if err := c.PreferH264(); err != nil {
		t.Fatalf("second PreferH264() = %v", err)
	}
	call(t, s, func() error { return c.KeyEvent(0x61, true) }, []byte{msgKeyEvent, 1, 0, 0, 0, 0, 0, 0x61})
}

func TestHPConcurrentPreferH264ListenHolding(t *testing.T) {
	c, s := hpSession(t, &HighPerformance{})
	ports := portsBody(t)
	s.send(append([]any{[]byte{msgFramebufferUpdate, 0}, uint16(1)}, mediaRect(ports)...)...)
	s.expect(ardAutoFBUpdate(true, 1, 1))
	s.expect(framebufferUpdateRequest(true, 1, 1))
	s.recvOffer()

	// Drain client writes emitted by PreferH264 so it never blocks on TCP.
	stop := make(chan struct{})
	stopDrain := make(chan struct{})
	go func() {
		defer close(stopDrain)
		buf := make([]byte, 4096)
		for {
			s.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			_, err := s.conn.Read(buf)
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					select {
					case <-stop:
						return
					default:
						continue
					}
				}
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		c.Close()
		<-stopDrain
	})

	c.mu.Lock()
	ap, vp := c.hp.ports[0], c.hp.ports[1]
	c.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 200 {
			_ = c.hpHolding()
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			_ = c.hpListen(ap, vp)
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_ = c.PreferH264()
			// Reset codec list under lock to repeatedly exercise the mutation path.
			c.mu.Lock()
			c.hp.offer.Codecs = nil
			c.mu.Unlock()
		}
	}()
	wg.Wait()
}
