// Mac Companion (MDP / MYC1 v1 over TLS 1.3) connection, in-session upgrade,
// lock-screen bridge, and tab lifecycle state machine.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"image"
	"net"
	"os"
	"strings"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

const (
	companionDirectProbeTimeout = 1500 * time.Millisecond
	companionUnlockPollInterval = 2 * time.Second
	companionStableUnlockProbes = 2
	companionBounceWindow       = 45 * time.Second
	companionOfferInitialDelay  = 1 * time.Second
	companionOfferPollInterval  = 8 * time.Second
)

// mdpPhase tracks where a tab sits in the VNC/ARD <-> MDP lifecycle.
type mdpPhase uint8

const (
	mdpIdle         mdpPhase = iota // plain VNC/ARD or direct mdp:// with no handoff active
	mdpSwitching                    // upgradeTabToMDP is moving a live VNC/ARD tab to MDP
	mdpUpgraded                     // tab ran MDP (kept across drops for reconnect / Use Here)
	mdpLockedBridge                 // temporary Standard RFB/ARD session opened to unlock a LockBlocked MDP host
)

// mdpOffer holds a discovered MDP host offered calmly during a live VNC/ARD session.
type mdpOffer struct {
	addr    string
	info    *companion.ProbeInfo
	target  viewer.Target
	paired  bool
	dismiss bool
}

// mdpState owns every piece of MDP upgrade, lock-bridge, and bounce-guard state
// on a tab so transitions update related fields atomically in one place.
type mdpState struct {
	phase      mdpPhase
	addr       string    // active/last MDP host:port while phase == mdpUpgraded
	offer      mdpOffer  // in-session "Switch to MDP" offer on a live VNC/ARD tab
	upgradedAt time.Time // last handoff to MDP (lock-bounce guard)
	autoPaused bool      // lock-bridge auto-upgrade paused after a rapid re-lock
}

func (m *mdpState) isSwitching() bool    { return m.phase == mdpSwitching }
func (m *mdpState) isLockedBridge() bool { return m.phase == mdpLockedBridge }
func (m *mdpState) hasOffer() bool       { return m.offer.addr != "" }
func (m *mdpState) offerPaired() bool    { return m.offer.paired }
func (m *mdpState) showOfferBanner() bool {
	return m.offer.addr != "" && !m.offer.dismiss
}
func (m *mdpState) reconnectMDPAddr(enabled bool) (string, bool) {
	if !enabled || m.phase != mdpUpgraded || m.addr == "" {
		return "", false
	}
	return m.addr, true
}
func (m *mdpState) canAutoUpgradeFromBridge() bool {
	return m.phase == mdpLockedBridge
}

func (m *mdpState) setOffer(addr string, info *companion.ProbeInfo, target viewer.Target, paired bool) {
	m.offer.addr = addr
	m.offer.info = info
	m.offer.target = target
	m.offer.paired = paired
}

func (m *mdpState) dismissOffer() {
	m.offer.dismiss = true
}

func (m *mdpState) currentOffer() (addr string, info *companion.ProbeInfo, target viewer.Target, ok bool) {
	if m.offer.addr == "" {
		return "", nil, viewer.Target{}, false
	}
	return m.offer.addr, m.offer.info, m.offer.target, true
}

func (m *mdpState) beginSwitch(target viewer.Target) {
	m.phase = mdpSwitching
	m.addr = ""
	m.offer = mdpOffer{target: target}
	m.autoPaused = false
	m.upgradedAt = time.Time{}
}

func (m *mdpState) cancelSwitch() viewer.Target {
	target := m.offer.target
	m.phase = mdpIdle
	m.addr = ""
	m.offer.addr, m.offer.info, m.offer.dismiss = "", nil, true
	return target
}

func (m *mdpState) onCompanionConnected(addr string, now time.Time) {
	if m.phase == mdpSwitching {
		m.upgradedAt = now
	}
	m.phase = mdpUpgraded
	m.addr = addr
	m.offer = mdpOffer{}
}

func (m *mdpState) onRFBConnectStart() {
	if m.phase == mdpLockedBridge {
		m.phase = mdpIdle
	}
}

func (m *mdpState) onRFBConnected() {
	if m.phase != mdpLockedBridge {
		m.phase = mdpIdle
	}
	m.addr = ""
	m.offer.addr, m.offer.info = "", nil
}

func (m *mdpState) onConnectFailed() {
	if m.phase == mdpLockedBridge || m.phase == mdpSwitching {
		m.phase = mdpIdle
	}
}

func (m *mdpState) onFallbackToARD() {
	if m.phase == mdpSwitching {
		m.offer.dismiss = true
	}
	m.phase = mdpIdle
	m.addr = ""
}

func (m *mdpState) onSessionEnded() {
	m.offer.addr, m.offer.info = "", nil
	if m.phase == mdpLockedBridge || m.phase == mdpSwitching {
		m.phase = mdpIdle
	}
}

func (m *mdpState) enterLockBridge(now time.Time) (paused bool) {
	if !m.upgradedAt.IsZero() && now.Sub(m.upgradedAt) < companionBounceWindow {
		m.autoPaused = true
	}
	m.addr = ""
	if m.autoPaused {
		m.phase = mdpIdle
		return true
	}
	m.phase = mdpLockedBridge
	return false
}

func (m *mdpState) markAutoUpgraded(now time.Time) {
	m.phase = mdpIdle
	m.upgradedAt = now
}

type companionOutcome uint8

const (
	companionOutcomeDone companionOutcome = iota
	companionOutcomeFallbackARD
	companionOutcomeScreenLocked
)

type companionConnectParams struct {
	cfg        viewer.Config
	clientName string
	logicalW   uint16
	logicalH   uint16
	scaleMilli uint16
	maxFPS     uint16
	initW      int
	initH      int
	initDens   int
	tokenPref  string
	probeFn    func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error)
	dialFn     func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (a *app) prepareCompanion(t *tab, cfg viewer.Config) companionConnectParams {
	initSize, initDensity := a.initialDisplaySize(cfg)
	dens := max(initDensity, 1)
	probeFn := a.companionProbe
	if probeFn == nil {
		probeFn = companion.Probe
	}
	clientName, _ := os.Hostname()
	return companionConnectParams{
		cfg:        cfg,
		clientName: clientName,
		logicalW:   uint16(min(max(initSize.X/dens, 0), 65535)),
		logicalH:   uint16(min(max(initSize.Y/dens, 0), 65535)),
		scaleMilli: uint16(min(max(dens*1000, 1000), 65535)),
		maxFPS:     uint16(cfg.EffectiveCompanionFPS()),
		initW:      initSize.X,
		initH:      initSize.Y,
		initDens:   initDensity,
		tokenPref:  t.compToken,
		probeFn:    probeFn,
		dialFn:     a.companionDial,
	}
}

// connectCompanion connects t directly to an MDP (MyVNC Display Protocol) host.
func (a *app) connectCompanion(t *tab, target viewer.Target, server, compAddr string, probed *companion.ProbeInfo, fallbackToARD bool, again bool) {
	a.disconnectRDP(t)
	if !again {
		a.cfg.AddServer(server)
		a.cfg.Username = a.user
		a.saveConfig()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.connecting, t.since, t.cancel = true, time.Now(), cancel
	t.stage, t.step, t.target = stageConnect, locales.StepConnecting, server
	if !again {
		t.errText = ""
		t.errKind = errKindNone
	}
	compParams := a.prepareCompanion(t, a.cfg)
	ardPort := a.companionARDPort
	if ardPort <= 0 {
		ardPort = 5900
	}
	ardTarget := target
	if target.Scheme == viewer.SchemeCompanion {
		ardTarget = viewer.Target{Scheme: viewer.SchemeVNC, Host: target.Host, Port: ardPort}
	}
	rfbParams := a.prepareRFB(t, ardTarget, server, again)
	t.openSize = viewer.TargetSize(float32(compParams.initW), float32(compParams.initH), 1)
	t.openDensity = compParams.initDens

	go func() {
		defer cancel()
		info := probed
		if info == nil {
			pctx, pcancel := context.WithTimeout(ctx, companionDirectProbeTimeout)
			pinfo, perr := compParams.probeFn(pctx, compAddr, companion.Options{
				ClientName:    compParams.clientName,
				LogicalWidth:  compParams.logicalW,
				LogicalHeight: compParams.logicalH,
				ScaleMilli:    compParams.scaleMilli,
				MaxFPS:        compParams.maxFPS,
				DialContext:   compParams.dialFn,
			})
			pcancel()
			if ctx.Err() != nil {
				a.post(func() { a.connected(t, nil, server, compAddr, "", "", nil) })
				return
			}
			if perr == nil && pinfo != nil {
				info = pinfo
			}
		}
		if info != nil && info.Welcome.Caps.LockBlocked() {
			a.bridgeLockedToARD(ctx, t, target, server, compAddr, fallbackToARD, compParams, rfbParams)
			return
		}
		switch a.runCompanion(ctx, t, server, compAddr, info, fallbackToARD, true, compParams) {
		case companionOutcomeFallbackARD:
			a.post(func() {
				if a.has(t) {
					t.mdp.onFallbackToARD()
				}
			})
			if fallbackToARD {
				a.runRFB(ctx, t, server, rfbParams)
			}
		case companionOutcomeScreenLocked:
			a.bridgeLockedToARD(ctx, t, target, server, compAddr, fallbackToARD, compParams, rfbParams)
		}
	}()
}

// bridgeLockedToARD connects via macOS Screen Sharing (Standard RFB/ARD) when
// a locked host cannot serve its lock screen (Caps.LockBlocked): an older
// MyVNC, or a macOS version where that is unverified. Hosts with
// CapDirectUnlock never come here: macOS locks the screen again when a Screen
// Sharing session that began locked ends, so the handoff to MDP costs the
// user a second sign-in.
//
// Crucially, this bridge forces Standard RFB (HighPerformance=false,
// DynamicResolution=false, no ARD Virtual Display): Apple's screensharingd
// automatically locks the Mac ~15s after an ARD High Performance Virtual
// Display disconnects, which would otherwise tear down the freshly upgraded
// MDP session and bounce the user back to ARD in an infinite loop.
func (a *app) bridgeLockedToARD(ctx context.Context, t *tab, target viewer.Target, server, compAddr string, fallbackToARD bool, compParams companionConnectParams, rfbParams rfbConnectParams) {
	rfbParams.cfg.HighPerformance = false
	rfbParams.cfg.DynamicResolution = false
	rfbParams.initSize = image.Point{}
	rfbParams.initDensity = 0

	pauseCh := make(chan bool, 1)
	a.post(func() {
		if !a.has(t) {
			pauseCh <- true
			return
		}
		pauseCh <- t.mdp.enterLockBridge(time.Now())
	})
	var paused bool
	select {
	case paused = <-pauseCh:
	case <-ctx.Done():
		return
	}

	if paused {
		a.log.Info("companion re-locked shortly after upgrade; staying on VNC/ARD without auto-bouncing", "addr", compAddr)
		rfbParams.lockedBridge = false
		a.runRFB(ctx, t, server, rfbParams)
		return
	}

	rfbParams.lockedBridge = true
	a.post(func() { a.notify(locales.CompanionLockedFallback()) })
	go a.watchCompanionUnlock(ctx, t, target, server, compAddr, fallbackToARD, compParams)
	a.runRFB(ctx, t, server, rfbParams)
}

func (a *app) watchCompanionUnlock(ctx context.Context, t *tab, target viewer.Target, server, compAddr string, fallbackToARD bool, p companionConnectParams) {
	interval := a.companionUnlockInterval
	if interval <= 0 {
		interval = companionUnlockPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	unlockedStreak := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			readyCh := make(chan bool, 1)
			a.post(func() {
				readyCh <- a.has(t) && t.sess != nil && !t.sess.IsCompanion() && t.mdp.canAutoUpgradeFromBridge()
			})
			select {
			case ready := <-readyCh:
				if !ready {
					unlockedStreak = 0
					continue
				}
			case <-ctx.Done():
				return
			}

			pctx, pcancel := context.WithTimeout(ctx, companionDirectProbeTimeout)
			info, err := p.probeFn(pctx, compAddr, companion.Options{
				ClientName:    p.clientName,
				LogicalWidth:  p.logicalW,
				LogicalHeight: p.logicalH,
				ScaleMilli:    p.scaleMilli,
				MaxFPS:        p.maxFPS,
				DialContext:   p.dialFn,
			})
			pcancel()
			if err != nil || info == nil || info.Welcome.Caps.LockBlocked() {
				unlockedStreak = 0
				continue
			}

			// Require two consecutive unlocked probes so loginwindow finishes
			// transitioning to the user desktop before handing off to MDP.
			unlockedStreak++
			if unlockedStreak < companionStableUnlockProbes {
				continue
			}

			// The Mac is now stably unlocked; upgrade the temporary Standard ARD session to MDP.
			done := make(chan bool, 1)
			a.post(func() {
				if !a.has(t) || t.sess == nil || t.sess.IsCompanion() || !t.mdp.canAutoUpgradeFromBridge() {
					done <- false
					return
				}
				old := t.sess
				a.releaseKeys(t)
				a.endSession(t)
				t.mdp.markAutoUpgraded(time.Now())
				old.Close()
				a.notify(locales.CompanionUnlockedUpgrading())
				a.connectCompanion(t, target, server, compAddr, info, fallbackToARD, false)
				done <- true
			})
			select {
			case upgraded := <-done:
				if upgraded {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}
}

// watchMDPUpgradeOffer periodically probes the MDP host port during an active
// VNC/ARD session so users who enable "Share This Mac" later (or connected
// before the host was ready) receive a calm in-session prompt to upgrade.
func (a *app) watchMDPUpgradeOffer(ctx context.Context, t *tab, target viewer.Target, server, compAddr string, p companionConnectParams) {
	if p.probeFn == nil {
		return
	}
	interval := a.companionOfferInterval
	if interval <= 0 {
		interval = companionOfferPollInterval
	}
	initialDelay := min(companionOfferInitialDelay, interval)
	timer := time.NewTimer(initialDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			checkCh := make(chan bool, 1)
			a.post(func() {
				checkCh <- a.has(t) && t.sess != nil && !t.sess.IsCompanion() && !t.sess.IsRDP() && !t.mdp.hasOffer()
			})
			select {
			case ok := <-checkCh:
				if !ok {
					return
				}
			case <-ctx.Done():
				return
			}

			pctx, pcancel := context.WithTimeout(ctx, companionDirectProbeTimeout)
			info, err := p.probeFn(pctx, compAddr, companion.Options{
				ClientName:    p.clientName,
				LogicalWidth:  p.logicalW,
				LogicalHeight: p.logicalH,
				ScaleMilli:    p.scaleMilli,
				MaxFPS:        p.maxFPS,
				DialContext:   p.dialFn,
			})
			pcancel()
			if err != nil || info == nil || info.Welcome.Caps.LockBlocked() {
				timer.Reset(interval)
				continue
			}

			paired := p.tokenPref != ""
			if !paired && p.cfg.Remember {
				c, ok := a.loadCredential(compAddr, credCompanion)
				paired = ok && c.Pass != ""
			}
			a.post(func() {
				if !a.has(t) || t.sess == nil || t.sess.IsCompanion() || t.sess.IsRDP() {
					return
				}
				t.mdp.setOffer(compAddr, info, target, paired)
			})
			return
		}
	}
}

// upgradeTabToMDP seamlessly upgrades an active VNC/ARD tab to the discovered
// MDP host on the same machine. When that fails or the user cancels, the tab
// returns to the connection it had (switchBack).
func (a *app) upgradeTabToMDP(t *tab) {
	if t == nil || !a.has(t) || t.sess == nil || t.sess.IsCompanion() {
		return
	}
	compAddr, info, target, ok := t.mdp.currentOffer()
	if !ok {
		return
	}
	server := t.target
	if server == "" {
		server = t.server
	}
	t.menuOpen = false
	old := t.sess
	a.releaseKeys(t)
	a.endSession(t)
	old.Close()
	t.mdp.beginSwitch(target)
	a.connectCompanion(t, target, server, compAddr, info, true, true)
}

// switchBack reconnects t the way it was before upgradeTabToMDP, after the
// switch failed with err or, with nil, was canceled. The offer stays in the
// session panel but does not pop up again.
func (a *app) switchBack(t *tab, server string, err error) {
	target := t.mdp.cancelSwitch()
	if err != nil {
		if errors.Is(err, companion.ErrAuthFailed) {
			t.compToken = "" // the next switch asks again
		}
		a.notifyError(locales.MdpSwitchFailed(errorText(err)))
	}
	a.connectRFB(t, target, server, true)
}

// runCompanion runs the Mac Companion connect, auth prompt, retry, and session
// loop on a background goroutine.
func (a *app) runCompanion(ctx context.Context, t *tab, server, compAddr string, probed *companion.ProbeInfo, fallbackToARD, bridgeLocked bool, p companionConnectParams) companionOutcome {
	lg := a.log.With("addr", compAddr, "proto", "companion")
	if probed != nil {
		lg.Info("connecting to Mac Companion", "server", server, "host", probed.Welcome.HostName, "refreshHz", probed.Welcome.RefreshHz)
	} else {
		lg.Info("connecting to Mac Companion", "server", server)
	}

	token := p.tokenPref
	var fromStore, typed bool
	if token == "" && p.cfg.Remember {
		if c, ok := a.loadCredential(compAddr, credCompanion); ok && c.Pass != "" {
			token, fromStore = c.Pass, true
		}
	}

	promptToken := func(rejected bool) (string, error) {
		msg := locales.CompanionTokenPrompt()
		if rejected {
			msg = locales.CompanionTokenRejected()
		}
		r, err := ask(a, ctx, func() {
			t.stage = stageAuthenticate
			t.step = locales.StepAuthenticating
			t.authUserNeeded = false
			t.authPairing = true
			t.authOpen, t.authUser, t.authPass, t.authMsg = true, "", "", msg
		}, &t.authReply)
		if err != nil {
			return "", err
		}
		if !r.ok {
			return "", errAuthCanceled
		}
		return strings.TrimSpace(r.pass), nil
	}

	if token == "" {
		tok, err := promptToken(false)
		if errors.Is(err, errAuthCanceled) && fallbackToARD {
			return companionOutcomeFallbackARD
		}
		if err != nil {
			if ctx.Err() != nil {
				err = nil
			}
			a.post(func() { a.connected(t, nil, server, compAddr, "", "", err) })
			return companionOutcomeDone
		}
		if tok == "" {
			if fallbackToARD {
				return companionOutcomeFallbackARD
			}
			a.post(func() { a.connected(t, nil, server, compAddr, "", "", companion.ErrAuthFailed) })
			return companionOutcomeDone
		}
		token, typed = tok, true
	}

	buildOpt := func(tok string) companion.Options {
		return companion.Options{
			ClientName:    p.clientName,
			Token:         tok,
			LogicalWidth:  p.logicalW,
			LogicalHeight: p.logicalH,
			ScaleMilli:    p.scaleMilli,
			MaxFPS:        p.maxFPS,
			MaxKbps:       p.cfg.MaxKbps,
			Logger:        lg,
			DialContext:   p.dialFn,
			VerifyCertificate: func(certs []*x509.Certificate, verr error) error {
				if verr == nil {
					return nil
				}
				return a.verifyCert(ctx, t, compAddr, certs[0], verr)
			},
			OnPhase: func(phase string) {
				a.post(func() {
					if !t.connecting {
						return
					}
					if phase == "authenticating" {
						t.stage = stageAuthenticate
						t.step = locales.StepAuthenticating
					} else {
						t.stage = stageConnect
						t.step = locales.StepConnecting
					}
				})
			},
		}
	}

	s, err := viewer.ConnectCompanion(ctx, compAddr, buildOpt(token), p.cfg.DecoderMode(), a.post)
	if errors.Is(err, companion.ErrScreenLocked) && bridgeLocked {
		return companionOutcomeScreenLocked
	}
	isPairingThrottled := errors.Is(err, companion.ErrPairingCooldown) || errors.Is(err, companion.ErrPairingLocked)
	if errors.Is(err, companion.ErrAuthFailed) && !isPairingThrottled && fromStore && !typed {
		lg.Info("stored companion token rejected; asking")
		tok, perr := promptToken(true)
		if errors.Is(perr, errAuthCanceled) && fallbackToARD {
			return companionOutcomeFallbackARD
		}
		if perr != nil {
			err = perr
		} else if tok == "" {
			if fallbackToARD {
				return companionOutcomeFallbackARD
			}
			err = companion.ErrAuthFailed
		} else {
			token, typed, fromStore = tok, true, false
			s, err = viewer.ConnectCompanion(ctx, compAddr, buildOpt(token), p.cfg.DecoderMode(), a.post)
			if errors.Is(err, companion.ErrScreenLocked) && bridgeLocked {
				return companionOutcomeScreenLocked
			}
		}
	}

	if ctx.Err() != nil {
		if s != nil {
			s.Close()
			s = nil
		}
		err = nil // canceled
	} else {
		if s != nil {
			s.SetFramePoster(a.framePost(), a.bump)
		}
		if err == nil && token != "" && p.cfg.Remember {
			a.saveCredential(compAddr, credCompanion, credential{Pass: token})
		}
	}
	if err != nil {
		lg.Info("companion connection failed", "err", err)
	}
	a.post(func() { a.connected(t, s, server, compAddr, "", token, err) })
	if s == nil {
		return companionOutcomeDone
	}
	lg.Info("connected", "security", s.SecurityKind(), "encrypted", s.Encrypted(), "refreshHz", s.CompanionRefreshHz())
	err = s.Run()
	lg.Info("session ended", "err", err)
	a.post(func() { a.disconnected(t, s, err) })
	return companionOutcomeDone
}

// handleGatherResult tells the user why a requested Gather windows did
// nothing. Moved windows are visible on their own, and the host also gathers
// on every connect, which nobody asked for and is not worth a toast.
func (a *app) handleGatherResult(t *tab, r companion.GatherResult) {
	if !a.has(t) || !t.gatherAsked {
		return
	}
	t.gatherAsked = false
	switch r.Status {
	case companion.GatherOK:
		if r.Moved == 0 && r.Restored == 0 {
			a.notify(locales.GatherNoWindows())
		}
	case companion.GatherNoPermission:
		a.notifyError(locales.GatherNoPermission())
	case companion.GatherNoVirtualDisplay:
		a.notifyError(locales.GatherNoVirtualDisplay())
	}
}
