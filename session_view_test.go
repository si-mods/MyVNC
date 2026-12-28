// Tests for active-session UX and tab-aware connecting/error recovery:
// title bar quick actions & contextual badges, dynamic shortcut hints,
// fullscreen edge handle pill, scrollable session popover, non-blocking
// stats HUD, file transfer chip, touch overlay exclusions, connecting step
// progress & Esc cancel, calm error classification & failed-tab recovery,
// and immediate reconnect.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/rdp"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/emulatemb"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

func TestSessionTitleBarActionsAndBadges(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	var fullCalls []bool
	a.setFullScreen = func(on bool) { fullCalls = append(fullCalls, on) }
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	// Contextual pills must not show spuriously in normal windowed state.
	if a.tt.HasText(locales.BadgeViewOnly()) || a.tt.HasText(locales.BadgeKeyboardUngrabbed()) {
		t.Fatalf("spurious badges shown: %q", a.tt.Texts())
	}

	// Ungrabbed badge appears only when explicitly ungrabbed (and not View only).
	a.active.ungrabbed = true
	a.tt.Frame()
	if !a.tt.HasText(locales.BadgeKeyboardUngrabbed()) {
		t.Errorf("missing ungrabbed badge: %q", a.tt.Texts())
	}

	// View only pill replaces ungrabbed pill when ViewOnly is enabled.
	a.cfg.ViewOnly = true
	a.tt.Frame()
	if !a.tt.HasText(locales.BadgeViewOnly()) {
		t.Errorf("missing view-only badge: %q", a.tt.Texts())
	}
	if a.tt.HasText(locales.BadgeKeyboardUngrabbed()) {
		t.Errorf("ungrabbed badge should hide in view-only mode: %q", a.tt.Texts())
	}
	a.cfg.ViewOnly, a.active.ungrabbed = false, false
	a.tt.Frame()

	// Quick-action Connection stats button toggles Stats HUD on and off.
	if a.cfg.Stats {
		t.Fatal("stats unexpectedly enabled by default")
	}
	if err := a.tt.Click(locales.TipConnectionStats()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.cfg.Stats || !a.tt.HasText("Encoding Raw") {
		t.Errorf("stats not enabled after clicking tool button: stats=%v texts=%q", a.cfg.Stats, a.tt.Texts())
	}
	if err := a.tt.Click(locales.TipConnectionStats()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.cfg.Stats {
		t.Error("stats still enabled after second click")
	}

	// Quick-action Fullscreen button enters fullscreen and shows the edge handle pill.
	if err := a.tt.Click(locales.TipFullscreen()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.cfg.FullScreen || len(fullCalls) == 0 || !fullCalls[len(fullCalls)-1] {
		t.Errorf("fullscreen not activated: cfg=%v calls=%v", a.cfg.FullScreen, fullCalls)
	}
	if a.pillRect.W <= 0 || a.pillRect.H <= 0 {
		t.Errorf("fullscreen pill has empty rect: %+v", a.pillRect)
	}

	// Return to windowed mode and verify quick-action Disconnect ends the session.
	a.toggleFullScreen()
	a.tt.Frame()
	if err := a.tt.Click(locales.TipDisconnect()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.tab().sess != nil || len(a.tabs) != 0 {
		t.Errorf("session still active after clicking title-bar Disconnect: tabs=%d", len(a.tabs))
	}
}

func TestSessionDynamicShortcuts(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.mods = keymap.ModControl | keymap.ModShift
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	if got := a.shortcutHint("M"); got != "Ctrl+Shift+M" {
		t.Fatalf("shortcutHint(M) = %q, want Ctrl+Shift+M", got)
	}
	if got := a.shortcutHint("Enter"); got != "Ctrl+Shift+Enter" {
		t.Fatalf("shortcutHint(Enter) = %q, want Ctrl+Shift+Enter", got)
	}
	if got := tipWithShortcut("Fullscreen", "Ctrl+Shift+Enter"); got != "Fullscreen  Ctrl+Shift+Enter" {
		t.Fatalf("tipWithShortcut = %q", got)
	}
	if got := tipWithShortcut("Fullscreen", ""); got != "Fullscreen" {
		t.Fatalf("tipWithShortcut empty = %q", got)
	}

	a.openMenu()
	a.tt.Frame()
	if !a.tt.HasText("Ctrl+Shift+M · Ctrl+Shift+Enter") {
		t.Errorf("popover missing dynamic shortcut hint; texts=%q", a.tt.Texts())
	}
	if a.tt.HasText("Ctrl+Alt+M") {
		t.Errorf("hardcoded Ctrl+Alt+M still shown; texts=%q", a.tt.Texts())
	}

	// Shortcuts disabled (0) hides the hint cleanly.
	a.mods = 0
	a.tt.Frame()
	if got := a.shortcutHint("M"); got != "" {
		t.Errorf("shortcutHint(M) with mods=0 = %q, want empty", got)
	}
	if a.tt.HasText("Ctrl+Shift+M") {
		t.Errorf("shortcut hint shown when mods=0; texts=%q", a.tt.Texts())
	}
	a.disconnect()
}

func TestSessionMenuAnchorToggle(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	// Windowed title-bar ellipsis button toggles the session menu open and closed.
	if err := a.tt.Click(locales.SessionMenu()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.tab().menuOpen {
		t.Fatal("first click on windowed Session menu did not open panel")
	}
	if err := a.tt.Click(locales.SessionMenu()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.tab().menuOpen {
		t.Error("second click on windowed Session menu did not close panel")
	}

	// Fullscreen edge handle pill also toggles the session menu open and closed on tap.
	a.cfg.FullScreen = true
	a.cfg.PillPos = 0.5
	a.tt.Frame()
	if err := a.tt.Click(locales.SessionMenu()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.tab().menuOpen {
		t.Fatal("first tap on fullscreen pill did not open panel")
	}
	if err := a.tt.Click(locales.SessionMenu()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.tab().menuOpen {
		t.Error("second tap on fullscreen pill did not close panel")
	}
	a.disconnect()
}

func TestSessionPopoverScrollableSummarySettingsAndDynResNote(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.cfg.DynamicResolution = true
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	// Populate many transfers and shrink window height to exercise vertical scrolling.
	a.tt.Resize(800, 480)
	dir := t.TempDir()
	for i := range 10 {
		a.active.xfers.Download(fmt.Sprintf("/Users/me/file-%02d.bin", i), dir)
	}
	a.openMenu()
	a.tt.Frame()

	// Live summary header + dynamic resolution scaling note + Settings item.
	for _, want := range []string{
		"fake",
		"Unencrypted · None",
		locales.DynamicResolutionScalingNote(),
		locales.TipSettings(),
		locales.Transfers(),
	} {
		if !a.tt.HasText(want) {
			t.Errorf("popover missing %q; texts=%q", want, a.tt.Texts())
		}
	}

	// Turning Dynamic resolution off removes the automatic-scaling note.
	if err := a.tt.Click(locales.DynamicResolution()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.cfg.DynamicResolution || a.tt.HasText(locales.DynamicResolutionScalingNote()) {
		t.Errorf("dynamic resolution note still shown after disabling: dyn=%v texts=%q", a.cfg.DynamicResolution, a.tt.Texts())
	}

	// Clear transfers so Settings item is immediately clickable without scrolling.
	a.active.xfers.List = nil
	a.tt.Frame()
	if err := a.tt.Click(locales.TipSettings()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.settingsOpen || a.tab().sess == nil || a.tab().menuOpen {
		t.Fatalf("after clicking Settings: settingsOpen=%v sess=%v menuOpen=%v", a.settingsOpen, a.tab().sess != nil, a.tab().menuOpen)
	}
	a.closeSettings()
	a.tt.Frame()
	if a.settingsOpen || a.tab().sess == nil || !a.tt.HasText(locales.SessionMenu()) {
		t.Errorf("closing settings did not return to live session: settingsOpen=%v sess=%v texts=%q", a.settingsOpen, a.tab().sess != nil, a.tt.Texts())
	}
	a.disconnect()
}

func TestStatsHUDPassThroughAndNoOverlap(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Stats = true
	a.add(ardServer(t))
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.tt.Advance(time.Second)
	a.tt.Frame()

	// Capture pointer events forwarded to the remote desktop.
	var clicks [][3]int
	a.active.emb = emulatemb.New(false, func(x, y int, m uint16) {
		clicks = append(clicks, [3]int{x, y, int(m)})
	})

	// Click directly over the stats HUD in the top-left of the screen box.
	hudRect, ok := a.tt.Find("FPS 0 · 0.0 Mbit/s · Decode 0.0 ms · Mode Standard")
	if !ok {
		hudRect = ui.Rect{X: a.screenRect.X + 20, Y: a.screenRect.Y + 20, W: 100, H: 30}
	}
	a.tt.ClickAt(ui.Point{X: hudRect.X + 16, Y: hudRect.Y + 10})
	a.tt.Frame()
	if len(clicks) == 0 {
		t.Fatalf("click over stats HUD did not pass through to remote screen (hudRect=%+v, screenRect=%+v)", hudRect, a.screenRect)
	}

	// Trigger High Performance fallback banner and verify zero vertical overlap with stats HUD.
	a.active.sess.OnMediaFallback(rfb.ErrMediaOtherViewer)
	a.tt.Frame()
	a.tt.Frame() // second frame uses committed hpBannerRect
	if a.hpBannerRect.H <= 0 {
		t.Fatalf("hpBannerRect empty: %+v", a.hpBannerRect)
	}
	top := a.statsTopOffset(a.active)
	hudAbsTop := a.screenRect.Y + top
	bannerBottom := a.hpBannerRect.Y + a.hpBannerRect.H
	if hudAbsTop < bannerBottom {
		t.Errorf("stats HUD top %v overlaps hpNote banner bottom %v (banner=%+v screen=%+v)", hudAbsTop, bannerBottom, a.hpBannerRect, a.screenRect)
	}

	// Dismiss banner and enter fullscreen: stats HUD must clear the fullscreen pill.
	a.active.hpNote = ""
	a.cfg.FullScreen = true
	a.tt.Frame()
	a.tt.Frame()
	if a.statsTopOffset(a.active) < pillH {
		t.Errorf("fullscreen stats top %v overlaps pill height %v", a.statsTopOffset(a.active), pillH)
	}
	a.disconnect()
}

func TestFullscreenEdgePillDragAndTouchOverlays(t *testing.T) {
	a := newTestApp(t)
	a.cfg.FullScreen = true
	a.cfg.PillPos = 0.5
	a.cfg.Stats = true
	a.add(ardServer(t))
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.active.sess.OnMediaFallback(rfb.ErrMediaOtherViewer)
	j := a.active.xfers.Download("/Users/me/report.pdf", t.TempDir())
	j.State = viewer.TransferRunning
	j.Total = 1000
	j.Done = 450
	a.tt.Frame()
	a.tt.Frame()

	// All three interactive overlays must be excluded from touchable().
	for _, tc := range []struct {
		name string
		r    ui.Rect
	}{
		{"pill", a.pillRect},
		{"hpBanner", a.hpBannerRect},
		{"transferChip", a.chipRect},
	} {
		if tc.r.W <= 0 || tc.r.H <= 0 {
			t.Fatalf("%s rect empty: %+v", tc.name, tc.r)
		}
		cx, cy := tc.r.X+tc.r.W/2, tc.r.Y+tc.r.H/2
		if a.touchable(cx, cy) {
			t.Errorf("touchable(%v, %v) = true inside %s %+v, want false", cx, cy, tc.name, tc.r)
		}
	}

	// Non-blocking stats HUD area must remain touchable (forwards to remote desktop).
	hudX := a.screenRect.X + 24
	hudY := a.screenRect.Y + a.statsTopOffset(a.active) + 12
	if !a.touchable(hudX, hudY) {
		t.Errorf("touchable(%v, %v) over stats HUD = false, want true", hudX, hudY)
	}

	// Horizontal drag on pill moves PillPos; canceled drag restores it; tap opens menu.
	ww := float32(800)
	left := float32(a.cfg.PillPos) * (ww - pillW)
	a.dragPill(ptrEvent{Kind: ptrDown, X: 20}, a.active, left, ww)
	a.dragPill(ptrEvent{Kind: ptrMove, X: 80}, a.active, left, ww)
	if a.cfg.PillPos <= 0.5 {
		t.Errorf("drag right did not increase PillPos: %v", a.cfg.PillPos)
	}
	a.dragPill(ptrEvent{Kind: ptrUp, Canceled: true}, a.active, left, ww)
	if a.cfg.PillPos != 0.5 {
		t.Errorf("canceled drag did not restore PillPos=0.5: %v", a.cfg.PillPos)
	}
	a.dragPill(ptrEvent{Kind: ptrDown, X: 20}, a.active, left, ww)
	a.dragPill(ptrEvent{Kind: ptrUp, X: 20}, a.active, left, ww)
	if !a.tab().menuOpen {
		t.Error("tap on fullscreen pill did not open session menu")
	}
	a.disconnect()
}

func TestFileDropFeedbackAndTransferChip(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	// Dropping files onto a non-ARD server must show a calm toast, never fail silently.
	a.dropFiles([]string{filepath.Join(t.TempDir(), "notes.txt")})
	a.tt.Frame()
	if !a.tt.HasText(locales.TransferUnavailable()) {
		t.Errorf("expected unavailable transfer toast; texts=%q", a.tt.Texts())
	}

	// Transfer chip shows directional label + filename + percentage and opens panel on click.
	j := a.active.xfers.Download("/Users/me/archive.zip", t.TempDir())
	j.State = viewer.TransferRunning
	j.Total = 2000
	j.Done = 1000
	a.tt.Frame()
	for _, want := range []string{locales.TransferDownloading(), "archive.zip", "50%"} {
		if !a.tt.HasText(want) {
			t.Errorf("download transfer chip missing %q; texts=%q", want, a.tt.Texts())
		}
	}

	// Switch direction to upload and verify Sending… label.
	j.Dir = viewer.Upload
	a.tt.Frame()
	if !a.tt.HasText(locales.TransferSending()) {
		t.Errorf("upload transfer chip missing %q; texts=%q", locales.TransferSending(), a.tt.Texts())
	}

	// Clicking transfer chip opens the session panel.
	if err := a.tt.Click(locales.Transfers()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.tab().menuOpen {
		t.Error("clicking transfer chip did not open session panel")
	}

	// Touch event inside chipRect is not forwarded when menu is closed.
	a.active.menuOpen = false
	a.tt.Frame()
	if a.touchEvent(win32.Touch{ID: 7, Phase: win32.TouchDown, X: a.chipRect.X + a.chipRect.W/2, Y: a.chipRect.Y + a.chipRect.H/2}) {
		t.Error("touch on transfer chip was forwarded to remote screen")
	}
	a.disconnect()
}

func TestConnectingStepProgressAndEscCancel(t *testing.T) {
	a := newTestApp(t)
	canceled := false
	tb := a.newTab()
	tb.connecting = true
	tb.cancel = func() { canceled = true }
	tb.stage = stageConnect
	tb.step = locales.StepConnecting
	tb.target = "studio.local:5900"
	tb.server = "studio.local:5900"
	a.tt.Frame()

	for _, want := range []string{
		locales.StepLabelConnect(),
		locales.StepLabelAuthenticate(),
		locales.StepLabelFirstFrame(),
		locales.StepConnecting(),
		"studio.local:5900",
		locales.EscToCancel(),
	} {
		if !a.tt.HasText(want) {
			t.Errorf("connecting view missing %q; texts=%q", want, a.tt.Texts())
		}
	}
	if a.tt.HasText(locales.WaitingFirstFrameNote()) {
		t.Errorf("first-frame note shown too early at stageConnect: %q", a.tt.Texts())
	}

	// Advance to waiting for first frame and verify calm helper copy.
	tb.stage = stageFirstFrame
	tb.step = locales.StepFirstFrame
	a.tt.Frame()
	if !a.tt.HasText(locales.WaitingFirstFrameNote()) {
		t.Errorf("missing waiting-for-first-frame helper note: %q", a.tt.Texts())
	}

	// Pressing Esc cancels and closes the connecting tab cleanly.
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if !canceled || len(a.tabs) != 0 || a.active != nil {
		t.Fatalf("Esc did not cancel/close connecting tab: canceled=%v tabs=%d active=%v", canceled, len(a.tabs), a.active)
	}
}

func TestCalmErrorClassificationAndFailedViewRecovery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		dropped bool
		want    connErrorKind
	}{
		{"nil", nil, false, errKindNone},
		{"dropped", errors.New("eof"), true, errKindDropped},
		{"deadline", os.ErrDeadlineExceeded, false, errKindTimeout},
		{"ctx-deadline", context.DeadlineExceeded, false, errKindTimeout},
		{"refused", errors.New("dial tcp 127.0.0.1:5900: connect: connection refused"), false, errKindRefused},
		{"rfb-auth", &rfb.AuthError{Reason: "bad password"}, false, errKindAuth},
		{"auth-canceled", errAuthCanceled, false, errKindCanceled},
		{"rdp-cred", fmt.Errorf("wrap: %w", rdp.ErrAuthenticationFailed), false, errKindAuth},
		{"security-unencrypted", errUnencryptedCanceled, false, errKindCanceled},
		{"security-cert", errCertRejected, false, errKindCanceled},
		{"security-hostkey", &viewer.HostKeyMismatchError{}, false, errKindIdentity},
		{"generic", errors.New("unexpected wire state"), false, errKindGeneric},
	} {
		if got := classifyError(tc.err, tc.dropped); got != tc.want {
			t.Errorf("classifyError(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Saved server failed tab shows calm recovery copy, Retry, Edit connection, and Close.
	a := newTestApp(t)
	const srv = "studio.local:5900"
	a.cfg.AddServer(srv)
	a.cfg.Computers[srv] = viewer.Computer{Alias: "Studio Mac", Username: "alice"}
	tb := a.newTab()
	tb.target, tb.server, tb.name = srv, srv, "Studio Mac"
	tb.errKind = errKindAuth
	tb.errText = "bad password"
	a.tt.Frame()

	for _, want := range []string{
		locales.ErrTitleAuth(),
		locales.ErrHintAuth(),
		locales.ErrReassurance(),
		"bad password",
		locales.Retry(),
		locales.EditConnection(),
		locales.Close(),
	} {
		if !a.tt.HasText(want) {
			t.Errorf("failedView missing %q; texts=%q", want, a.tt.Texts())
		}
	}

	// Clicking Edit connection opens editView modal right over the failed tab.
	if err := a.tt.Click(locales.EditConnection()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.editOpen || a.editFor != srv || !a.tt.HasText(locales.Save()) {
		t.Fatalf("Edit connection did not open editView modal: editOpen=%v editFor=%q texts=%q", a.editOpen, a.editFor, a.tt.Texts())
	}
	if err := a.tt.Click(locales.Cancel()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.editOpen {
		t.Fatal("Cancel did not close editView modal over failed tab")
	}

	// Unsaved server hides Edit connection, and Close removes the failed tab.
	tb.server = ""
	a.tt.Frame()
	if a.tt.HasText(locales.EditConnection()) {
		t.Errorf("Edit connection shown for unsaved server: %q", a.tt.Texts())
	}
	if err := a.tt.Click(locales.Close()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if len(a.tabs) != 0 || a.active != nil {
		t.Errorf("Close did not remove failed tab: tabs=%d active=%v", len(a.tabs), a.active)
	}
}

func TestReconnectNowCancelsBackoffAndRetriesImmediately(t *testing.T) {
	server, _ := fakeServer(t, 1, 8, 8)
	a := newTestApp(t)
	tb := a.newTab()
	tb.target, tb.server = server, server
	tb.rc = reconnect{server: server, attempt: 1}
	tb.errKind = errKindDropped
	tb.errText = locales.Disconnected("connection reset")
	a.scheduleReconnect(tb)
	tb.rc.due = time.Now().Add(11500 * time.Millisecond)
	a.tt.Frame()

	for _, want := range []string{
		locales.ReconnectingCalmTitle(server),
		locales.ReconnectingCalmDetail(2, viewer.ReconnectAttempts, 12),
		locales.Disconnected("connection reset"),
		locales.ReconnectNow(),
		locales.Cancel(),
	} {
		if !a.tt.HasText(want) {
			t.Errorf("reconnecting card missing %q; texts=%q", want, a.tt.Texts())
		}
	}

	if err := a.tt.Click(locales.ReconnectNow()); err != nil {
		t.Fatal(err)
	}
	a.until("reconnected session", func() bool { return tb.sess != nil && tb.sess.Screen != nil })
	a.closeTab(tb)
}

func TestCloseTabFlushesPendingConfigSave(t *testing.T) {
	a := newTestApp(t)
	tb := a.newTab()
	a.cfg.Quality = 9
	a.scheduleConfigSave()
	if !a.saveDirty {
		t.Fatal("expected pending debounced config save")
	}
	a.closeTab(tb)
	if a.saveDirty || a.saveTimer != nil {
		t.Fatalf("closeTab did not flush pending config save: dirty=%v timer=%v", a.saveDirty, a.saveTimer != nil)
	}
	loaded, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json"))
	if err != nil || loaded.Quality != 9 {
		t.Fatalf("flushed config Quality=%d err=%v, want 9", loaded.Quality, err)
	}
}

func TestFailedTabEditSyncsCredentialsForRetry(t *testing.T) {
	a := newTestApp(t)
	const srv = "studio.local:5900"
	a.cfg.AddServer(srv)
	a.cfg.Computers[srv] = viewer.Computer{Alias: "Studio Mac", Username: "olduser"}
	tb := a.newTab()
	tb.target, tb.server, tb.user, tb.pass = srv, srv, "olduser", "stale-secret"
	tb.errKind = errKindAuth
	tb.errText = "bad password"
	if !tb.failed() {
		t.Fatal("expected tab to be in failed state")
	}

	a.editComputer(srv)
	a.editForm.user = "newuser"
	a.editForm.pass = "new-secret"
	a.saveEdit()

	if tb.user != "newuser" || tb.pass != "" {
		t.Fatalf("after saveEdit on failed tab: user=%q pass=%q, want newuser and empty", tb.user, tb.pass)
	}
}

func TestStatsTopOffsetNoScrollDrift(t *testing.T) {
	a := newTestApp(t)
	tb := a.newTab()
	tb.hpNote = "fallback"
	a.hpBannerRect = ui.Rect{X: 16, Y: 52, W: 600, H: 40}
	a.screenRect = ui.Rect{X: 0, Y: -240, W: 1920, H: 1080}

	if got, want := a.statsTopOffset(tb), float32(8+40+8); got != want {
		t.Errorf("windowed statsTopOffset with negative screenRect.Y = %v, want %v", got, want)
	}
	a.cfg.FullScreen = true
	if got, want := a.statsTopOffset(tb), float32(8+pillH+40+8); got != want {
		t.Errorf("fullscreen statsTopOffset with negative screenRect.Y = %v, want %v", got, want)
	}
}

func TestModalHookKeyAndTabActivateCleanup(t *testing.T) {
	a := newTestApp(t)
	tb1 := a.newTab()
	tb2 := a.newTab()
	tb2.rdp = &win32.RDP{}

	// editOpen, addOpen, and credOpen all report modal() and suppress hookKey and rdpShown().
	for _, tc := range []struct {
		name string
		set  func(bool)
	}{
		{"editOpen", func(v bool) { a.editOpen = v }},
		{"addOpen", func(v bool) { a.addOpen = v }},
		{"credOpen", func(v bool) { a.credOpen = v }},
	} {
		tc.set(true)
		if !a.modal() {
			t.Errorf("%s: modal() = false, want true", tc.name)
		}
		if a.rdpShown() {
			t.Errorf("%s: rdpShown() = true while modal open, want false", tc.name)
		}
		k := keymap.WinKey{VK: 'Q'}
		k.State[keymap.VK_CONTROL], k.State[keymap.VK_MENU], k.State[keymap.VK_SHIFT] = 0x80, 0x80, 0x80
		if a.hookKey(k) {
			t.Errorf("%s: hookKey intercepted Ctrl+Alt+Shift+Q while modal open", tc.name)
		}
		tc.set(false)
	}

	// Activating another tab clears edit/add dialogs and passwords, and keeps RDP aside when Settings is open.
	a.editOpen, a.editForm.pass = true, "edit-secret"
	a.addOpen, a.pass, a.addErr, a.errText = true, "add-secret", "bad host", "bad host"
	a.settingsOpen = true
	a.activate(tb1)
	if a.editOpen || a.editForm.pass != "" || a.addOpen || a.pass != "" || a.addErr != "" || a.errText != "" {
		t.Fatalf("activate did not clear modal state: editOpen=%v editPass=%q addOpen=%v pass=%q addErr=%q errText=%q",
			a.editOpen, a.editForm.pass, a.addOpen, a.pass, a.addErr, a.errText)
	}
	a.activate(tb2)
	if !tb2.rdpAside || a.rdpShown() {
		t.Fatalf("activate RDP tab while settingsOpen: rdpAside=%v rdpShown=%v, want true, false", tb2.rdpAside, a.rdpShown())
	}
	tb2.rdp = nil // avoid nil-handle native cleanup on close

	if got := locales.ErrHintSecurity(); got == "" || got != "This server does not support the security level required by your settings. Review the server's encryption settings or adjust Connection in Settings." {
		t.Errorf("ErrHintSecurity = %q", got)
	}
}

// Without the Win32 keyboard hook (macOS), the screen box takes typed text
// itself; else printable keys never arrive as InputText.
func TestSessionScreenTakesTextWithoutHook(t *testing.T) {
	sent := make(chan []byte, 1024)
	server, _ := fakeServerWith(t, 1, 64, 32, func(r io.Reader) {
		for {
			b := make([]byte, 256)
			n, err := r.Read(b)
			if n > 0 {
				sent <- b[:n]
			}
			if err != nil {
				return
			}
		}
	})
	a := newTestApp(t)
	a.winHooked = false
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.tt.Press(ui.Point{X: 400, Y: 300}, 0)
	a.tt.Release(ui.Point{X: 400, Y: 300})
	// The window types into the session screen only as a text input,
	// with input methods off.
	if active, noIME := a.tt.TextInputActive(); !active || !noIME {
		t.Errorf("text input active %v, without input method %v; want both true", active, noIME)
	}
	// What is typed reaches the session as key events.
	a.tt.Type("h")
	want := []byte{4, 1, 0, 0, 0, 0, 0, 'h'} // KeyEvent: down, keysym h
	var stream []byte
	deadline := time.After(10 * time.Second)
	for !bytes.Contains(stream, want) {
		select {
		case b := <-sent:
			stream = append(stream, b...)
		case f := <-a.posted:
			f()
			a.tt.Frame()
		case <-deadline:
			t.Fatalf("no key event for the typed h; the client sent % x", stream)
		}
	}
}

func TestKeyboardCaptureSyncsAcrossModalsFocusAndDirectText(t *testing.T) {
	sent := make(chan []byte, 1024)
	server, _ := fakeServerWith(t, 1, 64, 32, func(r io.Reader) {
		for {
			b := make([]byte, 256)
			n, err := r.Read(b)
			if n > 0 {
				sent <- b[:n]
			}
			if err != nil {
				return
			}
		}
	})
	a := newTestApp(t)
	a.winHooked = true
	var grabLog []bool
	a.setGrab = func(on bool) { grabLog = append(grabLog, on) }

	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	if !a.grabbed || len(grabLog) == 0 || !grabLog[len(grabLog)-1] {
		t.Fatalf("expected grab active after connect; grabbed=%v log=%v", a.grabbed, grabLog)
	}

	// Clicking the session screen even with winHooked=true disables local IME
	// through mygo's NoInputMethod contract.
	a.tt.Press(ui.Point{X: 400, Y: 300}, 0)
	a.tt.Release(ui.Point{X: 400, Y: 300})
	if active, noIME := a.tt.TextInputActive(); !active || !noIME {
		t.Errorf("hooked screen text input active=%v noIME=%v; want true, true", active, noIME)
	}

	// Opening any modal via bump() immediately releases grab; closing restores it.
	a.openMenu()
	if a.grabbed {
		t.Fatalf("grab stayed active while session menu opened: log=%v", grabLog)
	}
	a.active.menuOpen = false
	a.bump()
	if !a.grabbed {
		t.Fatalf("grab did not restore after closing session menu: log=%v", grabLog)
	}

	a.settingsOpen = true
	a.bump()
	if a.grabbed {
		t.Fatalf("grab stayed active while settings opened: log=%v", grabLog)
	}
	a.settingsOpen = false
	a.bump()
	if !a.grabbed {
		t.Fatalf("grab did not restore after closing settings: log=%v", grabLog)
	}

	// Blur releases grab and suppresses direct text; focus restores both.
	a.blur()
	if a.grabbed {
		t.Fatalf("grab stayed active on blur: log=%v", grabLog)
	}
	if a.hookText('中') {
		t.Fatal("hookText intercepted character while window was unfocused")
	}
	a.focus()
	if !a.grabbed {
		t.Fatalf("grab did not restore on focus: log=%v", grabLog)
	}

	// Direct Unicode text (posted WM_CHAR) forwards CJK as Unicode keysym down+up.
	if !a.hookText('中') {
		t.Fatal("hookText('中') returned false for active session")
	}
	want := []byte{
		4, 1, 0, 0, 0x01, 0x00, 0x4e, 0x2d,
		4, 0, 0, 0, 0x01, 0x00, 0x4e, 0x2d,
	}
	var stream []byte
	deadline := time.After(10 * time.Second)
	for !bytes.Contains(stream, want) {
		select {
		case b := <-sent:
			stream = append(stream, b...)
		case f := <-a.posted:
			f()
			a.tt.Frame()
		case <-deadline:
			t.Fatalf("no CJK keysym pair for '中'; sent % x", stream)
		}
	}

	// While a modal is open, hookText does not intercept characters.
	a.active.dlOpen = true
	a.bump()
	if a.grabbed {
		t.Fatal("grab stayed active while download modal opened")
	}
	if a.hookText('中') {
		t.Fatal("hookText intercepted character while modal was open")
	}
}

func solidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestSessionFramePosterRepaintsCanvasWithoutRevBump(t *testing.T) {
	sendGreen := make(chan struct{})
	server, _ := fakeServerWith(t, 1, 64, 32, func(r io.Reader) {
		closed := make(chan struct{})
		go func() {
			io.Copy(io.Discard, r)
			close(closed)
		}()
		select {
		case <-sendGreen:
		case <-closed:
			return
		}
		var b bytes.Buffer
		b.Write([]byte{0, 0, 0, 1}) // FramebufferUpdate, 1 rect
		binary.Write(&b, binary.BigEndian, []uint16{0, 0, 64, 32})
		binary.Write(&b, binary.BigEndian, int32(0)) // Raw
		for range 64 * 32 {
			b.Write([]byte{0, 255, 0, 0}) // green
		}
		_, _ = r.(io.Writer).Write(b.Bytes())
		<-closed
	})

	a := newTestApp(t)
	a.cfg.DynamicResolution = false
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.flush()
	a.tt.Tester.Frame()

	centerPixel := func() color.RGBA {
		img := a.tt.Image()
		b := img.Bounds()
		return color.RGBAModel.Convert(img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2)).(color.RGBA)
	}
	if c := centerPixel(); c.R < 200 || c.G > 50 || c.B > 50 {
		t.Fatalf("initial frame middle pixel = %v, want red", c)
	}

	// Drain posted closures using Tester.Frame directly (without testTester.Frame's
	// forced a.bump) so rev only increments when code calls a.bump or a.post.
	waitPosted := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for !cond() {
			select {
			case f := <-a.posted:
				f()
				a.tt.Tester.Frame()
			case <-deadline:
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}

	sess := a.tab().sess
	rev0 := a.rev.Peek()
	frameRev0 := a.frameRev.Peek()
	presented0 := sess.Presented
	stats0 := a.tt.Stats()

	// Steady-state RFB frame at the same size must repaint the canvas via
	// frameRev without incrementing rev or re-measuring/shaping UI chrome.
	close(sendGreen)
	waitPosted("steady-state green frame", func() bool { return sess.Presented > presented0 })
	if got := a.rev.Peek(); got != rev0 {
		t.Errorf("steady-state RFB frame incremented rev: got %d, want %d", got, rev0)
	}
	if got := a.frameRev.Peek(); got <= frameRev0 {
		t.Errorf("steady-state RFB frame did not increment frameRev: got %d, want > %d", got, frameRev0)
	}
	if c := centerPixel(); c.G < 200 || c.R > 50 || c.B > 50 {
		t.Errorf("steady-state green frame not painted: middle pixel = %v", c)
	}
	stats1 := a.tt.Stats()
	if stats1.Measured != stats0.Measured || stats1.Shaped != stats0.Shaped {
		t.Errorf("steady-state frame triggered layout/text work: measured %d->%d shaped %d->%d",
			stats0.Measured, stats1.Measured, stats0.Shaped, stats1.Shaped)
	}
	if b := stats1.Bindings - stats0.Bindings; b > 1 {
		t.Errorf("steady-state frame re-evaluated %d bindings, want <= 1", b)
	}

	// Changing frame size and Media mode must invoke state callback (a.bump) and increment rev.
	revBefore := a.rev.Peek()
	frameRevBefore := a.frameRev.Peek()
	presBefore := sess.Presented
	sess.ShowMedia(solidRGBA(128, 64, color.RGBA{B: 255, A: 255}), "HEVC 4:4:4 128×64", mf.Info{Output: "BGRA"})
	waitPosted("resized media frame", func() bool { return sess.Presented > presBefore })
	if got := a.rev.Peek(); got != revBefore+1 {
		t.Errorf("resized media frame rev = %d, want %d", got, revBefore+1)
	}
	if got := a.frameRev.Peek(); got <= frameRevBefore {
		t.Errorf("resized media frame did not increment frameRev: got %d, want > %d", got, frameRevBefore)
	}
	if w, h := sess.Size(); w != 128 || h != 64 || sess.Media != "HEVC 4:4:4 128×64" {
		t.Errorf("session size/media after resize = %dx%d %q", w, h, sess.Media)
	}
	if c := centerPixel(); c.B < 200 || c.R > 50 || c.G > 50 {
		t.Errorf("resized blue frame not painted: middle pixel = %v", c)
	}

	// Steady-state ShowMedia at same size/mode/decoder must again leave rev untouched.
	revBefore = a.rev.Peek()
	frameRevBefore = a.frameRev.Peek()
	presBefore = sess.Presented
	sess.ShowMedia(solidRGBA(128, 64, color.RGBA{R: 255, B: 255, A: 255}), "HEVC 4:4:4 128×64", mf.Info{Output: "BGRA"})
	waitPosted("steady-state media frame", func() bool { return sess.Presented > presBefore })
	if got := a.rev.Peek(); got != revBefore {
		t.Errorf("steady-state media frame incremented rev: got %d, want %d", got, revBefore)
	}
	if got := a.frameRev.Peek(); got <= frameRevBefore {
		t.Errorf("steady-state media frame did not increment frameRev: got %d, want > %d", got, frameRevBefore)
	}
	if c := centerPixel(); c.R < 200 || c.B < 200 || c.G > 50 {
		t.Errorf("steady-state magenta frame not painted: middle pixel = %v", c)
	}

	// Changing Media mode alone at same 128x64 size must invoke a.bump and increment rev.
	revBefore = a.rev.Peek()
	presBefore = sess.Presented
	sess.ShowMedia(solidRGBA(128, 64, color.RGBA{R: 255, G: 255, A: 255}), "HEVC 4:2:0 128×64", mf.Info{Output: "NV12"})
	waitPosted("media mode change frame", func() bool { return sess.Presented > presBefore })
	if got := a.rev.Peek(); got != revBefore+1 {
		t.Errorf("media mode change rev = %d, want %d", got, revBefore+1)
	}
	if sess.Media != "HEVC 4:2:0 128×64" {
		t.Errorf("sess.Media = %q, want HEVC 4:2:0 128×64", sess.Media)
	}

	a.disconnect()
}

func TestAppFramePostFallbacks(t *testing.T) {
	// Zero-value app without postFrame or post runs callback safely without panicking.
	bare := &app{}
	called := false
	bare.framePost()(func() { called = true })
	if !called {
		t.Fatal("bare app framePost did not run callback")
	}

	// App with custom post and nil postFrame routes through post and increments frameRev.
	var customPosts int
	withPost := &app{
		rev:      ui.NewSignal(0),
		frameRev: ui.NewSignal(0),
		post:     func(f func()) { customPosts++; f() },
	}
	ran := false
	withPost.framePost()(func() { ran = true })
	if !ran || customPosts != 1 || withPost.frameRev.Peek() != 1 {
		t.Fatalf("custom post fallback: ran=%v posts=%d frameRev=%d, want true/1/1",
			ran, customPosts, withPost.frameRev.Peek())
	}
}

// A menu button names its computer, and a remote screen its session, as
// several of them can be on the screen.
func TestComputersAndScreensAreNamed(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.cfg.Servers = []string{"192.0.2.10", "192.0.2.11"}
	a.tt.Frame()
	for _, s := range a.cfg.Servers {
		if _, ok := a.tt.AccessNamed("More actions for " + s); !ok {
			t.Errorf("no menu button for %s", s)
		}
	}
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	if _, ok := a.tt.AccessNamed("Remote screen of " + a.active.sessionName()); !ok {
		t.Error("the remote screen has no name")
	}
}
