// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrNoDynamicResize is returned by SetDesktopSize when the server does not
// support the MS-RDPEDISP display control channel.
var ErrNoDynamicResize = errors.New("rdp: server does not support dynamic display resize")

// Handler receives decoded desktop updates and session events. Cursor, Bell,
// Clipboard and Name come on Run's goroutine. Resize, Updated, UpdateDone
// and VideoFrame (VideoFrameHandler) come on Run's goroutine or, for the
// graphics pipeline, on the goroutine that decodes it, never two at once;
// they can overlap the other four.
type Handler interface {
	Resize(w, h int)
	Updated(r image.Rectangle)
	UpdateDone()
	Cursor(img *image.RGBA, hotspot image.Point)
	Bell()
	Clipboard(text string)
	Name(name string)
}

// Options configures a pure-Go RDP connection.
type Options struct {
	Host               string
	Username           string
	Password           string
	PasswordFunc       func() (user, pass string, err error)
	ClientName         string
	DesktopWidth       int
	DesktopHeight      int
	DesktopScaleFactor int
	KeyboardLayout     uint32
	Clipboard          bool
	AutoDetectConnType bool
	Logger             *slog.Logger
	VerifyCertificate  func(certs []*x509.Certificate, err error) error
	OnPhase            func(phase string)
	DialContext        func(ctx context.Context, network, addr string) (net.Conn, error)
}

type clientConfig struct {
	host               string
	username           string
	password           string
	clientName         string
	desktopWidth       int
	desktopHeight      int
	desktopScaleFactor int
	deviceScaleFactor  int
	keyboardLayout     uint32
	clipboard          bool
	autoDetectConnType bool
}

type sessionState uint8

const (
	stateLicensing sessionState = iota
	stateWaitingDemandActive
	stateFinalizing
	stateActive
)

// Client is a pure-Go RDP client session.
type Client struct {
	cfg     clientConfig
	log     *slog.Logger
	handler Handler

	conn       net.Conn
	readBuf    []byte
	inboundBuf []byte
	inbound    []byte

	selectedProto SecurityProtocol
	negFlags      byte // flags of the server's RDP_NEG_RSP
	serverName    string
	srvData       serverData
	userChannel   uint16
	msgChannel    uint16 // the joined MCS message channel; 0 when none
	channelIDs    map[string]uint16
	shareID       uint32
	srvCaps       serverCapabilities

	state sessionState

	fb            *image.RGBA
	palette       []uint32
	fastPath      fastPathReader
	pointerCache  map[int]PointerImage
	framesToAck   []uint32
	insideFrame   bool
	dirtyCount    int
	pendingSince  time.Time // first unflushed update outside a frame; zero when none
	lastErrorInfo uint32
	channelChunks map[uint16][]byte
	lastRead      time.Time // when the last read from the connection returned
	autoDetect    autoDetect

	connMu    sync.Mutex
	writeMu   sync.Mutex
	kbd       rdpKeyboard
	mouse     rdpMouse
	clipboard *clipboardChannel
	dynvc     *dynamicChannels
	gfx       *gfxPipeline // the graphics goroutine's while Run runs (gfx_worker.go)
	gfxDecomp gfxDecompressor
	gfxW      *gfxWorker // set while Run runs
	closed    atomic.Bool

	bytesRecv atomic.Int64
	decodeNs  atomic.Int64
	gfxStats  gfxCounters
}

// Dial connects to addr, negotiates TLS/CredSSP, completes MCS and capability
// exchange, and returns an active Client ready for Run().
func Dial(ctx context.Context, addr string, opt Options, h Handler) (*Client, error) {
	if opt.Logger == nil {
		opt.Logger = slog.New(slog.DiscardHandler)
	}
	host := opt.Host
	if host == "" {
		if h, _, err := net.SplitHostPort(addr); err == nil {
			host = h
		} else {
			host = addr
		}
	}
	clientName := opt.ClientName
	if clientName == "" {
		clientName = "MyVNC"
	}
	w, hgt := opt.DesktopWidth, opt.DesktopHeight
	if w <= 0 {
		w = 1280
	}
	if hgt <= 0 {
		hgt = 800
	}
	w, hgt = UsableSize(w, hgt)
	scale := opt.DesktopScaleFactor
	if scale <= 0 {
		scale = 100
	}
	layout := opt.KeyboardLayout
	if layout == 0 {
		layout = 0x0409
	}

	c := &Client{
		cfg: clientConfig{
			host:               host,
			username:           opt.Username,
			password:           opt.Password,
			clientName:         clientName,
			desktopWidth:       w,
			desktopHeight:      hgt,
			desktopScaleFactor: scale,
			deviceScaleFactor:  DeviceScaleFactor(scale),
			keyboardLayout:     layout,
			clipboard:          opt.Clipboard,
			autoDetectConnType: opt.AutoDetectConnType,
		},
		log:           opt.Logger,
		handler:       h,
		channelIDs:    map[string]uint16{},
		pointerCache:  map[int]PointerImage{},
		channelChunks: map[uint16][]byte{},
		kbd:           newRDPKeyboard(),
	}

	dialFn := opt.DialContext
	if dialFn == nil {
		var d net.Dialer
		dialFn = d.DialContext
	}

	if err := c.negotiateAndAuth(ctx, addr, opt, dialFn); err != nil {
		c.closeConn()
		return nil, err
	}
	if err := c.connectMCS(opt.OnPhase); err != nil {
		c.closeConn()
		return nil, err
	}
	if err := c.sendIO(clientInfoPDU(c.cfg, true)); err != nil {
		c.closeConn()
		return nil, err
	}

	// Drive the activation handshake (Licensing -> DemandActive -> ConfirmActive -> FontMap).
	for c.state != stateActive {
		if err := ctx.Err(); err != nil {
			c.closeConn()
			return nil, err
		}
		if err := c.readAndDispatchOne(); err != nil {
			c.closeConn()
			return nil, err
		}
	}
	if c.serverName != "" && c.handler != nil {
		c.handler.Name(c.serverName)
	}
	return c, nil
}

func (c *Client) negotiateAndAuth(
	ctx context.Context,
	addr string,
	opt Options,
	dialFn func(context.Context, string, string) (net.Conn, error),
) error {
	// Attempt modern TLS first; retry with RSA key transport if needed, and
	// prompt for credentials once if the server demands NLA.
	rsaOnly := false
	prompted := false

	for {
		c.closeConn()
		c.inbound = nil
		c.inboundBuf = nil
		rawConn, err := dialFn(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		if tc, ok := rawConn.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
			_ = tc.SetReadBuffer(4 << 20)
			_ = tc.SetWriteBuffer(1 << 20)
		}
		c.setConn(rawConn)

		if opt.OnPhase != nil {
			opt.OnPhase("negotiating")
		}
		tryHybrid := c.cfg.password != "" || prompted
		protos := ProtoSSL
		if tryHybrid {
			protos = ProtoSSL | ProtoHybrid | ProtoHybridEx
		}
		_, user := splitAccount(c.cfg.username)
		cookie := sanitizeCookie(user)
		if err := c.writeRaw(x224ConnectionRequest(cookie, protos)); err != nil {
			return err
		}
		frame, err := c.readFrame()
		if err != nil {
			return err
		}
		if frame.kind != frameTPKT {
			return errMalformed("fast-path PDU in response to X.224 Connection Request")
		}
		confirm, err := parseX224ConnectionConfirm(frame.body)
		if err != nil {
			return err
		}
		switch confirm.kind {
		case x224ConfirmFailed:
			if !tryHybrid && !prompted && opt.PasswordFunc != nil &&
				(confirm.failCode == NegHybridRequired || confirm.failCode == NegSSLWithUserAuthRequired) {
				prompted = true
				u, p, perr := opt.PasswordFunc()
				if perr != nil {
					return perr
				}
				if u != "" {
					c.cfg.username = u
				}
				c.cfg.password = p
				continue
			}
			if !tryHybrid && (confirm.failCode == NegHybridRequired || confirm.failCode == NegSSLWithUserAuthRequired) {
				return &AuthError{}
			}
			return &NegotiationError{Reason: confirm.failCode}
		case x224ConfirmNoNegotiation:
			return &NegotiationError{Reason: NegSSLNotAllowed}
		}
		if confirm.selected == ProtoRDP {
			return &NegotiationError{Reason: NegSSLNotAllowed}
		}
		c.selectedProto = confirm.selected
		c.negFlags = confirm.flags

		if opt.OnPhase != nil {
			opt.OnPhase("securing")
		}
		tlsCfg := buildTLSConfig(c.cfg.host, rsaOnly)
		tlsConn := tls.Client(rawConn, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			if !rsaOnly && isTLSKeyUsageError(err) {
				rsaOnly = true
				continue
			}
			return fmt.Errorf("%w: %v", ErrTLSFailed, err)
		}
		state := tlsConn.ConnectionState()
		if len(state.PeerCertificates) == 0 {
			return fmt.Errorf("%w: server sent no certificate", ErrTLSFailed)
		}
		if opt.VerifyCertificate != nil {
			verr := verifyCertChain(state.PeerCertificates, c.cfg.host)
			if err := opt.VerifyCertificate(state.PeerCertificates, verr); err != nil {
				return fmt.Errorf("%w: %v", ErrCertificateRejected, err)
			}
		}
		c.setConn(tlsConn)
		c.inbound = nil
		c.inboundBuf = nil

		if c.selectedProto&(ProtoHybrid|ProtoHybridEx) != 0 {
			if opt.OnPhase != nil {
				opt.OnPhase("authenticating")
			}
			if err := c.authenticateCredSSP(state.PeerCertificates[0].Raw); err != nil {
				return err
			}
			if c.selectedProto&ProtoHybridEx != 0 {
				res, err := c.readExactly(4)
				if err != nil {
					return err
				}
				if binary.LittleEndian.Uint32(res) != 0 {
					return ErrAccessDenied
				}
			}
		}
		return nil
	}
}

func buildTLSConfig(host string, rsaOnly bool) *tls.Config {
	cfg := &tls.Config{
		InsecureSkipVerify: true, // Verified via VerifyCertificate callback.
		MinVersion:         tls.VersionTLS12,
		MaxVersion:         tls.VersionTLS12, // Windows TermService/CredSSP resets TLS 1.3 connections.
	}
	if sni := sniHostName(host); sni != "" {
		cfg.ServerName = sni
	}
	if rsaOnly {
		cfg.MaxVersion = tls.VersionTLS12
		cfg.CipherSuites = []uint16{
			tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_RSA_WITH_AES_256_CBC_SHA,
			tls.TLS_RSA_WITH_AES_128_CBC_SHA,
		}
	}
	return cfg
}

func sniHostName(host string) string {
	trimmed := strings.Trim(strings.TrimSpace(host), "[]")
	if trimmed == "" || net.ParseIP(trimmed) != nil {
		return ""
	}
	return trimmed
}

func isTLSKeyUsageError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "key usage") || strings.Contains(s, "handshake failure")
}

func verifyCertChain(certs []*x509.Certificate, host string) error {
	if len(certs) == 0 {
		return errors.New("no certificate")
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	_, err := certs[0].Verify(x509.VerifyOptions{
		DNSName:       sniHostName(host),
		Intermediates: inter,
	})
	return err
}

func sanitizeCookie(user string) string {
	var b strings.Builder
	for i := 0; i < len(user) && b.Len() < 9; i++ {
		ch := user[i]
		if ch > 0x20 && ch < 0x7F {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func (c *Client) authenticateCredSSP(certDER []byte) error {
	domain, user := splitAccount(c.cfg.username)
	ntlm := newNTLMClient(user, domain, c.cfg.password, c.cfg.clientName)

	pubKey, err := certSubjectPublicKey(certDER)
	if err != nil {
		return err
	}
	bindings, _ := certChannelBindingsHash(certDER)

	// Step 1: Send NTLM Negotiate.
	if err := c.sendCredSSP(credSSPRequest{
		version:   credSSPVersion,
		negoToken: ntlm.negotiate(),
	}); err != nil {
		return err
	}

	// Step 2: Receive NTLM Challenge.
	chalReq, err := c.readCredSSP()
	if err != nil {
		return err
	}
	if chalReq.hasErrorCode && chalReq.errorCode != 0 {
		return &AuthError{Status: chalReq.errorCode, HasStatus: true}
	}
	if len(chalReq.negoToken) == 0 {
		return errMalformed("server CredSSP reply has no NTLM challenge")
	}
	version := min(credSSPVersion, max(2, chalReq.version))
	authToken, err := ntlm.authenticate(chalReq.negoToken, bindings, "TERMSRV/"+c.cfg.host)
	if err != nil {
		return err
	}
	if name := ntlm.serverNames[avDNSComputerName]; name != "" {
		c.serverName = name
	} else if name := ntlm.serverNames[avNBComputerName]; name != "" {
		c.serverName = name
	}

	// Step 3: Send NTLM Authenticate + sealed pubKeyAuth.
	nonce, err := randomBytes(32)
	if err != nil {
		return err
	}
	binding := credSSPClientKeyBinding(pubKey, nonce, version)
	sealedBinding, err := ntlm.seal(binding)
	if err != nil {
		return err
	}
	req3 := credSSPRequest{
		version:    version,
		negoToken:  authToken,
		pubKeyAuth: sealedBinding,
	}
	if version >= 5 {
		req3.clientNonce = nonce
	}
	if err := c.sendCredSSP(req3); err != nil {
		return err
	}

	// Step 4: Verify server's pubKeyAuth.
	reply, err := c.readCredSSP()
	if err != nil {
		if errors.Is(err, ErrConnectionClosed) || errors.Is(err, io.EOF) {
			return &AuthError{}
		}
		return err
	}
	if reply.hasErrorCode && reply.errorCode != 0 {
		return &AuthError{Status: reply.errorCode, HasStatus: true}
	}
	if len(reply.pubKeyAuth) == 0 {
		return &AuthError{}
	}
	opened, err := ntlm.unseal(reply.pubKeyAuth)
	if err != nil {
		return err
	}
	expected := credSSPExpectedServerKeyBinding(pubKey, nonce, version)
	if !bytes.Equal(opened, expected) {
		return ErrServerIdentityMismatch
	}

	// Step 5: Send sealed TSPasswordCreds.
	creds := credSSPPasswordCredentials(domain, user, c.cfg.password)
	sealedCreds, err := ntlm.seal(creds)
	if err != nil {
		return err
	}
	return c.sendCredSSP(credSSPRequest{
		version:  version,
		authInfo: sealedCreds,
	})
}

func (c *Client) connectMCS(onPhase func(string)) error {
	if onPhase != nil {
		onPhase("starting")
	}
	var channels []staticChannelDef
	if c.cfg.clipboard {
		channels = append(channels, channelCliprdr)
	}
	channels = append(channels, channelDrdynvc)

	// The message channel carries the auto-detect and heartbeat PDUs.
	wantMsgChannel := c.negFlags&negExtendedClientData != 0
	blocks := clientDataBlocks(c.cfg, c.selectedProto, channels, wantMsgChannel)
	gcc := mcsConferenceCreateRequest(blocks)
	if err := c.sendX224(mcsConnectInitial(gcc)); err != nil {
		return err
	}
	respData, err := c.readX224()
	if err != nil {
		return err
	}
	srvBlocks, err := parseMCSConnectResponse(respData)
	if err != nil {
		return err
	}
	sd, err := parseServerData(srvBlocks)
	if err != nil {
		return err
	}
	if sd.encryptionMethod != 0 {
		return errUnsupported("Standard RDP Security encryption")
	}
	c.srvData = sd
	if wantMsgChannel && sd.hasMessageChannel {
		c.msgChannel = sd.messageChannel // zero: not to be joined ([MS-RDPBCGR] 2.2.1.4.5)
	}
	for i, ch := range channels {
		if i < len(sd.channelIDs) && sd.channelIDs[i] != 0 {
			c.channelIDs[ch.name] = sd.channelIDs[i]
		}
	}

	if err := c.sendX224(mcsErectDomainRequest); err != nil {
		return err
	}
	if err := c.sendX224(mcsAttachUserRequest); err != nil {
		return err
	}
	attachData, err := c.readX224()
	if err != nil {
		return err
	}
	attachPDU, err := parseMCSDomainPDU(attachData)
	if err != nil {
		return err
	}
	if attachPDU.kind != mcsAttachUserConfirm || attachPDU.result != 0 || !attachPDU.hasUser {
		return errMalformed("server did not confirm MCS AttachUser")
	}
	c.userChannel = attachPDU.user

	if !sd.skipsChannelJoin() {
		// User, I/O, message, then static channels ([MS-RDPBCGR] 3.2.5.3.8).
		joins := make([]uint16, 0, 3+len(sd.channelIDs))
		joins = append(joins, c.userChannel, sd.ioChannel)
		if c.msgChannel != 0 {
			joins = append(joins, c.msgChannel)
		}
		for _, id := range sd.channelIDs {
			if id != 0 {
				joins = append(joins, id)
			}
		}
		for _, ch := range joins {
			if err := c.sendX224(mcsChannelJoinRequest(c.userChannel, ch)); err != nil {
				return err
			}
			joinData, err := c.readX224()
			if err != nil {
				return err
			}
			joinPDU, err := parseMCSDomainPDU(joinData)
			if err != nil {
				return err
			}
			if joinPDU.kind != mcsChannelJoinConfirm || joinPDU.result != 0 {
				return errMalformed(fmt.Sprintf("server refused MCS channel join %d", ch))
			}
		}
	}

	c.writeMu.Lock()
	if id, ok := c.channelIDs["cliprdr"]; ok {
		c.clipboard = newClipboardChannel(id)
	}
	if id, ok := c.channelIDs["drdynvc"]; ok {
		c.dynvc = newDynamicChannels(id)
	}
	c.writeMu.Unlock()
	return nil
}

// Run reads and dispatches server updates until Close is called or an error
// occurs. The graphics pipeline decodes on a goroutine Run starts and ends.
func (c *Client) Run() error {
	w := c.startGFXWorker()
	defer func() {
		c.stopGFXWorker(w)
		c.releaseGFX()
	}()
	for {
		if err := c.readAndDispatchOne(); err != nil {
			if c.closed.Load() {
				return nil
			}
			if werr := c.gfxFailure(); werr != nil {
				return werr
			}
			if errors.Is(err, ErrConnectionClosed) && c.lastErrorInfo != 0 {
				return &EndedError{Reason: c.lastErrorInfo}
			}
			return err
		}
	}
}

func (c *Client) readAndDispatchOne() error {
	frame, err := c.readFrame()
	if err != nil {
		return err
	}
	c.autoDetect.observe(frame.size)
	switch frame.kind {
	case frameFastPath:
		if frame.header&0x80 != 0 {
			return errUnsupported("encrypted fast-path output")
		}
		updates, err := c.fastPath.read(frame.body)
		if err != nil {
			return err
		}
		for _, u := range updates {
			if err := c.applyUpdate(u); err != nil {
				return err
			}
		}
		c.scheduleFlush()
	case frameTPKT:
		payload, err := parseX224Data(frame.body)
		if err != nil {
			return err
		}
		pdu, err := parseMCSDomainPDU(payload)
		if err != nil {
			return err
		}
		return c.handleDomainPDU(pdu, frame.at)
	}
	return nil
}

// handleDomainPDU dispatches pdu, which the read at at completed.
func (c *Client) handleDomainPDU(pdu mcsDomainPDU, at time.Time) error {
	switch pdu.kind {
	case mcsSendDataIndication:
		if pdu.channel == c.srvData.ioChannel {
			return c.handleIO(pdu.data)
		}
		if c.msgChannel != 0 && pdu.channel == c.msgChannel {
			return c.handleMessageChannel(pdu.data, at)
		}
		return c.handleVirtualChannel(pdu.channel, pdu.data)
	case mcsDisconnectUltimatum:
		if c.lastErrorInfo != 0 {
			return &EndedError{Reason: c.lastErrorInfo}
		}
		return ErrConnectionClosed
	default:
		return nil
	}
}

func (c *Client) handleIO(data []byte) error {
	if c.state == stateLicensing && isLicensingPDU(data) {
		done, err := parseLicensingPDU(data)
		if err != nil {
			return err
		}
		if !done {
			return ErrLicensingRequired
		}
		c.state = stateWaitingDemandActive
		return nil
	}
	pdus, err := parseSharePDUs(data)
	if err != nil {
		return err
	}
	for _, p := range pdus {
		switch p.kind {
		case shareInDemandActive:
			if err := c.confirmActive(p.shareID, p.caps); err != nil {
				return err
			}
		case shareInDeactivateAll:
			c.state = stateWaitingDemandActive
		case shareInData:
			if err := c.handleShareData(p.dataType, p.body); err != nil {
				return err
			}
		case shareInRedirect:
			return ErrRedirected
		}
	}
	return nil
}

func (c *Client) confirmActive(shareID uint32, caps serverCapabilities) error {
	c.gfxIdle() // the framebuffer can be replaced below
	c.writeMu.Lock()
	c.shareID = shareID
	c.srvCaps = caps
	c.kbd.takesUnicode = caps.takesUnicode()
	c.writeMu.Unlock()

	w := max(1, caps.desktopWidth)
	h := max(1, caps.desktopHeight)
	capCount, capBytes := clientCapabilities(w, h, c.cfg.keyboardLayout)

	if err := c.sendIO(shareConfirmActivePDU(shareID, c.userChannel, capCount, capBytes)); err != nil {
		return err
	}
	if err := c.sendIO(shareSynchronizePDU(shareID, c.userChannel)); err != nil {
		return err
	}
	if err := c.sendIO(shareControlActionPDU(shareCtrlCooperate, shareID, c.userChannel)); err != nil {
		return err
	}
	if err := c.sendIO(shareControlActionPDU(shareCtrlRequestCtrl, shareID, c.userChannel)); err != nil {
		return err
	}
	if err := c.sendIO(shareFontListPDU(shareID, c.userChannel)); err != nil {
		return err
	}

	// Present coalesced updates before the framebuffer can be replaced.
	if !c.pendingSince.IsZero() {
		c.flushUpdates()
	}
	if c.fb == nil || c.fb.Rect.Dx() != w || c.fb.Rect.Dy() != h {
		c.fb = image.NewRGBA(image.Rect(0, 0, w, h))
		if c.handler != nil {
			c.handler.Resize(w, h)
		}
	}
	c.state = stateFinalizing
	return nil
}

func (c *Client) handleShareData(dataType byte, body []byte) error {
	switch dataType {
	case shareDataFontMap:
		if c.state != stateActive {
			c.state = stateActive
			_ = c.sendInputEvents([]inputEvent{{kind: inputSynchronize, toggles: toggleNumLock}})
		}
	case shareDataUpdate:
		u, err := parseSlowPathUpdate(body)
		if err != nil {
			return err
		}
		if err := c.applyUpdate(u); err != nil {
			return err
		}
		c.scheduleFlush()
	case shareDataPointer:
		u, err := parseSlowPathPointer(body)
		if err != nil {
			return err
		}
		return c.applyUpdate(u)
	case shareDataSetErrorInfo:
		r := newWireReader(body)
		if info, err := r.u32le("errorInfo"); err == nil && info != 0 {
			c.lastErrorInfo = info
		}
	case shareDataPlaySound:
		if c.handler != nil {
			c.handler.Bell()
		}
	}
	return nil
}

func (c *Client) applyUpdate(u outputUpdate) error {
	switch u.kind {
	case updBitmaps:
		c.gfxIdle()
		if c.fb == nil {
			return nil
		}
		for _, bm := range u.bitmaps {
			start := time.Now()
			rgba, err := c.decodeBitmap(bm)
			c.decodeNs.Add(int64(time.Since(start)))
			if err != nil {
				return err
			}
			dst := image.Rect(
				bm.dest.Min.X, bm.dest.Min.Y,
				bm.dest.Min.X+min(bm.dest.Dx(), bm.width),
				bm.dest.Min.Y+min(bm.dest.Dy(), bm.height),
			)
			blitRGBA(c.fb, rgba, bm.width, dst)
			clipped := dst.Intersect(c.fb.Rect)
			if !clipped.Empty() {
				c.dirtyCount++
				if c.handler != nil {
					c.handler.Updated(clipped)
				}
			}
		}
	case updPalette:
		c.palette = u.palette
	case updSurfaceBits:
		c.gfxIdle()
		if c.fb == nil || u.codec != 0 || u.bpp != 32 || len(u.data) < u.width*u.height*4 {
			return nil
		}
		// Uncompressed 32-bit surface bits arrive as top-down BGRA.
		rgba := bgraToRGBA(u.data, u.width, u.height)
		dst := image.Rect(
			u.dest.Min.X, u.dest.Min.Y,
			u.dest.Min.X+min(u.dest.Dx(), u.width),
			u.dest.Min.Y+min(u.dest.Dy(), u.height),
		)
		blitRGBA(c.fb, rgba, u.width, dst)
		clipped := dst.Intersect(c.fb.Rect)
		if !clipped.Empty() {
			c.dirtyCount++
			if c.handler != nil {
				c.handler.Updated(clipped)
			}
		}
	case updFrameMarker:
		c.insideFrame = u.frameBegin
		if !u.frameBegin {
			c.framesToAck = append(c.framesToAck, u.frameID)
			c.flushUpdates()
		}
	case updPointerHidden:
		if c.handler != nil {
			c.handler.Cursor(image.NewRGBA(image.Rect(0, 0, 1, 1)), image.Point{})
		}
	case updPointerDefault:
		// Clear custom cursor by sending nil or empty; MyVNC keeps dot/system cursor.
	case updPointerShape:
		c.pointerCache[u.cacheIndex] = u.pointer
		if c.handler != nil && u.pointer.Image != nil {
			c.handler.Cursor(u.pointer.Image, u.pointer.Hotspot)
		}
	case updCachedPointer:
		if ptr, ok := c.pointerCache[u.cacheIndex]; ok && c.handler != nil && ptr.Image != nil {
			c.handler.Cursor(ptr.Image, ptr.Hotspot)
		}
	}
	return nil
}

// Legacy bitmap updates carry no frame markers, and Windows servers split one
// screen change over many PDUs. To present a burst as one frame, a flush is
// postponed until the input goes quiet for up to coalesceDelay after the first
// unflushed update, or until the burst has run for coalesceMaxDelay.
const (
	coalesceDelay    = 16 * time.Millisecond
	coalesceMaxDelay = 33 * time.Millisecond
)

// scheduleFlush marks updates outside a frame as pending. It flushes at once
// only when a continuous burst has been pending for coalesceMaxDelay.
func (c *Client) scheduleFlush() {
	if c.state != stateActive || c.insideFrame || c.dirtyCount == 0 {
		return
	}
	now := time.Now()
	if c.pendingSince.IsZero() {
		c.pendingSince = now
		return
	}
	if now.Sub(c.pendingSince) >= coalesceMaxDelay {
		c.flushUpdates()
	}
}

func (c *Client) flushUpdates() {
	if c.dirtyCount > 0 && c.handler != nil {
		c.gfxIdle()
		c.handler.UpdateDone()
	}
	c.dirtyCount = 0
	c.pendingSince = time.Time{}
	if len(c.framesToAck) > 0 {
		last := c.framesToAck[len(c.framesToAck)-1]
		c.framesToAck = c.framesToAck[:0]
		c.writeMu.Lock()
		supportsAck := c.srvCaps.supportsFrameAcknowledge
		sid := c.shareID
		c.writeMu.Unlock()
		if supportsAck && c.state == stateActive {
			_ = c.sendIO(shareFrameAckPDU(sid, c.userChannel, last))
		}
	}
}

func (c *Client) decodeBitmap(bm bitmapUpdateItem) ([]byte, error) {
	if bm.compressed {
		if bm.bpp == 32 {
			return decodePlanarRGBA(bm.data, bm.width, bm.height, true)
		}
		return decodeInterleavedRGBA(bm.data, bm.width, bm.height, bm.bpp, c.palette)
	}
	return decodeUncompressedRGBA(bm.data, bm.width, bm.height, bm.bpp, c.palette)
}

func bgraToRGBA(bgra []byte, w, h int) []byte {
	n := w * h * 4
	out := make([]byte, n)
	for i := 0; i < n; i += 4 {
		out[i] = bgra[i+2]
		out[i+1] = bgra[i+1]
		out[i+2] = bgra[i]
		out[i+3] = 0xFF
	}
	return out
}

func blitRGBA(dst *image.RGBA, src []byte, srcWidth int, rect image.Rectangle) {
	clipped := rect.Intersect(dst.Rect)
	if clipped.Empty() {
		return
	}
	rowBytes := clipped.Dx() * 4
	for y := clipped.Min.Y; y < clipped.Max.Y; y++ {
		sy := y - rect.Min.Y
		sx := clipped.Min.X - rect.Min.X
		sOff := (sy*srcWidth + sx) * 4
		dOff := dst.PixOffset(clipped.Min.X, y)
		if sOff+rowBytes <= len(src) {
			copy(dst.Pix[dOff:dOff+rowBytes], src[sOff:sOff+rowBytes])
		}
	}
}

func (c *Client) handleVirtualChannel(channel uint16, data []byte) error {
	r := newWireReader(data)
	totalLen, err := r.u32le("vc totalLength")
	if err != nil {
		return err
	}
	flags, err := r.u32le("vc flags")
	if err != nil {
		return err
	}
	chunk := r.rest()
	if flags&0x01 != 0 {
		c.channelChunks[channel] = make([]byte, 0, min(int(totalLen), 1<<20))
	}
	c.channelChunks[channel] = append(c.channelChunks[channel], chunk...)
	if flags&0x02 == 0 {
		return nil
	}
	msg := c.channelChunks[channel]
	delete(c.channelChunks, channel)

	c.writeMu.Lock()
	clip := c.clipboard
	dyn := c.dynvc
	c.writeMu.Unlock()

	if clip != nil && channel == clip.channel {
		c.writeMu.Lock()
		replies, text, hasText, err := clip.receive(msg)
		c.writeMu.Unlock()
		if err != nil {
			return err
		}
		for _, rep := range replies {
			if err := c.sendChannel(channel, rep, true); err != nil {
				return err
			}
		}
		if hasText && c.handler != nil {
			c.handler.Clipboard(text)
		}
		return nil
	}

	if dyn != nil && channel == dyn.channel {
		dyn.mu.Lock()
		replies, err := dyn.receive(msg)
		var layoutMsgs [][]byte
		if err == nil {
			layoutMsgs = dyn.takeLayoutMessages()
		}
		gfxReset, gfxMsgs := dyn.takeGraphics()
		gfxID := dyn.graphicsID
		dyn.mu.Unlock()
		if err != nil {
			return err
		}
		if gfxReset {
			if c.gfxW != nil {
				if err := c.queueGFXReset(); err != nil {
					return err
				}
			} else {
				c.resetGFX()
			}
		}
		for _, rep := range replies {
			if err := c.sendChannel(channel, rep, false); err != nil {
				return err
			}
		}
		for _, lm := range layoutMsgs {
			if err := c.sendChannel(channel, lm, false); err != nil {
				return err
			}
		}
		for _, gm := range gfxMsgs {
			if c.gfxW != nil {
				if err := c.queueGFX(gm, gfxID, channel); err != nil {
					return err
				}
				continue
			}
			out, err := c.handleGFXMessage(gm)
			for _, pdu := range out {
				for _, dvc := range dynVCDataPDUs(gfxID, pdu) {
					if err := c.sendChannel(channel, dvc, false); err != nil {
						return err
					}
				}
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Client) sendChannel(channel uint16, message []byte, showProtocol bool) error {
	c.writeMu.Lock()
	chunkSize := max(1, int(c.srvCaps.virtualChannelChunkSize))
	c.writeMu.Unlock()

	for off := 0; off < len(message) || (len(message) == 0 && off == 0); {
		end := min(len(message), off+chunkSize)
		var flags uint32
		if off == 0 {
			flags |= 0x01
		}
		if end == len(message) {
			flags |= 0x02
		}
		if showProtocol {
			flags |= 0x10
		}
		w := newWireWriter(end - off + 8)
		w.u32le(uint32(len(message)))
		w.u32le(flags)
		w.bytes(message[off:end])
		if err := c.sendX224(mcsSendDataRequest(c.userChannel, channel, w.data)); err != nil {
			return err
		}
		if len(message) == 0 {
			break
		}
		off = end
	}
	return nil
}

// Public session API (safe to call from writer/UI goroutines).

func (c *Client) Framebuffer() *image.RGBA   { return c.fb }
func (c *Client) Encrypted() bool            { return true }
func (c *Client) Protocol() SecurityProtocol { return c.selectedProto }
func (c *Client) BytesReceived() int64       { return c.bytesRecv.Load() }
func (c *Client) DecodeNs() int64            { return c.decodeNs.Load() }
func (c *Client) Flush() error               { return nil }

func (c *Client) KeyEventCode(code, keysym uint32, down bool) error {
	c.writeMu.Lock()
	evs := c.kbd.key(code, keysym, down)
	c.writeMu.Unlock()
	return c.sendInputEvents(evs)
}

func (c *Client) PointerEvent(mask uint16, x, y int) error {
	c.writeMu.Lock()
	var evs []inputEvent
	if mask != c.mouse.buttons {
		evs = append(evs, c.kbd.sendHeldBackModifiers()...)
	}
	evs = append(evs, c.mouse.pointer(mask, x, y)...)
	c.writeMu.Unlock()
	return c.sendInputEvents(evs)
}

func (c *Client) WheelEvent(vertical, horizontal, x, y int) error {
	c.writeMu.Lock()
	evs := append(c.kbd.sendHeldBackModifiers(), c.mouse.wheel(vertical, horizontal, x, y)...)
	c.writeMu.Unlock()
	return c.sendInputEvents(evs)
}

// RefreshRect asks the server to repaint r (a Refresh Rect PDU, MS-RDPBCGR
// 2.2.11.2). r is clipped to the desktop.
func (c *Client) RefreshRect(r image.Rectangle) error {
	r = r.Intersect(image.Rect(0, 0, c.cfg.desktopWidth, c.cfg.desktopHeight))
	if r.Empty() {
		return nil
	}
	c.writeMu.Lock()
	sid := c.shareID
	c.writeMu.Unlock()
	return c.sendIO(shareDataPDU(shareDataRefreshRect, sid, c.userChannel, refreshRectBody(r)))
}

func (c *Client) SetDesktopSize(w, h, scalePercent int) error {
	if scalePercent <= 0 {
		scalePercent = 100
	}
	c.writeMu.Lock()
	dyn := c.dynvc
	c.writeMu.Unlock()
	if dyn == nil {
		return ErrNoDynamicResize
	}
	dyn.mu.Lock()
	if !dyn.displayControlOpen() {
		dyn.mu.Unlock()
		return ErrNoDynamicResize
	}
	dyn.wantLayout(w, h, scalePercent, DeviceScaleFactor(scalePercent))
	msgs := dyn.takeLayoutMessages()
	ch := dyn.channel
	dyn.mu.Unlock()
	for _, m := range msgs {
		if err := c.sendChannel(ch, m, false); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) ClipboardText(text string) error {
	c.writeMu.Lock()
	clip := c.clipboard
	if clip == nil {
		c.writeMu.Unlock()
		return nil
	}
	msgs := clip.offer(text)
	ch := clip.channel
	c.writeMu.Unlock()
	for _, m := range msgs {
		if err := c.sendChannel(ch, m, true); err != nil {
			return err
		}
	}
	return nil
}

const rdpCloseWriteTimeout = 200 * time.Millisecond

func (c *Client) currentConn() net.Conn {
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	return conn
}

func (c *Client) setConn(conn net.Conn) {
	c.connMu.Lock()
	c.conn = conn
	c.connMu.Unlock()
}

func (c *Client) takeConn() net.Conn {
	c.connMu.Lock()
	conn := c.conn
	c.conn = nil
	c.connMu.Unlock()
	return conn
}

func (c *Client) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	if conn := c.currentConn(); conn != nil {
		// Bound both any in-flight write holding writeMu and the best-effort
		// disconnect PDUs below so Close never stalls the caller (e.g. UI
		// shutdown over a dead TCP connection).
		_ = conn.SetWriteDeadline(time.Now().Add(rdpCloseWriteTimeout))
	}
	c.writeMu.Lock()
	evs := append(c.kbd.releaseAll(), c.mouse.releaseAll()...)
	c.writeMu.Unlock()
	if len(evs) > 0 {
		_ = c.sendInputEvents(evs)
	}
	// MCS DisconnectProviderUltimatum (user-requested).
	_ = c.sendX224([]byte{0x21, 0x80})
	return c.closeConn()
}

func (c *Client) closeConn() error {
	conn := c.takeConn()
	if conn != nil {
		return conn.Close()
	}
	return nil
}

func (c *Client) sendInputEvents(events []inputEvent) error {
	if len(events) == 0 {
		return nil
	}
	c.writeMu.Lock()
	fast := c.srvCaps.takesFastPathInput()
	sid := c.shareID
	c.writeMu.Unlock()

	if fast {
		return c.writeRaw(encodeFastPathInput(events))
	}
	return c.sendIO(shareDataPDU(shareDataInput, sid, c.userChannel, encodeSlowPathInputBody(events)))
}

// Low-level framing I/O.

func (c *Client) writeRaw(b []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	conn := c.currentConn()
	if conn == nil {
		return ErrConnectionClosed
	}
	_, err := conn.Write(b)
	return err
}

func (c *Client) sendCredSSP(req credSSPRequest) error {
	return c.writeRaw(req.encode())
}

func (c *Client) sendX224(payload []byte) error {
	return c.writeRaw(x224Data(payload))
}

func (c *Client) sendIO(payload []byte) error {
	return c.sendX224(mcsSendDataRequest(c.userChannel, c.srvData.ioChannel, payload))
}

func (c *Client) readMore(bufSize int) error {
	conn := c.currentConn()
	if conn == nil {
		return ErrConnectionClosed
	}
	if len(c.readBuf) < bufSize {
		c.readBuf = make([]byte, max(64*1024, bufSize))
	}
	tmp := c.readBuf[:bufSize]
	n, err := conn.Read(tmp)
	if n > 0 {
		c.lastRead = time.Now()
		c.bytesRecv.Add(int64(n))
		c.appendInbound(tmp[:n])
		return nil
	}
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
			return ErrConnectionClosed
		}
		return err
	}
	return ErrConnectionClosed
}

func (c *Client) appendInbound(p []byte) {
	if len(c.inbound) == 0 {
		if cap(c.inboundBuf) == 0 {
			c.inboundBuf = make([]byte, max(128*1024, len(p)))
		}
		c.inbound = c.inboundBuf[:0]
	} else if cap(c.inbound)-len(c.inbound) < len(p) {
		if len(c.inbound)+len(p) <= cap(c.inboundBuf) {
			dst := c.inboundBuf[:cap(c.inboundBuf)]
			n := copy(dst, c.inbound)
			c.inboundBuf = dst
			c.inbound = dst[:n]
		} else {
			next := make([]byte, len(c.inbound), max(cap(c.inboundBuf)*2, len(c.inbound)+len(p)))
			copy(next, c.inbound)
			c.inboundBuf = next[:cap(next)]
			c.inbound = next
		}
	}
	c.inbound = append(c.inbound, p...)
	if cap(c.inbound) > cap(c.inboundBuf) {
		c.inboundBuf = c.inbound[:cap(c.inbound)]
	}
}

func (c *Client) readFrame() (pduFrame, error) {
	for {
		f, ok, err := nextPDUFrame(&c.inbound)
		if err != nil {
			return pduFrame{}, err
		}
		if ok {
			// Every whole frame in the buffer is taken before the next
			// read, so the last read is the one that completed f.
			f.at = c.lastRead
			return f, nil
		}
		if err := c.gfxFailure(); err != nil {
			return pduFrame{}, err
		}
		if err := c.readMoreOrFlush(); err != nil {
			if werr := c.gfxFailure(); werr != nil {
				return pduFrame{}, werr
			}
			return pduFrame{}, err
		}
	}
}

// readMoreOrFlush reads more input. While a coalesced flush is pending, the
// read gets a deadline at the flush point; on timeout the pending updates are
// presented and reading goes on, so the tail of a burst is never left unshown.
// A read timeout is recoverable on both the raw conn and *tls.Conn (tls only
// records non-temporary read errors; only a write timeout corrupts its state).
func (c *Client) readMoreOrFlush() error {
	if c.pendingSince.IsZero() || c.insideFrame {
		return c.readMore(64 * 1024)
	}
	due := c.pendingSince.Add(coalesceDelay)
	if !time.Now().Before(due) {
		c.flushUpdates()
		return c.readMore(64 * 1024)
	}
	conn := c.currentConn()
	if conn == nil {
		return ErrConnectionClosed
	}
	_ = conn.SetReadDeadline(due)
	err := c.readMore(64 * 1024)
	_ = conn.SetReadDeadline(time.Time{})
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		c.flushUpdates()
		return nil
	}
	return err
}

func (c *Client) readExactly(n int) ([]byte, error) {
	for len(c.inbound) < n {
		if err := c.readMore(max(4096, n-len(c.inbound))); err != nil {
			return nil, err
		}
	}
	out := bytes.Clone(c.inbound[:n])
	consumeFrameBytes(&c.inbound, n)
	return out, nil
}

func (c *Client) readX224() ([]byte, error) {
	f, err := c.readFrame()
	if err != nil {
		return nil, err
	}
	if f.kind != frameTPKT {
		return nil, errMalformed("fast-path PDU during MCS connection sequence")
	}
	return parseX224Data(f.body)
}

func (c *Client) readCredSSP() (credSSPRequest, error) {
	for {
		raw, ok, err := nextDERFrame(&c.inbound)
		if err != nil {
			return credSSPRequest{}, err
		}
		if ok {
			return decodeCredSSPRequest(raw)
		}
		if err := c.readMore(16 * 1024); err != nil {
			return credSSPRequest{}, err
		}
	}
}
