// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"context"
	"errors"
	"image"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rdp"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/ard/media"
	"github.com/si-mods/MyVNC/rfb/decode"
)

// Session is a connection to a server and the remote screen it shows.
//
// Threading: rfb calls the Handler methods on the goroutine running Run,
// which copies each finished update into the back one of two images and
// hands it to the UI through post, which must run its function on the UI
// thread (Window.Update). The fields under "UI thread" and the methods
// Key, Pointer and SendClipboard belong to the UI thread; the input
// methods queue messages for a writer goroutine and never block.
type Session struct {
	// UI thread.
	Screen      *ui.Bitmap // nil until the first update
	CursorImage *ui.Bitmap // the remote cursor, nil for none
	Hotspot     image.Point
	Shown       *image.RGBA // what Screen shows; the read loop leaves it alone; nil for H.264 shown as video (Snapshot)
	Presented   int64       // counts the pictures Screen has shown
	// Media says how High Performance pictures come, as "HEVC 4:4:4
	// 1920×1080", while they do; "" in Standard mode.
	Media string
	// MediaDecoder is the decoder of those pictures.
	MediaDecoder mf.Info
	// OnMediaFallback, when set, hears why High Performance was given up
	// (see rfb.HighPerformance.OnFallback and NoDecoderError).
	OnMediaFallback func(err error)
	w, h            int // the framebuffer Screen stands for
	// OnName and OnClipboard, when set, see the desktop name and the
	// server's clipboard text, on the UI thread.
	OnName      func(string)
	OnClipboard func(string)
	// OnBell and OnLED, when set, hear the bell and the server's lock
	// key LEDs (rfb.LED* bits), on the UI thread.
	OnBell func()
	OnLED  func(state uint32)
	// OnDisplayLaid, when set, hears that the Mac answered a display change
	// with its layout of w x h pixels (rfb.DisplayLaidHandler), on Run's
	// goroutine; the Mac draws the display after.
	OnDisplayLaid func(w, h int)
	// OnResizeRefused, when set, hears that the server cannot or will not
	// change its size for SetDesktopSize, on the UI thread.
	OnResizeRefused func()
	// OnEncrypted, when set, hears that Encrypted changed, as when ARD
	// session encryption starts after the first update, on the UI thread.
	OnEncrypted func(encrypted bool)
	// OnGatherResult, when set, receives the result of a Mac Companion
	// GatherWindows request on the UI thread.
	OnGatherResult func(companion.GatherResult)
	// OnFrame, when set, makes the session headless: each finished update
	// goes to it, on Run's goroutine, with the live framebuffer and the
	// rectangles drawn since the last call (valid only during the call),
	// and nothing is double-buffered or shown. post must then run its
	// function at once.
	OnFrame func(fb *image.RGBA, dirty []image.Rectangle)
	clip    string // last clipboard text either side sent
	ptrMask uint16 // of the last pointer event

	client             atomic.Pointer[rfb.Client]
	rdpClient          atomic.Pointer[rdp.Client]
	rdpScale           int // requested desktop scale percent for pure-Go RDP, 0 for follow density
	compClient         atomic.Pointer[companion.Client]
	compHostName       string
	compCaps           atomic.Uint32
	compRefresh        atomic.Int32
	compVirtual        atomic.Bool
	compGathered       atomic.Bool
	compFPS            atomic.Int32
	compRate           *companionRate // Run's goroutine only
	compLog            *slog.Logger
	onVideoForTest     func(companion.VideoFrame) // tests: each picture as received
	compBtn            uint8                      // last sent companion button mask; writer goroutine only
	compMu             sync.Mutex
	compAudio          *pcmPlayer
	compAudioRate      int
	compAudioCh        int
	compAAC            aacDecoder
	disableAudioDevice bool // tests skip opening an OS audio device for companion PCM
	post               func(func())
	posterMu           sync.RWMutex
	postFrame          func(func())
	onUIStateChange    func()

	// High Performance, when the session negotiates it.
	video           *videoPipe
	hpAudio         *hpAudio       // the stream's audio, nil when off
	h264            *decode.H264   // nil without encoding 50
	mediaOff        atomic.Bool    // fell back: pictures still decoding are dropped
	mediaShown      atomic.Bool    // the picture is the stream's, not the framebuffer's
	fbSize          atomic.Int64   // the framebuffer's width<<32 | height, for media pictures
	rotation        atomic.Int32   // display rotation, degrees clockwise
	disp            *image.RGBA    // reused rotated copy, UI thread
	lastSrc         *image.RGBA    // the unrotated picture shown last, UI thread
	lastMediaNV12   *mf.NV12       // last NV12 picture shown via ShowMediaYUV, UI thread
	lastMediaAYUV   *mf.AYUV       // last AYUV picture shown via ShowMediaAYUV, UI thread
	lastMediaShared mf.SharedFrame // last DXGI shared texture shown via ShowMediaShared, UI thread
	lastMediaBuf    mf.PixelBuffer // last pixel buffer shown via ShowMediaBuffer, UI thread
	lastVideo       *rdp.VideoImage
	videoOn         bool        // Screen holds the H.264 drawn up to lastVideo, UI thread
	fbShown         bool        // Screen holds the framebuffer s.fb (not media/video), UI thread
	videoGone       bool        // ReleaseVideo was called, UI thread
	videoRGBA       *image.RGBA // lastVideo converted to rotate it, UI thread

	// Run's goroutine (and graphics goroutine for videoFree/videoUps).
	imgs       [2]*image.RGBA
	back       int
	pending    [2][]image.Rectangle // rects each image misses
	dirty      []image.Rectangle    // rects of the current update
	frameDirty []image.Rectangle    // rects handed to UpdateDirty for the in-flight frame
	resized    bool
	fbStale    bool                 // c.fb was swapped in and lacks pixels outside the current update
	fbSource   *image.RGBA          // last complete immutable frame while fbStale is true
	cover      cover                // of the framebuffer since a resize
	free       chan struct{}        // a token while imgs[back] is not shown
	videoFree  chan struct{}        // two tokens for pipelined RDP VideoFrames (nil falls back to free)
	videoUps   [2][]rdp.VideoUpdate // two-slot ring for RDP H.264 frames (VideoFrame)
	videoSlot  int                  // next slot in videoUps; graphics goroutine only
	audio      *audioOut

	muted      atomic.Bool // the audio plays silence
	background atomic.Bool // as SetBackground last said

	encrypted atomic.Bool
	n         counters

	mu    sync.Mutex
	queue []input
	err   error
	wake  chan struct{}
	done  chan struct{}
	once  sync.Once
}

// Connect dials addr and performs the handshake. post runs a function on
// the UI thread. Options.Decoders defaults to all of package decode. Video,
// High Performance's and H.264's, is decoded on the GPU or the CPU as dec
// says.
func Connect(ctx context.Context, addr string, opt rfb.Options, dec mf.Mode, post func(func())) (*Session, error) {
	return connect(opt, dec, post, func(opt rfb.Options, h rfb.Handler) (*rfb.Client, error) {
		return dial(ctx, addr, opt, h.(*Session))
	})
}

func connect(opt rfb.Options, dec mf.Mode, post func(func()), dial func(rfb.Options, rfb.Handler) (*rfb.Client, error)) (*Session, error) {
	if opt.Decoders == nil {
		opt.Decoders = decode.NewMode(dec)
	}
	s := &Session{
		post: post,
		free: make(chan struct{}, 1),
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	s.free <- struct{}{}
	s.n.encoding.Store(-1)
	s.h264, _ = opt.Decoders[rfb.EncodingH264].(*decode.H264)
	opt.Decoders = timeDecoders(opt.Decoders, &s.n)
	if opt.HighPerformance != nil {
		hp := *opt.HighPerformance
		var preferH264 func()
		if dec != mf.Software && len(hp.Offer.Codecs) == 0 {
			preferH264 = s.PreferH264
		}
		// A thirty-second heartbeat in the log, so a High Performance
		// teardown explains itself; the stream's stats are nil-safe.
		s.video = newVideoPipeWithHooks(dec, hp.MaxFPS, func() {
			if st := s.mediaStream(); st != nil {
				st.RequestKeyframe()
			}
		}, s.ShowMedia, videoHooks{
			showRGBA:   s.showMedia,
			showBuffer: s.ShowMediaBuffer,
			showShared: s.ShowMediaShared,
			showNV12:   s.ShowMediaYUV,
			showAYUV:   s.ShowMediaAYUV,
			rotated:    func() bool { return s.rotation.Load() != 0 },
			preferH264: preferH264,
		}, func(err error) {
			s.send(input{f: func(c *rfb.Client) error { return c.StopHighPerformance(err) }})
		}, func(kbps int) {
			if st := s.mediaStream(); st != nil {
				st.SetDecodeCap(kbps)
			}
		}, func() {
			if c := s.client.Load(); c != nil {
				c.LimitMediaFrameRate(true)
			}
		}, &s.n, opt.Logger, func() *media.Stats {
			if st := s.mediaStream(); st != nil {
				stats := st.Stats()
				return &stats
			}
			return nil
		})
		if f := hp.Offer.Flags; f != 0 && f&media.Flag60FPS == 0 {
			s.n.mediaFPS30.Store(true) // a reconnect keeping the lost session's limit
		}
		hp.OnUnit = s.video.push
		hp.OnFallback = s.mediaFallback
		// The stream's audio: on while High Performance is active, off
		// with an AudioOff option, as there is no AAC decoder off
		// Windows and the units would pile up for nothing.
		if !hp.AudioOff {
			s.hpAudio = newHPAudio(hp.AudioConfig, &s.muted, opt.Logger)
			hp.OnAudio = s.hpAudio.push
		}
		opt.HighPerformance = &hp
	}
	c, err := dial(opt, s)
	if errors.Is(err, rfb.ErrSessionSelectionDenied) && !opt.PlainRFB {
		// A Mac at its login window has no user session to hand over and
		// refuses the ARD selection. The standard 3.8 handshake works and
		// shows the login window, where the user can sign in.
		if opt.Logger != nil {
			opt.Logger.Info("rfb: the Mac refused ARD session selection; reconnecting as a plain RFB session")
		}
		opt.PlainRFB = true
		c, err = dial(opt, s)
	}
	if err != nil {
		if s.video != nil {
			s.video.close()
		}
		if s.hpAudio != nil {
			s.hpAudio.close()
		}
		return nil, err
	}
	s.client.Store(c)
	s.encrypted.Store(c.Encrypted())
	go s.writer()
	return s, nil
}

// SetBackground limits a High Performance session while its tab is not
// shown: two pictures a second and a lower decode cap. Off lifts them and
// asks for a keyframe. A Standard session ignores it; any goroutine.
func (s *Session) SetBackground(on bool) {
	s.background.Store(on)
	if s.video != nil {
		s.video.setBackground(on)
	}
}

// Background reports what SetBackground last said.
func (s *Session) Background() bool { return s.background.Load() }

// SetMuted silences the session's audio, Standard and High Performance,
// or gives it back. The audio keeps reading and dropping its samples, so
// nothing piles up and the devices stay open; any goroutine.
func (s *Session) SetMuted(on bool) { s.muted.Store(on) }

// Muted reports whether the audio is silenced.
func (s *Session) Muted() bool { return s.muted.Load() }

// mediaStream is the High Performance receiver. nil before the handshake
// ends, since the video pipe's callbacks run while the dial is still going.
func (s *Session) mediaStream() *media.Stream {
	if c := s.client.Load(); c != nil {
		return c.MediaStream()
	}
	return nil
}

// Run reads from the server until the connection ends: nil after Close,
// else the reason.
func (s *Session) Run() error {
	var err error
	if rc := s.rdpClient.Load(); rc != nil {
		err = rc.Run()
	} else if cc := s.compClient.Load(); cc != nil {
		err = cc.Run()
	} else {
		err = s.client.Load().Run()
	}
	s.Close()
	s.AudioEnd()
	s.closeCompanionAudio()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		err = s.err
	}
	return err
}

// Close ends the session; any goroutine.
func (s *Session) Close() {
	s.once.Do(func() {
		close(s.done)
		if c := s.client.Load(); c != nil {
			c.Close()
		}
		if rc := s.rdpClient.Load(); rc != nil {
			rc.Close()
		}
		if cc := s.compClient.Load(); cc != nil {
			cc.Close()
		}
		s.closeCompanionAudio()
		if s.video != nil {
			s.video.close()
		}
		if s.hpAudio != nil {
			s.hpAudio.close()
		}
	})
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	s.Close()
}

// Input, from the UI thread.

// input is one message for the writer. Pointer events are kept as data,
// so that a move can replace the move queued before it.
type input struct {
	ptr  bool
	move bool // same button mask as the pointer event before it
	mask uint16
	x, y int
	f    func(*rfb.Client) error
	rf   func(*rdp.Client) error
	cf   func(*companion.Client) error
}

// maxQueue is how many messages may wait for a stalled network before the
// session fails. Moves coalesce, so only presses, keys and the like count.
const maxQueue = 1024

// ErrStalled ends a session whose input cannot be sent.
var ErrStalled = errors.New("the network stalled: input could not be sent")

func (s *Session) send(in input) {
	s.mu.Lock()
	n := len(s.queue)
	// As TigerVNC's pointer rate limit: a move replaces the move before
	// it, never a press or release.
	if in.move && n > 0 && s.queue[n-1].move && s.queue[n-1].mask == in.mask {
		s.queue[n-1].x, s.queue[n-1].y = in.x, in.y
		s.mu.Unlock()
		return
	}
	full := n >= maxQueue
	if !full {
		s.queue = append(s.queue, in)
	}
	s.mu.Unlock()
	if full {
		s.fail(ErrStalled)
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Session) writer() {
	for {
		select {
		case <-s.wake:
		case <-s.done:
			return
		}
		for {
			// One at a time, so that what waits stays in the queue,
			// where moves coalesce.
			s.mu.Lock()
			if len(s.queue) == 0 {
				s.queue = nil
				s.mu.Unlock()
				break
			}
			in := s.queue[0]
			s.queue[0] = input{}
			s.queue = s.queue[1:]
			s.mu.Unlock()
			var err error
			if rc := s.rdpClient.Load(); rc != nil {
				if in.ptr {
					err = rc.PointerEvent(in.mask, in.x, in.y)
				} else if in.rf != nil {
					err = in.rf(rc)
				}
				if err == nil {
					err = rc.Flush()
				}
			} else if cc := s.compClient.Load(); cc != nil {
				if in.ptr {
					err = s.sendCompanionPointer(cc, in.mask, in.x, in.y)
				} else if in.cf != nil {
					err = in.cf(cc)
				}
			} else {
				c := s.client.Load()
				if in.ptr {
					err = c.PointerEvent(in.mask, in.x, in.y)
				} else if in.f != nil {
					err = in.f(c)
				}
				if err == nil {
					err = c.Flush() // a stalled link keeps the rest here
				}
			}
			if err != nil {
				s.fail(err)
				return
			}
		}
	}
}

// Key sends a key press or release: code is the RFB key code
// (keymap.Event.Code), used where the server takes QEMU key events.
func (s *Session) Key(code, keysym uint32, down bool) {
	if s.rdpClient.Load() != nil {
		s.send(input{rf: func(c *rdp.Client) error { return c.KeyEventCode(code, keysym, down) }})
		return
	}
	if s.compClient.Load() != nil {
		s.send(input{cf: func(c *companion.Client) error {
			return c.KeyEvent(companion.KeyEvent{KeySym: keysym, ScanCode: code, Down: down})
		}})
		return
	}
	s.send(input{f: func(c *rfb.Client) error { return c.KeyEventCode(code, keysym, down) }})
}

// Wheel sends a native scroll wheel delta (in 1/120th-notch units) when backed
// by a protocol that supports native wheel events (pure-Go RDP or MDP). Returns
// false if the caller should fall back to RFB wheel button clicks.
func (s *Session) Wheel(vertical, horizontal, x, y int) bool {
	if s.rdpClient.Load() != nil {
		if deg := int(s.rotation.Load()); deg != 0 {
			x, y = unrotatePoint(x, y, s.w, s.h, deg)
		}
		s.send(input{rf: func(c *rdp.Client) error { return c.WheelEvent(vertical, horizontal, x, y) }})
		return true
	}
	if s.compClient.Load() != nil {
		// 120 units per standard mouse wheel notch -> ~30px per notch.
		dy := float32(vertical) / 4.0
		dx := float32(horizontal) / 4.0
		s.send(input{cf: func(c *companion.Client) error {
			return c.ScrollEvent(companion.ScrollEvent{DX: dx, DY: dy})
		}})
		return true
	}
	return false
}

// Pointer sends the button mask (1 left, 2 middle, 4 right, 8/16 wheel
// up/down, 32/64 wheel left/right) at framebuffer pixel x, y.
func (s *Session) Pointer(mask uint16, x, y int) {
	if deg := int(s.rotation.Load()); deg != 0 {
		x, y = unrotatePoint(x, y, s.w, s.h, deg)
	}
	move := mask == s.ptrMask
	s.ptrMask = mask
	s.send(input{ptr: true, move: move, mask: mask, x: x, y: y})
}

// AppleWheelAvailable reports whether the session's server takes the
// Apple wheel event of AppleWheel.
func (s *Session) AppleWheelAvailable() bool {
	c := s.client.Load()
	return c != nil && c.AppleWheelAvailable()
}

// AppleWheelPoints queues one two-axis scroll at the pointer's position.
func (s *Session) AppleWheelPoints(dx, dy, x, y int) {
	if deg := int(s.rotation.Load()); deg != 0 {
		x, y = unrotatePoint(x, y, s.w, s.h, deg)
	}
	s.send(input{f: func(c *rfb.Client) error {
		return c.AppleWheelPoints(dx, dy, x, y)
	}})
}

// AppleWheel tells the Mac a native wheel event of lines at pixel x, y;
// positive lines scroll up. True when the session is to a Mac that takes
// the event, false to fall back to Pointer's wheel bits.
func (s *Session) AppleWheel(lines float64, x, y int) bool {
	if deg := int(s.rotation.Load()); deg != 0 {
		x, y = unrotatePoint(x, y, s.w, s.h, deg)
	}
	s.send(input{f: func(c *rfb.Client) error {
		if !c.AppleWheelAvailable() {
			return ErrNoAppleWheel
		}
		return c.AppleWheel(lines, x, y)
	}})
	return true
}

// AppleScrollPhase sends the Mac a scroll of lines under the gesture
// phase (1 began, 2 changed, 4 ended): the continuous wheel event plus
// the gesture event, as the Mac's own trackpad path pairs them.
func (s *Session) AppleScrollPhase(lines float64, phase uint32, x, y int) bool {
	if deg := int(s.rotation.Load()); deg != 0 {
		x, y = unrotatePoint(x, y, s.w, s.h, deg)
	}
	s.send(input{f: func(c *rfb.Client) error {
		if !c.AppleWheelAvailable() {
			return ErrNoAppleWheel
		}
		return c.AppleScrollPhase(lines, phase, x, y)
	}})
	return true
}

// ErrNoAppleWheel is what AppleWheel's queued callback reports when the
// server never advertised the event; the session then falls back to the
// paced wheel bits.
var ErrNoAppleWheel = rfb.ErrNoAppleWheel

// SetDesktopSize asks the server for a desktop of w×h pixels: a Mac that
// takes SetDisplayConfiguration for a virtual display of that many pixels
// at density (1 or 2) pixels a point, any other server for one screen
// keeping its id and flags. One that cannot is told OnResizeRefused.
func (s *Session) SetDesktopSize(w, h, density int) {
	if s.rdpClient.Load() != nil {
		scale := s.rdpScale
		if scale <= 0 {
			scale = max(100, density*100)
		}
		s.send(input{rf: func(c *rdp.Client) error {
			err := c.SetDesktopSize(w, h, scale)
			if errors.Is(err, rdp.ErrNoDynamicResize) {
				s.refused()
				return nil
			}
			return err
		}})
		return
	}
	if s.compClient.Load() != nil {
		if !s.DisplayConfigurationAvailable() {
			s.refused()
			return
		}
		if density <= 0 {
			density = 1
		}
		lw := uint16(min(max(w/density, 1), 65535))
		lh := uint16(min(max(h/density, 1), 65535))
		scaleMilli := uint16(min(max(density*1000, 1000), 65535))
		fps := uint16(s.compFPS.Load())
		if fps == 0 {
			fps = 120
		}
		s.send(input{cf: func(c *companion.Client) error {
			return c.ConfigureDisplay(companion.ConfigureDisplay{
				LogicalW:   lw,
				LogicalH:   lh,
				ScaleMilli: scaleMilli,
				RefreshHz:  fps,
			})
		}})
		return
	}
	s.send(input{f: func(c *rfb.Client) error {
		err := c.SetDisplayConfiguration(w/density, h/density, density)
		if errors.Is(err, rfb.ErrNoDisplayConfiguration) {
			err = c.SetDesktopSize(w, h)
		}
		if errors.Is(err, rfb.ErrNoSetDesktopSize) {
			s.refused()
			return nil
		}
		return err
	}})
}

func (s *Session) refused() {
	s.post(func() {
		if s.OnResizeRefused != nil {
			s.OnResizeRefused()
		}
	})
}

// DisplayConfigurationAvailable reports whether SetDesktopSize asks a Mac
// for a virtual display, which OnDisplayLaid then answers.
func (s *Session) DisplayConfigurationAvailable() bool {
	if s.compClient.Load() != nil {
		return companion.Caps(s.compCaps.Load())&companion.CapVirtualDisplay != 0
	}
	c := s.client.Load()
	return c != nil && c.DisplayConfigurationAvailable()
}

// DisplayLaid is rfb.DisplayLaidHandler, on Run's goroutine.
func (s *Session) DisplayLaid(w, h int) {
	if s.OnDisplayLaid != nil {
		s.OnDisplayLaid(w, h)
	}
}

// DesktopSizeFailed is rfb.DesktopSizeHandler.
func (s *Session) DesktopSizeFailed(int) { s.refused() }

// SendClipboard announces local clipboard text unless it is what was
// last exchanged.
func (s *Session) SendClipboard(text string) {
	if text == s.clip {
		return
	}
	s.clip = text
	if s.rdpClient.Load() != nil {
		s.send(input{rf: func(c *rdp.Client) error { return c.ClipboardText(text) }})
		return
	}
	if s.compClient.Load() != nil {
		s.send(input{cf: func(c *companion.Client) error { return c.SendClipboard(text) }})
		return
	}
	s.send(input{f: func(c *rfb.Client) error { return c.ClipboardText(text) }})
}

// FileCopyAvailable reports whether the session can carry files: an ARD
// server with encryption up.
func (s *Session) FileCopyAvailable() bool {
	c := s.client.Load()
	return c != nil && c.FileCopyAvailable()
}

// RequestClipboard fetches the server's clipboard text, which then comes
// through OnClipboard, if the server announced text that has not come
// yet; else it does nothing.
func (s *Session) RequestClipboard() {
	if s.rdpClient.Load() != nil || s.compClient.Load() != nil {
		return // RDP cliprdr and Mac Companion push clipboard text automatically
	}
	s.send(input{f: func(c *rfb.Client) error { return c.RequestClipboard() }})
}

// HighPerformance says the session negotiates ARD High Performance,
// whether or not it fell back.
func (s *Session) HighPerformance() bool {
	c := s.client.Load()
	return c != nil && c.HighPerformance()
}

// RetryHighPerformance asks the Mac for the media stream again after a
// fallback.
func (s *Session) RetryHighPerformance() {
	s.mediaOff.Store(false)
	s.send(input{f: func(c *rfb.Client) error {
		if err := c.RetryHighPerformance(); err != nil && !errors.Is(err, rfb.ErrNoHighPerformance) {
			return err
		}
		return nil
	}})
}

// PreferH264 switches High Performance offers to H.264 4:2:0 only and
// renegotiates the media stream.
func (s *Session) PreferH264() {
	s.mediaOff.Store(false)
	s.send(input{f: func(c *rfb.Client) error {
		if err := c.PreferH264(); err != nil && !errors.Is(err, rfb.ErrNoHighPerformance) {
			return err
		}
		return nil
	}})
}

// Size is the framebuffer size the picture shown stands for, in which
// pointer positions are; UI thread.
func (s *Session) Size() (w, h int) { return s.w, s.h }

// SetFramePoster configures separate UI posting callbacks for steady-state
// frame updates: frame posts canvas-only repaints (falling back to the default
// poster when nil), and state is called on the UI thread when frame dimensions,
// Media, or MediaDecoder change so surrounding UI chrome can update.
func (s *Session) SetFramePoster(frame func(func()), state func()) {
	s.posterMu.Lock()
	s.postFrame = frame
	s.onUIStateChange = state
	s.posterMu.Unlock()
}

func (s *Session) framePoster() func(func()) {
	s.posterMu.RLock()
	fn := s.postFrame
	s.posterMu.RUnlock()
	if fn != nil {
		return fn
	}
	return s.post
}

func (s *Session) notifyUIStateChange(prevW, prevH int, prevMedia string, prevDec mf.Info) {
	if s.w == prevW && s.h == prevH && s.Media == prevMedia && infoEqual(s.MediaDecoder, prevDec) {
		return
	}
	s.posterMu.RLock()
	fn := s.onUIStateChange
	s.posterMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func infoEqual(a, b mf.Info) bool {
	return a.Name == b.Name && a.Output == b.Output && a.GPU == b.GPU && a.Fallback == b.Fallback && slices.Equal(a.Outputs, b.Outputs)
}

// updateVideo, updateDirty, and updateBitmap default to *ui.Bitmap methods;
// tests replace them to inspect payloads and exercise platform paths on any OS.
var (
	updateVideo  = (*ui.Bitmap).UpdateVideo
	updateDirty  = (*ui.Bitmap).UpdateDirty
	updateBitmap = (*ui.Bitmap).Update
)

func yuvMatrix(bt709 bool) ui.YUVMatrix {
	if bt709 {
		return ui.BT709
	}
	return ui.BT601
}

// keepMediaBuf retains buf on the UI thread for Snapshot and rotation,
// releasing the previously retained pixel buffer if any.
func (s *Session) keepMediaBuf(buf mf.PixelBuffer) {
	if s.lastMediaBuf.Ref != 0 {
		releasePixelBuffer(s.lastMediaBuf.Ref)
	}
	s.lastMediaBuf = buf
}

// ShowMedia hands a decoded picture to the UI through the free token,
// dropping it while the UI has not shown the last; the decoder's goroutine.
func (s *Session) ShowMedia(img *image.RGBA, mode string, dec mf.Info) {
	s.showMedia(img, mode, dec)
}

func (s *Session) showMedia(img *image.RGBA, mode string, dec mf.Info) bool {
	if s.mediaOff.Load() {
		return false
	}
	select {
	case <-s.free:
	default:
		return false
	}
	s.mediaShown.Store(true)
	s.n.mediaShown.Add(1)
	s.framePoster()(func() {
		if s.OnFrame != nil {
			s.OnFrame(img, []image.Rectangle{img.Rect})
			s.Media, s.MediaDecoder = mode, dec
			s.free <- struct{}{}
			return
		}
		prevW, prevH, prevMedia, prevDec := s.w, s.h, s.Media, s.MediaDecoder
		s.present(img) // also sets the shown size, rotated or not
		s.Media, s.MediaDecoder = mode, dec
		s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
		s.free <- struct{}{}
	})
	return true
}

// ShowMediaBuffer hands a VideoToolbox pixel buffer to the UI through the free
// token for zero-copy GPU presentation, keeping buf retained as lastMediaBuf
// for Snapshot and rotation until the next frame or ReleaseVideo, or releasing
// buf.Ref immediately if dropped.
func (s *Session) ShowMediaBuffer(buf mf.PixelBuffer, mode string, dec mf.Info) {
	if buf.Ref == 0 || buf.Width <= 0 || buf.Height <= 0 || s.mediaOff.Load() {
		if buf.Ref != 0 {
			releasePixelBuffer(buf.Ref)
		}
		return
	}
	select {
	case <-s.free:
	default:
		releasePixelBuffer(buf.Ref)
		return
	}
	s.mediaShown.Store(true)
	s.n.mediaShown.Add(1)
	s.framePoster()(func() {
		if s.videoGone {
			releasePixelBuffer(buf.Ref)
			s.free <- struct{}{}
			return
		}
		prevW, prevH, prevMedia, prevDec := s.w, s.h, s.Media, s.MediaDecoder
		if s.rotation.Load() != 0 {
			rgba := pixelBufferToRGBA(buf)
			releasePixelBuffer(buf.Ref)
			if rgba != nil {
				s.present(rgba)
				s.Media, s.MediaDecoder = mode, dec
				s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
			}
			s.free <- struct{}{}
			return
		}
		if s.Screen == nil {
			s.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		}
		updateVideo(s.Screen, &ui.VideoUpdate{
			Mode:      ui.VideoYUV420,
			Width:     buf.Width,
			Height:    buf.Height,
			Main:      ui.VideoPicture{PixelBuffer: buf.Ref, Width: buf.Width, Height: buf.Height},
			Matrix:    yuvMatrix(buf.BT709),
			FullRange: buf.FullRange,
		})
		s.keepMediaBuf(buf)
		s.keepVideo(nil)
		s.videoOn = false
		s.fbShown = false
		s.lastMediaNV12 = nil
		s.lastMediaAYUV = nil
		s.lastMediaShared = mf.SharedFrame{}
		s.Shown, s.lastSrc = nil, nil
		s.w, s.h = buf.Width, buf.Height
		s.Media, s.MediaDecoder = mode, dec
		s.Presented++
		s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
		s.free <- struct{}{}
	})
}

// ShowMediaYUV hands a 4:2:0 NV12 picture to the UI through the free token for
// GPU UpdateYUV presentation, returning whether the frame was accepted so the
// caller only advances its NV12 ring when accepted.
func (s *Session) ShowMediaYUV(nv *mf.NV12, mode string, dec mf.Info) bool {
	if nv == nil || nv.Width <= 0 || nv.Height <= 0 || s.mediaOff.Load() {
		return false
	}
	select {
	case <-s.free:
	default:
		return false
	}
	s.mediaShown.Store(true)
	s.n.mediaShown.Add(1)
	s.framePoster()(func() {
		prevW, prevH, prevMedia, prevDec := s.w, s.h, s.Media, s.MediaDecoder
		if s.rotation.Load() != 0 {
			if rgba := nv.ToRGBA(nil); rgba != nil {
				s.present(rgba)
				s.Media, s.MediaDecoder = mode, dec
				s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
			}
			s.free <- struct{}{}
			return
		}
		if s.Screen == nil {
			s.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		}
		s.Screen.UpdateYUV(&ui.YUVImage{
			Format:    ui.NV12,
			Width:     nv.Width,
			Height:    nv.Height,
			Planes:    [3][]byte{nv.Y, nv.UV},
			Strides:   [3]int{nv.YStride, nv.UVStride},
			Matrix:    yuvMatrix(nv.BT709),
			FullRange: nv.FullRange,
		})
		s.keepVideo(nil)
		s.keepMediaBuf(mf.PixelBuffer{})
		s.videoOn = false
		s.fbShown = false
		s.Shown, s.lastSrc = nil, nil
		s.lastMediaNV12 = nv
		s.lastMediaAYUV = nil
		s.lastMediaShared = mf.SharedFrame{}
		s.w, s.h = nv.Width, nv.Height
		s.Media, s.MediaDecoder = mode, dec
		s.Presented++
		s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
		s.free <- struct{}{}
	})
	return true
}

// ShowMediaAYUV hands a packed 4:4:4 AYUV picture to the UI through the free
// token for GPU UpdateVideo (VideoAYUV444) presentation, returning whether the
// frame was accepted so the caller only advances its AYUV ring when accepted.
func (s *Session) ShowMediaAYUV(ay *mf.AYUV, mode string, dec mf.Info) bool {
	if ay == nil || ay.Width <= 0 || ay.Height <= 0 || ay.Stride < 4*ay.Width || len(ay.Pix) < (ay.Height-1)*ay.Stride+4*ay.Width || s.mediaOff.Load() {
		return false
	}
	select {
	case <-s.free:
	default:
		return false
	}
	s.mediaShown.Store(true)
	s.n.mediaShown.Add(1)
	s.framePoster()(func() {
		prevW, prevH, prevMedia, prevDec := s.w, s.h, s.Media, s.MediaDecoder
		if s.rotation.Load() != 0 {
			if rgba := ay.ToRGBA(nil); rgba != nil {
				s.present(rgba)
				s.Media, s.MediaDecoder = mode, dec
				s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
			}
			s.free <- struct{}{}
			return
		}
		if s.Screen == nil {
			s.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		}
		updateVideo(s.Screen, &ui.VideoUpdate{
			Mode:   ui.VideoAYUV444,
			Width:  ay.Width,
			Height: ay.Height,
			Main: ui.VideoPicture{
				Planes: &ui.YUVImage{
					Format:  ui.AYUV,
					Width:   ay.Width,
					Height:  ay.Height,
					Planes:  [3][]byte{ay.Pix},
					Strides: [3]int{ay.Stride},
				},
			},
			Matrix:    yuvMatrix(ay.BT709),
			FullRange: ay.FullRange,
		})
		s.keepVideo(nil)
		s.keepMediaBuf(mf.PixelBuffer{})
		s.videoOn = false
		s.fbShown = false
		s.Shown, s.lastSrc = nil, nil
		s.lastMediaNV12 = nil
		s.lastMediaShared = mf.SharedFrame{}
		s.lastMediaAYUV = ay
		s.w, s.h = ay.Width, ay.Height
		s.Media, s.MediaDecoder = mode, dec
		s.Presented++
		s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
		s.free <- struct{}{}
	})
	return true
}

// ShowMediaShared hands a Windows DXGI NT shared texture handle to the UI
// through the free token for zero-copy D3D11 GPU presentation.
func (s *Session) ShowMediaShared(f mf.SharedFrame, mode string, dec mf.Info) bool {
	if f.Handle == 0 || f.Width <= 0 || f.Height <= 0 || s.mediaOff.Load() {
		return false
	}
	select {
	case <-s.free:
	default:
		return false
	}
	s.mediaShown.Store(true)
	s.n.mediaShown.Add(1)
	s.framePoster()(func() {
		if s.videoGone {
			s.free <- struct{}{}
			return
		}
		prevW, prevH, prevMedia, prevDec := s.w, s.h, s.Media, s.MediaDecoder
		if s.rotation.Load() != 0 {
			// Shared textures live on the GPU with no CPU pixel copy; keep the
			// existing frame until the next rotated RGBA frame arrives.
			s.free <- struct{}{}
			return
		}
		if s.Screen == nil {
			s.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		}
		vm := ui.VideoYUV420
		if f.Format == "AYUV" {
			vm = ui.VideoAYUV444
		}
		tw, th := f.TexWidth, f.TexHeight
		if tw <= 0 {
			tw = f.Width
		}
		if th <= 0 {
			th = f.Height
		}
		updateVideo(s.Screen, &ui.VideoUpdate{
			Mode:   vm,
			Width:  f.Width,
			Height: f.Height,
			Main: ui.VideoPicture{
				SharedHandle: f.Handle,
				SharedID:     f.ID,
				Width:        tw,
				Height:       th,
			},
			Matrix:    yuvMatrix(f.BT709),
			FullRange: f.FullRange,
		})
		s.keepVideo(nil)
		s.keepMediaBuf(mf.PixelBuffer{})
		s.videoOn = false
		s.fbShown = false
		s.Shown, s.lastSrc = nil, nil
		s.lastMediaNV12 = nil
		s.lastMediaAYUV = nil
		s.lastMediaShared = f
		s.w, s.h = f.Width, f.Height
		s.Media, s.MediaDecoder = mode, dec
		s.Presented++
		s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
		s.free <- struct{}{}
	})
	return true
}

// mediaFallback is rfb.HighPerformance.OnFallback: the framebuffer's
// pictures again, which the full update asked for brings.
func (s *Session) mediaFallback(err error) {
	s.mediaOff.Store(true)
	s.mediaShown.Store(false)
	s.post(func() {
		s.Media = ""
		s.fbShown = false
		if s.OnMediaFallback != nil {
			s.OnMediaFallback(err)
		}
	})
}

// SecurityType is the negotiated security type; see rfb.Client.
func (s *Session) SecurityType() uint32 {
	if c := s.client.Load(); c != nil {
		return c.SecurityType()
	}
	return 0
}

// Encrypted reports whether the stream is encrypted, as last seen by the
// read loop; it never waits for the network.
func (s *Session) Encrypted() bool { return s.encrypted.Load() }

// rfb.Handler, on Run's goroutine.

func (s *Session) Resize(w, h int) {
	s.resized = true
	s.fbStale, s.fbSource = false, nil
	s.fbSize.Store(int64(w)<<32 | int64(h))
	if s.imgs[0] != nil || s.imgs[1] != nil {
		s.cover = cover{on: true, at: time.Now()}
	}
}

// SyncFramebuffer implements rfb.FrameSyncHandler: materializes the swapped
// framebuffer from the last complete frame before CopyRect or resize reads it.
func (s *Session) SyncFramebuffer(fb *image.RGBA) {
	if !s.fbStale || s.fbSource == nil || s.fbSource.Rect != fb.Rect {
		s.fbStale, s.fbSource = false, nil
		return
	}
	copy(fb.Pix, s.fbSource.Pix)
	s.fbStale, s.fbSource = false, nil
}

// cover is how much of the framebuffer the updates since a resize drew:
// until they have drawn all of it, the frame before the resize stays up,
// scaled, instead of the new size's black.
type cover struct {
	on   bool
	at   time.Time
	box  image.Rectangle
	area int
}

// coverWait is the longest the frame before a resize stays up.
const coverWait = 2 * time.Second

// waits says the new framebuffer fb is not drawn yet.
func (c *cover) waits(fb image.Rectangle) bool {
	if !c.on {
		return false
	}
	// Limitation: rectangles drawn twice count twice, so a partly drawn
	// framebuffer may show early; servers repaint all of it after a resize.
	if c.box == fb && c.area >= fb.Dx()*fb.Dy() || time.Since(c.at) > coverWait {
		c.on = false
	}
	return c.on
}

func (s *Session) Updated(r image.Rectangle) {
	if s.cover.on {
		s.cover.box = s.cover.box.Union(r)
		s.cover.area += r.Dx() * r.Dy()
	}
	if len(s.dirty) >= 64 {
		u := r
		for _, d := range s.dirty {
			u = u.Union(d)
		}
		s.dirty = append(s.dirty[:0], u)
		return
	}
	s.dirty = append(s.dirty, r)
}

// isFullCover reports whether dirty covers every pixel of full without relying
// on previous framebuffer contents. Pairwise-disjoint rectangles inside full
// whose areas sum to full's area provably partition full.
func isFullCover(dirty []image.Rectangle, full image.Rectangle) bool {
	if len(dirty) == 0 || full.Empty() {
		return false
	}
	if len(dirty) == 1 {
		return dirty[0] == full
	}
	want := full.Dx() * full.Dy()
	area := 0
	for i, r := range dirty {
		if r.Empty() || !r.In(full) {
			return false
		}
		area += r.Dx() * r.Dy()
		if area > want {
			return false
		}
		for j := 0; j < i; j++ {
			if r.Overlaps(dirty[j]) {
				return false
			}
		}
	}
	return area == want
}

func (s *Session) UpdateDone() {
	s.n.updates.Add(1)
	var fb *image.RGBA
	var rfbClient *rfb.Client
	if rc := s.rdpClient.Load(); rc != nil {
		s.n.bytes.Store(rc.BytesReceived())
		s.n.decodeNs.Store(rc.DecodeNs())
		fb = rc.Framebuffer()
	} else {
		rfbClient = s.client.Load()
		// ARD session encryption starts after the handshake.
		if enc := rfbClient.Encrypted(); s.encrypted.Swap(enc) != enc {
			s.post(func() {
				if s.OnEncrypted != nil {
					s.OnEncrypted(enc)
				}
			})
		}
		fb = rfbClient.Framebuffer()
	}
	if fb == nil {
		s.dirty, s.resized = s.dirty[:0], false
		return
	}
	if s.OnFrame != nil {
		s.OnFrame(fb, s.dirty)
		s.dirty, s.resized = s.dirty[:0], false
		return
	}
	if s.mediaShown.Load() {
		// The stream draws the picture; the framebuffer has no pixels.
		s.dirty, s.resized = s.dirty[:0], false
		return
	}
	if len(s.dirty) == 0 && !s.resized || s.cover.waits(fb.Rect) {
		return
	}
	select {
	case <-s.free:
	case <-s.done:
		return
	}
	b := s.back
	img := s.imgs[b]
	if rfbClient != nil && isFullCover(s.dirty, fb.Rect) {
		// O(1) triple-buffer pointer swap: c.fb was completely overwritten by
		// this update, so hand it directly to the UI and recycle imgs[b] as
		// the next decode target with zero pixels copied.
		if img == nil || img.Rect != fb.Rect {
			img = image.NewRGBA(fb.Rect)
		}
		shown := rfbClient.SwapFramebuffer(img)
		s.imgs[b] = shown
		s.fbStale, s.fbSource = true, shown
		s.pending[b] = s.pending[b][:0]
		s.pending[b^1] = append(s.pending[b^1][:0], fb.Rect)
		s.dirty, s.resized = s.dirty[:0], false
		s.back ^= 1
		s.postPresent(shown, nil)
		return
	}
	if rfbClient != nil && s.fbStale && s.fbSource != nil && s.fbSource.Rect == fb.Rect {
		if img == nil || img.Rect != fb.Rect {
			img = image.NewRGBA(fb.Rect)
			s.imgs[b] = img
		}
		copy(img.Pix, s.fbSource.Pix)
		for _, r := range s.dirty {
			CopyRect(img, fb, r)
		}
		copy(fb.Pix, img.Pix)
		if s.imgs[b^1] == s.fbSource {
			s.pending[b^1] = append(s.pending[b^1][:0], s.dirty...)
		} else {
			s.pending[b^1] = append(s.pending[b^1][:0], fb.Rect)
		}
		var rects []image.Rectangle
		if !s.resized && len(s.dirty) > 0 && !isFullCover(s.dirty, fb.Rect) {
			s.frameDirty = append(s.frameDirty[:0], s.dirty...)
			rects = s.frameDirty
		}
		s.fbStale, s.fbSource = false, nil
		s.pending[b] = s.pending[b][:0]
		s.dirty, s.resized = s.dirty[:0], false
		s.back ^= 1
		s.postPresent(img, rects)
		return
	}
	s.fbStale, s.fbSource = false, nil
	for i := range s.pending {
		s.pending[i] = append(s.pending[i], s.dirty...)
	}
	resized := s.resized || img == nil || img.Rect != fb.Rect
	var rects []image.Rectangle
	if !resized && len(s.dirty) > 0 && !isFullCover(s.dirty, fb.Rect) {
		s.frameDirty = append(s.frameDirty[:0], s.dirty...)
		rects = s.frameDirty
	}
	s.dirty, s.resized = s.dirty[:0], false
	if img == nil || img.Rect != fb.Rect {
		img = image.NewRGBA(fb.Rect)
		copy(img.Pix, fb.Pix)
		s.imgs[b] = img
	} else {
		for _, r := range s.pending[b] {
			CopyRect(img, fb, r)
		}
	}
	s.pending[b] = s.pending[b][:0]
	s.back ^= 1
	s.postPresent(img, rects)
}

func (s *Session) postPresent(img *image.RGBA, rects []image.Rectangle) {
	s.framePoster()(func() {
		prevW, prevH, prevMedia, prevDec := s.w, s.h, s.Media, s.MediaDecoder
		if len(rects) > 0 {
			s.presentDirty(img, rects)
		} else {
			s.present(img)
		}
		s.fbShown = true
		s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
		// The image shown until now is free.
		s.free <- struct{}{}
	})
}

// CopyRect copies rectangle r (clipped to dst.Rect and src.Rect) from src into dst.
func CopyRect(dst, src *image.RGBA, r image.Rectangle) {
	r = r.Intersect(dst.Rect).Intersect(src.Rect)
	if r.Empty() {
		return
	}
	if r.Min.X == dst.Rect.Min.X && r.Max.X == dst.Rect.Max.X &&
		r.Min.X == src.Rect.Min.X && r.Max.X == src.Rect.Max.X &&
		dst.Stride == src.Stride {
		do := dst.PixOffset(r.Min.X, r.Min.Y)
		so := src.PixOffset(r.Min.X, r.Min.Y)
		copy(dst.Pix[do:do+r.Dy()*dst.Stride], src.Pix[so:so+r.Dy()*src.Stride])
		return
	}
	n := 4 * r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		do := dst.PixOffset(r.Min.X, y)
		so := src.PixOffset(r.Min.X, y)
		copy(dst.Pix[do:do+n], src.Pix[so:so+n])
	}
}

func (s *Session) Cursor(img *image.RGBA, hotspot image.Point) {
	if s.OnFrame != nil {
		return
	}
	if blank(img) {
		// As TigerVNC with AlwaysCursor: a dot, so that the pointer
		// does not vanish.
		img, hotspot = dotCursor(), image.Pt(2, 2)
	}
	s.post(func() {
		if deg := int(s.rotation.Load()); deg != 0 {
			sw, sh := img.Rect.Dx(), img.Rect.Dy()
			var dx, dy int
			switch deg {
			case 90:
				dx, dy = sh-1-hotspot.Y, hotspot.X
			case 180:
				dx, dy = sw-1-hotspot.X, sh-1-hotspot.Y
			case 270:
				dx, dy = hotspot.Y, sw-1-hotspot.X
			}
			img, hotspot = rotateImage(nil, img, deg), image.Pt(dx, dy)
		}
		s.CursorImage, s.Hotspot = ui.NewBitmap(img), hotspot
	})
}

func blank(img *image.RGBA) bool {
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0 {
			return false
		}
	}
	return true
}

// dotCursor is TigerVNC's dotcursor_xpm: black 3×3 in a white frame.
func dotCursor() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 5, 5))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	for y := 1; y < 4; y++ {
		for x := 1; x < 4; x++ {
			o := img.PixOffset(x, y)
			copy(img.Pix[o:o+3], []byte{0, 0, 0})
		}
	}
	return img
}

func (s *Session) Bell() {
	s.post(func() {
		if s.OnBell != nil {
			s.OnBell()
		}
	})
}

// LEDState is rfb.LEDHandler.
func (s *Session) LEDState(state uint32) {
	s.post(func() {
		if s.OnLED != nil {
			s.OnLED(state)
		}
	})
}

func (s *Session) Clipboard(text string) {
	s.post(func() {
		s.clip = text
		if s.OnClipboard != nil {
			s.OnClipboard(text)
		}
	})
}

// ClipboardAnnounced is rfb.ClipboardAnnouncer, which makes rfb leave
// the server's extended clipboard there until RequestClipboard.
func (s *Session) ClipboardAnnounced(bool) {}

func (s *Session) Name(name string) {
	s.post(func() {
		if s.OnName != nil {
			s.OnName(name)
		}
	})
}

// Fit returns where an image of w×h pixels shows in a box of bw×bh,
// scaled to fit and centered, as ui.Contain fits it.
func Fit(bw, bh float32, w, h int) ui.Rect {
	if w <= 0 || h <= 0 {
		return ui.Rect{}
	}
	s := min(bw/float32(w), bh/float32(h))
	fw, fh := s*float32(w), s*float32(h)
	return ui.Rect{X: (bw - fw) / 2, Y: (bh - fh) / 2, W: fw, H: fh}
}

// ToFramebuffer maps point x, y of the box to the pixel of the w×h image
// fitted at fit, clamped to the image.
func ToFramebuffer(x, y float32, fit ui.Rect, w, h int) (int, int) {
	if fit.W <= 0 || fit.H <= 0 {
		return 0, 0
	}
	fx := int((x - fit.X) * float32(w) / fit.W)
	fy := int((y - fit.Y) * float32(h) / fit.H)
	return min(max(fx, 0), w-1), min(max(fy, 0), h-1)
}

// Place returns where the w×h image shows: scaling "Fit" fits it in the
// box of bw×bh, centered; "1:1" shows a framebuffer pixel on each device
// pixel (scale is device pixels per DIP) and "Zoom" zoom percent of
// that, from the top-left corner of a box that big, which scrolls.
func Place(scaling string, zoom int, scale, bw, bh float32, w, h int) ui.Rect {
	if scaling == "Fit" || scaling == "" {
		return Fit(bw, bh, w, h)
	}
	if scale <= 0 {
		scale = 1
	}
	k := 1 / scale
	if scaling == "Zoom" {
		k *= float32(zoom) / 100
	}
	return ui.Rect{W: k * float32(w), H: k * float32(h)}
}

// ReconnectDelay is the wait before reconnect attempt n (from 0) after an
// unexpected disconnect: 1 s, doubling up to 30 s; false after 8 tries.
func ReconnectDelay(attempt int) (time.Duration, bool) {
	if attempt < 0 || attempt >= ReconnectAttempts {
		return 0, false
	}
	return min(time.Second<<attempt, 30*time.Second), true
}

// ReconnectAttempts is how often a lost session is retried.
const ReconnectAttempts = 8

// H264Decoder describes the decoder of the last H.264 (encoding 50)
// rectangle; any goroutine. Zero before one, or without the encoding.
func (s *Session) H264Decoder() mf.Info {
	if s.h264 == nil {
		return mf.Info{}
	}
	return s.h264.Info()
}

// SetRotation turns the shown picture clockwise by deg (0, 90, 180 or
// 270), mapping the pointer back; the framebuffer itself is untouched.
func (s *Session) SetRotation(deg int) {
	deg = ((deg % 360) + 360) % 360
	if deg%90 != 0 {
		return
	}
	s.rotation.Store(int32(deg))
	s.post(func() {
		if s.lastSrc != nil {
			s.present(s.lastSrc)
		} else if s.lastVideo != nil {
			s.presentVideo(nil, s.lastVideo.Retain())
		} else if s.lastMediaNV12 != nil && deg != 0 {
			if rgba := s.lastMediaNV12.ToRGBA(nil); rgba != nil {
				s.present(rgba)
			}
		} else if s.lastMediaAYUV != nil && deg != 0 {
			if rgba := s.lastMediaAYUV.ToRGBA(nil); rgba != nil {
				s.present(rgba)
			}
		} else if s.lastMediaBuf.Ref != 0 && deg != 0 {
			if rgba := pixelBufferToRGBA(s.lastMediaBuf); rgba != nil {
				s.present(rgba)
			}
		} else if s.lastMediaShared.Handle != 0 && deg != 0 {
			s.requestMediaKeyframe()
		}
	})
}

func (s *Session) requestMediaKeyframe() {
	if s.video != nil && s.video.keyframe != nil {
		s.video.keyframe()
		return
	}
	if st := s.mediaStream(); st != nil {
		st.RequestKeyframe()
	}
}

// presentDirty uploads only rects of img when Screen already displays an
// unrotated RGBA framebuffer of the same dimensions, falling back to full
// present otherwise. UI thread only.
func (s *Session) presentDirty(img *image.RGBA, rects []image.Rectangle) {
	if len(rects) == 0 || s.rotation.Load() != 0 || s.Screen == nil ||
		s.Shown == nil || !s.fbShown || s.w != img.Rect.Dx() || s.h != img.Rect.Dy() || s.videoOn {
		s.present(img)
		return
	}
	s.lastSrc, s.videoOn, s.lastMediaNV12, s.lastMediaAYUV = img, false, nil, nil
	s.lastMediaShared = mf.SharedFrame{}
	s.keepVideo(nil)
	s.keepMediaBuf(mf.PixelBuffer{})
	s.Presented++
	updateDirty(s.Screen, img, rects)
	s.Shown, s.w, s.h = img, img.Rect.Dx(), img.Rect.Dy()
}

// present uploads img to the UI, rotated as set. UI thread only.
func (s *Session) present(img *image.RGBA) {
	s.lastSrc, s.videoOn, s.fbShown, s.lastMediaNV12, s.lastMediaAYUV = img, false, false, nil, nil
	s.lastMediaShared = mf.SharedFrame{}
	s.keepVideo(nil)
	s.keepMediaBuf(mf.PixelBuffer{})
	s.Presented++
	if deg := int(s.rotation.Load()); deg != 0 {
		img = rotateImage(s.disp, img, deg)
		s.disp = img
	}
	if s.Screen == nil {
		s.Screen = ui.NewBitmap(img)
	} else if w, h := s.Screen.Size(); w != img.Rect.Dx() || h != img.Rect.Dy() {
		s.Screen = ui.NewBitmap(img)
	} else {
		updateBitmap(s.Screen, img)
	}
	s.Shown, s.w, s.h = img, img.Rect.Dx(), img.Rect.Dy()
}
