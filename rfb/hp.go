// ARD High Performance: the RFB side of the media stream.
//
// Portions derived from remotex, Copyright 2026 Andrew Chen, Alessandro
// Barbosa, MIT License (src/vnc.rs, src/vnc_apple.rs).
// SPDX-License-Identifier: GPL-2.0-or-later

package rfb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/si-mods/MyVNC/rfb/ard/media"
)

// HighPerformance configures ARD High Performance (Options.HighPerformance).
//
// The sequence, as remotex measured it on macOS 26-27: SetDisplayConfiguration
// (0x1d) before SetPixelFormat when the ServerInit lists it and Mirror is
// false; once a display layout has arrived and the session is encrypted, a
// SetEncodings with 1010 first, after which the Mac sends no pixels; the
// Mac's encoding-1010 reply kind 1 names its UDP ports; the media.Stream
// binds them; one offer (0x1c) goes out; the answer (kind 2) stops the
// FramebufferUpdateRequests, AutoFBUpdate staying armed on one pixel for
// cursors and layouts. A kind 1 after a display change brings a new offer.
// A kind 3 error, a stream that cannot bind, or no media within
// MediaTimeout of the answer falls back to Standard.
type HighPerformance struct {
	// Mirror streams the Mac's own main display instead of asking for a
	// virtual display.
	Mirror bool
	// Size is the virtual display in pixels; zero is the ServerInit size.
	Size image.Point
	// Density is the virtual display pixels per point (1 or 2); zero
	// defaults to 1. Used when Size opens a single virtual display.
	Density int
	// Offer sets the offer's flags, codecs and tiles; its size is the
	// framebuffer's when the offer goes out.
	Offer media.Params
	// OnUnit receives each decodable access unit, on the media receiver's
	// goroutine; see media.StreamConfig.OnUnit.
	OnUnit func(*media.Unit)
	// OnPacket, when set, sees each picture packet; see
	// media.StreamConfig.OnPacket.
	OnPacket func(at time.Time, h media.RTPHeader, packet []byte, err error)
	// OnReply, when set, sees each encoding-1010 reply, on the Run goroutine.
	OnReply func(media.Reply)
	// OnFallback, when set, is told why High Performance was given up: an
	// ErrMediaOtherViewer, ErrMediaNotArrived or *MediaRefusedError, the
	// error given to StopHighPerformance, or another. On the Run goroutine,
	// or the goroutine of the timeout or of StopHighPerformance; the session
	// goes on in Standard mode, pixel updates resuming at once.
	OnFallback func(err error)
	// MediaTimeout is how long after the answer the first authentic RTP
	// packet may take; zero is 5 seconds. A NAT between this side and the
	// Mac drops the media: the Mac sends to the address it sees. An SSH
	// tunnel cannot carry this UDP either; only media.StreamConfig.Dialer
	// (which dials the legs through e.g. direct-tcpip) restores it — Tailscale
	// and other virtual networks need no injection, the default dial routes.
	MediaTimeout time.Duration
	// MaxKbps caps the adaptive RCTL bandwidth estimate; 0 is the Mac's
	// 60 Mbit/s ceiling.
	MaxKbps int
	// GOP asks for a keyframe after that many pictures, bounding the
	// effective group of pictures; 0 leaves it to the Mac.
	GOP int
	// MaxFPS caps how many decoded pictures per second are shown; 0 is
	// the stream's own rate.
	MaxFPS int
	// AudioConfig is the AAC-ELD+SBR AudioSpecificConfig the audio
	// decoder is opened with, as the offer's audio blob carries it
	// (frequency index and channel configuration); nil takes the
	// standard 48 kHz stereo ELD+SBR one, 0xF8E8. Audio plays when High
	// Performance is on and this decodes.
	AudioConfig []byte
	// AudioOff turns the High Performance stream's audio off.
	AudioOff bool
	// OnAudio, when set, receives each audio access unit off the media
	// stream's audio leg; see media.StreamConfig.OnAudio. When it is nil
	// the audio is dropped, as it is while AudioOff is set or nothing
	// here decodes AAC.
	OnAudio func(*media.AudioUnit)
	// Displays asks for those virtual displays instead of the one Size
	// names; empty keeps the one-display behaviour. At most two, as
	// Apple's Screen Sharing builds (AppleDisplayConfiguration.swift).
	Displays []DisplaySpec
}

// The reasons High Performance falls back, as OnFallback gets them.
var (
	// ErrMediaOtherViewer: the Mac's reply error type 1 sub-code 1. The
	// protocol does not say which viewer.
	ErrMediaOtherViewer = errors.New("rfb: another viewer holds the Mac's High Performance stream (error 1/1)")
	// ErrMediaNotArrived: no authentic RTP within MediaTimeout of the answer.
	ErrMediaNotArrived = errors.New("rfb: no High Performance media arrived after the answer")
	// ErrNoHighPerformance is returned by RetryHighPerformance and
	// StopHighPerformance when the session has no High Performance.
	ErrNoHighPerformance = errors.New("rfb: no High Performance in this session")
)

// MediaRefusedError is a reply error (kind 3) other than another viewer's.
type MediaRefusedError struct{ Type, Code uint32 }

func (e *MediaRefusedError) Error() string {
	return fmt.Sprintf("rfb: the Mac refused the media stream (error type %d, sub-code %d)", e.Type, e.Code)
}

// level51MaxLumaSamples is HEVC level 5.1's maximum luma-picture size;
// at or below it the Mac can send one ordinary full-frame 60-fps picture,
// above it the four-source subframe profile
// (AppleMediaNegotiation.swift:101-104).
const level51MaxLumaSamples = 8_912_896

// negotiatedTiles picks the tiles-per-frame to offer for totalLumaSamples
// pixels of capture surface: four when the surface is unknown or too big
// for a level-5.1 full frame, one otherwise
// (AppleMediaNegotiation.swift:148-156, totalLumaSamples <= 0 else 4,
// <= level51MaxLumaSamples then 1 else 4). MYVNC_TILES_PER_FRAME
// overrides it, 1 to 4, as the peer's ROOTSHELL_VNC_TILES_PER_FRAME does
// (AppleMediaNegotiation.swift:113-120); an invalid value is ignored.
func negotiatedTiles(totalLumaSamples int) int {
	if v := os.Getenv("MYVNC_TILES_PER_FRAME"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && 1 <= n && n <= 4 {
			return n
		}
	}
	if totalLumaSamples <= 0 {
		return 4
	}
	if totalLumaSamples <= level51MaxLumaSamples {
		return 1
	}
	return 4
}

type hpState struct {
	cfg      *HighPerformance
	secrets  *media.Secrets
	offer    media.Params
	tiles    int  // the offer's tiles-per-frame
	asked    bool // the SetEncodings with 1010 first went out
	invited  bool // ports named, no offer made on them yet
	pending  bool // an offer is out, unanswered
	live     bool // an offer was answered
	failed   bool
	answers  int // answers so far, so that a timeout knows its own
	ports    [2]uint16
	waitLogs bool
	stream   *media.Stream // under c.mu
	// limit30 is set by LimitMediaFrameRate for the offers to come.
	limit30 atomic.Bool
}

// MediaStream is the High Performance receiver, nil until the Mac has
// named its ports. Safe for concurrent use; Close stops it.
func (c *Client) MediaStream() *media.Stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hp == nil {
		return nil
	}
	return c.hp.stream
}

// LimitMediaFrameRate, when on, clears Flag60FPS in the offers made from
// now on, which asks the Mac for 30 pictures a second (UNVERIFIED on a
// live Mac): for a viewer whose decoder cannot take 60. It sends
// nothing; the next offer the session makes anyway (after a display
// change or RetryHighPerformance) carries it. Any goroutine.
func (c *Client) LimitMediaFrameRate(on bool) {
	if c.hp != nil {
		c.hp.limit30.Store(on)
	}
}

// offerFlags are the flags an offer carries: p's, or DefaultFlags, less
// Flag60FPS when the rate is limited.
func offerFlags(p media.Params, limit30 bool) uint32 {
	f := p.Flags
	if f == 0 {
		f = media.DefaultFlags
	}
	if limit30 {
		f &^= media.Flag60FPS
	}
	return f
}

// hpInit runs in finishInit: it sets up High Performance and returns the
// SetDisplayConfiguration to send before SetPixelFormat, if any.
func (c *Client) hpInit() [][]byte {
	cfg := c.opt.HighPerformance
	if cfg == nil || !c.appleARD {
		return nil
	}
	s, err := media.NewSecrets()
	if err != nil {
		c.log.Warn("rfb: High Performance disabled", "err", err)
		return nil
	}
	offer := cfg.Offer
	offer.Codecs = slices.Clone(offer.Codecs)
	c.hp = &hpState{cfg: cfg, secrets: s, offer: offer, tiles: cfg.Offer.Tiles}
	if cfg.Mirror {
		if cfg.Offer.Tiles == 0 && c.width > 0 && c.height > 0 {
			c.hp.tiles = negotiatedTiles(c.width * c.height)
		}
		c.log.Info("rfb: High Performance on the Mac's main display")
		return nil
	}
	if !c.takesDisplayConfiguration() {
		if cfg.Offer.Tiles == 0 && c.width > 0 && c.height > 0 {
			c.hp.tiles = negotiatedTiles(c.width * c.height)
		}
		c.log.Info("rfb: the Mac does not list SetDisplayConfiguration; High Performance on its main display")
		return nil
	}
	size := cfg.Size
	if size == (image.Point{}) {
		size = image.Pt(c.width, c.height)
	}
	if len(cfg.Displays) > 0 {
		dsp := cfg.Displays
		w := 0
		for _, d := range dsp { // the desktop spans the displays
			w = max(w, d.Origin.X+max(d.PixelW, d.PointW))
		}
		// Area, as the Mac counts its capture budget: every display's
		// luma samples summed (TransportSession.swift:3185-3190), so a
		// two-display Retina desktop still gets four tiles. The user's
		// explicit Tiles wins; otherwise the area picks, as the peer's
		// selectedAppleMediaTilesPerFrame does
		// (TransportSession.swift:5190-5211, AppleMediaNegotiation.swift:148-156).
		if cfg.Offer.Tiles == 0 {
			area := 0
			for _, d := range dsp {
				area += max(d.PixelW, d.PointW) * max(d.PixelH, d.PointH)
			}
			c.hp.tiles = negotiatedTiles(area)
		}
		c.log.Info("rfb: asking for virtual displays", "count", len(dsp))
		c.disp.mode = [3]int{w, size.Y, 1}
		return [][]byte{BuildDisplayConfiguration(dsp)}
	}
	density := cfg.Density
	if density == 0 {
		density = 1
	}
	density = min(max(density, 1), 2)
	size.X = min(max(size.X, density), dynamicMaxWidth) / density * density
	size.Y = min(max(size.Y, density), dynamicMaxHeight) / density * density
	// One virtual display: the area picks the tiles unless the user set
	// Tiles (see the Displays branch above).
	if cfg.Offer.Tiles == 0 {
		c.hp.tiles = negotiatedTiles(size.X * size.Y)
	}
	c.log.Info("rfb: asking for a virtual display", "width", size.X, "height", size.Y, "density", density)
	c.disp.mode = [3]int{size.X, size.Y, density}
	return [][]byte{ardSetDisplayConfiguration(size.X, size.Y, density)}
}

// hpHolding: from the SetEncodings with 1010 first on, the picture is the
// media stream's. Safe for concurrent use.
func (c *Client) hpHolding() bool {
	if c.hp == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hpHoldingLocked()
}

func (c *Client) hpHoldingLocked() bool { return c.hp != nil && c.hp.asked && !c.hp.failed }

// hpOff says High Performance is not or no longer negotiated; any goroutine.
func (c *Client) hpOff() bool {
	if c.hp == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hp.failed
}

// HighPerformance says the session negotiates ARD High Performance: an ARD
// server and Options.HighPerformance set, whether or not it fell back.
func (c *Client) HighPerformance() bool { return c.hp != nil }

// RetryHighPerformance asks for the media stream again after a fallback,
// as once another viewer has left: a SetEncodings with 1010 first, after
// which the Mac names its ports and one offer goes out. It does nothing
// while High Performance is on.
func (c *Client) RetryHighPerformance() error {
	if c.hp == nil {
		return ErrNoHighPerformance
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.retryHighPerformanceLocked()
}

func (c *Client) retryHighPerformanceLocked() error {
	hp := c.hp
	if !hp.failed {
		return nil
	}
	asked := hp.asked
	hp.failed, hp.invited, hp.pending, hp.live = false, false, false, false
	if !asked {
		return nil // hpStep asks once the session is ready
	}
	c.log.Info("rfb: High Performance: asking for the media stream again")
	return c.writeLocked(setEncodings(c.hpEncodings()))
}

// PreferH264 switches High Performance offers to H.264 4:2:0 only and
// renegotiates the stream if not already H.264-only. Returns
// ErrNoHighPerformance when the session has no High Performance.
func (c *Client) PreferH264() error {
	hp := c.hp
	if hp == nil {
		return ErrNoHighPerformance
	}
	c.mu.Lock()
	if len(hp.offer.Codecs) == 1 && hp.offer.Codecs[0] == media.H264 {
		c.mu.Unlock()
		return nil
	}
	hp.offer.Codecs = []media.Codec{media.H264}
	if !hp.asked {
		c.mu.Unlock()
		return nil
	}
	var oldStream *media.Stream
	if !hp.failed {
		hp.failed, hp.live, hp.pending, hp.invited = true, false, false, false
		oldStream, hp.stream = hp.stream, nil
		hp.ports = [2]uint16{}
		if err := c.writeLocked(setEncodings(c.encodingList())); err != nil {
			c.mu.Unlock()
			if oldStream != nil {
				oldStream.Close()
			}
			return err
		}
	}
	err := c.retryHighPerformanceLocked()
	c.mu.Unlock()
	if oldStream != nil {
		oldStream.Close()
	}
	return err
}

// StopHighPerformance gives High Performance up for err, as when nothing
// here decodes the codec the Mac sends: OnFallback hears err.
func (c *Client) StopHighPerformance(err error) error {
	if c.hp == nil {
		return ErrNoHighPerformance
	}
	return c.hpFallback(err)
}

func (c *Client) hpEncodings() []int32 {
	encs := slices.DeleteFunc(c.encodingList(), func(e int32) bool { return e == EncodingARDProMode })
	return append([]int32{EncodingARDProMode}, encs...)
}

// hpStep runs at the end of each update and after each reply: it sends
// the SetEncodings naming the stream, then the offer.
func (c *Client) hpStep() error {
	hp := c.hp
	if c.hpOff() {
		return nil
	}
	if !c.Encrypted() || !c.ardLayout {
		if !hp.waitLogs {
			hp.waitLogs = true
			c.log.Info("rfb: High Performance waits for session encryption and a display layout",
				"encrypted", c.Encrypted(), "layout", c.ardLayout)
		}
		return nil
	}
	if !hp.asked {
		c.mu.Lock()
		hp.asked = true
		c.mu.Unlock()
		encs := c.hpEncodings()
		c.log.Info("rfb: High Performance: asking for the media stream", "encodings", encs)
		return c.write(setEncodings(encs))
	}
	return c.hpOffer()
}

// hpOffer makes the one offer for the ports named, unless one is out or a
// display change holds it (displayOfferHold). Its size is the
// framebuffer's, which the Mac's layout sets, or while a change is out
// past that hold the size asked:
// the Mac takes a while to lay a new display out (1.9 to 2.3 seconds on
// a Mac mini) and answers with the display it has then. Any goroutine.
func (c *Client) hpOffer() error {
	hp := c.hp
	if hp == nil {
		return nil
	}
	c.mu.Lock()
	d := &c.disp
	if hp.failed || !hp.asked || !hp.invited || hp.pending || d.holds() ||
		!d.out.IsZero() && time.Since(d.out) < displayOfferHold {
		// Offered mid-change, the stream would be torn down by the change.
		c.mu.Unlock()
		return nil
	}
	p := hp.offer
	p.Tiles = hp.tiles
	p.Flags = offerFlags(p, hp.limit30.Load())
	p.Width, p.Height = c.width, c.height
	if !c.disp.out.IsZero() {
		p.Width, p.Height = c.disp.mode[0], c.disp.mode[1]
	}
	hp.invited, hp.pending = false, true
	c.mu.Unlock()
	offer := hp.secrets.Offer(p)
	c.log.Info("rfb: High Performance: offering the media stream", "width", p.Width, "height", p.Height,
		"bytes", len(offer), "flags", fmt.Sprintf("%#x", binary.BigEndian.Uint32(offer[6:])),
		"limit30", hp.limit30.Load())
	return c.write(offer)
}

// hpReply acts on an encoding-1010 rectangle.
func (c *Client) hpReply(payload []byte) error {
	hp := c.hp
	if c.hpOff() {
		return nil
	}
	r, err := media.ParseReply(payload)
	if err == nil && r.Kind == 0 {
		// Not a kind 1/2/3 reply: an AVC media message (rootshell
		// TransportSession.swift:5243-5305). Message type 1 names the
		// server's UDP ports and drives the same offer flow a kind-1
		// reply does, so parse it as one; anything else stays kind 0.
		r, err = media.ParseAVCMessage(payload)
	}
	if err != nil {
		c.log.Warn("rfb: unreadable media-stream reply", "err", err, "bytes", len(payload))
		return nil
	}
	c.log.Info("rfb: media-stream reply", "reply", r.String())
	if hp.cfg.OnReply != nil {
		hp.cfg.OnReply(r)
	}
	switch r.Kind {
	case media.ReplyPorts:
		c.mu.Lock()
		// The Mac repeats its ports while an offer is out, also as it
		// lays out a display changed meanwhile, and answers that offer
		// with the new display; a second offer as its capture starts can
		// fail it (remotex: didStart error 32000).
		if !hp.pending || hp.ports != [2]uint16{r.AudioPort, r.VideoPort} {
			hp.invited = true
			hp.live = false // a display change stops the stream until the next offer
		}
		c.mu.Unlock()
		if err := c.hpListen(r.AudioPort, r.VideoPort); err != nil {
			return c.hpFallback(fmt.Errorf("rfb: binding the media ports failed: %w", err))
		}
	case media.ReplyAnswer:
		c.mu.Lock()
		hp.pending, hp.live = false, true
		hp.answers++
		n := hp.answers
		c.mu.Unlock()
		if r.Answer != nil {
			if s := c.MediaStream(); s != nil {
				s.SetVideoSize(int(r.Answer.Width), int(r.Answer.Height))
				s.SetBandCount(int(r.Answer.Tiles))
			}
		}
		c.hpWatch(n)
	case media.ReplyError:
		c.mu.Lock()
		hp.pending = false
		c.mu.Unlock()
		if r.ErrType == 1 && r.ErrCode == 1 {
			return c.hpFallback(ErrMediaOtherViewer)
		}
		return c.hpFallback(&MediaRefusedError{r.ErrType, r.ErrCode})
	}
	return c.hpStep()
}

// hpListen binds the named ports on this side's address of the RFB
// connection, connected to the same ports on the Mac's: before the offer,
// since the Mac sends as soon as it has answered.
func (c *Client) hpListen(audio, video uint16) error {
	hp := c.hp
	c.mu.Lock()
	same := hp.stream != nil && hp.ports == [2]uint16{audio, video}
	c.mu.Unlock()
	if same {
		return nil // the Mac names the same ports every time
	}
	c.hpStop()
	local, ok1 := c.conn.LocalAddr().(*net.TCPAddr)
	peer, ok2 := c.conn.RemoteAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return fmt.Errorf("the RFB connection is not TCP (%v)", c.conn.LocalAddr())
	}
	// The UDP legs dial the TCP connection's IP literals, not the host name
	// we dialed: re-resolving it could pick the other address family or a
	// different address than the one the Mac's media answers on (the Swift
	// reference does the same via TCPConnection.remoteEndpointHost).
	s, err := media.Listen(media.StreamConfig{
		Local: local.IP, Peer: peer.IP, AudioPort: int(audio), VideoPort: int(video),
		Secrets: hp.secrets, DONL: hp.tiles > 1, OnUnit: hp.cfg.OnUnit, OnPacket: hp.cfg.OnPacket,
		OnAudio: hp.cfg.OnAudio, MaxKbps: hp.cfg.MaxKbps, GOP: hp.cfg.GOP, Logger: c.log,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	if hp.failed || c.closed.Load() {
		c.mu.Unlock()
		s.Close()
		return nil
	}
	hp.stream, hp.ports = s, [2]uint16{audio, video}
	c.mu.Unlock()
	return nil
}

func (c *Client) hpStop() {
	c.mu.Lock()
	var s *media.Stream
	if c.hp != nil {
		s, c.hp.stream = c.hp.stream, nil
	}
	c.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

// hpWatch falls back when answer n brings no authentic RTP within the
// timeout.
func (c *Client) hpWatch(n int) {
	d := c.hp.cfg.MediaTimeout
	if d <= 0 {
		d = 5 * time.Second
	}
	time.AfterFunc(d, func() {
		c.mu.Lock()
		hp := c.hp
		current := !hp.failed && hp.live && hp.answers == n && !c.closed.Load()
		c.mu.Unlock()
		s := c.MediaStream()
		if !current || s == nil {
			return
		}
		st := s.Stats()
		if st.Video.SRTPOK > 0 {
			return
		}
		c.log.Warn("rfb: no High Performance media after the answer", "after", d,
			"videoDatagrams", st.Video.Datagrams, "audioDatagrams", st.Audio.Datagrams)
		if err := c.hpFallback(ErrMediaNotArrived); err != nil {
			c.log.Info("rfb: falling back", "err", err)
		}
	})
}

// hpFallback gives High Performance up: pixels come back at once with the
// Standard encodings, the whole region armed and a full update request.
// Any goroutine.
func (c *Client) hpFallback(reason error) error {
	hp := c.hp
	c.mu.Lock()
	if hp.failed {
		c.mu.Unlock()
		return nil
	}
	hp.failed, hp.live, hp.pending = true, false, false
	asked := hp.asked
	c.mu.Unlock()
	c.log.Warn("rfb: High Performance given up", "reason", reason)
	c.hpStop()
	if hp.cfg.OnFallback != nil {
		hp.cfg.OnFallback(reason)
	}
	if !asked {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.writeLocked(setEncodings(c.encodingList())); err != nil {
		return err
	}
	w, h := c.requestSizeLocked() // a display change's answer asks for the rest
	if err := c.writeLocked(ardAutoFBUpdate(true, w, h)); err != nil {
		return err
	}
	return c.writeLocked(framebufferUpdateRequest(false, w, h))
}
