// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/viewer"
)

// The Updates page checks now through the plugin, flips the automatic
// check, and shows when the app last checked.
func TestSettingsUpdates(t *testing.T) {
	a := newTestApp(t)
	checks, auto, last := 0, true, time.Time{}
	a.upds = &updateHooks{
		check:   func() { checks++ },
		auto:    func() bool { return auto },
		setAuto: func(on bool) { auto = on },
		last:    func() time.Time { return last },
	}
	for _, step := range []string{"Settings", "Updates"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
	}
	if texts := strings.Join(a.tt.Texts(), "|"); !strings.Contains(texts, "Never checked for updates") {
		t.Errorf("no last check; texts %q", texts)
	}
	if err := a.tt.Click("Check now"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if checks != 1 {
		t.Fatalf("checks %d, want 1", checks)
	}
	r, ok := a.tt.Find("Check for updates automatically")
	if !ok {
		t.Fatalf("no automatic switch; texts %q", a.tt.Texts())
	}
	for _, want := range []bool{false, true} {
		a.tt.ClickAt(ui.Point{X: r.X + r.W + 20, Y: r.Y + r.H/2})
		a.tt.Frame()
		if auto != want {
			t.Fatalf("automatic checks %v after the click, want %v", auto, want)
		}
	}
	// A successful check shows its time; the page names it.
	last = time.Date(2026, 10, 27, 9, 30, 0, 0, time.Local)
	a.tt.Frame()
	if texts := strings.Join(a.tt.Texts(), "|"); !strings.Contains(texts, "Last checked") || !strings.Contains(texts, "2026") {
		t.Errorf("no check time; texts %q", texts)
	}
}

// The Updates page chooses between stable and beta releases. Until the user
// does, the channel is the installed version's.
func TestUpdateChannel(t *testing.T) {
	for _, c := range []struct {
		version, chosen string
		beta            bool
	}{
		{"0.10.14", "", false},
		{"0.10.14", "beta", true},
		{"1.0.0-beta.1", "", true},
		{"1.0.0-beta.1", "stable", false},
		{"1.0.0", "", false}, // a beta that became stable leaves the betas
		{"1.0.0+build-7", "", false},
	} {
		got := !c.beta
		a := &app{version: c.version, upds: &updateHooks{setBeta: func(on bool) { got = on }}}
		a.cfg.UpdateChannel = c.chosen
		a.applyUpdateChannel()
		if got != c.beta {
			t.Errorf("%s, chosen %q: betas %v, want %v", c.version, c.chosen, got, c.beta)
		}
	}

	a := newTestApp(t)
	a.version = "1.0.0-beta.1"
	var got []bool
	a.upds = &updateHooks{check: func() {}, setBeta: func(on bool) { got = append(got, on) }}
	click := func(label string) {
		t.Helper()
		if err := a.tt.Click(label); err != nil {
			t.Fatalf("%v; texts %q", err, a.tt.Texts())
		}
		a.tt.Frame()
	}
	click("Settings")
	click("Updates")
	click("Beta") // what a beta shows before any choice; opens the menu
	click("Stable")
	if a.cfg.UpdateChannel != "stable" || !slices.Equal(got, []bool{false}) {
		t.Fatalf("after choosing Stable: %q, %v", a.cfg.UpdateChannel, got)
	}
	if saved, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json")); err != nil || saved.UpdateChannel != "stable" {
		t.Errorf("saved %q, %v", saved.UpdateChannel, err)
	}
	click("Stable")
	click("Beta")
	if a.cfg.UpdateChannel != "beta" || !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("after choosing Beta: %q, %v", a.cfg.UpdateChannel, got)
	}
}

// Without the plugin, as in development builds, the page says the build
// cannot update itself instead of offering a check that would fail.
func TestSettingsUpdatesWithoutPlugin(t *testing.T) {
	a := newTestApp(t)
	if err := a.tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Updates"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	texts := strings.Join(a.tt.Texts(), "|")
	if !strings.Contains(texts, "cannot update itself") {
		t.Errorf("no unavailable note; texts %q", texts)
	}
	if strings.Contains(texts, "Check now") {
		t.Errorf("a check is offered without an updater; texts %q", texts)
	}
}

// The TigerVNC page holds the import and export the title bar used to:
// each runs its file dialog over the settings, which stay open.
func TestSettingsTigerVNC(t *testing.T) {
	a := newTestApp(t)
	var calls []string
	a.importFile = func() { calls = append(calls, "import") }
	a.exportFile = func() { calls = append(calls, "export") }
	open := func() {
		t.Helper()
		for _, step := range []string{"Settings", "TigerVNC files"} {
			if err := a.tt.Click(step); err != nil {
				t.Fatal(err)
			}
			a.tt.Frame()
		}
	}
	open()
	if !strings.Contains(strings.Join(a.tt.Texts(), "|"), "holds a server address") {
		t.Errorf("no help text; texts %q", a.tt.Texts())
	}
	for _, step := range []string{"Import .tigervnc…", "Export .tigervnc…"} {
		open()
		if a.settingsOpen != true {
			t.Fatalf("settings closed before %q", step)
		}
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
		if !a.settingsOpen {
			t.Errorf("%q left the settings", step)
		}
		a.closeSettings()
		a.tt.Frame()
	}
	if want := []string{"import", "export"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

// Importing with the settings open shows the file's values in them, says
// what it did and offers to connect; a file that does not read says why.
func TestImportTigerReportsItsResult(t *testing.T) {
	a := newTestApp(t)
	path := filepath.Join(a.dir, "studio.tigervnc")
	a.click("Settings", "TigerVNC files")
	a.importTiger(path)
	a.tt.Frame()
	if !strings.Contains(strings.Join(a.tt.Texts(), "|"), "Could not import the file: ") {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	var b strings.Builder
	from := a.cfg
	from.Quality = 3
	if err := tigerParams(&from).Save(&b, "127.0.0.1::1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	a.importTiger(path)
	a.tt.Frame()
	if !a.settingsOpen || a.cfg.Quality != 3 || a.quality != 3 || !slices.Contains(a.cfg.Servers, "127.0.0.1::1") {
		t.Fatalf("open %v, quality %d and %v, servers %q", a.settingsOpen, a.cfg.Quality, a.quality, a.cfg.Servers)
	}
	if !a.tt.HasText("Imported studio.tigervnc") {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	a.click("Connect")
	if a.inSettings || a.active == nil || a.active.target != "127.0.0.1::1" {
		t.Errorf("Connect: in settings %v, tab %+v", a.inSettings, a.active)
	}
	a.exported(filepath.Join(a.dir, "out.tigervnc"), nil)
	a.tt.Frame()
	if !a.tt.HasText("Exported out.tigervnc") {
		t.Errorf("texts %q", a.tt.Texts())
	}
}
