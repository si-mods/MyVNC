// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

// The Agent (MCP) page's switch turns MCP on and writes it to config.json.
func TestSettingsMCPSwitch(t *testing.T) {
	a := newTestApp(t)
	if a.cfg.MCPEnabled {
		t.Fatal("MCP starts on")
	}
	for _, step := range []string{"Settings", "Agent (MCP)"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
	}
	if !strings.Contains(strings.Join(a.tt.Texts(), "|"), "Off by default") {
		t.Errorf("no warning text; texts %q", a.tt.Texts())
	}
	path := filepath.Join(a.dir, "config.json")
	// The title is the row's left cell; the switch sits right of it.
	r, ok := a.tt.Find("Allow agents to control computers (MCP)")
	if !ok {
		t.Fatalf("no switch row; texts %q", a.tt.Texts())
	}
	for _, want := range []bool{true, false} {
		a.tt.ClickAt(ui.Point{X: r.X + r.W + 20, Y: r.Y + r.H/2})
		a.tt.Frame()
		saved, err := viewer.LoadConfig(path)
		if a.cfg.MCPEnabled != want || saved.MCPEnabled != want || err != nil {
			t.Fatalf("after the click: memory %v, disk %v (%v), want %v", a.cfg.MCPEnabled, saved.MCPEnabled, err, want)
		}
	}
}

// TestSettingsVideoControls checks the outcome-first video page, summary card,
// collapsible Advanced section, Custom preset detection, and HP/encoding sync.
func TestSettingsVideoControls(t *testing.T) {
	a := newTestApp(t)
	a.tt.Resize(900, 900)
	a.tt.Frame()
	if err := a.tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	texts := strings.Join(a.tt.Texts(), "|")
	for _, want := range []string{"Interface", "Video", "Clipboard", "Input", "Connection", "Credentials", "Window"} {
		if !strings.Contains(texts, want) {
			t.Errorf("settings lack the %q page; texts %q", want, texts)
		}
	}
	if err := a.tt.Click("Video"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	texts = strings.Join(a.tt.Texts(), "|")
	for _, want := range []string{"Video quality", "Automatic · ARD High Performance", "Preset",
		"Automatic", "Crisper text", "Smoother", "Low data",
		"Video mode", "ARD High Performance", "H.264 over RFB", "JPEG (Tight)",
		"Orientation", "Default", "90°", "180°", "270°", "Advanced"} {
		if !strings.Contains(texts, want) {
			t.Errorf("video page lacks %q; texts %q", want, texts)
		}
	}
	// Expand Advanced to inspect low-level controls.
	if err := a.tt.Click("Advanced"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	texts = strings.Join(a.tt.Texts(), "|")
	for _, want := range []string{"Preferred encoding", "JPEG quality", "Compression level", "Max fps", "Video bitrate limit", "Keyframe interval", "Video decoding"} {
		if !strings.Contains(texts, want) {
			t.Errorf("expanded Advanced lacks %q; texts %q", want, texts)
		}
	}
	// Clicking outcome-first presets updates config and summary card cleanly.
	if err := a.tt.Click("Crisper text"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if detectVideoPreset(a.cfg) != presetCrisp || a.cfg.Quality != 9 || a.cfg.Compress != 1 {
		t.Fatalf("Crisper text preset: quality=%d compress=%d preset=%v", a.cfg.Quality, a.cfg.Compress, detectVideoPreset(a.cfg))
	}
	if err := a.tt.Click("Smoother"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if detectVideoPreset(a.cfg) != presetSmooth || a.cfg.MaxFPS != 30 || a.cfg.MaxKbps != 15000 {
		t.Fatalf("Smoother preset: fps=%d kbps=%d preset=%v", a.cfg.MaxFPS, a.cfg.MaxKbps, detectVideoPreset(a.cfg))
	}
	if err := a.tt.Click("Low data"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if detectVideoPreset(a.cfg) != presetLowData || a.cfg.MaxKbps != 8000 {
		t.Fatalf("Low data preset: kbps=%d preset=%v", a.cfg.MaxKbps, detectVideoPreset(a.cfg))
	}
	if err := a.tt.Click("Automatic"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if detectVideoPreset(a.cfg) != presetAuto {
		t.Fatalf("Automatic preset not restored: %v", detectVideoPreset(a.cfg))
	}
	if err := a.tt.Click("JPEG (Tight)"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	texts = strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(texts, "JPEG (Tight) can use") {
		t.Errorf("legacy mode lacks the bandwidth warning: %q", a.tt.Texts())
	}
	if !strings.Contains(texts, "Custom") {
		t.Errorf("switching to JPEG mode did not reflect Custom preset: %q", a.tt.Texts())
	}
	a.closeSettings()
	a.tt.Frame()
	if a.cfg.HighPerformance || a.cfg.Encoding != "Tight" {
		t.Errorf("legacy mode: hp %v encoding %q", a.cfg.HighPerformance, a.cfg.Encoding)
	}
	if err := a.tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Video"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("ARD High Performance"); err != nil {
		t.Fatal(err)
	}
	a.closeSettings()
	a.tt.Frame()
	if !a.cfg.HighPerformance || a.cfg.Encoding != "Auto" {
		t.Errorf("ARD mode: hp %v encoding %q", a.cfg.HighPerformance, a.cfg.Encoding)
	}
}

// The settings have no OK button: a control's value is saved as it
// changes, irrelevant controls are disabled, and Back and Escape leave the page.
func TestSettingsApplyLive(t *testing.T) {
	a := newTestApp(t)
	for _, step := range []string{"Settings", "Interface"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
	}
	if strings.Contains(strings.Join(a.tt.Texts(), "|"), "|OK|") {
		t.Errorf("the settings have an OK button; texts %q", a.tt.Texts())
	}
	if !a.tt.HasText("Appearance & view") || !a.tt.HasText("Dynamic resolution manages scaling automatically.") {
		t.Errorf("interface summary or dynamic resolution note missing; texts %q", a.tt.Texts())
	}
	// In Fit mode, Zoom% is disabled.
	zoom := a.cfg.Zoom
	a.tt.Click("Increase")
	a.tt.Frame()
	if a.cfg.Zoom != zoom {
		t.Fatalf("zoom changed while disabled in Fit mode: %d -> %d", zoom, a.cfg.Zoom)
	}
	// Dynamic resolution scales by itself: neither has an effect with it.
	a.cfg.Scaling = "Zoom"
	a.tt.Frame()
	a.tt.Click("Increase")
	a.tt.Frame()
	if in, _ := a.tt.AccessByRole(ui.RolePopUpButton, "Scaling"); !in.Disabled || a.cfg.Zoom != zoom {
		t.Fatalf("dynamic resolution: scaling %+v, zoom %d -> %d", in, zoom, a.cfg.Zoom)
	}
	// Switching to Zoom mode enables Zoom% and saves live to disk.
	a.cfg.DynamicResolution = false
	a.tt.Frame()
	if err := a.tt.Click("Increase"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	saved, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if a.cfg.Zoom <= zoom || saved.Zoom != a.cfg.Zoom {
		t.Fatalf("zoom %d in memory, %d on disk, from %d", a.cfg.Zoom, saved.Zoom, zoom)
	}
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if a.settingsOpen {
		t.Fatal("Escape left the settings open")
	}
	if !strings.Contains(strings.Join(a.tt.Texts(), "|"), "Add computer") {
		t.Errorf("no home view; texts %q", a.tt.Texts())
	}
}

// Toggling boolean switches and changing selects in Settings persists each
// change to config.json immediately.
func TestSettingsSwitchesAndSelectsPersist(t *testing.T) {
	a := newTestApp(t)
	path := filepath.Join(a.dir, "config.json")

	if err := a.tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()

	// Select on Interface: Scaling ("Fit to window" -> "1:1").
	a.cfg.DynamicResolution = false
	a.tt.Frame()
	if err := a.tt.Click("Fit to window"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("1:1"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.Scaling != "1:1" || saved.Scaling != "1:1" {
		t.Fatalf("Scaling: memory %q, disk %q (%v), want 1:1", a.cfg.Scaling, saved.Scaling, err)
	}

	// Switch on Clipboard: AcceptClipboard (default true -> false).
	if err := a.tt.Click("Clipboard"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Receive the server's clipboard"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.AcceptClipboard || saved.AcceptClipboard {
		t.Fatalf("AcceptClipboard: memory %v, disk %v (%v), want false", a.cfg.AcceptClipboard, saved.AcceptClipboard, err)
	}

	// Switch on Input: ViewOnly (default false -> true).
	if err := a.tt.Click("Input"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("View only"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || !a.cfg.ViewOnly || !saved.ViewOnly {
		t.Fatalf("ViewOnly: memory %v, disk %v (%v), want true", a.cfg.ViewOnly, saved.ViewOnly, err)
	}

	// Switch on Connection: SecureOnly (default false -> true).
	if err := a.tt.Click("Connection"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Refuse None, VNC auth, Plain and other weak types"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || !a.cfg.SecureOnly || !saved.SecureOnly {
		t.Fatalf("SecureOnly: memory %v, disk %v (%v), want true", a.cfg.SecureOnly, saved.SecureOnly, err)
	}

	// Switch on Window: DynamicResolution (default true -> false).
	a.cfg.DynamicResolution = true
	if err := a.tt.Click("Window"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Dynamic resolution"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.DynamicResolution || saved.DynamicResolution {
		t.Fatalf("DynamicResolution: memory %v, disk %v (%v), want false", a.cfg.DynamicResolution, saved.DynamicResolution, err)
	}
}

// All Settings switches and selects persist immediately to config.json, while
// continuous video sliders debounce and flush on close.
func TestSettingsPersistenceAndSliderDebounce(t *testing.T) {
	a := newTestApp(t)
	path := filepath.Join(a.dir, "config.json")
	if err := a.tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()

	// Connection summary card reflects live config toggles.
	if err := a.tt.Click(locales.Connection()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.tt.HasText(locales.SummaryConnectionTitle()) || !a.tt.HasText("Auto-reconnect on · Standard security") {
		t.Fatalf("connection summary card missing: %q", a.tt.Texts())
	}

	switchCases := []struct {
		page  string
		label string
		get   func(c viewer.Config) bool
	}{
		{locales.Clipboard(), locales.AcceptClipboard(), func(c viewer.Config) bool { return c.AcceptClipboard }},
		{locales.Clipboard(), locales.SendClipboard(), func(c viewer.Config) bool { return c.SendClipboard }},
		{locales.Input(), locales.ViewOnly(), func(c viewer.Config) bool { return c.ViewOnly }},
		{locales.Input(), locales.EmulateMiddleButton(), func(c viewer.Config) bool { return c.EmulateMiddleButton }},
		{locales.Connection(), locales.Shared(), func(c viewer.Config) bool { return c.Shared }},
		{locales.Connection(), locales.Reconnect(), func(c viewer.Config) bool { return c.Reconnect }},
		{locales.Connection(), locales.SecureOnly(), func(c viewer.Config) bool { return c.SecureOnly }},
		{locales.Window(), locales.FullScreen(), func(c viewer.Config) bool { return c.FullScreen }},
		{locales.Window(), locales.DynamicResolution(), func(c viewer.Config) bool { return c.DynamicResolution }},
	}
	for _, tc := range switchCases {
		if err := a.tt.Click(tc.page); err != nil {
			t.Fatalf("open %s: %v", tc.page, err)
		}
		a.tt.Frame()
		before := tc.get(a.cfg)
		if err := a.tt.Click(tc.label); err != nil {
			t.Fatalf("click %s/%s: %v", tc.page, tc.label, err)
		}
		a.tt.Frame()
		saved, err := viewer.LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if tc.get(a.cfg) == before || tc.get(saved) != tc.get(a.cfg) {
			t.Fatalf("%s/%s: before=%v mem=%v disk=%v", tc.page, tc.label, before, tc.get(a.cfg), tc.get(saved))
		}
	}

	// Continuous slider change debounces (does not write synchronously on frame),
	// then flushes cleanly on closeSettings.
	a.quality = 3
	a.syncSettings()
	if !a.saveDirty {
		t.Fatal("slider change did not schedule debounced save")
	}
	savedBeforeFlush, err := viewer.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if savedBeforeFlush.Quality == 3 {
		t.Fatal("slider change wrote synchronously instead of debouncing")
	}
	a.closeSettings()
	savedAfterFlush, err := viewer.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if savedAfterFlush.Quality != 3 || a.saveDirty {
		t.Fatalf("closeSettings did not flush slider save: disk=%d dirty=%v", savedAfterFlush.Quality, a.saveDirty)
	}
}

func TestUpdatesSwitchPersistentBinding(t *testing.T) {
	a := newTestApp(t)
	enabled := false
	var calls []bool
	a.upds = &updateHooks{
		check:   func() {},
		auto:    func() bool { return enabled },
		setAuto: func(on bool) { enabled = on; calls = append(calls, on) },
	}
	for _, step := range []string{"Settings", "Updates"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
	}
	if err := a.tt.Click(locales.AutoUpdate()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !enabled || !a.autoUpdate || len(calls) != 1 || !calls[0] {
		t.Fatalf("toggle on failed: enabled=%v field=%v calls=%v", enabled, a.autoUpdate, calls)
	}
	if err := a.tt.Click(locales.AutoUpdate()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if enabled || a.autoUpdate || len(calls) != 2 || calls[1] {
		t.Fatalf("toggle off failed: enabled=%v field=%v calls=%v", enabled, a.autoUpdate, calls)
	}
}

func TestOpenSettingsFromSession(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	var fsCalls []bool
	a.setFullScreen = func(on bool) { fsCalls = append(fsCalls, on) }
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })

	a.openSettingsFromSession()
	a.tt.Frame()
	if !a.settingsOpen || a.modal() || !a.tt.HasText("Appearance & view") {
		t.Fatalf("settings from session failed: open=%v modal=%v texts=%q", a.settingsOpen, a.modal(), a.tt.Texts())
	}
	// Toggling Full screen and Dynamic resolution in Settings mid-session must
	// immediately sync the live OS window and active tab resizer state.
	if err := a.tt.Click(locales.Window()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	fsBefore := len(fsCalls)
	if err := a.tt.Click(locales.FullScreen()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.cfg.FullScreen || len(fsCalls) != fsBefore+1 || !fsCalls[len(fsCalls)-1] {
		t.Fatalf("mid-session FullScreen toggle did not apply: cfg=%v calls=%v", a.cfg.FullScreen, fsCalls)
	}
	a.active.dynUrgent = false
	if err := a.tt.Click(locales.DynamicResolution()); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.cfg.DynamicResolution || !a.active.dynUrgent {
		t.Fatalf("mid-session DynamicResolution toggle did not mark dynUrgent: cfg=%v dynUrgent=%v", a.cfg.DynamicResolution, a.active.dynUrgent)
	}

	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if a.settingsOpen || a.tab().sess == nil || a.tab().sess.Screen == nil {
		t.Fatalf("closing settings did not return to live session: open=%v sess=%v", a.settingsOpen, a.tab().sess)
	}
	a.disconnect()
}

func TestSyncSettingsBackgroundTabsAndOrient0(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	bg := a.active
	bg.dynUrgent = false

	// Switch to Home so a.active == nil and bg is a background tab.
	a.activate(nil)
	a.openSettings()
	a.orient = 1 // 90°
	a.cfg.DynamicResolution = false
	a.syncSettings()

	if a.orient0 != 1 {
		t.Fatalf("orient0 = %d with nil active tab, want 1", a.orient0)
	}
	if !bg.dynUrgent {
		t.Fatal("background tab dynUrgent not set after DynamicResolution toggle")
	}
	a.until("background tab rotated", func() bool {
		w, h := bg.sess.Size()
		return w == 32 && h == 64
	})
	a.closeTab(bg)
}

func TestSettingsARDCodec(t *testing.T) {
	a := newTestApp(t)
	a.tt.Resize(900, 1600)
	a.tt.Frame()
	path := filepath.Join(a.dir, "config.json")

	for _, step := range []string{"Settings", "Video", "Advanced"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
	}
	a.tt.Advance(500 * time.Millisecond)
	a.tt.Frame()
	texts := strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(texts, "High Performance codec") || !strings.Contains(texts, "Auto (HEVC)") {
		t.Fatalf("missing ARD codec row in Advanced Video: %q", a.tt.Texts())
	}

	// Select H.264 4:2:0 -> saved immediately to config.json.
	if err := a.tt.Click("Auto (HEVC)"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("H.264 4:2:0"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.ARDCodec != "h264" || saved.ARDCodec != "h264" {
		t.Fatalf("H.264 select: memory %q disk %q (%v)", a.cfg.ARDCodec, saved.ARDCodec, err)
	}

	// Select HEVC 4:4:4 -> saved immediately to config.json.
	if err := a.tt.Click("H.264 4:2:0"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("HEVC 4:4:4"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.ARDCodec != "hevc" || saved.ARDCodec != "hevc" {
		t.Fatalf("HEVC select: memory %q disk %q (%v)", a.cfg.ARDCodec, saved.ARDCodec, err)
	}

	// Switching away from ARD High Performance disables the ARD codec selector.
	if err := a.tt.Click("H.264 over RFB"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	_ = a.tt.Click("HEVC 4:4:4")
	a.tt.Frame()
	if a.cfg.ARDCodec != "hevc" || len(a.tt.Menu()) != 0 {
		t.Fatalf("disabled ARD codec select opened menu %v / changed value to %q", a.tt.Menu(), a.cfg.ARDCodec)
	}

	// Switching back to ARD High Performance re-enables the selector; restore Auto (HEVC).
	if err := a.tt.Click("ARD High Performance"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("HEVC 4:4:4"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Auto (HEVC)"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.ARDCodec != "" || saved.ARDCodec != "" {
		t.Fatalf("Auto restore: memory %q disk %q (%v)", a.cfg.ARDCodec, saved.ARDCodec, err)
	}
}

// The frame rate and the keyframe interval are for ARD High Performance only,
// the bitrate limit for MDP too, which the video mode does not turn off.
func TestVideoLimitsFollowMode(t *testing.T) {
	for mode := range 3 {
		a := newTestApp(t)
		a.cfg.SetVideoMode(mode)
		a.tt.Resize(900, 1800)
		a.tt.Frame()
		for _, step := range []string{"Settings", "Video", "Advanced"} {
			a.click(step)
		}
		a.tt.Advance(500 * time.Millisecond)
		a.tt.Frame()
		for _, name := range []string{"Max fps", "Keyframe interval"} {
			if in, ok := a.tt.AccessByRole(ui.RolePopUpButton, name); !ok || in.Disabled != (mode != 0) {
				t.Errorf("mode %d: %s found %v, disabled %v", mode, name, ok, in.Disabled)
			}
		}
		if in, ok := a.tt.AccessByRole(ui.RoleSlider, "Video bitrate limit"); !ok || in.Disabled {
			t.Errorf("mode %d: the bitrate limit found %v, disabled %v", mode, ok, in.Disabled)
		}
	}
}

func TestSettingsCompanionControls(t *testing.T) {
	a := newTestApp(t)
	a.tt.Resize(900, 1800)
	a.tt.Frame()
	path := filepath.Join(a.dir, "config.json")

	for _, step := range []string{"Settings", "Video", "Advanced"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
	}
	a.tt.Advance(500 * time.Millisecond)
	a.tt.Frame()
	texts := strings.Join(a.tt.Texts(), "|")
	for _, want := range []string{"Mac Companion", "Companion max frame rate", "120 Hz"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("missing %q in Advanced Video: %q", want, a.tt.Texts())
		}
	}

	// Click the select trigger right of the "Mac Companion" label (since other selects also show "Auto").
	r, ok := a.tt.Find("Mac Companion")
	if !ok {
		t.Fatalf("no Mac Companion row; texts %q", a.tt.Texts())
	}
	a.tt.ClickAt(ui.Point{X: 820, Y: r.Y + r.H/2})
	a.tt.Frame()
	if err := a.tt.Click("Off"); err != nil {
		t.Fatalf("%v; texts %q", err, a.tt.Texts())
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.CompanionMode != "off" || saved.CompanionMode != "off" {
		t.Fatalf("CompanionMode: mem=%q disk=%q err=%v", a.cfg.CompanionMode, saved.CompanionMode, err)
	}

	if err := a.tt.Click("120 Hz"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("60 Hz"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if saved, err := viewer.LoadConfig(path); err != nil || a.cfg.CompanionFPS != 60 || saved.CompanionFPS != 60 {
		t.Fatalf("CompanionFPS: mem=%d disk=%d err=%v", a.cfg.CompanionFPS, saved.CompanionFPS, err)
	}
}

// Leaving the settings returns to the place on the home page they were
// opened from.
// Home stays as it is behind the Settings window.
func TestSettingsReturnToHome(t *testing.T) {
	a := newTestApp(t)
	for i := range 40 {
		a.cfg.Servers = append(a.cfg.Servers, "host"+string(rune('a'+i%26))+string(rune('a'+i/26))+":5900")
	}
	a.tt.Frame()
	a.tt.Wheel(ui.Point{X: 400, Y: 400}, 0, 15, false, 0)
	a.tt.Advance(time.Second)
	was := a.homeScroll.Y()
	if was == 0 {
		t.Fatal("the home page did not scroll")
	}
	if err := a.tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.tt.Focused("Interface") {
		t.Error("the settings open without the focus")
	}
	a.closeSettings()
	a.tt.Frame()
	a.tt.Advance(time.Second)
	if got := a.homeScroll.Y(); got != was {
		t.Errorf("the home page is at %v, was at %v", got, was)
	}
}

func TestSettingsPagesOpenAtTheirTop(t *testing.T) {
	a := newTestApp(t)
	a.click("Settings", "Video")
	a.tt.Resize(settingsW, settingsMinH)
	a.tt.Scroll(ui.Point{X: 500, Y: 400}, 0, 400)
	a.tt.Advance(time.Second)
	if r, _ := a.tt.Find("Video quality"); r.Y > -20 {
		t.Fatalf("the page did not scroll: %+v", r)
	}
	a.click("Credentials")
	if r, ok := a.tt.Find(locales.CredentialsHelp()); !ok || r.Y < 60 {
		t.Errorf("the page opens scrolled: %+v", r)
	}
}

// Screen readers hear what a control sets, and which choice is on; the
// arrow keys move between the pages and between the presets.
func TestSettingsControlsAreNamed(t *testing.T) {
	a := newTestApp(t)
	a.tt.Resize(900, 1800)
	a.click("Settings")
	for _, name := range []string{"Appearance", "Language", "Scaling"} {
		if in, ok := a.tt.AccessByRole(ui.RolePopUpButton, name); !ok || in.Value == "" {
			t.Errorf("no select named %q: %+v", name, in)
		}
	}
	if err := a.tt.Focus("Interface"); err != nil {
		t.Fatal(err)
	}
	a.tt.Key(0, ui.KeyDown)
	a.tt.Frame()
	if a.settingsPage != "video" || !a.tt.Focused("Video") {
		t.Fatalf("Down in the sidebar: page %q", a.settingsPage)
	}
	checked := func(name string) bool {
		in, ok := a.tt.AccessByRole(ui.RoleRadio, name)
		if !ok {
			t.Fatalf("no radio button %q", name)
		}
		return in.Checked
	}
	if !checked("Automatic") || checked("Crisper text") {
		t.Error("the preset on is not the one checked")
	}
	if err := a.tt.Focus("Automatic"); err != nil {
		t.Fatal(err)
	}
	a.tt.Key(0, ui.KeyDown)
	a.tt.Frame()
	if detectVideoPreset(a.cfg) != presetCrisp || !checked("Crisper text") {
		t.Errorf("Down in the presets: %v", detectVideoPreset(a.cfg))
	}
}

// In a narrow window a control goes below its label instead of squeezing
// it, and nothing leaves the window.
func TestSettingsFitANarrowWindow(t *testing.T) {
	a := newTestApp(t)
	a.hd.supported = true
	a.cfg.GOP = 77 // the Custom badge shows
	a.openSettings()
	// From 560 to 640 the sidebar gets its labels, which leaves less room.
	for _, w := range []float32{420, 480, 560, 640, 700} {
		a.tt.Resize(w, 1800)
		for page, labels := range map[string][]string{
			"video":  {"Preset", "Video mode", "Orientation"},
			"hidden": {"VNC password", "Startup app", "Port"},
		} {
			a.settingsPage = page
			a.tt.Frame()
			a.tt.Advance(100 * time.Millisecond)
			for _, l := range labels {
				if r, ok := a.tt.Find(l); !ok || r.H > 24 || r.W < 30 {
					t.Errorf("%v wide: %q is %+v", w, l, r)
				}
			}
			for _, in := range a.tt.AccessAll() {
				if b := in.Bounds; b.X+b.W > w+1 {
					t.Errorf("%v wide: %q reaches %v", w, in.Name, b.X+b.W)
				}
			}
			if page == "video" {
				if _, menu := a.tt.AccessByRole(ui.RolePopUpButton, "Video mode"); menu != (w < 500 || w == 640) {
					t.Errorf("%v wide: video mode is a menu: %v", w, menu)
				}
			}
		}
	}
}

// The Settings window is over the main one, inside the display, and as much
// larger as the text is.
func TestSettingsBounds(t *testing.T) {
	work := mygo.Rectangle{X: 0, Y: 30, Width: 1920, Height: 1000}
	for _, tc := range []struct {
		main  mygo.Rectangle
		scale float32
		want  mygo.Rectangle
	}{
		{mygo.Rectangle{X: 100, Y: 100, Width: 1280, Height: 800}, 1, mygo.Rectangle{X: 300, Y: 140, Width: settingsW, Height: settingsH}},
		{mygo.Rectangle{X: -400, Y: -300, Width: 800, Height: 600}, 1, mygo.Rectangle{X: 0, Y: 30, Width: settingsW, Height: settingsH}},
		{mygo.Rectangle{X: 1800, Y: 900, Width: 800, Height: 600}, 1, mygo.Rectangle{X: 1920 - settingsW, Y: 1030 - settingsH, Width: settingsW, Height: settingsH}},
		{mygo.Rectangle{X: 100, Y: 100, Width: 1280, Height: 800}, 3, work},
	} {
		if got := settingsBounds(tc.main, work, tc.scale); got != tc.want {
			t.Errorf("over %+v at %v× text: %+v, want %+v", tc.main, tc.scale, got, tc.want)
		}
	}
}

// Both windows live at once: the session goes on beside Settings, each shows
// its own toasts, and closing Settings by any way keeps what was typed.
func TestSettingsWindowBesideTheMainOne(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.openSettingsFromSession()
	a.tt.Frame()
	first := a.tt.settings
	if first == nil || a.tt.main.HasText("Appearance & view") || !a.tt.main.HasText(locales.SessionMenu()) {
		t.Fatalf("the main window shows %q", a.tt.main.Texts())
	}
	a.notify("from settings")
	a.tt.Frame()
	if !a.tt.settings.HasText("from settings") || a.tt.main.HasText("from settings") {
		t.Error("a toast of Settings is not in their window")
	}
	a.toMain()
	a.notify("from main")
	a.tt.Frame()
	if a.tt.settings.HasText("from main") || !a.tt.main.HasText("from main") {
		t.Error("a toast of the main window is not in it")
	}
	if !a.settingsOpen {
		t.Fatal("going back to the main window closed Settings")
	}
	a.openSettings()
	a.tt.Frame()
	if a.tt.settings != first || a.tt.Tester != first {
		t.Error("a second Settings window opened")
	}
	a.quality = 3
	a.closeSettings()
	a.tt.Frame()
	saved, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json"))
	if err != nil || saved.Quality != 3 {
		t.Errorf("saved quality %d (%v), want 3", saved.Quality, err)
	}
	a.disconnect()
}
