// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/emulatemb"
)

// connectingTabs opens n tabs that connect, named by letters.
func connectingTabs(a *testApp, n int) {
	for i := range n {
		t := a.newTab()
		t.connecting, t.since, t.name = true, time.Now(), "computer-"+string(rune('a'+i))
	}
	a.tt.Frame()
	a.tt.Frame() // the strip's width is known after the first
	a.tt.Advance(time.Second)
}

func (a *testApp) find(label string) ui.Rect {
	a.t.Helper()
	r, ok := a.tt.Find(label)
	if !ok {
		a.t.Fatalf("no %q in %q", label, a.tt.Texts())
	}
	return r
}

// The home tab stays in the window however many tabs there are, and the
// active tab is scrolled into view.
func TestTabStripKeepsHomeAndActiveTabInView(t *testing.T) {
	for _, tc := range []struct {
		width float32
		tabs  int
	}{{1024, 4}, {800, 3}, {520, 1}, {800, 12}, {420, 5}} {
		a := newTestApp(t)
		a.tt.Resize(tc.width, 600)
		connectingTabs(a, tc.tabs)
		for _, i := range []int{tc.tabs - 1, 0, tc.tabs - 1} {
			a.activate(a.tabs[i])
			a.tt.Frame()
			a.tt.Advance(time.Second)
			home, tab := a.find("Computers"), a.find(a.tabs[i].name)
			if home.X+home.W > tc.width {
				t.Errorf("%d tabs at %v wide: the home tab is at %+v", tc.tabs, tc.width, home)
			}
			if tab.X < 0 || tab.X+min(tab.W, 110) > home.X {
				t.Errorf("%d tabs at %v wide: tab %d is at %+v, the home tab at %+v", tc.tabs, tc.width, i, tab, home)
			}
		}
	}
}

// The wheel, which turns down only, moves the strip sideways.
func TestTabStripWheel(t *testing.T) {
	a := newTestApp(t)
	connectingTabs(a, 12)
	a.activate(a.tabs[0])
	a.tt.Frame()
	a.tt.Advance(time.Second)
	was := a.find("computer-b")
	a.tt.Wheel(a.find("computer-a").Center(), 0, 3, false, 0)
	a.tt.Advance(time.Second)
	if got := a.find("computer-b"); got.X >= was.X {
		t.Errorf("after the wheel the second tab is at %v, was at %v", got.X, was.X)
	}
}

// In a narrow window a status badge keeps only its icon, so that the
// buttons after it stay in the window.
func TestBadgeNarrowWindow(t *testing.T) {
	a := tabsApp(t)
	a.open(watchServer(t).server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.active.ungrabbed = true
	a.tt.Frame()
	wide, ok := a.tt.AccessNamed("Keyboard ungrabbed")
	if !ok {
		t.Fatalf("no badge at 800 wide: %q", a.tt.Texts())
	}
	a.tt.Resize(420, 480)
	a.tt.Frame()
	a.tt.Frame()
	if b, ok := a.tt.AccessNamed("Keyboard ungrabbed"); !ok || b.Bounds.W > 40 || b.Bounds.W >= wide.Bounds.W {
		t.Errorf("the badge is %v wide, was %v", b.Bounds.W, wide.Bounds.W)
	}
	// The window's own controls, which tests do not draw, take 119 of the
	// strip's room and leave some for a tab beside the home tab.
	if left := a.tabsRoom - 119 - homeTabW - tabGap; left < 20 {
		t.Errorf("%v left for the tabs", left)
	}
}

// What is typed reaches the remote computer without a click on its screen
// first: once it shows, after the session menu and after a title bar tool.
func TestTypingNeedsNoClick(t *testing.T) {
	w := watchServer(t)
	a := tabsApp(t)
	a.open(w.server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	typed := func(when string, key string) {
		t.Helper()
		a.tt.Frame()
		a.tt.Type(key)
		a.until(when+": the key", func() bool { return w.key("+" + key) })
	}
	typed("once shown", "a")
	if err := a.tt.Click("Session menu"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	a.tt.Key(0, ui.KeyEscape)
	if a.active.menuOpen {
		t.Fatal("Escape leaves the menu open")
	}
	typed("after the menu", "b")
	if err := a.tt.Click("Connection stats"); err != nil {
		t.Fatal(err)
	}
	typed("after a tool", "c")
}

// The press that closes the session menu does not reach the remote
// computer, nor do its moves and its release; the next one does whole.
func TestMenuClosingPressStaysHere(t *testing.T) {
	w := watchServer(t)
	a := tabsApp(t)
	a.open(w.server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	pressed := func() (n int) {
		w.has(func() bool {
			for _, m := range w.masks {
				if m != 0 {
					n++
				}
			}
			return true
		})
		return n
	}
	if err := a.tt.Click("Session menu"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	at := ui.Point{X: 60, Y: 400}
	a.tt.Press(at, 0)
	a.flush()
	if a.active.menuOpen {
		t.Fatal("the press left the menu open")
	}
	a.tt.Release(at)
	a.flush()
	if a.active.swallowed != 0 || a.active.buttons != 0 {
		t.Fatalf("after the release: swallowed %b, held %b", a.active.swallowed, a.active.buttons)
	}
	// The click after it arrives, press and release.
	a.tt.ClickAt(at)
	a.flush()
	a.until("the second click", func() bool { return pressed() > 0 })
	a.until("its release", func() bool {
		return w.has(func() bool { return w.masks[len(w.masks)-1] == 0 })
	})
	if n := pressed(); n != 1 {
		t.Errorf("%d events with a button down, want 1", n)
	}
}

// A press taken for the menu ends with the first release, the only one MyGo
// tells of.
func TestSwallowedPress(t *testing.T) {
	tb := &tab{menuShut: true}
	down := func(b int) ptrEvent { return ptrEvent{Kind: ptrDown, Button: b} }
	up := func(b int) ptrEvent { return ptrEvent{Kind: ptrUp, Button: b} }
	if !tb.swallow(down(0)) {
		t.Fatal("the press went on")
	}
	tb.menuShut = false
	if !tb.swallow(ptrEvent{Kind: ptrMove}) || !tb.swallow(down(1)) || !tb.swallow(ptrEvent{Kind: ptrUp, Button: 1, Canceled: true}) {
		t.Error("part of the press went on")
	}
	if tb.swallow(ptrEvent{Kind: ptrMove}) || tb.swallow(down(0)) || tb.swallow(up(0)) {
		t.Error("the next press was dropped")
	}
	// Its release got lost: the next press of the button is a new one.
	tb.swallowed = 1
	if tb.swallow(down(0)) || tb.swallow(up(0)) {
		t.Error("a press after a lost release was dropped")
	}
}

// The transfer chip tells how a transfer ended: for a while when it is
// done, until the panel opens when it failed.
func TestTransferChipTellsTheEnd(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	tb := a.active
	j := tb.xfers.Download("/Users/me/report.pdf", t.TempDir())
	j.State, j.Paths = viewer.TransferDone, []string{"report.pdf"}
	tb.xfers.OnEnd(j)
	a.tt.Frame()
	if !a.tt.HasText("Saved report.pdf") {
		t.Fatalf("done: %q", a.tt.Texts())
	}
	a.tt.Advance(10 * time.Second)
	if a.tt.HasText("Saved report.pdf") {
		t.Error("the chip never goes")
	}

	j2 := tb.xfers.Download("/Users/me/film.mov", t.TempDir())
	j2.State, j2.Err = viewer.TransferFailed, errors.New("disk full")
	tb.xfers.OnEnd(j2)
	tb.xfers.OnEnd(j) // a later one that is done does not hide the failure
	a.tt.Frame()
	a.tt.Advance(time.Minute)
	if !a.tt.HasText("film.mov") || !a.tt.HasText("Failed: disk full") {
		t.Fatalf("failed: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Transfers"); err != nil { // the chip, which opens the panel at them
		t.Fatal(err)
	}
	a.tt.Frame()
	var shown string
	a.showFile = func(p string) { shown = p }
	if err := a.tt.Click("Show in folder"); err != nil {
		t.Fatal(err)
	}
	if shown != "report.pdf" {
		t.Errorf("showed %q", shown)
	}
	tb.menuOpen = false
	a.tt.Frame()
	if a.tt.HasText("Failed: disk full") {
		t.Error("the chip stays after the panel showed the failure")
	}

	// In the background a toast tells it, and leads to the transfers.
	a.activate(nil)
	tb.xfers.OnEnd(j)
	a.tt.Frame()
	if !a.tt.HasText("Saved report.pdf") {
		t.Fatalf("no toast: %q", a.tt.Texts())
	}
	if err := a.tt.Click("View"); err != nil {
		t.Fatal(err)
	}
	if a.active != tb || !tb.menuOpen {
		t.Errorf("View: active %v, menu %v", a.active == tb, tb.menuOpen)
	}
}

// Closing a session with a transfer under way asks first, from its tab, its
// menu, the title bar and the window.
func TestDisconnectAsksWhileTransferring(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	tb := a.active
	j := tb.xfers.Download("/Users/me/film.mov", t.TempDir())
	const title = "Stop 1 file transfer and disconnect?"
	asked := func(how string) {
		t.Helper()
		a.tt.Frame()
		if !a.tt.HasText(title) || !a.modal() || !a.has(tb) {
			t.Fatalf("%s: open %v, texts %q", how, a.has(tb), a.tt.Texts())
		}
		if err := a.tt.Click("Keep connected"); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
		if a.modal() || !a.has(tb) || j.State != viewer.TransferQueued {
			t.Fatalf("%s: kept: modal %v, open %v, state %v", how, a.modal(), a.has(tb), j.State)
		}
	}
	for _, label := range []string{"Disconnect", "Close " + tb.sessionName()} {
		if err := a.tt.Click(label); err != nil {
			t.Fatal(err)
		}
		asked(label)
	}
	if !a.askClose() {
		t.Fatal("the window closed on a transfer")
	}
	asked("the window")
	if err := a.tt.Click("Disconnect"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if err := a.tt.Click("Stop and disconnect"); err != nil {
		t.Fatal(err)
	}
	if a.has(tb) || a.modal() || j.State != viewer.TransferCanceled && j.State != viewer.TransferFailed {
		t.Errorf("stopped: open %v, modal %v, state %v", a.has(tb), a.modal(), j.State)
	}
}

// The download form does not take the home folder it starts with.
func TestDownloadNeedsAName(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.user = "me"
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	tb := a.active
	tb.dlPath, tb.dlOpen = "/Users/me/", true
	a.tt.Frame()
	a.tt.Key(0, ui.KeyEnter)
	a.tt.Frame()
	if !tb.dlOpen {
		t.Fatal("Enter downloads the home folder")
	}
	if in, _ := a.tt.AccessNamed("Download"); !in.Disabled {
		t.Error("Download is not disabled")
	}
	if !a.tt.HasText("Type the file or folder name") {
		t.Errorf("no hint in %q", a.tt.Texts())
	}
	a.tt.Type("a.txt")
	if tb.dlPath != "/Users/me/a.txt" {
		t.Errorf("typing gives %q", tb.dlPath)
	}
	a.tt.Key(0, ui.KeyEnter)
	if tb.dlOpen {
		t.Error("Enter does not start a named download")
	}
}

// A press outside the name-clash dialog answers nothing; Escape skips this
// file only.
func TestConflictDialogNeedsAnAnswer(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	tb := a.active
	j := tb.xfers.Download("/Users/me/a.txt", t.TempDir())
	j.State, j.Conflict = viewer.TransferAsking, &viewer.Conflict{Path: "/tmp/a.txt"}
	a.tt.Frame()
	a.tt.ClickAt(ui.Point{X: 5, Y: 595})
	a.tt.Frame()
	if !a.tt.HasText("Keep both") || !tb.conflictOn {
		t.Fatalf("a press outside closed the dialog: %q", a.tt.Texts())
	}
	a.tt.Key(0, ui.KeyEscape)
	if tb.conflictOn {
		t.Error("Escape does not answer")
	}
	tb.xfers.Cancel(j)
}

// A tab's name is followed by its state for who cannot tell the colors,
// and Tab and the arrows reach the tabs.
func TestTabsKeyboardAndState(t *testing.T) {
	a := newTestApp(t)
	connectingTabs(a, 2)
	a.tabs[1].connecting = false // failed
	a.activate(nil)
	a.tt.Frame()
	for name, want := range map[string]string{"computer-a": "computer-a · Connecting…", "computer-b": "computer-b · Connection failed"} {
		if in, ok := a.tt.AccessNamed(name); !ok || in.Description != want {
			t.Errorf("%s: described as %q, want %q", name, in.Description, want)
		}
	}
	if err := a.tt.Focus("Computers"); err != nil {
		t.Fatal(err)
	}
	a.tt.Key(0, ui.KeyHome)
	if !a.tt.Focused("computer-a") {
		t.Fatal("Home does not go to the first tab")
	}
	a.tt.Key(0, ui.KeyEnter)
	if a.active != a.tabs[0] {
		t.Error("Enter does not show the tab")
	}
}

// Touching a toast stays off the remote screen, until the toast is gone.
func TestToastTakesTouch(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	a.notify("Something happened")
	a.tt.Frame()
	a.tt.Advance(time.Second)
	r := a.find("Something happened")
	touch := func() bool { return a.touchable(r.X+r.W/2, r.Y+r.H/2) }
	if touch() {
		t.Error("a touch on the toast goes to the remote screen")
	}
	// The transfer chip and a toast show side by side.
	a.active.xfers.Download("/Users/me/film.mov", t.TempDir())
	a.tt.Frame()
	a.tt.Advance(100 * time.Millisecond)
	a.flush()
	if at := a.find("Something happened"); at.Y+at.H > a.chipRect.Y {
		t.Errorf("the toast at %+v covers the chip at %+v", at, a.chipRect)
	}
	a.tt.Advance(10 * time.Second)
	a.tt.Advance(time.Second)
	if !touch() || len(a.toastRects) != 0 {
		t.Errorf("the toast is gone and its place still takes touches: %d", len(a.toastRects))
	}
}

// The reconnect card stays while a try is under way, its buttons where they
// were, and full screen stays until the reconnect gives up.
func TestReconnectKeepsCardAndFullScreen(t *testing.T) {
	server, _ := fakeServer(t, 1, 8, 8)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	var full []bool
	a.setFullScreen = func(on bool) { full = append(full, on) }
	a.cfg.FullScreen = true
	tb, sess := a.active, a.active.sess
	sess.Close()
	a.disconnected(tb, sess, errors.New("connection reset"))
	a.tt.Frame()
	if len(full) != 0 {
		t.Errorf("full screen calls %v as the session drops", full)
	}
	if !slices.ContainsFunc(a.tt.Texts(), func(s string) bool { return strings.Contains(s, "Next try in") }) {
		t.Errorf("no word of the next try in %q", a.tt.Texts())
	}
	now, cancel := a.find("Reconnect now"), a.find("Cancel")
	tb.connecting = true
	tb.rc.attempt++
	a.tt.Frame()
	if got := a.find("Reconnect now"); got != now {
		t.Errorf("Reconnect now moved from %+v to %+v", now, got)
	}
	if got := a.find("Cancel"); got != cancel {
		t.Errorf("Cancel moved from %+v to %+v", cancel, got)
	}
	if in, _ := a.tt.AccessNamed("Reconnect now"); !in.Disabled {
		t.Error("Reconnect now is on while it reconnects")
	}
	if err := a.tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	if len(full) != 1 || full[0] {
		t.Errorf("full screen calls %v after Cancel, want [false]", full)
	}
}

// A computer that does not answer is said to be slow after ten seconds.
func TestSlowConnect(t *testing.T) {
	const note = "This is taking longer than usual. Check that the computer is awake."
	a := newTestApp(t)
	connectingTabs(a, 1)
	if a.tt.HasText(note) {
		t.Fatal("slow at once")
	}
	a.tt.Advance(slowConnect)
	a.tt.Frame()
	if !a.tt.HasText(note) {
		t.Errorf("no note in %q", a.tt.Texts())
	}
	a.active.stage = stageAuthenticate
	a.tt.Frame()
	if a.tt.HasText(note) {
		t.Error("the note stays once the computer answered")
	}
}

// The session menu keeps Disconnect in view in a low window, and leaves no
// room unused in a tall one.
func TestSessionMenuFitsTheWindow(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	for i := range 10 {
		a.active.xfers.Download("/Users/me/file-"+string(rune('a'+i)), t.TempDir())
	}
	a.openMenu()
	for _, h := range []float32{480, 600, 1000} {
		a.tt.Resize(800, h)
		a.tt.Frame()
		a.tt.Advance(time.Second) // the menu has opened
		var last ui.Rect
		for _, in := range a.tt.AccessAll() {
			if in.Name == "Disconnect" && in.Bounds.Y > titleH {
				last = in.Bounds
			}
		}
		if last.H < 20 || last.Y+last.H > h || last.Y+last.H < h-60 {
			t.Errorf("%v high: Disconnect is at %+v", h, last)
		}
	}
}

// Asking for the server's clipboard says what came of it, and View only
// turns off what it keeps from working.
func TestSessionMenuAnswers(t *testing.T) {
	w := watchServer(t)
	a := tabsApp(t)
	a.open(w.server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	tb := a.active
	ask := func() {
		t.Helper()
		a.openMenu()
		a.tt.Frame()
		if err := a.tt.Click("Copy the server's clipboard here"); err != nil {
			t.Fatal(err)
		}
	}
	ask()
	a.tt.Advance(2 * time.Second)
	a.tt.Frame()
	if !a.tt.HasText("Nothing new on the server's clipboard") {
		t.Errorf("no answer in %q", a.tt.Texts())
	}
	ask()
	tb.sess.OnClipboard("text")
	a.tt.Frame()
	if !a.tt.HasText("Clipboard copied") {
		t.Errorf("no answer in %q", a.tt.Texts())
	}
	a.cfg.ViewOnly = true
	a.openMenu()
	a.tt.Frame()
	if in, _ := a.tt.AccessNamed("Send Ctrl+Alt+Del"); !in.Disabled {
		t.Error("Send Ctrl+Alt+Del is on in View only")
	}
}

// The statistics stay below the warning about Apple's screen sharing.
func TestStatsBelowConflictNote(t *testing.T) {
	a := newTestApp(t)
	tb := &tab{ardConflictNote: "a warning"}
	a.hpBannerRect = ui.Rect{H: 40}
	if got := a.statsTopOffset(tb); got < 8+40 {
		t.Errorf("the statistics start at %v, over the banner", got)
	}
}

// Clicks on what shows over the remote screen leave the typing with it.
func TestClicksOverTheScreenKeepTyping(t *testing.T) {
	w := watchServer(t)
	a := tabsApp(t)
	a.open(w.server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	next := 'a'
	typed := func(when string) {
		t.Helper()
		key := string(next)
		next++
		a.tt.Frame()
		a.tt.Type(key)
		a.flush()
		for range 100 {
			if w.key("+" + key) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("%s: the key did not arrive", when)
		a.tt.ClickAt(ui.Point{X: 60, Y: 400}) // give the focus back
	}
	typed("at first")
	a.notify("hello toast")
	a.tt.Advance(time.Second)
	a.click("hello toast")
	typed("after a click on a toast's text")
	a.click("Dismiss")
	typed("after closing a toast")
	a.tt.Advance(time.Second)
	a.active.hpNote = "fell back"
	a.tt.Frame()
	note, _ := a.tt.Find("fell back")
	a.tt.ClickAt(note.Center())
	typed("after a click on the High Performance note")
	a.click("Dismiss")
	typed("after closing the High Performance note")
	a.active.ardConflictNote = "in use"
	a.tt.Frame()
	a.click("Dismiss")
	typed("after closing the conflict note")
	a.active.mdp.offer.addr = "mac.local:5910"
	a.tt.Frame()
	a.click("Not now")
	typed("after putting off the upgrade")
	a.cfg.FullScreen = true
	a.tt.Frame()
	a.tt.Frame()
	at := a.pillRect.Center()
	a.tt.Press(at, 0)
	a.tt.MoveTo(ui.Point{X: at.X + 60, Y: at.Y})
	a.tt.Release(ui.Point{X: at.X + 60, Y: at.Y})
	if a.active.menuOpen {
		t.Fatal("the drag opened the menu")
	}
	typed("after dragging the full screen handle")
}

// Two buttons held as the menu closes: MyGo tells of the first release only,
// and the remote computer gets the clicks after it.
func TestMenuClosingChord(t *testing.T) {
	for _, first := range []int{0, 1} {
		w := watchServer(t)
		a := tabsApp(t)
		a.open(w.server)
		a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
		a.click("Session menu")
		at := ui.Point{X: 60, Y: 400}
		a.tt.PressButton(at, 0, 1)
		a.flush()
		a.tt.PressButton(at, 1, 1)
		a.tt.ReleaseButton(at, first)
		a.tt.ReleaseButton(at, 1-first)
		a.flush()
		if a.active.menuOpen || a.active.swallowed != 0 || a.active.buttons != 0 {
			t.Errorf("first %d: menu %v, swallowed %b, held %b", first, a.active.menuOpen, a.active.swallowed, a.active.buttons)
		}
		if w.has(func() bool { return slices.ContainsFunc(w.masks, func(m uint16) bool { return m != 0 }) }) {
			t.Error("the chord reached the remote computer")
		}
	}
}

// A Control-click on a Mac, which MyGo gives as a secondary click, reaches
// the remote computer as the primary button; a right click stays one.
func TestControlClickIsPrimary(t *testing.T) {
	w := watchServer(t)
	a := tabsApp(t)
	a.open(w.server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	at, to := ui.Point{X: 60, Y: 400}, ui.Point{X: 100, Y: 400}
	for _, c := range []struct {
		name  string
		press func()
		mask  uint16
	}{
		{"Control-click", func() { a.tt.PressControlClick(at) }, 1},
		{"right click", func() { a.tt.PressButton(at, 1, 1) }, 4},
	} {
		for _, end := range []string{"released", "canceled"} {
			var masks []uint16
			a.active.emb = emulatemb.New(false, func(_, _ int, m uint16) { masks = append(masks, m) })
			c.press()
			a.tt.MoveTo(to)
			a.tt.Frame()
			if end == "released" {
				a.tt.ReleaseButton(to, 1)
			} else {
				a.tt.CancelPress()
			}
			a.flush()
			masks = slices.Compact(masks)
			if !slices.Equal(masks, []uint16{c.mask, 0}) {
				t.Errorf("%s, %s: sent buttons %v, want %v", c.name, end, masks, []uint16{c.mask, 0})
			}
		}
	}
}
