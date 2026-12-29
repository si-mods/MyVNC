// VNC/ARD and RDP connection orchestration, reconnect, dynamic resolution,
// and TigerVNC parameter conversion.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/rdp"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/ard/media"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/emulatemb"
	"github.com/si-mods/MyVNC/viewer/keymap"
	"github.com/si-mods/MyVNC/viewer/params"
)

// reconnect is the auto-reconnect state after a session dropped.
type reconnect struct {
	active  bool
	attempt int // of the next try, from 0
	server  string
	gen     int       // invalidates the timers of canceled tries
	due     time.Time // of the next try
	limit30 bool      // the lost session's decoder asked for 30 fps; the next keeps it
	timer   *time.Timer
}

// security is the session panel's word on the connection's protection.
func (t *tab) security() (level, kind string) {
	if t.sess != nil && (t.sess.IsRDP() || t.sess.IsCompanion()) {
		return viewer.LevelSecure, t.sess.SecurityKind()
	}
	return viewer.SecurityLevel(t.secType, t.sess.Encrypted()), viewer.SecTypeName(t.secType)
}

// scaling is the scaling mode in force: Fit while dynamic resolution is
// on, which then shows the remote desktop 1:1, and the frame before a
// resize scaled until the new one arrives; Fit too when the server
// refuses to resize.
func (a *app) scaling() string {
	if a.cfg.DynamicResolution {
		return "Fit"
	}
	return a.cfg.Scaling
}

// initialDisplaySize computes the initial virtual display pixel dimensions and
// density from the current canvas/window bounds and scale.
func (a *app) initialDisplaySize(cfg viewer.Config) (size image.Point, density int) {
	w, h := a.screenRect.W, a.screenRect.H
	if w <= 0 || h <= 0 {
		if a.winSize.Width > 0 && a.winSize.Height > 0 {
			w, h = a.winSize.Width, a.winSize.Height
		} else if a.win != nil {
			cw, ch := a.win.ContentSize()
			w, h = float32(cw), float32(ch)
		}
		if w <= 0 || h <= 0 {
			w, h = 1024, 720
		}
		if !cfg.FullScreen {
			h = max(h-titleH, 1)
		}
	}
	scale := a.pxScale
	if scale <= 0 {
		scale = a.rootScale
	}
	if scale <= 0 && a.win != nil {
		if d := mygo.Screen.DisplayMatching(a.win.Bounds()); d.ScaleFactor > 0 {
			scale = float32(d.ScaleFactor)
		}
	}
	if scale <= 0 {
		scale = 1
	}
	return viewer.TargetSize(w, h, scale), viewer.Density(scale)
}

// followWindow asks the server for the screen box r's size in device
// pixels once the window has kept it for viewer.ResizeDebounce, as macOS
// Screen Sharing's dynamic resolution; a Mac gets a virtual display at the
// monitor's density.
func (a *app) followWindow(t *tab, p *ui.Painter, r ui.Rect) {
	if !a.cfg.DynamicResolution || t.dynRefused || t.mdp.isLockedBridge() || a.cfg.ViewOnly || a.cfg.Orientation != 0 {
		return
	}
	if t.sess != nil && t.sess.IsRDP() && t.rdpFixW > 0 && t.rdpFixH > 0 {
		return
	}
	scale := p.Scale()
	density := viewer.Density(scale)
	want := viewer.DesktopSize(r.W, r.H, scale)
	if t.sess != nil && t.sess.DisplayConfigurationAvailable() {
		want = viewer.ClampARDSize(want, density)
		if t.openDensity != 0 && density != t.openDensity {
			t.dyn.Forget()
			t.openDensity = density
		}
	}
	t.dyn.Want(want, p.Now(), t.dynUrgent)
	t.dynUrgent = false
	size, ok, wait := t.dyn.Due(p.Now())
	if wait > 0 {
		p.RepaintAfter(wait)
	}
	if !ok {
		return
	}
	if t.sess != nil && t.sess.DisplayConfigurationAvailable() {
		t.openSize, t.openDensity = size, density
	}
	a.log.Debug("dynamic resolution", "width", size.X, "height", size.Y, "scale", scale)
	t.sess.SetDesktopSize(size.X, size.Y, density)
}

// mediaFallback tells the user why High Performance gave way to Standard
// mode, and offers a retry.
func (a *app) mediaFallback(t *tab, err error) {
	a.log.Warn("High Performance fell back to Standard mode", "err", err,
		"hint", "High Performance needs a direct UDP path; over an SSH tunnel or a restricted network it cannot arrive")
	t.hpNote, t.hpFailed = mediaText(err), true
}

// mediaText is a High Performance fallback for the user. The protocol
// does not say who the other viewer is, so neither does this.
func mediaText(err error) string {
	var refused *rfb.MediaRefusedError
	var noDec *viewer.NoDecoderError
	switch {
	case errors.Is(err, rfb.ErrMediaOtherViewer):
		return locales.HpOtherViewer()
	case errors.Is(err, rfb.ErrMediaNotArrived):
		return locales.HpNoMedia()
	case errors.As(err, &noDec):
		return locales.HpNoDecoder(noDec.Codec.String())
	case errors.As(err, &refused):
		return locales.HpRefused(strconv.Itoa(int(refused.Type)), strconv.Itoa(int(refused.Code)))
	}
	return locales.HpUnavailable(strings.TrimPrefix(err.Error(), "rfb: "))
}

// mediaMode is the session's mode, for the panel and the HUD.
func (t *tab) mediaMode() string {
	if t.sess == nil {
		return locales.ModeStandard()
	}
	if t.sess.IsCompanion() {
		hz := t.sess.CompanionRefreshHz()
		detail := decoderName(t.sess.MediaDecoder)
		if t.sess.Media != "" {
			detail = t.sess.Media + " · " + detail
		}
		if hz > 0 {
			return locales.ModeCompanionHz(strconv.Itoa(hz), detail)
		}
		return locales.ModeCompanion(detail)
	}
	if t.sess.Media != "" {
		return locales.ModeHighPerformance(t.sess.Media + " · " + decoderName(t.sess.MediaDecoder))
	}
	return locales.ModeStandard()
}

// decoderName says where a video decoder decodes.
func decoderName(i mf.Info) string {
	switch {
	case i.GPU != "":
		return locales.DecoderHardware(i.GPU)
	case i.Fallback != "":
		return locales.DecoderFallback()
	}
	return locales.DecoderSoftware()
}

// retryMedia asks for High Performance again.
func (t *tab) retryMedia() {
	t.hpNote, t.hpFailed = "", false
	t.sess.RetryHighPerformance()
}

// resizeRefused falls back to Fit scaling for the session.
func (a *app) resizeRefused(t *tab) {
	if !t.dynRefused {
		a.log.Info("the server does not change its size; scaling to fit")
		t.dynRefused, t.dynHint = true, true
	}
}

func (a *app) setName(t *tab, name string) {
	if t.sess != nil && t.server != "" && !t.localHidden { // "": the computer was removed
		c := a.cfg.Computers[t.server]
		c.Name = name
		a.cfg.Computers[t.server] = c
		a.saveConfig()
		if c.Alias != "" {
			name = c.Alias
		}
	}
	t.name = name
	a.setTitle(t, t.sess != nil && t.sess.Encrypted())
}

// setTitle shows the desktop and how it is protected in the title bar,
// as "desktop - MyVNC (ARD DH, encrypted)"; the window shows the active
// tab's.
func (a *app) setTitle(t *tab, encrypted bool) {
	title := appName
	if t.sess != nil {
		enc := "no"
		if encrypted {
			enc = "yes"
		}
		kind := viewer.SecTypeName(t.secType)
		if t.sess.IsRDP() || t.sess.IsCompanion() {
			kind = t.sess.SecurityKind()
		}
		title = locales.TitleSession(t.name, appName, kind, enc)
	}
	if title != t.title {
		t.title = title
		if a.win != nil && t == a.active {
			a.win.SetTitle(title)
		}
	}
}

// The reasons a connection ends that MyVNC gives itself; errorText says
// them in the language shown.
var (
	errAuthCanceled        = errors.New("authentication canceled")
	errUnencryptedCanceled = errors.New("canceled: the connection is not encrypted")
	errHostKeyRejected     = errors.New("the host key was rejected")
	errCertRejected        = errors.New("the server certificate was rejected")
)

// connErrorKind classifies connection failures for calm, actionable recovery copy.
type connErrorKind uint8

const (
	errKindNone connErrorKind = iota
	errKindTimeout
	errKindRefused
	errKindAuth
	errKindSecurity
	errKindIdentity // another host key or certificate than the one trusted
	errKindCanceled // the user answered no to a question
	errKindDropped
	errKindGeneric
)

// classifyError buckets connection errors for calm, actionable recovery copy.
func classifyError(err error, dropped bool) connErrorKind {
	if dropped {
		return errKindDropped
	}
	if err == nil {
		return errKindNone
	}
	for _, no := range []error{errAuthCanceled, errUnencryptedCanceled, errHostKeyRejected, errCertRejected, rfb.ErrSessionSelectionCanceled} {
		if errors.Is(err, no) {
			return errKindCanceled
		}
	}
	var hkm *viewer.HostKeyMismatchError
	var cm *viewer.CertMismatchError
	if errors.As(err, &hkm) || errors.As(err, &cm) {
		return errKindIdentity
	}
	var ne net.Error
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return errKindTimeout
	}
	var ae *rfb.AuthError
	if errors.As(err, &ae) || rdp.IsCredentialProblem(err) || errors.Is(err, companion.ErrAuthFailed) {
		return errKindAuth
	}
	if errors.Is(err, companion.ErrCertificateRejected) {
		return errKindSecurity
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "connection refused") || strings.Contains(low, "actively refused") || strings.Contains(low, "econnrefused"):
		return errKindRefused
	case strings.Contains(low, "timeout") || strings.Contains(low, "timed out") || strings.Contains(low, "deadline exceeded"):
		return errKindTimeout
	case strings.Contains(low, "authentication") || strings.Contains(low, "password") || strings.Contains(low, "credentials"):
		return errKindAuth
	case strings.Contains(low, "tls") || strings.Contains(low, "certificate") || strings.Contains(low, "security type") || strings.Contains(low, "encrypted"):
		return errKindSecurity
	default:
		return errKindGeneric
	}
}

// errorCopy returns the icon, calm headline, and recovery hint for kind; the
// hint is empty where there is nothing to recover from.
func errorCopy(kind connErrorKind) (glyph, title, hint string) {
	switch kind {
	case errKindTimeout:
		return "wifi-off", locales.ErrTitleTimeout(), locales.ErrHintTimeout()
	case errKindRefused:
		return "circle-alert", locales.ErrTitleRefused(), locales.ErrHintRefused()
	case errKindAuth:
		return "key-round", locales.ErrTitleAuth(), locales.ErrHintAuth()
	case errKindSecurity:
		return "circle-alert", locales.ErrTitleSecurity(), locales.ErrHintSecurity()
	case errKindIdentity:
		return "circle-alert", locales.ErrTitleIdentity(), locales.ErrHintIdentity()
	case errKindCanceled:
		return "circle-alert", locales.ErrTitleCanceled(), ""
	case errKindDropped:
		return "wifi-off", locales.ErrTitleDropped(), locales.ErrHintDropped()
	default:
		return "circle-alert", locales.ErrTitleGeneric(), locales.ErrHintGeneric()
	}
}

// errorText is err for the user.
func errorText(err error) string {
	var pe *companion.PairingError
	if errors.As(err, &pe) {
		switch {
		case errors.Is(err, companion.ErrPairingLocked):
			return locales.CompanionPairingLocked()
		case errors.Is(err, companion.ErrPairingCooldown):
			if pe.Message != "" {
				return locales.CompanionPairingCooldownDetail(pe.Message)
			}
			return locales.CompanionPairingCooldown()
		}
	}
	var hkm *viewer.HostKeyMismatchError
	if errors.As(err, &hkm) {
		return locales.ErrIdentityDetail(hkm.Addr, hkm.Fingerprint)
	}
	var cm *viewer.CertMismatchError
	if errors.As(err, &cm) {
		return locales.ErrIdentityDetail(cm.Addr, cm.Fingerprint)
	}
	for _, e := range []struct {
		err error
		say func() string
	}{
		{viewer.ErrNoHost, locales.ErrEmptyServer},
		{viewer.ErrBadHost, locales.ErrBadHost},
		{viewer.ErrBadPort, locales.ErrBadPort},
		{viewer.ErrBadBracket, locales.ErrBadBracket},
		{viewer.ErrBadScheme, locales.ErrBadScheme},
		{errAuthCanceled, locales.ErrAuthCanceled},
		{errUnencryptedCanceled, locales.ErrUnencryptedCanceled},
		{errHostKeyRejected, locales.ErrHostKeyRejected},
		{errCertRejected, locales.ErrCertRejected},
		{rfb.ErrSessionSelectionCanceled, locales.ErrSessionCanceled},
		{companion.ErrScreenLocked, locales.CompanionScreenLockedNoARD},
		{companion.ErrPairingLocked, locales.CompanionPairingLocked},
		{companion.ErrPairingCooldown, locales.CompanionPairingCooldown},
	} {
		if errors.Is(err, e.err) {
			return e.say()
		}
	}
	return err.Error()
}

func (a *app) connect() { a.open(strings.TrimSpace(a.server)) }

// open connects to server in a new tab, or shows the tab open for it.
func (a *app) open(server string) { a.openWith(server, "") }

// openWith is open with the password typed for server in the Add
// computer dialog. Only that computer's new tab gets it; a tab already
// open keeps its own.
func (a *app) openWith(server, pass string) {
	a.openWithUser(server, "", pass)
}

// openWithUser is open with the username and password typed for server in the
// Add computer dialog.
func (a *app) openWithUser(server, user, pass string) {
	target, err := viewer.ParseURL(server)
	if err != nil {
		a.errText = errorText(err)
		return
	}
	a.errText = ""
	for _, t := range a.tabs {
		if t.target == server {
			a.activate(t)
			return
		}
	}
	t := a.newTab()
	t.target, t.server, t.user = server, server, user
	if target.Scheme == viewer.SchemeCompanion {
		t.compToken = pass
	} else {
		t.pass = pass
	}
	if n := a.cfg.Computers[server].DisplayName(); n != "" {
		t.name = n
	}
	a.connectTo(t, server, false)
}

// connectTo connects t to server; again tells a reconnect, which asks
// nothing the user already answered for this session.
func (a *app) connectTo(t *tab, server string, again bool) {
	if t.connecting {
		return
	}
	target, err := viewer.ParseURL(server)
	if err != nil {
		t.errText = errorText(err)
		t.errKind = classifyError(err, false)
		return
	}
	a.proto = target.Scheme // the Add computer dialog starts there next time
	switch target.Scheme {
	case viewer.SchemeRDP:
		if a.useNativeRDP() {
			a.connectRDP(t, target, server)
		} else {
			a.connectPureRDP(t, target, server, again)
		}
	case viewer.SchemeCompanion:
		a.disconnectRDP(t)
		a.connectCompanion(t, target, server, target.Addr(), nil, false, again)
	default: // VNC / ARD connect directly; MDP is offered calmly in-session.
		a.disconnectRDP(t)
		if again {
			if addr, ok := t.mdp.reconnectMDPAddr(a.cfg.EffectiveCompanionMode() != "off"); ok {
				a.connectCompanion(t, target, server, addr, nil, true, true)
				return
			}
		}
		a.connectRFB(t, target, server, again)
	}
}

type rfbConnectParams struct {
	target       viewer.Target
	addr         string
	secTypes     []uint32
	cfg          viewer.Config
	user         string
	pass         string
	again        bool
	limit30      bool
	initSize     image.Point
	initDensity  int
	hasPrevSess  bool
	prevW        int
	prevH        int
	localHidden  bool
	lockedBridge bool
	compParams   companionConnectParams
	rejected     bool // the last sign-in was not accepted: the prompt says so
}

func (a *app) prepareRFB(t *tab, target viewer.Target, server string, again bool) rfbConnectParams {
	// An explicit vnc://, ard:// or rdp:// scheme pins the protocol; a bare
	// address stays VNC and Apple's dialect is still detected on the wire.
	// The computer's own authentication choice outranks the scheme and
	// loses only to the command line's -SecurityTypes.
	secTypes := a.cfg.SecurityAllowList(server, a.secTypes, target.Scheme.SecurityTypes())
	if t.localHidden {
		secTypes = []uint32{rfb.SecTypeVncAuth, rfb.SecTypeNone}
	}
	cfg, user, pass := a.cfg, a.user, t.pass
	if t.user != "" {
		user = t.user
	} else if c := cfg.Computers[server]; c.Username != "" {
		user = c.Username // the account this server last took
	}
	limit30 := false
	if again {
		limit30 = t.rc.limit30
	}
	var initSize image.Point
	var initDensity int
	if cfg.HighPerformance && cfg.DynamicResolution && !cfg.TwoDisplays {
		initSize, initDensity = a.initialDisplaySize(cfg)
	}
	var hasPrev bool
	var prevW, prevH int
	if t.sess != nil {
		hasPrev = true
		prevW, prevH = t.sess.Size()
	}
	var compParams companionConnectParams
	if !t.localHidden && target.Host != "" && cfg.EffectiveCompanionMode() != "off" {
		compParams = a.prepareCompanion(t, cfg)
	}
	return rfbConnectParams{
		target:      target,
		addr:        target.Addr(),
		secTypes:    secTypes,
		cfg:         cfg,
		user:        user,
		pass:        pass,
		again:       again,
		limit30:     limit30,
		initSize:    initSize,
		initDensity: initDensity,
		hasPrevSess: hasPrev,
		prevW:       prevW,
		prevH:       prevH,
		localHidden: t.localHidden,
		compParams:  compParams,
		rejected:    t.authRejected,
	}
}

func (a *app) connectRFB(t *tab, target viewer.Target, server string, again bool) {
	if !again && !t.localHidden {
		a.cfg.AddServer(server)
		a.cfg.Username = a.user
		a.saveConfig()
	}
	t.mdp.onRFBConnectStart()
	ctx, cancel := context.WithCancel(context.Background())
	t.connecting, t.since, t.cancel = true, time.Now(), cancel
	t.stage, t.step, t.target = stageConnect, locales.StepConnecting, server
	if !again {
		t.errText = ""
		t.errKind = errKindNone
	}
	p := a.prepareRFB(t, target, server, again)
	t.openSize, t.openDensity = p.initSize, p.initDensity
	go func() {
		defer cancel()
		a.runRFB(ctx, t, server, p)
	}()
}

func (a *app) runRFB(ctx context.Context, t *tab, server string, p rfbConnectParams) {
	addr, secTypes, cfg, user, pass, again := p.addr, p.secTypes, p.cfg, p.user, p.pass, p.again
	lg := a.log.With("addr", addr)
	lg.Info("connecting", "server", server, "reconnect", again)
	// What the session authenticates with, for keeping it after:
	// used is the password, usedUser the account.
	var used, usedUser string
	var fromStore, typed, warned bool
	// Once a sign-in was refused the user is asked: a stored record would
	// replace the account name typed, and send its password again.
	useStore, rejected := cfg.Remember && !p.rejected, p.rejected
	var secType atomic.Uint32
	clientName, _ := os.Hostname()
	opt := rfb.Options{
		Username:      user,
		ClientName:    clientName,
		Shared:        cfg.Shared,
		Encodings:     cfg.EncodingList(),
		AutoSelect:    cfg.AutoSelect(),
		Logger:        lg,
		MaxClipboard:  cfg.ClipboardKiB << 10,
		SecurityTypes: secTypes,
		OnWaitingForApproval: func(string) {
			a.post(func() {
				if t.connecting {
					t.stage = stageAuthenticate
					t.step = locales.StepWaitingApproval
				}
			})
		},
		ChooseSession: func(req rfb.SessionRequest) (rfb.SessionAnswer, error) {
			return a.chooseSession(ctx, t, req)
		},
		OnSecurityType: func(st uint32) {
			secType.Store(st)
			a.post(func() {
				if t.connecting {
					t.stage = stageAuthenticate
					t.step = locales.StepAuthenticating
				}
			})
		},
		Password: func() (string, string, error) {
			st := secType.Load()
			if !p.localHidden && viewer.PasswordUnprotected(st) && !again && !warned && !slices.Contains(cfg.Unencrypted, addr) {
				warned = true
				if err := a.warnUnencrypted(ctx, t, addr, st); err != nil {
					return "", "", err
				}
			}
			kind := kindOf(st)
			userNeeded := viewer.NeedsUsername(st)
			if pass == "" && useStore {
				if c, ok := a.loadCredential(addr, kind); ok {
					if c.User != "" {
						user = c.User
					}
					pass, fromStore = c.Pass, c.Pass != ""
				}
			}
			// ARD, Mac authentication, MS Logon II and Plain need the
			// account name too; a password alone authenticates nothing.
			msg, prefill := "", ""
			if userNeeded && user == "" {
				msg, prefill = locales.AuthNeedsAccount(), pass
			} else if pass == "" && rejected {
				msg = locales.AuthRejected()
			}
			if pass == "" || msg != "" {
				r, err := ask(a, ctx, func() {
					t.authUserNeeded = userNeeded
					t.authOpen, t.authUser, t.authPass, t.authMsg = true, user, prefill, msg
				}, &t.authReply)
				if err != nil {
					return "", "", err
				}
				if !r.ok {
					return "", "", errAuthCanceled
				}
				user, pass, typed, fromStore = r.user, r.pass, true, false
			}
			used, usedUser = pass, user
			return user, pass, nil
		},
		VerifyHostKey: func(key []byte, fp string) error { return a.verifyHostKey(ctx, t, addr, key, fp) },
		VerifyCertificate: func(certs []*x509.Certificate, verr error) error {
			return a.verifyCert(ctx, t, addr, certs[0], verr)
		},
	}
	if cfg.HighPerformance {
		hp := &rfb.HighPerformance{ // only an ARD server takes it
			MaxKbps: cfg.MaxKbps, GOP: cfg.GOP, MaxFPS: cfg.MaxFPS,
			Offer: media.Params{Codecs: cfg.OfferCodecs()},
		}
		if cfg.TwoDisplays {
			w, h := 0, 0
			if p.hasPrevSess {
				w, h = p.prevW, p.prevH
			}
			hp.Displays = rfb.TwoVirtual(image.Pt(w, h))
		} else if p.initSize != (image.Point{}) {
			hp.Size, hp.Density = p.initSize, p.initDensity
		}
		opt.HighPerformance = hp
		if p.limit30 {
			opt.HighPerformance.Offer.Flags = media.DefaultFlags &^ media.Flag60FPS
		}
	}
	s, err := viewer.Connect(ctx, addr, opt, cfg.DecoderMode(), a.post)
	var ae *rfb.AuthError
	if errors.As(err, &ae) && fromStore && !typed {
		// A remembered record the server no longer takes: ask, once,
		// in this same connection rather than sending the user back
		// to Connect for nothing.
		lg.Info("remembered credentials were rejected; asking", "reason", ae.Reason)
		pass, fromStore, useStore, rejected = "", false, false, true
		s, err = viewer.Connect(ctx, addr, opt, cfg.DecoderMode(), a.post)
	}
	if s != nil {
		s.SetFramePoster(a.framePost(), a.bump)
	}
	if err == nil && used != "" && cfg.Remember && !p.localHidden {
		a.saveCredential(addr, kindOf(s.SecurityType()), credential{User: usedUser, Pass: used})
	}
	if ctx.Err() != nil && err != nil {
		err = nil // canceled
	}
	if err != nil {
		if p.lockedBridge && classifyError(err, false) == errKindRefused {
			err = companion.ErrScreenLocked
		}
		lg.Info("connection failed", "err", err)
	}
	if usedUser == "" {
		usedUser = user // no password was asked for, as with security type None
	}
	a.post(func() { a.connected(t, s, server, addr, usedUser, used, err) })
	if s == nil {
		return
	}
	lg.Info("connected", "security", viewer.SecTypeName(s.SecurityType()), "encrypted", s.Encrypted())
	if !p.localHidden && !p.lockedBridge && p.target.Host != "" && cfg.EffectiveCompanionMode() != "off" {
		compAddr := net.JoinHostPort(p.target.Host, strconv.Itoa(cfg.EffectiveCompanionPort()))
		go a.watchMDPUpgradeOffer(ctx, t, p.target, server, compAddr, p.compParams)
	}
	err = s.Run()
	lg.Info("session ended", "err", err)
	a.post(func() { a.disconnected(t, s, err) })
}

// ask shows a prompt on the main thread and waits for its answer on the
// connection goroutine.
func ask[T any](a *app, ctx context.Context, open func(), reply *chan T) (T, error) {
	ch := make(chan T, 1)
	a.post(func() {
		*reply = ch
		open()
	})
	select {
	case v := <-ch:
		return v, nil
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// warnUnencrypted asks before a password goes over a connection that
// does not protect it.
func (a *app) warnUnencrypted(ctx context.Context, t *tab, addr string, secType uint32) error {
	i, err := ask(a, ctx, func() {
		t.warnOpen = true
		t.warnMsg = locales.UnencryptedMessage(addr, viewer.SecTypeName(secType))
	}, &t.warnReply)
	if err != nil {
		return err
	}
	switch i {
	case 1: // always
		a.post(func() {
			if !slices.Contains(a.cfg.Unencrypted, addr) {
				a.cfg.Unencrypted = append(a.cfg.Unencrypted, addr)
				a.saveConfig()
			}
		})
	case 2: // continue
	default:
		return errUnencryptedCanceled
	}
	return nil
}

func (a *app) verifyHostKey(ctx context.Context, t *tab, addr string, key []byte, fp string) error {
	err := a.known.Check(addr, key, fp)
	if !errors.Is(err, viewer.ErrUnknownHost) {
		return err
	}
	i, err := ask(a, ctx, func() {
		t.keyOpen = true
		t.keyMsg = locales.HostKeyMessage(addr, fp)
	}, &t.keyReply)
	if err != nil {
		return err
	}
	if i != 1 {
		return errHostKeyRejected
	}
	return a.known.Add(addr, key)
}

// chooseSession answers a Mac's ARD session selection prompt. When only one
// choice is available it is taken directly; when both sharing the console
// and opening a separate session are offered, the user chooses.
func (a *app) chooseSession(ctx context.Context, t *tab, req rfb.SessionRequest) (rfb.SessionAnswer, error) {
	switch {
	case req.CanShareConsole && !req.CanOwn:
		return rfb.SessionAnswer{Choice: rfb.SessionShareConsole}, nil
	case !req.CanShareConsole && req.CanOwn:
		return rfb.SessionAnswer{Choice: rfb.SessionOwn}, nil
	case !req.CanShareConsole && !req.CanOwn:
		return rfb.SessionAnswer{}, rfb.ErrSessionSelectionDenied
	}
	i, err := ask(a, ctx, func() {
		t.sessOpen = true
		t.sessMsg = locales.SessionSelectMessage(req.ConsoleUser)
	}, &t.sessReply)
	if err != nil {
		return rfb.SessionAnswer{}, err
	}
	switch i {
	case 1:
		return rfb.SessionAnswer{Choice: rfb.SessionShareConsole}, nil
	case 2:
		return rfb.SessionAnswer{Choice: rfb.SessionOwn}, nil
	default:
		return rfb.SessionAnswer{Choice: rfb.SessionCancel}, nil
	}
}

// verifyCert asks about a certificate that failed verification, unless
// the user trusted it before; a changed one is refused.
func (a *app) verifyCert(ctx context.Context, t *tab, addr string, cert *x509.Certificate, verr error) error {
	err := a.known.CheckCert(addr, cert.Raw)
	if !errors.Is(err, viewer.ErrUnknownHost) {
		return err
	}
	i, err := ask(a, ctx, func() {
		t.certOpen = true
		t.certMsg = locales.CertMessage(addr, fmt.Sprint(verr), cert.Subject.String(), cert.Issuer.String(),
			viewer.CertFingerprint(cert.Raw))
	}, &t.certReply)
	if err != nil {
		return err
	}
	switch i {
	case 1: // always
		return a.known.AddCert(addr, cert.Raw)
	case 2: // once
		return nil
	}
	return errCertRejected
}

func (a *app) connected(t *tab, s *viewer.Session, server, addr, user, pass string, err error) {
	if !a.has(t) {
		if s != nil {
			s.Close() // the tab was closed while it connected
		}
		return
	}
	t.connecting, t.cancel = false, nil
	t.authOpen, t.keyOpen, t.warnOpen, t.certOpen = false, false, false, false
	t.authPairing = false
	if t.mdp.isSwitching() && s == nil {
		a.switchBack(t, server, err)
		return
	}
	t.takenOverBy = ""
	t.ardConflictNote = ""
	// A computer removed while its tab was open stays removed: a
	// reconnect writes nothing of it.
	saved := slices.Contains(a.cfg.Servers, server)
	if err != nil {
		t.mdp.onConnectFailed()
		if c := a.cfg.Computers[server]; saved && c.Last.IsZero() && c.Name == "" && !c.Never {
			c.Never = true // it did not connect once
			a.cfg.Computers[server] = c
			a.saveConfig()
		}
		t.errText = errorText(err)
		t.errKind = classifyError(err, false)
		var ae *rfb.AuthError
		pairingThrottled := errors.Is(err, companion.ErrPairingCooldown) || errors.Is(err, companion.ErrPairingLocked)
		compAuthFail := errors.Is(err, companion.ErrAuthFailed) && !pairingThrottled
		authFail := errors.As(err, &ae) || rdp.IsCredentialProblem(err) || errors.Is(err, companion.ErrAuthFailed)
		if authFail { // another failure says nothing about the last sign-in
			t.authRejected = !compAuthFail && !pairingThrottled
		}
		if authFail && !pairingThrottled {
			if compAuthFail {
				t.compToken = "" // Retry asks again
			} else {
				t.pass = "" // Retry asks again, with the account name typed
				if user != "" {
					t.user = user
				}
			}
		}
		// The user's no, and a changed identity, are not tried again either.
		final := authFail || t.errKind == errKindCanceled || t.errKind == errKindIdentity
		if t.rc.active && !final {
			a.scheduleReconnect(t)
		} else {
			a.endReconnect(t) // the tab shows the error; its transfers wait for Retry
		}
		return
	}
	if s == nil {
		t.mdp.onConnectFailed()
		a.endReconnect(t)
		return // canceled
	}
	t.cancelReconnect()
	t.authRejected = false
	if s.IsCompanion() {
		t.sess, t.addr, t.compToken, t.secType = s, addr, pass, s.SecurityType()
		t.mdp.onCompanionConnected(addr, time.Now())
	} else {
		t.sess, t.addr, t.user, t.pass, t.secType = s, addr, user, pass, s.SecurityType()
		t.mdp.onRFBConnected()
	}
	s.SetRotation(a.cfg.Orientation)
	t.stage, t.step = stageFirstFrame, locales.StepFirstFrame
	if saved {
		t.server = server
		c := a.cfg.Computers[server]
		c.Never = false
		if s.IsCompanion() {
			if hn := strings.TrimSpace(s.CompanionHostName()); hn != "" {
				c.Name = hn
			}
		} else {
			c.Username = user
		}
		c.Last = time.Now()
		a.cfg.Computers[server] = c
		a.credRows = nil // the credentials page reads them again
		// The desktop name is kept by setName when the server tells it.
		a.saveConfig()
	}
	t.emb = emulatemb.New(a.cfg.EmulateMiddleButton, func(x, y int, m uint16) { s.Pointer(m, x, y) })
	t.stats = statsSample{}
	name := a.cfg.Computers[t.server].DisplayName()
	if t.localHidden {
		name = locales.HiddenDesktop()
	}
	t.name, t.buttons, t.swallowed, t.ptrMove, t.errText, t.errKind = name, 0, 0, false, "", errKindNone
	t.wheelPend = nil
	t.scrollAcc = [2]float32{}
	t.ungrabbed, t.menuOpen, t.srvLED = false, false, keymap.LEDUnknown
	t.dyn, t.dynUrgent, t.dynRefused, t.dynHint = viewer.Resizer{}, true, false, false
	if (s.HighPerformance() || s.IsCompanion()) && s.DisplayConfigurationAvailable() && t.openSize != (image.Point{}) {
		t.dyn.Seed(t.openSize)
	} else {
		t.openSize, t.openDensity = image.Point{}, 0
	}
	t.hpNote, t.hpFailed = "", false
	if s.IsCompanion() && s.CompanionCaps()&companion.CapARDConflict != 0 {
		t.ardConflictNote = locales.MdpArdConflictNotice()
	}
	a.setTitle(t, s.Encrypted())
	s.OnName = func(name string) { a.setName(t, name) }
	s.OnEncrypted = func(encrypted bool) {
		if t.sess == s && a.has(t) {
			a.setTitle(t, encrypted)
			if encrypted && t == a.active {
				a.sendClipboard(t) // files copied before the session came up
			}
			if s.FileCopyAvailable() {
				t.xfers.Attach(s, server) // resumes interrupted transfers
			}
		}
	}
	s.OnClipboard = func(text string) {
		// A tab in the background does not replace what the user copied.
		if t == a.active && t.sess == s && !a.cfg.ViewOnly && a.cfg.AcceptClipboard {
			a.svc.WriteClipboard(text)
			if t.clipAsked {
				t.clipAsked = false
				a.notify(locales.ClipboardCopied())
			}
		}
	}
	s.OnBell = a.beep
	s.OnLED = func(state uint32) { a.serverLED(t, state) }
	s.OnResizeRefused = func() { a.resizeRefused(t) }
	s.OnMediaFallback = func(err error) { a.mediaFallback(t, err) }
	s.OnGatherResult = func(r companion.GatherResult) {
		if t.sess == s && a.has(t) {
			a.handleGatherResult(t, r)
		}
	}
	if s.FileCopyAvailable() {
		t.xfers.Attach(s, server)
	}
	if t != a.active {
		s.SetBackground(true)
		s.SetMuted(true)
		return
	}
	a.sendClipboard(t)
	a.fullScreen(a.cfg.FullScreen)
	a.syncKeyboardCapture()
}

// disconnect closes the active tab.
func (a *app) disconnect() {
	if t := a.active; t != nil {
		a.closeTab(t)
	}
}

// connectRDP starts an embedded Microsoft Remote Desktop session. The
// system ActiveX control brings NLA, codecs, audio and clipboard.
func (a *app) connectRDP(t *tab, target viewer.Target, server string) {
	host, port := target.Host, target.Port
	if a.newRDP == nil && a.win == nil {
		return
	}
	a.disconnectRDP(t)
	t.connecting = false
	t.errText = ""
	t.errKind = errKindNone
	var r *win32.RDP
	var err error
	if a.newRDP != nil {
		r, err = a.newRDP()
	} else {
		r, err = win32.NewRDP(a.win.NativeHandle())
	}
	if err != nil {
		t.errText = err.Error()
		t.errKind = classifyError(err, false)
		a.log.Warn("RDP control", "err", err)
		return
	}
	t.rdp, t.rdpAddr = r, server
	a.cfg.AddServer(server)
	a.cfg.Username = a.user
	a.saveConfig()
	addr := target.Addr()
	user, pass := "", t.pass // what was typed for this computer only
	if t.user != "" {
		user = t.user
	} else if c, ok := a.cfg.Computers[server]; ok {
		user = c.Username
	} else {
		user = a.user
	}
	if pass == "" && a.cfg.Remember {
		if c, ok := a.loadCredential(addr, credAccount); ok {
			if c.User != "" {
				user = c.User
			}
			pass = c.Pass
		}
	}
	t.name = rdpTabName(server, a.cfg.Computers[server])
	t.title = t.name + " - " + appName
	if t == a.active && a.win != nil {
		a.win.SetTitle(t.title)
	}
	if a.winScale <= 0 {
		a.winScale = float32(r.DPIPercent()) / 100
	}
	// Below the title bar; rdpView fits it again each frame.
	var w, h int32
	full := false
	if a.win != nil {
		full = a.win.IsFullScreen()
		w, h = win32.ClientRect(a.win.NativeHandle())
	}
	top := a.rdpTop(full)
	r.Fit(0, top, w, h-top)
	r.Show(true)
	account := user // with the domain, as the user gave it
	t.user = account
	domain := ""
	if i := strings.LastIndex(user, `\`); i >= 0 {
		domain, user = user[:i], user[i+1:]
	}
	// A fixed size and scale of the computer, kept for the whole session.
	c := a.cfg.Computers[server]
	t.rdpFixW, t.rdpFixH, t.rdpScale = int32(c.Width), int32(c.Height), int32(c.Scale)
	t.rdpLocal, t.rdpZoomed = c.LocalScale, false
	if t.rdpLocal && (t.rdpFixW <= 0 || t.rdpFixH <= 0) {
		// The control is created with the size of the window at 100%.
		fw, fh := localDesktop(w, h-top, t.localScale(r))
		r.SetDesktop(fw, fh)
	} else {
		r.SetDesktop(t.rdpFixW, t.rdpFixH)
	}
	if r.AdviseErr != nil {
		a.log.Warn("RDP events", "err", r.AdviseErr)
	}
	r.OnEvent = func(name string, arg int32) {
		a.log.Info("RDP event", "event", name, "arg", arg)
	}
	r.OnLogonError = func(code int32) {
		a.log.Info("RDP logon error", "code", code)
	}
	r.OnLoginComplete = func() {
		if a.post != nil {
			a.post(func() { a.rdpLoginComplete(t, r, server, addr, account, pass) })
		}
	}
	r.OnDisconnected = func(reason int32) {
		if a.post != nil {
			a.post(func() { a.rdpDisconnected(t, r, reason) })
		}
	}
	connectFn := (*win32.RDP).Connect
	if a.rdpConnect != nil {
		connectFn = a.rdpConnect
	}
	if err := connectFn(r, host, port, user, pass, domain); err != nil {
		a.log.Warn("RDP connect", "err", err)
		t.errText = err.Error()
		t.errKind = classifyError(err, false)
		a.disconnectRDP(t)
		return
	}
	a.syncKeyboardCapture()
}

func (a *app) rdpLoginComplete(t *tab, r *win32.RDP, server, addr, account, pass string) {
	if !a.has(t) || t.rdp != r {
		return
	}
	t.rdpUp = true
	if slices.Contains(a.cfg.Servers, server) {
		c := a.cfg.Computers[server]
		c.Last = time.Now()
		if account != "" {
			c.Username = account
		}
		if a.cfg.Computers == nil {
			a.cfg.Computers = map[string]viewer.Computer{}
		}
		a.cfg.Computers[server] = c
		a.saveConfig()
		if a.cfg.Remember && pass != "" {
			a.saveCredential(addr, credAccount, credential{User: account, Pass: pass})
		}
		a.credRows = nil
	}
}

func (a *app) rdpDisconnected(t *tab, r *win32.RDP, reason int32) {
	if !a.has(t) || t.rdp != r {
		return
	}
	up, ext := t.rdpUp, r.ExtendedReason()
	msg := r.ErrorDescription(reason)
	if msg == "" {
		msg = locales.Disconnected(fmt.Sprintf("code %d", reason))
	}
	a.log.Info("RDP disconnected", "reason", reason, "extended", ext, "loggedIn", up, "text", msg)
	a.disconnectRDP(t)
	if up && rdpEndedCleanly(reason, ext) {
		a.closeTab(t)
		return
	}
	t.errText = msg
	t.errKind = classifyError(errors.New(msg), up)
}

// rdpEndedCleanly reports whether a Remote Desktop session ended because
// somebody signed out or disconnected it on the remote side: no error to
// show. reason is OnDisconnected's and ext the control's
// ExtendedDisconnectReason, 0 when it has none.
func rdpEndedCleanly(reason, ext int32) bool {
	switch ext {
	case 0:
		return reason == 2 // disconnectReasonRemoteByUser
	case 1, 2, 11, 12: // disconnect and logoff, by a program or the user
		return true
	}
	return false
}

// scheduleRDPResize changes the remote desktop once the window size has
// been stable for 250 ms, matching the Mac viewer's dynamic resolution.
func (a *app) scheduleRDPResize(t *tab, w, h int32) {
	if t.rdp == nil || (w == t.rdpW && h == t.rdpH && t.rdpResize != nil) {
		return
	}
	t.rdpW, t.rdpH = w, h
	a.armRDPResize(t, 250*time.Millisecond, 0)
}

// armRDPResize runs the resize after d. A fixed size, or a fixed scale, is
// sent once the session is up, so it tries again each second until then.
func (a *app) armRDPResize(t *tab, d time.Duration, tries int) {
	if t.rdpResize != nil {
		t.rdpResize.Stop()
	}
	t.rdpResize = time.AfterFunc(d, func() {
		if a.post == nil {
			return
		}
		a.post(func() {
			r := t.rdp
			if r == nil {
				return
			}
			w, h := t.rdpW, t.rdpH
			fixed := t.rdpFixW > 0 && t.rdpFixH > 0
			if fixed {
				w, h = t.rdpFixW, t.rdpFixH
			}
			scale := t.rdpScale
			if t.rdpLocal {
				if !fixed {
					w, h = localDesktop(w, h, t.localScale(r))
				}
				scale = 100
			}
			applied, err := r.ResizeRemoteNow(w, h, scale)
			if applied {
				rw, rh := r.RemoteSize()
				a.log.Info("RDP resize", "width", w, "height", h, "scale", r.Scale(), "fixed", fixed,
					"localScale", t.rdpLocal, "remoteWidth", rw, "remoteHeight", rh, "err", err)
				if fixed && !t.rdpLocal {
					// A fixed desktop larger than the window is scaled
					// down to it; smart sizing never scales up.
					if err := r.SetSmartSizing(true); err != nil {
						a.log.Warn("RDP smart sizing", "err", err)
					}
				}
			}
			if t.rdpLocal && !t.rdpZoomed && r.Connected() {
				// The control zooms the smaller desktop up to the window,
				// as mstsc's Zoom menu: smart sizing only scales down.
				z := t.localScale(r)
				_ = r.SetSmartSizing(false)
				zerr := r.SetZoom(z)
				t.rdpZoomed = zerr == nil
				a.log.Info("RDP zoom", "percent", z, "err", zerr)
			}
			if (fixed || t.rdpLocal || t.rdpScale > 0) && (err != nil || !applied && !r.Connected() || t.rdpLocal && !t.rdpZoomed) && tries < 120 {
				a.armRDPResize(t, time.Second, tries+1)
			}
		})
	})
}

func (a *app) disconnectRDP(t *tab) {
	if t.rdpResize != nil {
		t.rdpResize.Stop()
		t.rdpResize = nil
	}
	if t.rdp != nil {
		t.rdp.Close()
		t.rdp = nil
	}
	t.rdpAddr, t.rdpUp = "", false
	a.setTitle(t, false)
	a.syncKeyboardCapture()
}

// releaseKeys lets go of the keys held in t, whose session is about to be
// closed from this side: the Mac keeps a modifier it never saw released.
func (a *app) releaseKeys(t *tab) {
	if a.sc != nil && t == a.active {
		a.sendKeys(a.sc.Reset())
	}
}

func (a *app) endSession(t *tab) {
	a.saveThumbnail(t.server, t.sess.Snapshot())
	t.sess.ReleaseVideo()
	t.sess, t.emb = nil, nil
	t.xfers.Detach()
	if a.sc != nil && t == a.active {
		a.sc.Reset() // the server is gone: nothing to release
	}
	t.menuOpen = false
	t.gatherAsked = false
	t.mdp.onSessionEnded()
	a.setTitle(t, false)
	a.syncKeyboardCapture()
}

func (a *app) disconnected(t *tab, s *viewer.Session, err error) {
	if t.sess != s || !a.has(t) {
		return // closed by the user
	}
	server := t.target
	a.endSession(t)
	if err == nil {
		a.closeTab(t) // the server ended it
		return
	}
	defer func() {
		// While it reconnects the window stays as it is.
		if t == a.active && !t.rc.active {
			a.fullScreen(false)
		}
	}()
	if errors.Is(err, companion.ErrTakenOver) {
		var to *companion.TakenOverError
		by := ""
		if errors.As(err, &to) {
			by = strings.TrimSpace(to.By)
		}
		if by == "" {
			by = locales.TakenOverAnotherDevice()
		}
		t.takenOverBy = by
		t.errText = ""
		t.errKind = errKindNone
		t.cancelReconnect()
		return
	}
	t.errText = locales.Disconnected(errorText(err))
	t.errKind = classifyError(err, true)
	if a.cfg.Reconnect {
		t.rc = reconnect{server: server, gen: t.rc.gen, limit30: s.Stats().MediaFrameRate30}
		a.scheduleReconnect(t)
	}
}

// reconnectNow cancels the backoff timer for t and retries immediately.
func (a *app) reconnectNow(t *tab) {
	if t == nil || !a.has(t) || !t.rc.active || t.connecting || t.sess != nil {
		return
	}
	if t.rc.timer != nil {
		t.rc.timer.Stop()
		t.rc.timer = nil
	}
	t.rc.gen++
	t.rc.attempt++
	a.connectTo(t, t.rc.server, true)
}

// scheduleReconnect waits before the next try, or gives up.
func (a *app) scheduleReconnect(t *tab) {
	d, ok := viewer.ReconnectDelay(t.rc.attempt)
	if !ok {
		a.log.Info("giving up reconnecting", "server", t.rc.server)
		a.endReconnect(t) // the tab shows the error; its transfers wait for Retry
		return
	}
	t.rc.active, t.rc.due = true, time.Now().Add(d)
	t.rc.gen++
	gen := t.rc.gen
	a.log.Info("reconnecting", "server", t.rc.server, "attempt", t.rc.attempt+1, "in", d)
	t.rc.timer = time.AfterFunc(d, func() {
		a.post(func() {
			if a.has(t) && t.rc.active && t.rc.gen == gen && t.sess == nil {
				t.rc.attempt++
				a.connectTo(t, t.rc.server, true)
			}
		})
	})
}

// endReconnect gives up getting t's session back: without one, full screen
// has nothing to show.
func (a *app) endReconnect(t *tab) {
	was := t.rc.active
	t.cancelReconnect()
	if was && t == a.active {
		a.fullScreen(false)
	}
}

func (t *tab) cancelReconnect() {
	if t.rc.timer != nil {
		t.rc.timer.Stop()
	}
	t.rc = reconnect{gen: t.rc.gen + 1}
}

// tigerParams is TigerVNC's parameter set holding cfg's values.
func tigerParams(cfg *viewer.Config) *params.Viewer {
	p := params.NewViewer()
	p.Shared.Set(cfg.Shared)
	p.AutoSelect.Set(cfg.AutoSelect())
	if !cfg.AutoSelect() {
		p.PreferredEncoding.SetString(cfg.Encoding)
	}
	p.CustomCompressLevel.Set(cfg.Compress != 2)
	p.CompressLevel.Set(cfg.Compress)
	p.QualityLevel.Set(cfg.Quality)
	p.FullScreen.Set(cfg.FullScreen)
	p.RemoteResize.Set(cfg.DynamicResolution)
	p.ViewOnly.Set(cfg.ViewOnly)
	p.EmulateMiddleButton.Set(cfg.EmulateMiddleButton)
	p.AcceptClipboard.Set(cfg.AcceptClipboard)
	p.SendClipboard.Set(cfg.SendClipboard)
	p.VideoDecoding.SetString(cfg.VideoDecoding)
	p.WheelScrollLines.Set(cfg.WheelLines)
	return p
}

// applyParams takes p's values into a.cfg; SecurityTypes and
// ShortcutModifiers hold for this run.
func (a *app) applyParams(p *params.Viewer) {
	c := &a.cfg
	c.Shared = p.Shared.Value()
	c.Encoding = p.PreferredEncoding.Value()
	if p.AutoSelect.Value() {
		c.Encoding = "Auto"
	}
	if p.CustomCompressLevel.Value() {
		c.Compress = p.CompressLevel.Value()
	}
	c.Quality = p.QualityLevel.Value()
	c.FullScreen = p.FullScreen.Value()
	c.DynamicResolution = p.RemoteResize.Value()
	c.ViewOnly = p.ViewOnly.Value()
	c.EmulateMiddleButton = p.EmulateMiddleButton.Value()
	c.AcceptClipboard = p.AcceptClipboard.Value()
	c.SendClipboard = p.SendClipboard.Value()
	c.VideoDecoding = p.VideoDecoding.Value()
	c.WheelLines = p.WheelScrollLines.Value()
	if !p.SecurityTypes.IsDefault() {
		a.secTypes = p.SecTypes()
	}
	a.mods = p.Modifiers()
	if a.sc != nil {
		a.sc.SetModifiers(a.mods)
	}
	if a.settingsOpen {
		a.loadSettings()
	}
}

// loadTiger reads a .tigervnc file into p and returns its server.
func (a *app) loadTiger(p *params.Viewer, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	server, warnings, err := p.Load(f)
	for _, w := range warnings {
		a.log.Warn("loading "+path, "warning", w)
	}
	return server, err
}

// loadRDP reads a .rdp file into a.cfg and returns its rdp:// server URL.
func (a *app) loadRDP(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return a.cfg.ImportRDP(data, filepath.Base(path))
}

// parseArgs reads TigerVNC's command line: parameters, then a server,
// a .tigervnc file or a .rdp file, to connect to at once.
func (a *app) parseArgs(args []string) (server string, err error) {
	args = slices.DeleteFunc(slices.Clone(args), func(s string) bool {
		return s == "-verbose" || s == "--verbose" || s == macHostLaunchAgentBackgroundFlag
	})
	p := tigerParams(&a.cfg)
	rest, err := p.ParseArgs(args)
	if err != nil {
		return "", err
	}
	if len(rest) > 1 {
		return "", fmt.Errorf("Extra argument: %s", rest[1])
	}
	if len(rest) == 1 {
		server = rest[0]
		switch {
		case strings.Contains(server, "://"):
			// A scheme names a server, not a file path, even though its
			// slashes would look like one.
			if _, err := viewer.ParseURL(server); err != nil {
				return "", err
			}
		case viewer.IsRDPFilePath(server):
			if server, err = a.loadRDP(server); err != nil {
				return "", err
			}
		case strings.ContainsAny(server, `/\`):
			if server, err = a.loadTiger(p, server); err != nil {
				return "", err
			}
		}
	}
	a.applyParams(p)
	return server, nil
}

func usage() string {
	var b strings.Builder
	b.WriteString("usage: MyVNC [parameters] [vnc://][host][:displayNum] | ard://host[:port] | rdp://host[:port] | mdp://host[:port] | [parameters] file.tigervnc | file.rdp\n\nParameters:\n")
	for _, p := range tigerParams(&viewer.Config{}).Params() {
		fmt.Fprintf(&b, "  %s - %s (default=%s)\n", p.Name(), p.Description(), p.DefaultStr())
	}
	b.WriteString("  -verbose - debug level in the log, as with MYVNC_LOG=debug in the environment\n")
	b.WriteString("\nOther modes, with the flag as the first argument:\n" +
		"  --mcp [--help] - serve AI agents over MCP on stdin and stdout, without a window\n" +
		"  --serve-hidden [-help] - serve a hidden desktop over VNC, without a window (Windows only)\n")
	return b.String()
}
