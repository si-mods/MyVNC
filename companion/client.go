// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultProbeTimeout = 250 * time.Millisecond
	defaultPingInterval = 5 * time.Second
	maxPendingPings     = 16
)

var (
	// ErrTakenOver is matched via errors.Is when the active session is taken over
	// by another authenticated client.
	ErrTakenOver = errors.New("companion: session taken over by another device")
	// ErrPairingCooldown is matched via errors.Is when the host temporarily
	// throttles pairing attempts after consecutive authentication failures.
	ErrPairingCooldown = errors.New("companion: pairing temporarily in cooldown")
	// ErrPairingLocked is matched via errors.Is when the host locks out pairing
	// after repeated authentication failures until reset on the host.
	ErrPairingLocked = errors.New("companion: pairing locked due to too many failed attempts")
)

// TakenOverError reports that another authenticated device took over the session.
type TakenOverError struct {
	By string
}

func (e *TakenOverError) Error() string {
	if e.By == "" {
		return ErrTakenOver.Error()
	}
	return fmt.Sprintf("companion: session taken over by %s", e.By)
}

func (e *TakenOverError) Is(target error) bool { return target == ErrTakenOver }

// PairingError reports that authentication was rejected because pairing is in
// cooldown or locked out on the host, carrying the host's human-readable detail.
type PairingError struct {
	Sentinel error
	Message  string
	auth     *AuthError
}

func (e *PairingError) Error() string {
	if e.Message == "" {
		return e.Sentinel.Error()
	}
	return fmt.Sprintf("%s: %s", e.Sentinel, e.Message)
}

func (e *PairingError) Unwrap() []error {
	if e.auth != nil {
		return []error{e.Sentinel, e.auth}
	}
	return []error{e.Sentinel, ErrAuthFailed}
}

// Options configures Probe and Dial.
type Options struct {
	ClientName        string
	Token             string
	TokenFunc         func(welcome Welcome) (string, error)
	Caps              Caps
	LogicalWidth      uint16
	LogicalHeight     uint16
	ScaleMilli        uint16
	MaxFPS            uint16
	MaxKbps           int // limit for the video bitrate a viewer asks for; 0 for none
	Logger            *slog.Logger
	DialContext       func(ctx context.Context, network, addr string) (net.Conn, error)
	VerifyCertificate func(certs []*x509.Certificate, verr error) error
	OnPhase           func(string)
	// OnLinkRate gets the speed of the link in kbit/s if CapLinkProbe is set:
	// from the host's datagrams, or without them from the first picture. Not at
	// the same time as OnVideoFrame.
	OnLinkRate func(kbps int)
}

// Handler receives asynchronous messages from the companion server during Client.Run.
type Handler interface {
	OnVideoFrame(VideoFrame)
	OnAudioFrame(AudioFrame)
	OnDisplayChanged(DisplayChanged)
	OnGatherResult(GatherResult)
	OnClipboard(string)
	OnCursorShape(CursorShape)
}

// ProbeInfo holds the server Welcome message and leaf certificate returned by Probe.
type ProbeInfo struct {
	Welcome     Welcome
	Cert        *x509.Certificate
	Fingerprint string
}

// Client is an authenticated MYC1 v1 TLS 1.3 client connection.
type Client struct {
	conn         net.Conn
	br           *bufio.Reader
	writeMu      sync.Mutex
	welcome      Welcome
	h            Handler
	log          *slog.Logger
	encrypted    bool
	rtt          atomic.Int64
	closed       atomic.Bool
	closeOnce    sync.Once
	closeErr     error
	pingInterval time.Duration

	pingMu       sync.Mutex
	pendingPings map[uint64]time.Time

	mediaMu sync.Mutex // also held while a picture or sound is handed over
	rx      *mediaReceiver
	onRate  func(kbps int)
	timed   timedReader               // the first picture on TCP, when no train told the speed
	media   *mediaLink                // nil without UDP
	link    atomic.Pointer[mediaLink] // media, for readers without the lock
	onUDP   atomic.Bool
}

func (o *Options) logger() *slog.Logger {
	if o.Logger != nil {
		return o.Logger
	}
	return slog.New(slog.DiscardHandler)
}

func (o *Options) phase(name string) {
	if o.OnPhase != nil {
		o.OnPhase(name)
	}
}

func (o *Options) dialTCP(ctx context.Context, addr string) (net.Conn, error) {
	if o.DialContext != nil {
		return o.DialContext(ctx, "tcp", addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

func (o *Options) hello() Hello {
	return Hello{
		Version:    ProtocolVersion,
		Caps:       o.Caps,
		LogicalW:   o.LogicalWidth,
		LogicalH:   o.LogicalHeight,
		ScaleMilli: o.ScaleMilli,
		MaxFPS:     o.MaxFPS,
		ClientName: o.ClientName,
	}
}

func dialTLS(ctx context.Context, addr string, opt *Options, verify func([]*x509.Certificate, error) error) (*tls.Conn, *x509.Certificate, func() bool, error) {
	opt.phase("connecting")
	rawConn, err := opt.dialTCP(ctx, addr)
	if err != nil {
		return nil, nil, nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = rawConn.Close()
	})

	opt.phase("securing")
	tlsCfg := ClientTLSConfig(hostFromAddr(addr), verify)
	tlsConn := tls.Client(rawConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		stopCancel()
		_ = rawConn.Close()
		return nil, nil, nil, err
	}
	state := tlsConn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		stopCancel()
		_ = tlsConn.Close()
		return nil, nil, nil, errors.New("companion: server sent no certificate")
	}
	return tlsConn, state.PeerCertificates[0], stopCancel, nil
}

func exchangeHello(r io.Reader, w io.Writer, hello Hello) (Welcome, error) {
	payload, err := MarshalHello(hello)
	if err != nil {
		return Welcome{}, err
	}
	if err := WriteFrame(w, MsgHello, 0, payload); err != nil {
		return Welcome{}, err
	}
	frame, err := readFrameLimit(r, MaxHandshakePayloadSize)
	if err != nil {
		return Welcome{}, err
	}
	if frame.Type != MsgWelcome {
		return Welcome{}, fmt.Errorf("%w: got 0x%02x, want MsgWelcome", ErrUnexpectedMessage, frame.Type)
	}
	welcome, err := UnmarshalWelcome(frame.Payload)
	if err != nil {
		return Welcome{}, err
	}
	if welcome.Version != ProtocolVersion {
		return Welcome{}, fmt.Errorf("%w: server version %d", ErrUnsupportedVersion, welcome.Version)
	}
	return welcome, nil
}

// Probe performs a fast TLS 1.3 Hello/Welcome exchange and closes the connection.
// If ctx has no deadline, a 250ms timeout is applied.
// Because Probe sends no credentials, a nil opt.VerifyCertificate allows self-signed
// certificates so callers can inspect the returned Cert and Fingerprint before Dial.
func Probe(ctx context.Context, addr string, opt Options) (*ProbeInfo, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultProbeTimeout)
		defer cancel()
	}
	verify := opt.VerifyCertificate
	if verify == nil {
		verify = func([]*x509.Certificate, error) error { return nil }
	}
	tlsConn, leaf, stopCancel, err := dialTLS(ctx, addr, &opt, verify)
	if err != nil {
		return nil, err
	}
	defer func() {
		stopCancel()
		_ = tlsConn.Close()
	}()

	br := bufio.NewReader(tlsConn)
	welcome, err := exchangeHello(br, tlsConn, opt.hello())
	if err != nil {
		return nil, err
	}
	return &ProbeInfo{
		Welcome:     welcome,
		Cert:        leaf,
		Fingerprint: CertFingerprint(leaf),
	}, nil
}

// Dial connects to a MYC1 v1 server over TLS 1.3, exchanges Hello/Welcome, and
// performs mutual HMAC-SHA256 authentication.
func Dial(ctx context.Context, addr string, opt Options, h Handler) (*Client, error) {
	log := opt.logger()
	tlsConn, _, stopCancel, err := dialTLS(ctx, addr, &opt, opt.VerifyCertificate)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		stopCancel()
		_ = tlsConn.Close()
	}

	br := bufio.NewReader(tlsConn)
	welcome, err := exchangeHello(br, tlsConn, opt.hello())
	if err != nil {
		cleanup()
		return nil, err
	}
	if welcome.Caps.LockBlocked() {
		cleanup()
		return nil, ErrScreenLocked
	}

	opt.phase("authenticating")
	token := opt.Token
	if token == "" && opt.TokenFunc != nil {
		token, err = opt.TokenFunc(welcome)
		if err != nil {
			cleanup()
			return nil, err
		}
	}
	if token == "" {
		cleanup()
		return nil, fmt.Errorf("%w: missing token", ErrAuthFailed)
	}

	var clientNonce [32]byte
	if _, err := rand.Read(clientNonce[:]); err != nil {
		cleanup()
		return nil, fmt.Errorf("companion: generate client nonce: %w", err)
	}
	authMsg := Auth{
		ClientNonce: clientNonce,
		ClientProof: ComputeClientProof(token, welcome.ServerNonce, clientNonce),
	}
	if err := WriteFrame(tlsConn, MsgAuth, 0, MarshalAuth(authMsg)); err != nil {
		cleanup()
		return nil, err
	}

	frame, err := readFrameLimit(br, MaxHandshakePayloadSize)
	if err != nil {
		cleanup()
		return nil, err
	}
	if frame.Type != MsgAuthResult {
		cleanup()
		return nil, fmt.Errorf("%w: got 0x%02x, want MsgAuthResult", ErrUnexpectedMessage, frame.Type)
	}
	res, err := UnmarshalAuthResult(frame.Payload)
	if err != nil {
		cleanup()
		return nil, err
	}
	if !res.OK {
		cleanup()
		switch {
		case strings.HasPrefix(res.Reason, "screen_locked"):
			return nil, ErrScreenLocked
		case res.Reason == "pairing_cooldown" || strings.HasPrefix(res.Reason, "pairing_cooldown:"):
			msg := strings.TrimSpace(strings.TrimPrefix(res.Reason, "pairing_cooldown:"))
			if res.Reason == "pairing_cooldown" {
				msg = ""
			}
			return nil, &PairingError{
				Sentinel: ErrPairingCooldown,
				Message:  msg,
				auth:     &AuthError{Reason: res.Reason},
			}
		case res.Reason == "pairing_locked" || strings.HasPrefix(res.Reason, "pairing_locked:"):
			msg := strings.TrimSpace(strings.TrimPrefix(res.Reason, "pairing_locked:"))
			if res.Reason == "pairing_locked" {
				msg = ""
			}
			return nil, &PairingError{
				Sentinel: ErrPairingLocked,
				Message:  msg,
				auth:     &AuthError{Reason: res.Reason},
			}
		default:
			return nil, &AuthError{Reason: res.Reason}
		}
	}
	expectedServerProof := ComputeServerProof(token, clientNonce, welcome.ServerNonce)
	if !VerifyProof(expectedServerProof, res.ServerProof) {
		cleanup()
		return nil, ErrServerAuthFailed
	}

	if !stopCancel() {
		_ = tlsConn.Close()
		return nil, ctx.Err()
	}
	if err := tlsConn.SetDeadline(time.Time{}); err != nil {
		_ = tlsConn.Close()
		return nil, err
	}
	log.Info("companion: connected", "addr", addr, "host", welcome.HostName, "version", welcome.Version)
	c := &Client{
		conn:         tlsConn,
		br:           br,
		welcome:      welcome,
		h:            h,
		log:          log,
		encrypted:    true,
		pingInterval: defaultPingInterval,
		pendingPings: make(map[uint64]time.Time),
		onRate:       opt.OnLinkRate,
	}
	c.rx = newMediaReceiver(c.videoPayload, c.audioPayload)
	c.timed = timedReader{r: br, on: opt.OnLinkRate != nil && opt.Caps&CapLinkProbe != 0}
	return c, nil
}

func (c *Client) videoPayload(b []byte) {
	if vf, err := UnmarshalVideoFrame(b); err == nil && c.h != nil {
		c.h.OnVideoFrame(vf)
	}
}

func (c *Client) audioPayload(b []byte) {
	if af, err := UnmarshalAudioFrame(b); err == nil && c.h != nil {
		c.h.OnAudioFrame(af)
	}
}

// Run reads frames from the server, dispatches callbacks to Handler, replies to
// pings, and sends periodic keepalive pings to measure RTT. It returns nil after
// Close is called.
func (c *Client) Run() error {
	interval := c.pingInterval
	if interval <= 0 {
		interval = defaultPingInterval
	}
	stopPing := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.pingLoop(interval, stopPing)
	}()
	defer func() {
		close(stopPing)
		wg.Wait()
	}()

	for {
		c.timed.start()
		frame, err := ReadFrame(&c.timed)
		if err != nil {
			if c.closed.Load() {
				return nil
			}
			_ = c.Close()
			return err
		}
		if err := c.dispatch(frame); err != nil {
			if c.closed.Load() {
				return nil
			}
			_ = c.Close()
			return err
		}
	}
}

func (c *Client) pingLoop(interval time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			if c.closed.Load() {
				return
			}
			ts := uint64(now.UnixNano())
			c.recordPingSent(ts, now)
			if err := c.send(MsgPing, MarshalPing(ts)); err != nil {
				if !c.closed.Load() {
					c.log.Debug("companion: send ping failed", "err", err)
				}
				return
			}
		}
	}
}

func (c *Client) recordPingSent(ts uint64, now time.Time) {
	c.pingMu.Lock()
	defer c.pingMu.Unlock()
	if len(c.pendingPings) >= maxPendingPings {
		var oldestTS uint64
		var oldestAt time.Time
		for k, v := range c.pendingPings {
			if oldestAt.IsZero() || v.Before(oldestAt) {
				oldestTS, oldestAt = k, v
			}
		}
		delete(c.pendingPings, oldestTS)
	}
	c.pendingPings[ts] = now
}

func (c *Client) recordPong(ts uint64) {
	c.pingMu.Lock()
	sentAt, ok := c.pendingPings[ts]
	if ok {
		delete(c.pendingPings, ts)
	}
	c.pingMu.Unlock()
	if ok {
		if d := time.Since(sentAt); d >= 0 {
			c.rtt.Store(int64(d))
		}
	}
}

func (c *Client) dispatch(frame Frame) error {
	switch frame.Type {
	case MsgVideoFrame:
		vf, err := UnmarshalVideoFrame(frame.Payload)
		if err != nil {
			return err
		}
		c.mediaMu.Lock()
		defer c.mediaMu.Unlock()
		if c.rx.acceptTCP(vf.Keyframe()) && c.h != nil {
			c.h.OnVideoFrame(vf)
		}
		if c.timed.on {
			c.timed.on = false
			if kbps := c.timed.rate(); kbps > 0 && (c.media == nil || !c.media.train.told) {
				c.log.Info("companion: link timed with the first picture", "kbps", kbps)
				c.onRate(kbps)
			}
		}
	case MsgAudioFrame:
		af, err := UnmarshalAudioFrame(frame.Payload)
		if err != nil {
			return err
		}
		if c.h != nil {
			c.h.OnAudioFrame(af)
		}
	case MsgMediaOffer:
		o, err := UnmarshalMediaOffer(frame.Payload)
		if err != nil {
			return err
		}
		if err := c.openMedia(o); err != nil {
			c.log.Info("companion: no UDP, staying on TCP", "err", err)
		}
	case MsgMediaSwitch:
		m, err := UnmarshalMediaSwitch(frame.Payload)
		if err != nil {
			return err
		}
		c.log.Info("companion: pictures and sound change path", "udp", m.UDP)
		c.mediaMu.Lock()
		defer c.mediaMu.Unlock()
		c.rx.switched(m)
		c.onUDP.Store(m.UDP)
		c.rx.deliver(time.Now())
	case MsgDisplayChanged:
		dc, err := UnmarshalDisplayChanged(frame.Payload)
		if err != nil {
			return err
		}
		if c.h != nil {
			c.h.OnDisplayChanged(dc)
		}
	case MsgGatherResult:
		gr, err := UnmarshalGatherResult(frame.Payload)
		if err != nil {
			return err
		}
		if c.h != nil {
			c.h.OnGatherResult(gr)
		}
	case MsgClipboard:
		text, err := UnmarshalClipboard(frame.Payload)
		if err != nil {
			return err
		}
		if c.h != nil {
			c.h.OnClipboard(text)
		}
	case MsgCursorShape:
		cs, err := UnmarshalCursorShape(frame.Payload)
		if err != nil {
			return err
		}
		if c.h != nil {
			c.h.OnCursorShape(cs)
		}
	case MsgSessionTakenOver:
		msg, err := DecodeSessionTakenOver(frame.Payload)
		if err != nil {
			return err
		}
		return &TakenOverError{By: msg.By}
	case MsgPing:
		ts, err := UnmarshalPing(frame.Payload)
		if err != nil {
			return err
		}
		if err := c.send(MsgPong, MarshalPong(ts)); err != nil && !c.closed.Load() {
			return err
		}
	case MsgPong:
		ts, err := UnmarshalPong(frame.Payload)
		if err != nil {
			return err
		}
		c.recordPong(ts)
	default:
		c.log.Debug("companion: ignoring unexpected frame type", "type", frame.Type)
	}
	return nil
}

func (c *Client) send(msgType uint8, payload []byte) error {
	if c.closed.Load() {
		return ErrClosed
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return ErrClosed
	}
	return WriteFrame(c.conn, msgType, 0, payload)
}

// Close closes the underlying connection. It is safe to call concurrently and multiple times.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		if c.conn != nil {
			c.closeErr = c.conn.Close()
		}
		// Not under mediaMu alone: a handler that closes holds it.
		go func() {
			c.mediaMu.Lock()
			defer c.mediaMu.Unlock()
			if c.media != nil {
				c.media.close()
			}
		}()
	})
	return c.closeErr
}

// Welcome returns the Welcome message received from the server during handshake.
func (c *Client) Welcome() Welcome { return c.welcome }

// Encrypted reports whether the session is encrypted over TLS.
func (c *Client) Encrypted() bool { return c.encrypted }

// RTT returns the most recently measured keepalive round-trip time.
func (c *Client) RTT() time.Duration { return time.Duration(c.rtt.Load()) }

// ConfigureDisplay asks the server to adjust display geometry/refresh settings.
func (c *Client) ConfigureDisplay(cfg ConfigureDisplay) error {
	return c.send(MsgConfigureDisplay, MarshalConfigureDisplay(cfg))
}

// GatherWindows asks the server to gather windows or restore previous placements.
func (c *Client) GatherWindows(restore bool) error {
	return c.send(MsgGatherWindows, MarshalGatherWindows(GatherWindows{Restore: restore}))
}

// RequestKeyframe requests an immediate IDR/keyframe from the encoder.
func (c *Client) RequestKeyframe() error {
	return c.send(MsgRequestKeyframe, MarshalRequestKeyframe())
}

// SendFeedback sends network and decode feedback to the server.
func (c *Client) SendFeedback(fb Feedback) error {
	return c.send(MsgFeedback, MarshalFeedback(fb))
}

// PointerEvent sends a pointer motion or button event.
func (c *Client) PointerEvent(ev PointerEvent) error {
	payload, err := MarshalPointerEvent(ev)
	if err != nil {
		return err
	}
	return c.send(MsgPointerEvent, payload)
}

// ScrollEvent sends a scroll wheel/trackpad delta event.
func (c *Client) ScrollEvent(ev ScrollEvent) error {
	return c.send(MsgScrollEvent, MarshalScrollEvent(ev))
}

// KeyEvent sends a keyboard key event.
func (c *Client) KeyEvent(ev KeyEvent) error {
	return c.send(MsgKeyEvent, MarshalKeyEvent(ev))
}

// TouchEvent sends a multi-touch contact frame.
func (c *Client) TouchEvent(contacts []TouchContact) error {
	payload, err := MarshalTouchEvent(contacts)
	if err != nil {
		return err
	}
	return c.send(MsgTouchEvent, payload)
}

// SendAudio sends an S16LE PCM audio frame to the server.
func (c *Client) SendAudio(frame AudioFrame) error {
	payload, err := MarshalAudioFrame(frame)
	if err != nil {
		return err
	}
	return c.send(MsgAudioFrame, payload)
}

// SendClipboard sends UTF-8 clipboard text to the server.
func (c *Client) SendClipboard(text string) error {
	payload, err := MarshalClipboard(text)
	if err != nil {
		return err
	}
	return c.send(MsgClipboard, payload)
}
