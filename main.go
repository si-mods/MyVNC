// Derived in part from TigerVNC vncviewer/CConn.cxx, DesktopWindow.cxx,
// Viewport.cxx, ServerDialog.cxx, AuthDialog.cxx and OptionsDialog.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright (C) 2011 D. R. Commander.  All Rights Reserved.
// Copyright 2009-2014 Pierre Ossman for Cendio AB
// Copyright 2011-2025 Pierre Ossman for Cendio AB
// Copyright 2011 Pierre Ossman for Cendio AB
// Copyright 2012 Samuel Mannehed for Cendio AB
// Copyright 2024 Adam Halim for Cendio AB
// Copyright 2011-2026 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/hiddendesktop"
	"github.com/si-mods/MyVNC/internal/mcpserver"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/keymap"
	"github.com/si-mods/MyVNC/viewer/params"
)

const appName = "MyVNC"

const saveDebounce = 250 * time.Millisecond

type pendingToast struct {
	msg    string
	action string
	onAct  func()
	failed bool
}

// settingsSnapshot captures every scalar persisted field of viewer.Config so
// syncSettings detects any control change reliably.
type settingsSnapshot struct {
	Theme                   string
	Language                string
	Scaling                 string
	Zoom                    int
	Encoding                string
	Quality                 int
	Compress                int
	MaxFPS                  int
	MaxKbps                 int
	GOP                     int
	Orientation             int
	VideoDecoding           string
	ARDCodec                string
	UpdateChannel           string
	CompanionMode           string
	CompanionPort           int
	CompanionFPS            int
	ClipboardKiB            int
	AcceptClipboard         bool
	SendClipboard           bool
	ViewOnly                bool
	EmulateMiddleButton     bool
	WheelLines              int
	Shared                  bool
	Reconnect               bool
	HighPerformance         bool
	SecureOnly              bool
	FullScreen              bool
	DynamicResolution       bool
	FullScreenDisplay       string
	MCPEnabled              bool
	HiddenDesktopEnabled    bool
	HiddenDesktopApp        string
	HiddenDesktopCustomCmd  string
	HiddenDesktopResolution string
	HiddenDesktopLAN        bool
	HiddenDesktopPort       int
	MacHostEnabled          bool
	MacHostPort             int
	MacHostCodec            string
	MacHostFPS              int
	MacHostVirtualDisplay   bool
	MacHostAudio            bool
	MacHostCurtain          bool
	MacHostLockOnDisconnect bool
	MacHostLaunchAtLogin    bool
	MacHostAdaptiveFPS      bool
	Remember                bool
	TwoDisplays             bool
	Stats                   bool
}

func cfgSnapshot(c viewer.Config) settingsSnapshot {
	return settingsSnapshot{
		Theme:                   c.Theme,
		Language:                c.Language,
		Scaling:                 c.Scaling,
		Zoom:                    c.Zoom,
		Encoding:                c.Encoding,
		Quality:                 c.Quality,
		Compress:                c.Compress,
		MaxFPS:                  c.MaxFPS,
		MaxKbps:                 c.MaxKbps,
		GOP:                     c.GOP,
		Orientation:             c.Orientation,
		VideoDecoding:           c.VideoDecoding,
		ARDCodec:                c.ARDCodec,
		UpdateChannel:           c.UpdateChannel,
		CompanionMode:           c.CompanionMode,
		CompanionPort:           c.CompanionPort,
		CompanionFPS:            c.CompanionFPS,
		ClipboardKiB:            c.ClipboardKiB,
		AcceptClipboard:         c.AcceptClipboard,
		SendClipboard:           c.SendClipboard,
		ViewOnly:                c.ViewOnly,
		EmulateMiddleButton:     c.EmulateMiddleButton,
		WheelLines:              c.WheelLines,
		Shared:                  c.Shared,
		Reconnect:               c.Reconnect,
		HighPerformance:         c.HighPerformance,
		SecureOnly:              c.SecureOnly,
		FullScreen:              c.FullScreen,
		DynamicResolution:       c.DynamicResolution,
		FullScreenDisplay:       c.FullScreenDisplay,
		MCPEnabled:              c.MCPEnabled,
		HiddenDesktopEnabled:    c.HiddenDesktopEnabled,
		HiddenDesktopApp:        c.HiddenDesktopApp,
		HiddenDesktopCustomCmd:  c.HiddenDesktopCustomCmd,
		HiddenDesktopResolution: c.HiddenDesktopResolution,
		HiddenDesktopLAN:        c.HiddenDesktopLAN,
		HiddenDesktopPort:       c.HiddenDesktopPort,
		MacHostEnabled:          c.MacHostEnabled,
		MacHostPort:             c.MacHostPort,
		MacHostCodec:            c.MacHostCodec,
		MacHostFPS:              c.MacHostFPS,
		MacHostVirtualDisplay:   c.MacHostVirtualDisplay,
		MacHostAudio:            c.MacHostAudio,
		MacHostCurtain:          c.EffectiveMacHostCurtain(),
		MacHostLockOnDisconnect: c.MacHostLockOnDisconnect,
		MacHostLaunchAtLogin:    c.MacHostLaunchAtLogin,
		MacHostAdaptiveFPS:      c.EffectiveMacHostAdaptiveFPS(),
		Remember:                c.Remember,
		TwoDisplays:             c.TwoDisplays,
		Stats:                   c.Stats,
	}
}

func withoutSliders(s settingsSnapshot) settingsSnapshot {
	s.Quality = 0
	s.MaxFPS = 0
	s.MaxKbps = 0
	s.GOP = 0
	return s
}

// app is the window's state. Everything in it belongs to the main thread;
// connections run on goroutines that reach it through post.
type app struct {
	// rev counts the changes of the state the view shows (bump).
	rev *ui.Signal[int]
	// frameRev counts remote frames presented to the session canvas (bumpFrame).
	frameRev *ui.Signal[int]

	dir   string // where config.json and known_hosts.json live
	cfg   viewer.Config
	known *viewer.KnownHosts
	log   *slog.Logger

	// From the command line or a .tigervnc file, for this run.
	secTypes []uint32 // nil for the default
	mods     keymap.Modifier

	// auth is the Add computer dialog's authentication choice, kept for
	// the next computer added (viewer.AuthAuto, AuthARD or AuthVNC).
	auth string

	// The home and connecting views.
	server, user, pass string
	proto              viewer.Scheme // the Add computer dialog's protocol
	addOpen            bool
	addErr             string // why the Add computer dialog did not connect or import
	addErrFile         bool   // addErr is of a file to import, not of the address
	addServerEl        ui.Element
	addRemember        bool // its Remember password, applied as it connects
	addForm0           addForm
	searchQuery        string
	searchEl           ui.Element
	cardEls            map[string]ui.Element // the home page's cards, by server
	undos              []removal             // the removals that can be undone, the last one last
	saveFailed         bool                  // the last save of the config failed, which the user was told
	editOpen           bool                  // the Edit dialog of a saved computer
	editFor            string
	editIsRDP          bool
	editForm           rdpForm
	editForm0          rdpForm // as the dialog opened
	editErr            string
	editErrAt          editField // the field editErr is about
	editEls            [editFields]ui.Element
	editSizeNote       ui.Element
	settingsOpen       bool         // the Settings window is
	inSettings         bool         // the user is in it, not in the main one
	settingsWin        *mygo.Window // nil in tests
	settingsSvc        services
	settingsPage       string // the settings page shown
	settingsSnap       settingsSnapshot
	saveTimer          *time.Timer
	saveDirty          bool
	saveGen            int
	autoUpdate         bool
	autoUpdateLoaded   bool
	videoAdvanced      bool
	quality, compress  float64
	maxFPS, maxKbps    float64
	gop                float64
	videoMode          int
	videoMode0         int // the mode when the form opened
	orient             int
	orient0            int
	zoom, clipKiB      float64
	wheelLines         float64
	errText            string                // the home page's own error: a bad address
	thumbs             map[string]*ui.Bitmap // by server, nil for none
	pendingToasts      []pendingToast

	// The connections, one a tab.
	tabs     []*tab
	active   *tab // nil: the home page is shown
	nextTab  int  // the last tab's id
	closeAsk bool // "Close N sessions?" shows
	closeOK  bool // the user said yes: the window closes
	// The question whether to stop file transfers and disconnect.
	stopAsk   bool
	stopTab   *tab // the tab to close, nil for the window
	stopCount int

	// The session view.
	pill      pillDrag
	sysLines  int              // the system's lines per notch, as notches report
	wheelNow  func() time.Time // injectable, for the tests
	svc       services         // the window's clipboard
	focused   bool
	pxScale   float32
	rootScale float32      // display scale painted on root, fallback before screenView paints
	winSize   ui.Size      // the window's content size in DIPs, updated reactively
	version   string       // the app's version for the home view
	upds      *updateHooks // the updater plugin, nil without one
	updChan   string       // the update channel the Updates page shows
	winScale  float32      // the window's pixels per DIP, for the RDP control

	// Credentials: the system's store, one record per server, and the
	// records the credentials page shows.
	secrets  secretStore
	credRows []credRow
	credOpen bool
	credFor  string // the server being edited, as in Config.Servers
	credUser string
	credPass string // empty keeps the stored password
	credHas  bool   // a password is stored for credFor
	credErr  string // why the store refused the password

	// removed are the computers removed from Home whose picture and
	// passwords are still kept: true once the time to Undo is over.
	removed map[string]bool

	// Asked by the Add computer dialog, and by Settings.
	addForget, settingsForget forgetQuestion

	// Platform hooks; nil in tests but post.
	// confirmStart tells the updater that this version started well; set
	// only when the app starts without a window.
	confirmStart            func()
	post                    func(func())
	postFrame               func(func())
	win                     *mygo.Window
	kb                      *keymap.Keyboard
	sc                      *keymap.Shortcuts
	winHooked               bool // true when the Win32 keyboard hook is active
	forcePureRDP            bool // forces pure-Go RDP even on Windows (for tests)
	rdpDial                 func(ctx context.Context, network, addr string) (net.Conn, error)
	companionProbe          func(ctx context.Context, addr string, opt companion.Options) (*companion.ProbeInfo, error)
	companionDial           func(ctx context.Context, network, addr string) (net.Conn, error)
	companionARDPort        int           // override port 5900 for lock-screen ARD unlock bridge (tests)
	companionUnlockInterval time.Duration // override poll interval for lock-screen unlock watcher (tests)
	companionOfferInterval  time.Duration // override poll interval for in-session ARD->MDP upgrade offer (tests)
	newRDP                  func() (*win32.RDP, error)
	rdpConnect              func(r *win32.RDP, host string, port int, user, pass, domain string) error
	setFullScreen           func(bool)
	showSettings            func()        // shows the Settings window in front
	hideSettings            func()        // closes it
	focusMain               func()        // brings the main window to the front
	setGrab                 func(on bool) // toggles low-level keyboard grab of Win, Alt+Tab…
	closeKeyboard           func()        // uninstalls the Win32 keyboard hook & grab on shutdown
	grabbed                 bool          // last grab state applied via setGrab
	remoteKeyOwned          bool          // whether a remote session owned keyboard input on last sync
	beep                    func()
	localLED                func() uint32
	setLED                  func(uint32) error
	displays                func() []string
	importFile              func()
	exportFile              func()
	importRDP               func()
	exportRDP               func(server string)
	showFile                func(path string) // shows a file in the system's file manager
	setLocale               func(tag string)  // "" follows the system
	setAppIcon              func()            // shows the icon in the colors of the config

	perf *perfTest // -perftest, else nil
	hd   *hiddenDesktopCtrl
	mh   *macHostCtrl
	bg   *macBackground // macOS only, else nil

	touch                                        touchState
	screenRect, pillRect, hpBannerRect, chipRect ui.Rect    // of the last frame, in window DIPs, for touch
	toastRects                                   []*ui.Rect // the toasts' that show

	// Kept while other views show.
	tabsRoom   float32         // the tab strip's width
	tabsScroll *ui.ScrollState // where the tab strip was left
	homeScroll *ui.ScrollState // where the home page was left
}

// setThemeSource applies the saved appearance: system, light or dark.
func setThemeSource(s string) {
	switch s {
	case "light":
		mygo.Theme.SetSource(mygo.ThemeLight)
	case "dark":
		mygo.Theme.SetSource(mygo.ThemeDark)
	default:
		mygo.Theme.SetSource(mygo.ThemeSystem)
	}
}

func newApp(dir string) *app {
	a := &app{
		dir: dir, known: &viewer.KnownHosts{Path: filepath.Join(dir, "known_hosts.json")},
		log: slog.New(slog.DiscardHandler), focused: true,
		mods: keymap.DefaultShortcutModifiers, thumbs: map[string]*ui.Bitmap{}, removed: map[string]bool{}, cardEls: map[string]ui.Element{},
		wheelNow: time.Now, proto: viewer.SchemeVNC, auth: viewer.AuthAuto,
		secrets: mygo.Secrets, rev: ui.NewSignal(0), frameRev: ui.NewSignal(0),
		tabsScroll: ui.NewScrollState(), homeScroll: ui.NewScrollState(),
	}
	a.initTouch()
	cfg, err := viewer.LoadConfig(filepath.Join(dir, "config.json"))
	if err != nil {
		log.Print(err)
	}
	a.cfg = cfg
	if a.cfg.Computers == nil {
		a.cfg.Computers = map[string]viewer.Computer{}
	}
	a.user = cfg.Username
	if len(cfg.Servers) > 0 {
		a.server = cfg.Servers[0]
		if t, err := viewer.ParseURL(a.server); err == nil {
			a.proto = t.Scheme // the dialog opens on the protocol last saved
		}
	}
	a.hd = newHiddenDesktopCtrl(runtime.GOOS == "windows", &a.cfg.HiddenDesktopPort)
	a.mh = newMacHostCtrl(macSharingSupported(), &a.cfg.MacHostPort)
	a.mh.adaptiveFPS = a.cfg.EffectiveMacHostAdaptiveFPS()
	a.mh.curtain = a.cfg.EffectiveMacHostCurtain()
	a.settingsSnap = cfgSnapshot(a.cfg)
	return a
}

// openLog writes the log to dir/myvnc.log, keeping the previous run's as
// myvnc.log.1.
func openLog(dir string, level slog.Level) (*slog.Logger, io.Closer, error) {
	path := filepath.Join(dir, "myvnc.log")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	os.Rename(path, path+".1") // none the first time
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, nil, err
	}
	return slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: level})), f, nil
}

// logLevel is Debug with -verbose or MYVNC_LOG=debug.
func logLevel(args []string, env string) slog.Level {
	if slices.Contains(args, "-verbose") || slices.Contains(args, "--verbose") || strings.EqualFold(env, "debug") {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

func (a *app) saveConfig() {
	if a.saveTimer != nil {
		a.saveTimer.Stop()
		a.saveTimer = nil
	}
	a.saveDirty = false
	a.saveGen++
	a.settingsSnap = cfgSnapshot(a.cfg)
	err := a.cfg.Save(filepath.Join(a.dir, "config.json"))
	told := a.saveFailed
	a.saveFailed = err != nil
	if err != nil {
		a.log.Error("saving the config", "err", err)
		if !told { // once, until a save works again
			a.notifyError(locales.SettingsNotSaved(err.Error()))
		}
	}
}

// scheduleConfigSave debounces disk writes for continuous slider edits.
func (a *app) scheduleConfigSave() {
	a.saveDirty = true
	a.saveGen++
	gen := a.saveGen
	if a.saveTimer != nil {
		a.saveTimer.Stop()
	}
	a.saveTimer = time.AfterFunc(saveDebounce, func() {
		if a.post != nil {
			a.post(func() {
				if a.saveGen == gen {
					a.flushConfigSave()
				}
			})
		}
	})
}

// flushConfigSave immediately writes any debounced config edits to disk.
func (a *app) flushConfigSave() {
	if a.saveTimer != nil {
		a.saveTimer.Stop()
		a.saveTimer = nil
	}
	if !a.saveDirty {
		return
	}
	a.saveDirty = false
	a.saveConfig()
}

// notify queues a non-blocking toast message to show on the next frame.
func (a *app) notify(msg string) {
	if msg == "" {
		return
	}
	a.pendingToasts = append(a.pendingToasts, pendingToast{msg: msg})
	a.refresh()
}

// notifyError queues a toast that says what failed: it stays longer than
// notify's, looks like an error and is read out at once.
func (a *app) notifyError(msg string) {
	if msg == "" {
		return
	}
	a.pendingToasts = append(a.pendingToasts, pendingToast{msg: msg, failed: true})
	a.refresh()
}

// notifyAction queues a non-blocking toast with an action button.
func (a *app) notifyAction(msg, action string, onAct func()) {
	if msg == "" {
		return
	}
	a.pendingToasts = append(a.pendingToasts, pendingToast{msg: msg, action: action, onAct: onAct})
	a.refresh()
}

// importTiger takes the settings and the computer of a .tigervnc file.
func (a *app) importTiger(path string) {
	p := tigerParams(&a.cfg)
	server, err := a.loadTiger(p, path)
	if err != nil {
		a.importError(err)
		return
	}
	a.applyParams(p)
	if server != "" {
		a.cfg.AddServer(server)
		a.server = server
		a.credRows = nil
	}
	a.saveConfig()
	a.imported(filepath.Base(path), server)
}

// imported says that a file was read, and offers to connect to the
// computer in it.
func (a *app) imported(name, server string) {
	if server == "" {
		a.notify(locales.ImportedFile(name))
		return
	}
	a.notifyAction(locales.ImportedFile(name), locales.Connect(), func() {
		a.toMain()
		a.server = server
		a.connect()
	})
}

// importError says why a file was not imported, nil for a dialog the user
// canceled: in the Add computer dialog while it is open, else in a toast.
func (a *app) importError(err error) {
	if err == nil {
		return
	}
	msg := locales.ImportFailed(err.Error())
	if !a.addOpen {
		a.notifyError(msg)
		return
	}
	if a.errText == a.addErr {
		a.errText = "" // the refused address msg takes the place of
	}
	a.addErr, a.addErrFile = msg, true
	a.svc.Announce(msg)
}

// exported says how writing path went; "" is a dialog the user canceled.
func (a *app) exported(path string, err error) {
	switch {
	case err != nil:
		a.notifyError(locales.ExportFailed(err.Error()))
	case path != "":
		a.notify(locales.ExportedFile(filepath.Base(path)))
	}
}

// openSettingsFromSession opens Settings while keeping active sessions alive.
func (a *app) openSettingsFromSession() {
	if t := a.active; t != nil {
		t.menuOpen = false
	}
	a.openSettings()
}

// sendClipboard sends the local clipboard to t's session; t may be nil.
func (a *app) sendClipboard(t *tab) {
	if t == nil || t.sess == nil || a.cfg.ViewOnly || !a.cfg.SendClipboard {
		return
	}
	t.sess.SendClipboard(a.svc.ReadClipboard())
}

// requestClipboard pulls the server's announced clipboard text, which
// rfb leaves on the server until then (#11).
func (a *app) requestClipboard() {
	if t := a.active; t != nil && t.sess != nil && !a.cfg.ViewOnly && a.cfg.AcceptClipboard {
		t.sess.RequestClipboard()
	}
}

// fetchClipboard is requestClipboard for the user who asked for it, who
// hears whether anything came.
func (a *app) fetchClipboard(c *ui.Context, t *tab) {
	t.clipAsked = true
	a.requestClipboard()
	c.After(time.Second, a.on(func() {
		if t.clipAsked {
			t.clipAsked = false
			a.notify(locales.ClipboardNothingNew())
		}
	}))
}

// remoteHome is the folder the download form starts in.
func (a *app) remoteHome(t *tab) string { return "/Users/" + a.tabUser(t) + "/" }

// downloadNamed reports whether the download form names something to
// download: not nothing, nor the whole home folder it starts with.
func (a *app) downloadNamed(t *tab) bool {
	p := strings.TrimRight(strings.TrimSpace(t.dlPath), "/")
	return p != "" && p != strings.TrimRight(a.remoteHome(t), "/")
}

// tabUser returns t's authenticated username, falling back to a.user.
func (a *app) tabUser(t *tab) string {
	if t != nil && t.user != "" {
		return t.user
	}
	return a.user
}

// sendFiles queues dropped files and folders for the Mac's Downloads
// folder; the session panel shows the transfer. Only an explicit drop
// transfers files; copying on Windows leaves the clipboard to text.
func (a *app) sendFiles(t *tab, files []string) {
	user := a.tabUser(t)
	if user == "" || len(files) == 0 || !t.sess.FileCopyAvailable() {
		return
	}
	dir := "/Users/" + user + "/Downloads"
	t.xfers.Attach(t.sess, t.server)
	t.xfers.Upload(files, dir)
	a.log.Info("file transfer: queued", "items", len(files), "dir", dir)
}

// dropFiles takes files dropped from Explorer on the session window and
// uploads them to the Mac's Downloads folder (#43).
func (a *app) dropFiles(paths []string) {
	a.log.Info("files dropped", "n", len(paths))
	t := a.active
	if len(paths) == 0 || t == nil || t.sess == nil {
		return
	}
	if !t.sess.FileCopyAvailable() {
		a.notifyError(locales.TransferUnavailable())
		return
	}
	if a.cfg.ViewOnly {
		a.notifyError(locales.TransferBlockedViewOnly())
		return
	}
	a.sendFiles(t, paths)
}

// startDownload queues the remote path in the download form for the
// local Downloads folder; the session panel shows the transfer. It is the
// viewer-initiated half of the ARD file transfer; the Mac streams the
// records over the session (#43).
func (a *app) startDownload(t *tab) {
	if t == nil {
		return
	}
	p := strings.TrimSpace(t.dlPath)
	t.dlOpen = false
	if p == "" || t.sess == nil {
		return
	}
	if !t.sess.FileCopyAvailable() {
		a.notifyError(locales.TransferUnavailable())
		return
	}
	if a.cfg.ViewOnly {
		a.notifyError(locales.TransferBlockedViewOnly())
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		a.log.Warn("download", "err", err)
		return
	}
	dir := filepath.Join(home, "Downloads")
	a.log.Info("download", "path", p, "dir", dir)
	t.xfers.Attach(t.sess, t.server)
	t.xfers.Download(p, dir)
}

// answerConflict answers the name clash the asking transfer shows.
func (t *tab) answerConflict(j *viewer.Transfer, act viewer.ConflictAction, all bool) {
	t.xfers.Answer(j, viewer.Resolution{Action: act, All: all})
	t.conflictAll, t.conflictOn = false, false
}

// takeShotArg strips --shot=path from the arguments and returns the
// path, "" when absent.
func takeShotArg(args []string) (rest []string, path string) {
	rest = make([]string, 0, len(args))
	for _, s := range args {
		if p, ok := strings.CutPrefix(s, "--shot="); ok {
			path = p
			continue
		}
		rest = append(rest, s)
	}
	return rest, path
}

// takeBackgroundHostArg strips --background-host (passed by the macOS login
// LaunchAgent) so the app starts cleanly without a CLI error.
func takeBackgroundHostArg(args []string) (rest []string, backgroundHost bool) {
	rest = make([]string, 0, len(args))
	for _, s := range args {
		if s == macHostLaunchAgentBackgroundFlag {
			backgroundHost = true
			continue
		}
		rest = append(rest, s)
	}
	return rest, backgroundHost
}

// takeShot is --shot=path: with a server on the command line, wait for
// the session to settle and capture the window; without one, capture
// the home view. Either way the app exits when the file is written.
// Marketing shots need no hands.
func takeShot(a *app, win *mygo.Window, path string, waitForSession bool) {
	deadline := time.Now().Add(30 * time.Second)
	if waitForSession {
		for time.Now().Before(deadline) {
			up := make(chan bool)
			a.post(func() { up <- a.active != nil && a.active.sess != nil })
			if <-up {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		// Let the desktop arrive, the resize settle and the HUD tick.
		time.Sleep(3 * time.Second)
	} else {
		time.Sleep(1500 * time.Millisecond)
	}
	if !time.Now().Before(deadline) {
		a.log.Warn("shot: session never connected")
	}
	b, err := win.CapturePage()
	if err != nil {
		a.log.Warn("shot: capture", "err", err)
		mygo.App.Exit(3)
		return
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		a.log.Warn("shot: write", "err", err)
	}
	a.log.Info("shot: saved", "path", path, "bytes", len(b))
	// End the session first: the home card's thumbnail is saved on
	// disconnect, and the app exits cleanly either way.
	bye := make(chan bool)
	a.post(func() {
		a.disconnect()
		bye <- true
	})
	<-bye
	time.Sleep(800 * time.Millisecond)
	mygo.App.Exit(0)
}

func main() {
	// --mcp, first: an MCP server on stdio. Nothing of the window, the
	// settings or the updater is touched.
	if len(os.Args) > 1 && os.Args[1] == "--mcp" {
		attachConsole()
		dir := func() (string, error) { return mygo.App.Path(mygo.PathUserData) }
		os.Exit(mcpserver.Run(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, mcpserver.ConfigGate(dir), dir))
	}
	if len(os.Args) > 1 && os.Args[1] == "--serve-hidden" {
		attachConsole()
		os.Exit(hiddendesktop.Run(os.Args[2:], os.Stdout, os.Stderr))
	}
	perf, args, perfErr := perfArgs(os.Args[1:])
	if perfErr != nil {
		log.Fatal(perfErr)
	}
	args, shotPath := takeShotArg(args)
	args, backgroundHost := takeBackgroundHostArg(args)
	// Without a host to run, a start in the background would show nothing.
	backgroundHost = backgroundHost && macSharingSupported()
	dir, err := mygo.App.Path(mygo.PathUserData)
	if perf != nil {
		dir, err = os.MkdirTemp("", "myvnc-perftest") // the user's settings stay as they are
		log.SetOutput(io.MultiWriter(os.Stderr, perf))
	}
	if err != nil {
		log.Fatal(err)
	}
	a := newApp(dir)
	if lg, f, err := openLog(dir, logLevel(args, os.Getenv("MYVNC_LOG"))); err != nil {
		log.Print("log: ", err)
	} else {
		defer f.Close()
		a.log = lg
		mf.SetLogger(lg)
	}
	a.version = mygo.App.Version()
	// One MyVNC a Mac: a second one, as the login item starts, would find the
	// host's port taken.
	secondArgs := func([]string) {}
	if runtime.GOOS == "darwin" && perf == nil && shotPath == "" {
		mygo.App.OnSecondInstance(func(args []string, _ string) { secondArgs(args) })
		if !mygo.App.RequestSingleInstanceLock() {
			return
		}
		if backgroundHost {
			mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
		}
	}
	a.log.Info("starting", "app", appName, "version", a.version, "go", runtime.Version())
	start, argErr := a.parseArgs(args)
	if errors.Is(argErr, params.ErrHelp) {
		attachConsole()
		fmt.Print(usage())
		return
	}
	setThemeSource(a.cfg.Theme)
	mygo.App.SetLocale(a.cfg.Language) // the setting is the config's
	if perf == nil {                   // perf runs never check for updates
		mygo.Use(updater.New(updater.Options{Language: a.cfg.Language}))
		a.upds = &updateHooks{
			check:   updater.CheckForUpdates,
			auto:    updater.AutomaticChecks,
			setAuto: updater.SetAutomaticChecks,
			last:    updater.LastCheck,
			setBeta: mygo.Updater.SetPrereleases,
		}
		a.applyUpdateChannel()
	}
	mygo.App.WhenReady(func() {
		if argErr != nil {
			a.log.Error("command line", "err", argErr)
			go func() {
				mygo.Dialog.Error(appName, argErr.Error()+"\n\n"+usage())
				mygo.Updater.ConfirmStart() // the arguments are wrong, not the app
				mygo.App.Exit(2)
			}()
			return
		}
		// The view draws the title bar (titleBar), and on Windows the
		// window's controls; the hidden title bar keeps the window's top
		// edge, which resizes it.
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:             appName,
			Width:             1024,
			Height:            720,
			MinWidth:          420,
			MinHeight:         480,
			StateKey:          "main",
			TitleBarStyle:     mygo.TitleBarHidden,
			HideWindowButtons: ownControls,
			// macOS centers the buttons in its own, lower title bar.
			TrafficLightPosition: &mygo.Point{X: trafficInset, Y: trafficInset},
			BackgroundColor:      a.firstBackground(),
			Content:              ui.View(a.view),
			Hidden:               runtime.GOOS == "darwin" && backgroundHost,
		})
		a.win = win
		if runtime.GOOS == "darwin" {
			a.wireBackground(win, backgroundHost)
			if backgroundHost {
				a.confirmStart = mygo.Updater.ConfirmStart
			}
			secondArgs = func(args []string) {
				if _, bg := takeBackgroundHostArg(args); bg {
					return
				}
				a.toFront()
				if server, err := a.parseArgs(args); err == nil && server != "" {
					a.server = server
					a.connect()
				}
			}
		}
		// What a connection posts changes the state the view shows.
		a.post = func(f func()) { win.Update(func() { f(); a.bump() }) }
		// Remote frames only repaint the session canvas unless size or media changes.
		a.postFrame = func(f func()) { win.Update(func() { f(); a.bumpFrame() }) }
		if shotPath != "" {
			go takeShot(a, win, shotPath, start != "")
		}
		if err := win32.RegisterFileDrop(win.NativeHandle(), func(paths []string) {
			a.dropFiles(paths)
			a.refresh()
		}); err != nil {
			a.log.Warn("file drop", "err", err)
		}
		win.OnClose(func(e *mygo.CloseEvent) {
			if a.askClose() || a.toBackground() {
				e.PreventDefault()
			}
		})
		win.OnClosed(func() {
			a.closeSettings()
			a.stopHiddenDesktop()
			a.stopMacHost()
			a.flushConfigSave()
			if a.closeKeyboard != nil {
				a.closeKeyboard()
			}
			win32.UnregisterFileDrop()
			for _, t := range a.tabs {
				t.xfers.Close() // staged downloads go; nothing is kept across runs
				a.disconnectRDP(t)
				if t.sess != nil {
					t.sess.Close()
				}
			}
			a.sweepRemoved(true)
		})
		a.setLocale = mygo.App.SetLocale
		a.setAppIcon = a.showAppIcon
		a.showAppIcon()
		a.showFile = mygo.Shell.ShowItemInFolder
		mygo.App.OnLocaleChanged(func(string) {
			for _, t := range a.tabs {
				t.title = "" // said again in the new language
				a.setTitle(t, t.sess != nil && t.sess.Encrypted())
			}
			if a.settingsWin != nil {
				a.settingsWin.SetTitle(locales.Settings())
			}
			a.refresh()
		})
		a.beep = mygo.Shell.Beep
		a.displays = func() []string {
			var ds []string
			for _, d := range mygo.Screen.Displays() {
				ds = append(ds, d.Label)
			}
			return ds
		}
		a.setFullScreen = func(on bool) {
			if on && a.cfg.FullScreenDisplay != "" {
				for _, d := range mygo.Screen.Displays() {
					if d.Label == a.cfg.FullScreenDisplay {
						win.SetBounds(d.Bounds)
					}
				}
			}
			win.SetFullScreen(on)
		}
		a.wireSettings(win)
		filters := []mygo.FileFilter{{Name: "TigerVNC", Extensions: []string{"tigervnc"}}}
		a.importFile = func() {
			parent := a.settingsWin // Settings offer both
			go func() {
				paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: parent, Title: locales.ImportTigerTitle(), Filters: filters})
				if err != nil || len(paths) == 0 {
					a.post(func() { a.importError(err) })
					return
				}
				a.post(func() { a.importTiger(paths[0]) })
			}()
		}
		a.exportFile = func() {
			server, parent := a.server, a.settingsWin
			go func() {
				path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: parent, Title: locales.ExportTigerTitle(),
					DefaultPath: "MyVNC.tigervnc", Filters: filters})
				a.post(func() {
					if err == nil && path != "" {
						var b strings.Builder
						if err = tigerParams(&a.cfg).Save(&b, server); err == nil {
							err = os.WriteFile(path, []byte(b.String()), 0o600)
						}
					}
					a.exported(path, err)
				})
			}()
		}
		rdpFilters := []mygo.FileFilter{{Name: "Remote Desktop", Extensions: []string{"rdp"}}}
		a.importRDP = func() {
			go func() {
				paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: locales.ImportRDPTitle(), Filters: rdpFilters})
				if err != nil || len(paths) == 0 {
					a.post(func() { a.importError(err) })
					return
				}
				data, err := os.ReadFile(paths[0])
				if err != nil {
					a.post(func() { a.importError(err) })
					return
				}
				parsed, err := viewer.ParseRDPFile(data)
				if err != nil {
					a.post(func() { a.importError(err) })
					return
				}
				name := filepath.Base(paths[0])
				a.post(func() {
					server := a.cfg.ApplyRDP(parsed, name)
					a.server = server
					a.errText = ""
					a.addOpen = false
					a.saveConfig()
					a.imported(name, server)
				})
			}()
		}
		a.exportRDP = func(server string) {
			comp := a.cfg.Computers[server]
			content, err := viewer.FormatRDPFile(server, comp)
			if err != nil {
				a.exported("", err)
				return
			}
			defName := viewer.RDPDefaultFilename(server, comp)
			go func() {
				path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: win, Title: locales.ExportRDPTitle(),
					DefaultPath: defName, Filters: rdpFilters})
				if err == nil && path != "" {
					err = os.WriteFile(path, []byte(content), 0o600)
				}
				a.post(func() { a.exported(path, err) })
			}()
		}
		wireKeyboard(a, win)
		wireTouch(a, win)
		if _, err := win32.WatchClipboard(func() { a.post(func() { a.sendClipboard(a.active) }) }); err != nil {
			a.log.Warn("clipboard listener", "err", err)
		}
		if start != "" {
			a.server = start
			t, err := viewer.ParseURL(start)
			if err == nil && t.Scheme == viewer.SchemeRDP {
				// Let the window show and the message loop run first: the
				// RDP ActiveX is an in-place OLE control and needs both.
				time.AfterFunc(500*time.Millisecond, func() {
					a.post(a.connect) // Update draws the frame after
				})
			} else {
				a.connect()
			}
		}
		if a.cfg.HiddenDesktopEnabled {
			a.startHiddenDesktop()
		}
		if a.cfg.MacHostEnabled || (backgroundHost && a.mh != nil && a.mh.supported) {
			a.startMacHost()
		}
		if perf != nil {
			a.startPerf(perf)
		}
	})
	defer a.stopHiddenDesktop()
	defer a.stopMacHost()
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
