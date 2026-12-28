// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/hiddendesktop"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

const hiddenDesktopSecretKey = "myvnc:hidden-desktop-password"

const hiddenDesktopPassAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

var (
	hiddenDesktopResolutions = []string{"1280x800", "1920x1080", "2560x1440"}
	hiddenDesktopApps        = []string{"ego", "none", "custom"}
)

// hiddenDesktopCtrl owns the in-process Windows hidden-desktop VNC server
// lifecycle driven from the GUI. All mutating fields are touched on the main
// UI thread via a.post.
type hiddenDesktopCtrl struct {
	supported bool
	factory   func(hiddendesktop.Options) (hiddendesktop.Backend, error)

	running  bool
	starting bool
	started  hiddenDesktopSettings // what the start running took
	gen      uint64
	cancel   context.CancelFunc
	done     chan struct{} // closed once the last start has ended
	backend  hiddendesktop.Backend
	port     int // actual bound TCP port
	pass     string
	errText  string
	showPass bool
	regenAsk bool // the question before a new password
	portIn   portField
}

func newHiddenDesktopCtrl(supported bool, port *int) *hiddenDesktopCtrl {
	return &hiddenDesktopCtrl{
		supported: supported,
		factory:   hiddendesktop.NewPlatformBackend,
		portIn:    portField{setting: port},
	}
}

// hiddenDesktopSettings is what a start takes from the settings. Changing
// one while the desktop runs waits for the next start, as a restart closes
// the programs in it.
type hiddenDesktopSettings struct {
	app, command, resolution string
	lan                      bool
	port                     int
}

func (a *app) hiddenDesktopSettings() hiddenDesktopSettings {
	set := hiddenDesktopSettings{
		app: a.cfg.HiddenDesktopApp, resolution: a.cfg.HiddenDesktopResolution,
		lan: a.cfg.HiddenDesktopLAN, port: a.cfg.HiddenDesktopPort,
	}
	if set.app == "custom" {
		set.command = strings.TrimSpace(a.cfg.HiddenDesktopCustomCmd)
	}
	return set
}

// hiddenDesktopStale says whether the running desktop has to start again
// to use the settings.
func (a *app) hiddenDesktopStale() bool {
	return a.hd.running && a.hd.started != a.hiddenDesktopSettings()
}

func generateHiddenPassword() string {
	const n = 8 // VncAuth DES uses up to 8 bytes
	var b strings.Builder
	b.Grow(n)
	maxIdx := big.NewInt(int64(len(hiddenDesktopPassAlphabet)))
	for range n {
		idx, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			b.WriteByte('X')
			continue
		}
		b.WriteByte(hiddenDesktopPassAlphabet[idx.Int64()])
	}
	return b.String()
}

func (a *app) hiddenPassword() string {
	if a.hd != nil && a.hd.pass != "" {
		return a.hd.pass
	}
	if a.secrets != nil {
		if raw, err := a.secrets.Get(hiddenDesktopSecretKey); err == nil && len(raw) > 0 {
			if c, ok := decodeCredential(raw); ok && c.Pass != "" {
				if a.hd != nil {
					a.hd.pass = c.Pass
				}
				return c.Pass
			}
		}
	}
	return ""
}

func (a *app) ensureHiddenPassword() string {
	if p := a.hiddenPassword(); p != "" {
		return p
	}
	p := generateHiddenPassword()
	if a.hd != nil {
		a.hd.pass = p
	}
	if a.secrets != nil {
		if err := a.secrets.Set(hiddenDesktopSecretKey, []byte(p)); err != nil {
			a.log.Warn("hidden desktop password save failed", "err", err)
		}
	}
	return p
}

func (a *app) regenerateHiddenPassword() {
	p := generateHiddenPassword()
	if a.secrets != nil {
		if err := a.secrets.Set(hiddenDesktopSecretKey, []byte(p)); err != nil {
			a.log.Warn("hidden desktop password save failed", "err", err)
			a.notifyError(locales.HiddenDesktopPasswordNotSaved())
			return
		}
	}
	a.hd.pass = p
	a.notify(locales.HiddenDesktopPasswordUpdated())
	if a.hd.running || a.hd.starting {
		a.startHiddenDesktop()
	} else {
		a.bump()
	}
}

func parseResolution(res string) (int, int) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(res)), "x")
	if len(parts) == 2 {
		w, err1 := strconv.Atoi(parts[0])
		h, err2 := strconv.Atoi(parts[1])
		if err1 == nil && err2 == nil && w >= 320 && w <= 4096 && h >= 240 && h <= 2160 {
			return w, h
		}
	}
	return 1920, 1080
}

func preferredLANIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	var fallback string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			if ip.IsPrivate() {
				return ip.String()
			}
			if fallback == "" {
				fallback = ip.String()
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	return "127.0.0.1"
}

func (a *app) hiddenDisplayAddr() string {
	port := a.hd.port
	if port <= 0 {
		port = a.cfg.HiddenDesktopPort
	}
	if port <= 0 {
		port = viewer.DefaultHiddenDesktopPort
	}
	lan := a.cfg.HiddenDesktopLAN
	if a.hd.running {
		lan = a.hd.started.lan
	}
	host := "127.0.0.1"
	if lan {
		host = preferredLANIP()
	}
	return fmt.Sprintf("vnc://%s:%d", host, port)
}

func (a *app) hiddenLoopbackAddr() string {
	port := a.hd.port
	if port <= 0 {
		port = a.cfg.HiddenDesktopPort
	}
	return fmt.Sprintf("vnc://127.0.0.1:%d", port)
}

func (a *app) startHiddenDesktop() {
	if a.hd == nil || !a.hd.supported {
		return
	}
	a.endHiddenDesktop()

	gen := a.hd.gen
	set := a.hiddenDesktopSettings()
	a.hd.started = set
	a.hd.starting = true
	a.hd.errText = ""
	a.bump()

	pass := a.ensureHiddenPassword()
	w, h := parseResolution(set.resolution)
	listenHost := "127.0.0.1"
	if set.lan {
		listenHost = "0.0.0.0"
	}
	port := set.port
	if port < 0 || port > 65535 {
		port = viewer.DefaultHiddenDesktopPort
	}
	listenAddr := net.JoinHostPort(listenHost, strconv.Itoa(port))

	opts := hiddendesktop.Options{
		DesktopName: "MyVNC-Hidden",
		Width:       w,
		Height:      h,
		Log:         a.log,
	}
	switch set.app {
	case "ego":
		opts.LaunchEgo = true
		opts.ProfileDir = filepath.Join(a.dir, "hidden-ego-profile")
	case "custom":
		opts.Command = hiddendesktop.SplitCommand(set.command)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ended, done := a.hd.done, make(chan struct{})
	a.hd.cancel = cancel
	a.hd.done = done
	factory := a.hd.factory

	go func() {
		defer close(done)
		// The one before holds the port and the desktop's name until it ended.
		if ended != nil {
			<-ended
		}
		if ctx.Err() != nil {
			return
		}
		fail := func(err error) {
			if ctx.Err() != nil {
				return
			}
			a.post(func() {
				if a.hd.gen != gen {
					return
				}
				a.hd.starting = false
				a.hd.running = false
				a.hd.errText = err.Error()
				a.cfg.HiddenDesktopEnabled = false
				a.saveConfig()
			})
		}

		ln, err := net.Listen("tcp", listenAddr)
		if err != nil {
			fail(err)
			return
		}
		backend, err := factory(opts)
		if err != nil {
			_ = ln.Close()
			fail(err)
			return
		}
		srv, err := hiddendesktop.NewServer(backend, hiddendesktop.ServerConfig{
			DesktopName: "MyVNC-Hidden",
			Password:    pass,
			FPS:         20,
			JPEGQuality: 75,
			Log:         a.log,
		})
		if err != nil {
			_ = ln.Close()
			_ = backend.Close()
			fail(err)
			return
		}

		boundPort := port
		if ta, ok := ln.Addr().(*net.TCPAddr); ok {
			boundPort = ta.Port
		}
		if ctx.Err() == nil {
			a.post(func() {
				if a.hd.gen != gen {
					return
				}
				a.hd.backend = backend
				a.hd.port = boundPort
				a.hd.starting = false
				a.hd.running = true
				a.hd.errText = ""
			})
		}

		serveErr := srv.Serve(ctx, ln)
		_ = ln.Close()
		_ = backend.Close()
		if ctx.Err() != nil {
			return
		}
		a.post(func() {
			if a.hd.gen != gen {
				return
			}
			a.hd.running = false
			a.hd.starting = false
			a.hd.backend = nil
			if serveErr != nil {
				a.hd.errText = serveErr.Error()
			}
		})
	}()
}

// endHiddenDesktop tells the desktop to end and does not wait for it, which
// would hold the window: hd.done closes once it has.
func (a *app) endHiddenDesktop() {
	a.hd.gen++
	cancel := a.hd.cancel
	a.hd.cancel = nil
	a.hd.running = false
	a.hd.starting = false
	a.hd.backend = nil
	if cancel != nil {
		cancel()
	}
	a.bump()
}

// stopHiddenDesktop ends the desktop and waits until it has, as the app
// closes.
func (a *app) stopHiddenDesktop() {
	if a.hd == nil {
		return
	}
	a.endHiddenDesktop()
	if a.hd.done != nil {
		<-a.hd.done
	}
}

func (a *app) toggleHiddenDesktop() {
	a.saveConfig()
	if a.cfg.HiddenDesktopEnabled {
		a.startHiddenDesktop()
	} else {
		a.hd.errText = ""
		a.endHiddenDesktop()
	}
}

func (a *app) copyHiddenAddress() {
	addr := a.hiddenDisplayAddr()
	a.svc.WriteClipboard(addr)
	a.notify(locales.HiddenDesktopAddressCopied())
}

func (a *app) copyHiddenPassword() {
	pass := a.ensureHiddenPassword()
	a.svc.WriteClipboard(pass)
	a.notify(locales.HiddenDesktopPasswordCopied())
}

// openHiddenDesktopPreview opens a local VNC tab pointing at this machine's
// running hidden desktop with its password prefilled and local loopback trust.
func (a *app) openHiddenDesktopPreview() {
	if a.hd == nil || !a.hd.running {
		return
	}
	if a.settingsOpen {
		a.closeSettings()
	}
	server := a.hiddenLoopbackAddr()
	pass := a.ensureHiddenPassword()
	for _, t := range a.tabs {
		if t.target == server {
			a.activate(t)
			return
		}
	}
	t := a.newTab()
	t.target = server
	t.name = locales.HiddenDesktop()
	t.pass = pass
	t.localHidden = true
	a.connectTo(t, server, false)
}

func hiddenDesktopAppName(appKind string) string {
	switch appKind {
	case "ego":
		return locales.HiddenDesktopAppEgo()
	case "custom":
		return locales.HiddenDesktopAppCustom()
	default:
		return locales.HiddenDesktopAppNone()
	}
}

func (a *app) hiddenDesktopHomeCard(k *colors) {
	a.show(func() bool { return a.hd != nil && a.hd.running }, func() {
		calmNoticeCard(
			toneGood,
			"eye-off",
			locales.HiddenDesktopRunningTitle(),
			a.str(func() string { return locales.HiddenDesktopRunningDetail(a.hiddenDisplayAddr()) }),
			noticeAction{Label: locales.HiddenDesktopOpenPreview(), Primary: true, OnClick: a.on(a.openHiddenDesktopPreview)},
			noticeAction{Label: locales.HiddenDesktopCopyAddress(), OnClick: a.on(a.copyHiddenAddress)},
			noticeAction{Label: locales.Settings(), OnClick: a.on(func() {
				a.settingsPage = "hidden"
				a.openSettings()
			})},
		)
	})
}

func (a *app) hiddenDesktopView(k *colors) {
	settingNote(k, locales.HiddenDesktopHelp())

	// Live status card with quick actions when running, or error notice if startup failed.
	keyed(a, func() string {
		a.rev.Get()
		switch {
		case a.hd.errText != "":
			return "err:" + a.hd.errText
		case a.hd.running:
			return fmt.Sprintf("run:%s:%v", a.hiddenDisplayAddr(), a.hiddenDesktopStale())
		case a.hd.starting:
			return "starting"
		default:
			return "stopped"
		}
	}, func(_ string) {
		switch {
		case a.hd.errText != "":
			calmNoticeCard(toneDanger, "circle-alert", locales.HiddenDesktopErrorTitle(), a.hd.errText)
		case a.hd.running:
			detail := locales.HiddenDesktopRunningDetail(a.hiddenDisplayAddr())
			actions := []noticeAction{
				{Label: locales.HiddenDesktopOpenPreview(), Primary: true, OnClick: a.on(a.openHiddenDesktopPreview)},
				{Label: locales.HiddenDesktopCopyAddress(), OnClick: a.on(a.copyHiddenAddress)},
				{Label: locales.HiddenDesktopCopyPassword(), OnClick: a.on(a.copyHiddenPassword)},
			}
			if a.hiddenDesktopStale() {
				detail += "\n" + locales.HiddenDesktopRestartDetail()
				actions = append(actions, noticeAction{Label: locales.RestartNow(), OnClick: a.on(a.startHiddenDesktop)})
			}
			calmNoticeCard(toneGood, "eye-off", locales.HiddenDesktopRunningTitle(), detail, actions...)
		case a.hd.starting:
			settingsSummaryCard("eye-off", locales.HiddenDesktopStarting(), locales.HiddenDesktopStartingDetail(), false)
		default:
			settingsSummaryCard("eye-off", locales.HiddenDesktopStoppedTitle(), locales.HiddenDesktopStoppedDetail(), false)
		}
	})

	a.settingSwitch(k, locales.HiddenDesktopEnable(), locales.HiddenDesktopEnableHint(), &a.cfg.HiddenDesktopEnabled, a.toggleHiddenDesktop)

	settingRow(k, locales.HiddenDesktopAppLabel(), nextStart(locales.HiddenDesktopAppHint()), func() {
		selectOf(a, &a.cfg.HiddenDesktopApp, hiddenDesktopApps, hiddenDesktopAppName, a.saveConfig).Label(locales.HiddenDesktopAppLabel())
	})

	a.show(func() bool { return a.cfg.HiddenDesktopApp == "custom" }, func() {
		settingStackState(k, locales.HiddenDesktopCustomCmd(), nextStart(locales.HiddenDesktopCustomCmdHint()), nil, func() {
			ui.TextInput(bind(a, &a.cfg.HiddenDesktopCustomCmd)).
				Placeholder("notepad.exe").
				Label(locales.HiddenDesktopCustomCmd()).
				Style(s.Width(s.Percent(100)))
		})
	})

	settingRow(k, locales.HiddenDesktopResolution(), locales.AppliesNextStart(), func() {
		selectOf(a, &a.cfg.HiddenDesktopResolution, hiddenDesktopResolutions, func(v string) string { return v }, a.saveConfig).Label(locales.HiddenDesktopResolution())
	})

	a.settingSwitch(k, locales.HiddenDesktopAllowLAN(), nextStart(locales.HiddenDesktopAllowLANHint()), &a.cfg.HiddenDesktopLAN, a.saveConfig)

	a.portRow(k, locales.HiddenDesktopPort(), nextStart(locales.HiddenDesktopPortHint()), &a.hd.portIn)

	settingRow(k, locales.HiddenDesktopPassword(), locales.HiddenDesktopPasswordHint(), func() {
		ui.Text(a.str(func() string {
			p := a.hiddenPassword()
			if p == "" {
				return "—"
			}
			if a.hd.showPass {
				return p
			}
			return "••••••••"
		})).Style(s.FontSize(scaled(13)), s.FontWeight(600), s.TextColor(k.text), s.SingleLine(true))
		ui.Button(a.str(func() string {
			if a.hd.showPass {
				return locales.Hide()
			}
			return locales.Show()
		})).OnClick(a.on(func() {
			a.ensureHiddenPassword()
			a.hd.showPass = !a.hd.showPass
		}))
		ui.Button(locales.Copy()).OnClick(a.on(a.copyHiddenPassword))
		ui.Button(locales.HiddenDesktopRegenerate()).OnClick(a.on(func() { a.hd.regenAsk = true }))
	})
	ui.AlertDialog(a.dialogOpen(&a.hd.regenAsk, nil), locales.HiddenDesktopRegenerateTitle(),
		a.str(func() string { return locales.HiddenDesktopRegenerateMessage(yesNo(a.hd.running || a.hd.starting)) }),
		ui.AlertButton{Label: locales.Cancel()},
		ui.AlertButton{Label: locales.HiddenDesktopRegenerate(), Destructive: true, OnClick: a.on(a.regenerateHiddenPassword)})
}

// yesNo is b as the select of a message reads it.
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// nextStart is a hint of a setting that a running service takes only as it
// starts again.
func nextStart(hint string) string { return hint + "\n" + locales.AppliesNextStart() }
