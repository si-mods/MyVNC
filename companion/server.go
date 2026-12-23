// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const defaultServerHandshakeTimeout = 10 * time.Second

// ServerHandler receives authenticated client messages on a ServerConn.
type ServerHandler interface {
	OnConfigureDisplay(conn *ServerConn, cfg ConfigureDisplay)
	OnGatherWindows(conn *ServerConn, req GatherWindows)
	OnPointer(conn *ServerConn, ev PointerEvent)
	OnScroll(conn *ServerConn, ev ScrollEvent)
	OnKey(conn *ServerConn, ev KeyEvent)
	OnTouch(conn *ServerConn, contacts []TouchContact)
	OnClipboard(conn *ServerConn, text string)
	OnRequestKeyframe(conn *ServerConn)
	OnFeedback(conn *ServerConn, fb Feedback)
	OnAudio(conn *ServerConn, frame AudioFrame)
}

// ServerConfig configures a reference MYC1 v1 Server.
type ServerConfig struct {
	TLSConfig        *tls.Config
	Token            string
	Welcome          Welcome
	Logger           *slog.Logger
	Handler          ServerHandler
	HandshakeTimeout time.Duration
	SingleSession    bool
	OnConnect        func(conn *ServerConn, hello Hello)
	OnDisconnect     func(conn *ServerConn)
}

// Server is a reference/test MYC1 v1 TLS 1.3 server.
type Server struct {
	tlsCfg           *tls.Config
	token            string
	welcome          Welcome
	log              *slog.Logger
	handler          ServerHandler
	handshakeTimeout time.Duration
	singleSession    bool
	onConnect        func(conn *ServerConn, hello Hello)
	onDisconnect     func(conn *ServerConn)

	mu        sync.Mutex
	closed    bool
	listeners map[net.Listener]struct{}
	rawConns  map[net.Conn]struct{}
	conns     map[*ServerConn]struct{}
	wg        sync.WaitGroup
}

// ServerConn represents an authenticated client connection accepted by Server.
type ServerConn struct {
	conn      net.Conn
	writeMu   sync.Mutex
	hello     Hello
	welcome   Welcome
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// NewServer constructs a Server enforcing TLS 1.3 and mutual HMAC-SHA256 authentication.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.TLSConfig == nil {
		return nil, errors.New("companion: ServerConfig.TLSConfig is required")
	}
	if cfg.Token == "" {
		return nil, errors.New("companion: ServerConfig.Token is required")
	}
	tlsCfg := cfg.TLSConfig.Clone()
	tlsCfg.MinVersion = tls.VersionTLS13
	tlsCfg.MaxVersion = tls.VersionTLS13
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	hsTimeout := cfg.HandshakeTimeout
	if hsTimeout <= 0 {
		hsTimeout = defaultServerHandshakeTimeout
	}
	welcome := cfg.Welcome
	if welcome.Version == 0 {
		welcome.Version = ProtocolVersion
	}
	return &Server{
		tlsCfg:           tlsCfg,
		token:            cfg.Token,
		welcome:          welcome,
		log:              log,
		handler:          cfg.Handler,
		handshakeTimeout: hsTimeout,
		singleSession:    cfg.SingleSession,
		onConnect:        cfg.OnConnect,
		onDisconnect:     cfg.OnDisconnect,
		listeners:        make(map[net.Listener]struct{}),
		rawConns:         make(map[net.Conn]struct{}),
		conns:            make(map[*ServerConn]struct{}),
	}, nil
}

// Serve accepts TLS 1.3 MYC1 connections on ln until ln fails or Close is called.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = ln.Close()
		return ErrClosed
	}
	s.listeners[ln] = struct{}{}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.listeners, ln)
		s.mu.Unlock()
	}()

	for {
		rawConn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = rawConn.Close()
			return nil
		}
		s.rawConns[rawConn] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.handleConn(rawConn)
		}()
	}
}

// Close closes all active listeners and connections and waits for handlers to exit.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	listeners := make([]net.Listener, 0, len(s.listeners))
	for ln := range s.listeners {
		listeners = append(listeners, ln)
	}
	rawConns := make([]net.Conn, 0, len(s.rawConns))
	for rc := range s.rawConns {
		rawConns = append(rawConns, rc)
	}
	conns := make([]*ServerConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	var firstErr error
	for _, ln := range listeners {
		if err := ln.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, c := range conns {
		if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) && firstErr == nil {
			firstErr = err
		}
	}
	for _, rc := range rawConns {
		if err := rc.Close(); err != nil && !errors.Is(err, net.ErrClosed) && firstErr == nil {
			firstErr = err
		}
	}
	s.wg.Wait()
	return firstErr
}

func (s *Server) handleConn(rawConn net.Conn) {
	tlsConn := tls.Server(rawConn, s.tlsCfg)
	defer func() {
		_ = tlsConn.Close()
		s.mu.Lock()
		delete(s.rawConns, rawConn)
		s.mu.Unlock()
	}()

	if err := tlsConn.SetDeadline(time.Now().Add(s.handshakeTimeout)); err != nil {
		return
	}
	if err := tlsConn.Handshake(); err != nil {
		s.log.Debug("companion: server TLS handshake failed", "remote", rawConn.RemoteAddr(), "err", err)
		return
	}

	br := bufio.NewReader(tlsConn)
	helloFrame, err := readFrameLimit(br, MaxHandshakePayloadSize)
	if err != nil {
		s.log.Debug("companion: server read hello failed", "remote", rawConn.RemoteAddr(), "err", err)
		return
	}
	if helloFrame.Type != MsgHello {
		s.log.Debug("companion: expected MsgHello", "type", helloFrame.Type)
		return
	}
	hello, err := UnmarshalHello(helloFrame.Payload)
	if err != nil {
		s.log.Debug("companion: malformed hello", "err", err)
		return
	}
	if hello.Version != ProtocolVersion {
		s.log.Debug("companion: unsupported client version", "version", hello.Version)
		return
	}

	welcome := s.welcome
	welcome.Version = ProtocolVersion
	if _, err := rand.Read(welcome.ServerNonce[:]); err != nil {
		s.log.Error("companion: generate server nonce", "err", err)
		return
	}
	welcomePayload, err := MarshalWelcome(welcome)
	if err != nil {
		s.log.Error("companion: marshal welcome", "err", err)
		return
	}
	if err := WriteFrame(tlsConn, MsgWelcome, 0, welcomePayload); err != nil {
		s.log.Debug("companion: write welcome failed", "err", err)
		return
	}

	authFrame, err := readFrameLimit(br, MaxHandshakePayloadSize)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
			s.log.Debug("companion: probe disconnected after welcome", "remote", rawConn.RemoteAddr())
			return
		}
		s.log.Debug("companion: read auth failed", "remote", rawConn.RemoteAddr(), "err", err)
		return
	}
	if authFrame.Type != MsgAuth {
		s.log.Debug("companion: expected MsgAuth", "type", authFrame.Type)
		return
	}
	authMsg, err := UnmarshalAuth(authFrame.Payload)
	if err != nil {
		s.log.Debug("companion: malformed auth", "err", err)
		return
	}

	expectedClientProof := ComputeClientProof(s.token, welcome.ServerNonce, authMsg.ClientNonce)
	if !VerifyProof(expectedClientProof, authMsg.ClientProof) {
		failPayload, mErr := MarshalAuthResult(AuthResult{OK: false, Reason: "invalid token"})
		if mErr == nil {
			_ = WriteFrame(tlsConn, MsgAuthResult, 0, failPayload)
		}
		s.log.Debug("companion: client auth rejected", "remote", rawConn.RemoteAddr())
		return
	}

	serverProof := ComputeServerProof(s.token, authMsg.ClientNonce, welcome.ServerNonce)
	okPayload, err := MarshalAuthResult(AuthResult{OK: true, ServerProof: serverProof})
	if err != nil {
		s.log.Error("companion: marshal auth result", "err", err)
		return
	}
	if err := WriteFrame(tlsConn, MsgAuthResult, 0, okPayload); err != nil {
		s.log.Debug("companion: write auth result failed", "err", err)
		return
	}
	if err := tlsConn.SetDeadline(time.Time{}); err != nil {
		return
	}

	sc := &ServerConn{
		conn:    tlsConn,
		hello:   hello,
		welcome: welcome,
	}
	var displaced []*ServerConn
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = sc.Close()
		return
	}
	if s.singleSession {
		for existing := range s.conns {
			displaced = append(displaced, existing)
		}
	}
	s.conns[sc] = struct{}{}
	s.mu.Unlock()

	for _, old := range displaced {
		_ = old.SendSessionTakenOver(hello.ClientName)
		_ = old.Close()
	}

	defer func() {
		_ = sc.Close()
		s.mu.Lock()
		delete(s.conns, sc)
		s.mu.Unlock()
		if s.onDisconnect != nil {
			s.onDisconnect(sc)
		}
	}()

	if s.onConnect != nil {
		s.onConnect(sc, hello)
	}

	for {
		frame, err := ReadFrame(br)
		if err != nil {
			if !sc.closed.Load() && !errors.Is(err, io.EOF) {
				s.log.Debug("companion: server read loop ended", "err", err)
			}
			return
		}
		if err := s.dispatch(sc, frame); err != nil {
			if !sc.closed.Load() {
				s.log.Debug("companion: server dispatch error", "type", frame.Type, "err", err)
			}
			return
		}
	}
}

func (s *Server) dispatch(sc *ServerConn, frame Frame) error {
	switch frame.Type {
	case MsgConfigureDisplay:
		cfg, err := UnmarshalConfigureDisplay(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnConfigureDisplay(sc, cfg)
		}
	case MsgGatherWindows:
		req, err := UnmarshalGatherWindows(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnGatherWindows(sc, req)
		}
	case MsgPointerEvent:
		ev, err := UnmarshalPointerEvent(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnPointer(sc, ev)
		}
	case MsgScrollEvent:
		ev, err := UnmarshalScrollEvent(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnScroll(sc, ev)
		}
	case MsgKeyEvent:
		ev, err := UnmarshalKeyEvent(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnKey(sc, ev)
		}
	case MsgTouchEvent:
		contacts, err := UnmarshalTouchEvent(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnTouch(sc, contacts)
		}
	case MsgClipboard:
		text, err := UnmarshalClipboard(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnClipboard(sc, text)
		}
	case MsgRequestKeyframe:
		if err := UnmarshalRequestKeyframe(frame.Payload); err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnRequestKeyframe(sc)
		}
	case MsgFeedback:
		fb, err := UnmarshalFeedback(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnFeedback(sc, fb)
		}
	case MsgAudioFrame:
		af, err := UnmarshalAudioFrame(frame.Payload)
		if err != nil {
			return err
		}
		if s.handler != nil {
			s.handler.OnAudio(sc, af)
		}
	case MsgPing:
		ts, err := UnmarshalPing(frame.Payload)
		if err != nil {
			return err
		}
		if err := sc.send(MsgPong, MarshalPong(ts)); err != nil && !sc.closed.Load() {
			return err
		}
	case MsgPong:
		if _, err := UnmarshalPong(frame.Payload); err != nil {
			return err
		}
	default:
		s.log.Debug("companion: server ignoring unexpected frame type", "type", frame.Type)
	}
	return nil
}

func (sc *ServerConn) send(msgType uint8, payload []byte) error {
	if sc.closed.Load() {
		return ErrClosed
	}
	sc.writeMu.Lock()
	defer sc.writeMu.Unlock()
	if sc.closed.Load() {
		return ErrClosed
	}
	return WriteFrame(sc.conn, msgType, 0, payload)
}

// Hello returns the client's Hello message.
func (sc *ServerConn) Hello() Hello { return sc.hello }

// Welcome returns the Welcome message sent for this connection.
func (sc *ServerConn) Welcome() Welcome { return sc.welcome }

// RemoteAddr returns the client's remote network address.
func (sc *ServerConn) RemoteAddr() net.Addr { return sc.conn.RemoteAddr() }

// SendVideoFrame sends an encoded video frame to the client.
func (sc *ServerConn) SendVideoFrame(frame VideoFrame) error {
	payload, err := MarshalVideoFrame(frame)
	if err != nil {
		return err
	}
	return sc.send(MsgVideoFrame, payload)
}

// SendAudioFrame sends an S16LE PCM audio frame to the client.
func (sc *ServerConn) SendAudioFrame(frame AudioFrame) error {
	payload, err := MarshalAudioFrame(frame)
	if err != nil {
		return err
	}
	return sc.send(MsgAudioFrame, payload)
}

// SendDisplayChanged sends a display geometry update to the client.
func (sc *ServerConn) SendDisplayChanged(ev DisplayChanged) error {
	return sc.send(MsgDisplayChanged, MarshalDisplayChanged(ev))
}

// SendGatherResult sends the outcome of a GatherWindows request to the client.
func (sc *ServerConn) SendGatherResult(res GatherResult) error {
	payload, err := MarshalGatherResult(res)
	if err != nil {
		return err
	}
	return sc.send(MsgGatherResult, payload)
}

// SendCursorShape sends the current cursor shape to the client.
func (sc *ServerConn) SendCursorShape(shape CursorShape) error {
	payload, err := MarshalCursorShape(shape)
	if err != nil {
		return err
	}
	return sc.send(MsgCursorShape, payload)
}

// SendClipboard sends UTF-8 clipboard text to the client.
func (sc *ServerConn) SendClipboard(text string) error {
	payload, err := MarshalClipboard(text)
	if err != nil {
		return err
	}
	return sc.send(MsgClipboard, payload)
}

// SendSessionTakenOver notifies the client that another authenticated device
// took over the active session.
func (sc *ServerConn) SendSessionTakenOver(by string) error {
	payload, err := EncodeSessionTakenOver(SessionTakenOver{By: by})
	if err != nil {
		return err
	}
	return sc.send(MsgSessionTakenOver, payload)
}

// Close closes the server connection. It is safe to call concurrently and multiple times.
func (sc *ServerConn) Close() error {
	sc.closeOnce.Do(func() {
		sc.closed.Store(true)
		if sc.conn != nil {
			sc.closeErr = sc.conn.Close()
		}
	})
	return sc.closeErr
}
