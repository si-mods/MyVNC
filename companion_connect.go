// Mac Companion (MYC1 v1 over TLS 1.3) auto-upgrade, fallback, and
// connection orchestration.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

const companionProbeTimeout = 250 * time.Millisecond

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

// probeAndConnect probes addr:CompanionPort on a background goroutine before
// choosing between Mac Companion and standard VNC/ARD.
func (a *app) probeAndConnect(t *tab, target viewer.Target, server, mode string, again bool) {
	if !again {
		a.cfg.AddServer(server)
		a.cfg.Username = a.user
		a.saveConfig()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.connecting, t.cancel = true, cancel
	t.stage, t.step, t.target = stageConnect, locales.StepConnecting, server
	if !again {
		t.errText = ""
		t.errKind = errKindNone
	}

	compAddr := net.JoinHostPort(target.Host, strconv.Itoa(a.cfg.EffectiveCompanionPort()))
	compParams := a.prepareCompanion(t, a.cfg)
	rfbParams := a.prepareRFB(t, target, server, again)
	t.openSize, t.openDensity = rfbParams.initSize, rfbParams.initDensity
	lg := a.log.With("addr", target.Addr(), "companion", compAddr)

	go func() {
		defer cancel()
		pctx, pcancel := context.WithTimeout(ctx, companionProbeTimeout)
		info, perr := compParams.probeFn(pctx, compAddr, companion.Options{
			ClientName:    compParams.clientName,
			LogicalWidth:  compParams.logicalW,
			LogicalHeight: compParams.logicalH,
			ScaleMilli:    compParams.scaleMilli,
			MaxFPS:        compParams.maxFPS,
			DialContext:   compParams.dialFn,
		})
		pcancel()

		if ctx.Err() != nil {
			a.post(func() { a.connected(t, nil, server, target.Addr(), "", "", nil) })
			return
		}
		if perr == nil && info != nil {
			lg.Info("companion probe succeeded; upgrading connection")
			if a.runCompanion(ctx, t, server, compAddr, info, mode == "auto", compParams) {
				lg.Info("companion declined; falling back to VNC/ARD")
				a.runRFB(ctx, t, server, rfbParams)
			}
			return
		}
		if mode == "only" {
			if perr == nil {
				perr = errors.New(locales.CompanionUnreachable())
			}
			lg.Info("companion probe failed in companion-only mode", "err", perr)
			a.post(func() { a.connected(t, nil, server, compAddr, "", "", perr) })
			return
		}
		lg.Debug("companion probe failed; proceeding with VNC/ARD", "err", perr)
		a.runRFB(ctx, t, server, rfbParams)
	}()
}

// connectCompanion connects t directly to a Mac Companion host (companion://).
func (a *app) connectCompanion(t *tab, target viewer.Target, server, compAddr string, probed *companion.ProbeInfo, fallbackToARD bool, again bool) {
	a.disconnectRDP(t)
	if !again {
		a.cfg.AddServer(server)
		a.cfg.Username = a.user
		a.saveConfig()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.connecting, t.cancel = true, cancel
	t.stage, t.step, t.target = stageConnect, locales.StepConnecting, server
	if !again {
		t.errText = ""
		t.errKind = errKindNone
	}
	compParams := a.prepareCompanion(t, a.cfg)
	var rfbParams rfbConnectParams
	if fallbackToARD {
		rfbParams = a.prepareRFB(t, target, server, again)
	}
	t.openSize = viewer.TargetSize(float32(compParams.initW), float32(compParams.initH), 1)
	t.openDensity = compParams.initDens

	go func() {
		defer cancel()
		if a.runCompanion(ctx, t, server, compAddr, probed, fallbackToARD, compParams) && fallbackToARD {
			a.runRFB(ctx, t, server, rfbParams)
		}
	}()
}

// runCompanion runs the Mac Companion connect, auth prompt, retry, and session
// loop on a background goroutine. It returns true when fallbackToARD is enabled
// and the user canceled the pairing token prompt so the caller can fall back to
// VNC/ARD cleanly.
func (a *app) runCompanion(ctx context.Context, t *tab, server, compAddr string, probed *companion.ProbeInfo, fallbackToARD bool, p companionConnectParams) (fallback bool) {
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
			return true
		}
		if err != nil {
			if ctx.Err() != nil {
				err = nil
			}
			a.post(func() { a.connected(t, nil, server, compAddr, "", "", err) })
			return false
		}
		if tok == "" {
			if fallbackToARD {
				return true
			}
			a.post(func() { a.connected(t, nil, server, compAddr, "", "", companion.ErrAuthFailed) })
			return false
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
	if errors.Is(err, companion.ErrAuthFailed) && fromStore && !typed {
		lg.Info("stored companion token rejected; asking")
		tok, perr := promptToken(true)
		if errors.Is(perr, errAuthCanceled) && fallbackToARD {
			return true
		}
		if perr != nil {
			err = perr
		} else if tok == "" {
			if fallbackToARD {
				return true
			}
			err = companion.ErrAuthFailed
		} else {
			token, typed, fromStore = tok, true, false
			s, err = viewer.ConnectCompanion(ctx, compAddr, buildOpt(token), p.cfg.DecoderMode(), a.post)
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
		return false
	}
	lg.Info("connected", "security", s.SecurityKind(), "encrypted", s.Encrypted(), "refreshHz", s.CompanionRefreshHz())
	err = s.Run()
	lg.Info("session ended", "err", err)
	a.post(func() { a.disconnected(t, s, err) })
	return false
}

// handleGatherResult reports the outcome of a Mac Companion GatherWindows
// request via a calm non-blocking toast.
func (a *app) handleGatherResult(t *tab, r companion.GatherResult) {
	if !a.has(t) {
		return
	}
	switch r.Status {
	case companion.GatherOK:
		switch {
		case r.Moved > 0:
			a.notify(locales.GatherMoved(int(r.Moved)))
		case r.Restored > 0:
			a.notify(locales.GatherRestored(int(r.Restored)))
		default:
			a.notify(locales.GatherNoWindows())
		}
	case companion.GatherNoPermission:
		a.notify(locales.GatherNoPermission())
	case companion.GatherNoVirtualDisplay:
		a.notify(locales.GatherNoVirtualDisplay())
	}
}
