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

// session opens a tab with a live session.
func (a *testApp) session() *tab {
	a.t.Helper()
	server, _ := fakeServer(a.t, 1, 64, 32)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.tt.Frame()
	return a.active
}

// settle runs what was posted and lets the transitions end.
func (a *testApp) settle() {
	a.tt.Frame()
	a.drain()
	a.tt.Advance(400 * time.Millisecond)
}

// Settings that cannot be saved are said once, and again only after a save
// that worked.
func TestSaveFailureIsSaidOnce(t *testing.T) {
	a := newTestApp(t)
	good := a.dir
	a.dir = filepath.Join(good, "file", "config")
	if err := os.WriteFile(filepath.Join(good, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const text = "Your settings could not be saved"
	said := func() (n int) {
		a.tt.Frame()
		for _, s := range a.tt.Texts() {
			if strings.HasPrefix(s, text) {
				n++
			}
		}
		return n
	}
	a.saveConfig()
	if said() == 0 {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	a.tt.Advance(errorToastTime + time.Second)
	a.saveConfig()
	if said() != 0 {
		t.Error("said again")
	}
	a.dir = good
	a.saveConfig()
	a.dir = filepath.Join(good, "file", "config")
	a.saveConfig()
	if said() == 0 {
		t.Error("a new failure is not said")
	}
}

// An address that names its protocol sets the one shown, and choosing
// another takes the name out of the address.
func TestAddressSetsProtocol(t *testing.T) {
	a := newTestApp(t)
	a.click("Add computer")
	a.tt.Type("rdp://pc")
	a.tt.Frame()
	if a.proto != viewer.SchemeRDP {
		t.Fatalf("protocol %q", a.proto)
	}
	for in, want := range map[string]viewer.Scheme{"pc": viewer.SchemeARD, "ard://": viewer.SchemeARD, "what://pc": viewer.SchemeARD, "vnc://pc": viewer.SchemeVNC} {
		if got := schemeOf(in, viewer.SchemeARD); got != want {
			t.Errorf("schemeOf(%q) = %q, want %q", in, got, want)
		}
	}
	a.click(protocolName(viewer.SchemeRDP), protocolName(viewer.SchemeVNC))
	a.tt.Frame()
	if a.server != "pc" || a.proto != viewer.SchemeVNC {
		t.Errorf("server %q, protocol %q", a.server, a.proto)
	}
}

// Removing a computer leaves the focus on the card that takes its place, and
// Ctrl+Z brings the computer back, the last removed one first.
func TestRemoveKeepsFocusAndUndoes(t *testing.T) {
	a := newTestApp(t)
	servers := []string{"192.0.2.10", "192.0.2.11", "192.0.2.12"}
	a.store(servers...)
	order := slices.Clone(a.cfg.Servers)
	a.tt.Frame()
	a.removeCard(order[1])
	a.settle()
	if !a.tt.Focused(order[2]) {
		t.Errorf("the focus is not on %s", order[2])
	}
	a.removeCard(order[2])
	a.settle()
	if !a.tt.Focused(order[0]) {
		t.Errorf("the focus is not on %s", order[0])
	}
	a.tt.Key(ui.Cmd, ui.KeyZ)
	a.settle()
	if want := []string{order[0], order[2]}; !slices.Equal(a.cfg.Servers, want) {
		t.Fatalf("after one undo: %q, want %q", a.cfg.Servers, want)
	}
	a.tt.Key(ui.Cmd, ui.KeyZ)
	a.settle()
	if !slices.Equal(a.cfg.Servers, order) {
		t.Fatalf("after two undos: %q, want %q", a.cfg.Servers, order)
	}
	a.removeCard(order[0])
	a.tt.Advance(10 * time.Second)
	a.drain()
	a.tt.Key(ui.Cmd, ui.KeyZ)
	a.settle()
	if slices.Contains(a.cfg.Servers, order[0]) || len(a.undos) != 0 {
		t.Errorf("undone after the toast went: %q, %d undos", a.cfg.Servers, len(a.undos))
	}
}

// A card keeps the focus as what it shows changes.
func TestCardKeepsFocusWhenEdited(t *testing.T) {
	a := newTestApp(t)
	a.store("192.0.2.10")
	a.tt.Frame()
	a.must(a.tt.Focus("192.0.2.10"))
	c := a.cfg.Computers["192.0.2.10"]
	c.Alias = "Studio"
	a.cfg.Computers["192.0.2.10"] = c
	a.bump()
	a.tt.Frame()
	if !a.tt.Focused("Studio") {
		t.Errorf("the card lost the focus; texts %q", a.tt.Texts())
	}
	// A new address makes a new card, which the focus goes to.
	a.editComputer("192.0.2.10")
	a.settle()
	a.editForm.server = "192.0.2.99"
	a.on(a.saveEdit)()
	a.settle()
	if !a.tt.Focused("Studio") || !slices.Contains(a.cfg.Servers, "192.0.2.99") {
		t.Errorf("servers %q, focused %v", a.cfg.Servers, a.tt.Focused("Studio"))
	}
}

// Clear search leaves the typing in the search field.
func TestClearSearchKeepsTyping(t *testing.T) {
	a := newTestApp(t)
	a.store("192.0.2.10")
	a.searchQuery = "nothing"
	a.bump()
	a.tt.Frame()
	a.click("Clear search")
	a.tt.Frame()
	if a.searchQuery != "" || !a.tt.Focused("Search computers…") {
		t.Errorf("query %q, focused %v", a.searchQuery, a.tt.Focused("Search computers…"))
	}
}

// A toast steps aside for the menu it would cover.
func TestToastAsideOfMenu(t *testing.T) {
	a := newTestApp(t)
	a.store("192.0.2.10")
	a.notify("a message")
	a.settle()
	if !a.tt.HasText("a message") {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	a.click("More actions for 192.0.2.10")
	a.tt.Frame()
	if _, ok := a.tt.AccessNamed("a message"); ok {
		t.Error("the toast stays over the menu")
	}
	a.tt.Key(0, ui.KeyEscape)
	a.settle()
	if !a.tt.HasText("a message") {
		t.Error("the toast did not come back")
	}
}

// A failed connection has the focus on what to do next, and Escape closes it.
func TestFailedPageKeys(t *testing.T) {
	a := newTestApp(t)
	tb := a.newTab()
	tb.target, tb.server, tb.errText = "192.0.2.10", "192.0.2.10", "refused"
	a.activate(tb)
	a.tt.Frame()
	if !a.tt.Focused("Retry") {
		t.Errorf("the focus is not on Retry; texts %q", a.tt.Texts())
	}
	a.tt.KeyRepeat(0, ui.KeyEscape)
	a.tt.Frame()
	if len(a.tabs) != 1 {
		t.Fatal("a held Escape closed the page")
	}
	a.tt.KeyRelease(0, ui.KeyEscape)
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if len(a.tabs) != 0 {
		t.Error("Escape did not close the page")
	}
}

// A question over the connecting page moves nothing on it.
func TestConnectingPageStaysPut(t *testing.T) {
	a := newTestApp(t)
	tb := a.newTab()
	tb.target, tb.connecting = "192.0.2.10", true
	a.activate(tb)
	a.tt.Frame()
	before, ok := a.tt.Find("192.0.2.10")
	if _, cancel := a.tt.AccessNamed("Cancel"); !ok || !cancel {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	a.closeAsk = true
	a.bump()
	a.settle()
	if after, _ := a.tt.Find("192.0.2.10"); after != before {
		t.Errorf("moved from %v to %v", before, after)
	}
}

// The session panel opened by its shortcut can be used with the keyboard:
// it has the focus, and the same keys close it and turn full screen on.
func TestPanelShortcuts(t *testing.T) {
	a := newTestApp(t)
	tb := a.session()
	mods := a.shortcutMods()
	if mods == 0 {
		t.Fatal("no shortcut keys")
	}
	a.toggleMenu(tb)
	a.bump()
	a.settle()
	if !a.tt.Focused("Session menu") {
		t.Error("the panel has no focus")
	}
	a.tt.KeyRepeat(mods, ui.KeyM) // still held from opening it
	a.tt.Frame()
	if !tb.menuOpen {
		t.Fatal("holding the keys closed the panel")
	}
	a.tt.KeyRelease(mods, ui.KeyM)
	a.tt.Key(mods, ui.KeyM)
	a.settle()
	if tb.menuOpen {
		t.Error("the keys did not close the panel")
	}
	a.toggleMenu(tb)
	a.bump()
	a.settle()
	full := a.cfg.FullScreen
	a.tt.Key(mods, ui.KeyEnter)
	a.settle()
	if a.cfg.FullScreen == full {
		t.Error("the keys did not toggle full screen")
	}
}

// The badge of a keyboard that stays here sends it to the remote computer.
func TestUngrabbedBadgeGrabs(t *testing.T) {
	a := newTestApp(t)
	tb := a.session()
	a.sc = nil
	tb.ungrabbed = true
	a.bump()
	a.tt.Frame()
	a.click("Keyboard ungrabbed")
	a.tt.Frame()
	if tb.ungrabbed {
		t.Error("still ungrabbed")
	}
}

// A transfer's chip says what it waits for.
func TestTransferChipStates(t *testing.T) {
	a := newTestApp(t)
	tb := a.session()
	j := tb.xfers.Download("/Users/me/report.pdf", t.TempDir()) // no ARD session: it waits
	a.tt.Frame()
	if !a.tt.HasText("Waiting to start") {
		t.Errorf("queued: %q", a.tt.Texts())
	}
	j.State = viewer.TransferRunning
	a.bump()
	a.tt.Frame()
	if a.tt.HasText("Waiting to start") || !a.tt.HasText("report.pdf") {
		t.Errorf("running: %q", a.tt.Texts())
	}
}

// The view follows the desktop's wish for more contrast.
func TestHighContrast(t *testing.T) {
	a := newTestApp(t)
	defer func() { highContrast = false }()
	a.tt.SetPreferences(ui.Preferences{HighContrast: true})
	a.tt.Frame()
	if colorsOf() != &contrastColors {
		t.Error("the colors stayed")
	}
	if !a.tt.HasText("Add computer") {
		t.Errorf("texts %q", a.tt.Texts())
	}
	a.tt.SetPreferences(ui.Preferences{})
	a.tt.Frame()
	if colorsOf() != &themeColors {
		t.Error("the stronger colors stayed")
	}
}

// Without saved computers the Credentials page says so.
func TestNoSavedComputers(t *testing.T) {
	a := newTestApp(t)
	a.click("Settings")
	a.tt.Frame()
	a.click("Credentials")
	a.tt.Frame()
	if !a.tt.HasText("No saved computers yet. The ones you add show up here.") {
		t.Errorf("texts %q", a.tt.Texts())
	}
}

// A frame rate saved before stays among the choices.
func TestWithValue(t *testing.T) {
	if got := withValue(45, 0, 30, 60); !slices.Equal(got, []float64{0, 30, 45, 60}) {
		t.Errorf("got %v", got)
	}
	if got := withValue(30, 0, 30, 60); !slices.Equal(got, []float64{0, 30, 60}) {
		t.Errorf("got %v", got)
	}
}
