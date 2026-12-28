// Pointer, wheel, keyboard, shortcut, grab and full-screen input handling.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"math"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

func (a *app) openMenu() {
	t := a.active
	if t == nil || t.sess == nil {
		return
	}
	t.menuOpen = true
	a.syncKeyboardCapture()
}

// ctrlAltDel presses and releases Ctrl+Alt+Del, as TigerVNC's menu.
func (a *app) ctrlAltDel() {
	keys := []keymap.Event{
		{Down: true, Code: 0x1d, KeySym: keymap.XK_Control_L},
		{Down: true, Code: 0x38, KeySym: keymap.XK_Alt_L},
		{Down: true, Code: 0xd3, KeySym: keymap.XK_Delete},
	}
	for i := len(keys) - 1; i >= 0; i-- {
		e := keys[i]
		e.Down = false
		keys = append(keys, e)
	}
	a.sendKeys(keys)
}

func (a *app) toggleFullScreen() {
	a.cfg.FullScreen = !a.cfg.FullScreen
	a.applyFullScreen()
}

func (a *app) applyFullScreen() {
	a.saveConfig()
	if t := a.active; t != nil {
		t.dynUrgent = true
	}
	a.fullScreen(a.cfg.FullScreen)
}

func (a *app) fullScreen(on bool) {
	if a.setFullScreen != nil {
		a.setFullScreen(on)
	}
}

// pointerMask maps ui buttons (primary, secondary, middle) to RFB bits.
var pointerMask = [3]uint16{1, 4, 2}

// ptrKind is the kind of a ptrEvent.
type ptrKind uint8

const (
	ptrDown ptrKind = iota + 1
	ptrUp
	ptrMove
	ptrScroll
)

// ptrEvent is the pointer on the session's screen, or a handle over it:
// X and Y in the element's box, DX and DY a scroll's DIPs, Precise a
// touchpad's, and Canceled a release that ends a press the system took.
type ptrEvent struct {
	Kind     ptrKind
	X, Y     float32
	DX, DY   float32
	Precise  bool
	Button   int
	Canceled bool
}

func (a *app) pointer(t *tab, ev ptrEvent) bool {
	s := t.sess
	if s == nil || s.Screen == nil {
		return false
	}
	t.ptrX, t.ptrY = ev.X, ev.Y
	if t.swallow(ev) {
		return true
	}
	if a.cfg.ViewOnly {
		return false
	}
	switch ev.Kind {
	case ptrDown, ptrUp:
		if ev.Button < 0 || ev.Button >= len(pointerMask) {
			return false
		}
		if ev.Kind == ptrDown {
			t.buttons |= pointerMask[ev.Button]
		} else {
			t.buttons &^= pointerMask[ev.Button]
		}
	case ptrMove:
		// At most one move a frame (RDP's cadence, TigerVNC's rate
		// limit): flushPointer sends it when the frame is drawn.
		t.ptrMove = true
		return true
	case ptrScroll:
		if s.IsCompanion() {
			dx, dy := -ev.DX, -ev.DY
			if dx != 0 || dy != 0 {
				s.Scroll(dx, dy, 0)
			}
			return true
		}
		if s.IsRDP() {
			x, y := a.toFramebuffer(t, t.screen.Bounds(), ev.X, ev.Y)
			vert := int(math.Round(-float64(ev.DY) / scrollLineDIP * 120))
			horiz := int(math.Round(float64(ev.DX) / scrollLineDIP * 120))
			if vert != 0 || horiz != 0 {
				s.Wheel(vert, horiz, x, y)
			}
			return true
		}
		// A Mac takes the entire distance in one event. Emulating a
		// click per point here made scrolling depend on the draw rate.
		if s.AppleWheelAvailable() {
			dx, dy := a.macScroll(t, ev)
			if dx != 0 || dy != 0 {
				x, y := a.toFramebuffer(t, t.screen.Bounds(), ev.X, ev.Y)
				a.flushAltGr()
				s.AppleWheelPoints(dx, dy, x, y)
			}
			return true
		}
		a.log.Debug("wheel: click path", "DY", ev.DY, "precise", ev.Precise)
		// The click pairs go out one a frame (flushPointer): RFB's
		// pointer is a state, so a press and release the server sees in
		// one breath can merge into no click at all. Native wheels
		// spread their notches over time; so do we.
		if len(t.wheelPend) < 32 {
			t.wheelPend = append(t.wheelPend, a.wheel(t, ev)...)
		}
		return true
	default:
		return false
	}
	// A click carries its position, so the move waiting is its twin:
	// one event is enough.
	t.ptrMove = false
	x, y := a.toFramebuffer(t, t.screen.Bounds(), ev.X, ev.Y)
	a.flushAltGr()
	a.sendPointer(t, x, y, t.buttons)
	return true
}

// swallow reports whether ev belongs to the press that closed the session
// panel, which is not for the remote computer: that press, the moves and
// the wheel while it is held, and its release. Dropping only some of them
// would leave a button held down there.
func (t *tab) swallow(ev ptrEvent) bool {
	if (ev.Kind == ptrDown || ev.Kind == ptrUp) && (ev.Button < 0 || ev.Button >= len(pointerMask)) {
		return t.swallowed != 0
	}
	switch ev.Kind {
	case ptrDown:
		bit := pointerMask[ev.Button]
		if !t.menuShut && t.swallowed&^bit == 0 {
			t.swallowed = 0 // a new press; the release of the last one was lost if any
			return false
		}
		t.swallowed |= bit
		return true
	case ptrUp:
		took := t.swallowed&pointerMask[ev.Button] != 0
		t.swallowed = 0 // MyGo tells of the first release only, of buttons held together
		return took
	}
	return t.swallowed != 0
}

// keyInput passes a key or text that reaches the screen to the session,
// unless the keyboard hook takes the keys or a dialog shows; it reports
// whether it took it.
func (a *app) keyInput(t *tab, ev ui.InputEvent) bool {
	s := t.sess
	if s == nil || s.Screen == nil || a.cfg.ViewOnly || a.winHooked || a.modal() {
		return false
	}
	evs := uiKeyToEvents(ev)
	if len(evs) == 0 {
		return false
	}
	a.keys(evs)
	a.bump() // a shortcut can change what shows
	return true
}

// flushPointer sends the move that waits and one wheel click pair, for
// the image placed at f in the screen box. The frame is the pointer's
// clock: one pair a frame keeps every press and its release a separate
// event, whatever the server merges.
func (a *app) flushPointer(t *tab, f ui.Rect, w, h int) {
	if !t.ptrMove && len(t.wheelPend) == 0 {
		return
	}
	move := t.ptrMove
	t.ptrMove = false
	if t.sess == nil || t.emb == nil || a.cfg.ViewOnly {
		t.wheelPend = nil // nothing to scroll: drop what waits
		return
	}
	x, y := viewer.ToFramebuffer(t.ptrX, t.ptrY, f, w, h)
	a.flushAltGr()
	if move {
		a.sendPointer(t, x, y, t.buttons)
	}
	if len(t.wheelPend) > 0 {
		a.log.Debug("wheel: click", "bit", t.wheelPend[0])
		a.sendPointer(t, x, y, t.buttons|t.wheelPend[0])
		a.sendPointer(t, x, y, t.buttons)
		t.wheelPend = t.wheelPend[1:]
	}
}

// sendPointer passes a pointer event through the middle button emulation
// to the session; the emulation's timer comes back to the main thread.
func (a *app) sendPointer(t *tab, x, y int, mask uint16) {
	emb := t.emb
	if err := emb.Filter(x, y, mask); err != nil {
		a.log.Warn("middle button emulation", "err", err)
	}
	if d, ok := emb.NextTimeout(); ok {
		time.AfterFunc(d+time.Millisecond, func() {
			a.post(func() {
				if t.emb == emb {
					emb.CheckTimeouts()
				}
			})
		})
	}
}

// wheelAccelFor reads the wheel's repeat acceleration without touching
// the click conversion.
func (a *app) wheelAccelFor(t *tab, ev ptrEvent) float64 {
	now := a.wheelNow()
	if t.wheelLast.IsZero() || now.Sub(t.wheelLast) > 200*time.Millisecond {
		t.wheelAccel = 1
	} else {
		t.wheelAccel = min(t.wheelAccel+0.4, 3)
	}
	t.wheelLast = now
	return float64(t.wheelAccel)
}

// macScroll converts MyGo DIPs to Mac points, positive left/up. Keep
// sub-point motion per tab. Precise devices already include acceleration.
func (a *app) macScroll(t *tab, ev ptrEvent) (int, int) {
	line := a.wheelLineDIP(ev)
	points := func(axis int, delta float32) int {
		if delta == 0 {
			return 0
		}
		d := t.scrollAcc[axis] - delta*rfb.ApplePointsPerLine/line
		n := int(math.Round(float64(d)))
		t.scrollAcc[axis] = d - float32(n)
		return n
	}
	return points(1, ev.DX), points(0, ev.DY)
}

// MyGo reports 33 DIPs per system line. WheelLines overrides the number
// of lines per notch for both native Mac events and RFB button clicks.
const scrollLineDIP = 33

func (a *app) wheelLineDIP(ev ptrEvent) float32 {
	// A notch reports the system's lines-per-notch setting: |d| = lines*33.
	if !ev.Precise {
		if n := int(math.Round(math.Abs(float64(ev.DY)) / scrollLineDIP)); n > 0 {
			a.sysLines = min(n, 15)
		}
	}
	// The distance of one click, in DIPs.
	line := float32(scrollLineDIP)
	if L := a.cfg.WheelLines; L > 0 {
		sys := a.sysLines
		if sys == 0 {
			sys = 3
		}
		line = scrollLineDIP * float32(sys) / float32(L)
	}
	return line
}

// wheel turns a scroll into clicks of buttons 4-7 on standard RFB servers.
func (a *app) wheel(t *tab, ev ptrEvent) []uint16 {
	accel := a.wheelAccelFor(t, ev)
	line := a.wheelLineDIP(ev)
	clicks := int(math.Round(accel))
	var out []uint16
	add := func(bit uint16, n int) {
		for range min(max(n, 1), 32-len(out)) {
			out = append(out, bit)
		}
	}
	for i, d := range [2]float32{ev.DY, ev.DX} {
		neg, pos := uint16(8), uint16(16) // up, down
		if i == 1 {
			neg, pos = 32, 64 // left, right
		}
		if !ev.Precise {
			if d == 0 {
				continue // a notch turns one axis; the least of one click is for that
			}
			bit := neg
			if d > 0 {
				bit = pos
			}
			add(bit, int(math.Round(math.Abs(float64(d))/float64(line)*accel)))
			continue
		}
		t.scrollAcc[i] += d
		for ; t.scrollAcc[i] <= -line; t.scrollAcc[i] += line {
			add(neg, clicks)
		}
		for ; t.scrollAcc[i] >= line; t.scrollAcc[i] -= line {
			add(pos, clicks)
		}
	}
	return out
}

// Keyboard.

// keys passes the keyboard's events through the shortcut keys to the
// server.
func (a *app) keys(evs []keymap.Event) {
	if a.sc == nil {
		a.sendKeys(evs)
		return
	}
	send, act := a.sc.Filter(evs)
	a.sendKeys(send)
	t := a.active
	switch act {
	case keymap.ActionGrab:
		if t != nil {
			t.ungrabbed = false
		}
		a.syncKeyboardCapture()
	case keymap.ActionUngrab:
		if t != nil {
			t.ungrabbed = true // until the user grabs again, as TigerVNC
		}
		a.syncKeyboardCapture()
	case keymap.ActionFullScreen:
		a.toggleFullScreen()
	case keymap.ActionMenu:
		a.openMenu()
	default:
		a.tabAction(act)
	}
}

// sendKeys sends keys to the active tab's session.
func (a *app) sendKeys(evs []keymap.Event) {
	t := a.active
	if t == nil || t.sess == nil || a.cfg.ViewOnly {
		return
	}
	for _, e := range evs {
		t.sess.Key(e.Code, e.KeySym, e.Down)
	}
}

func (a *app) flushAltGr() {
	if a.kb != nil {
		a.keys(a.kb.FlushAltGr())
	}
}

// modal reports whether a dialog takes the keyboard from the session:
// the active tab's, or the window's. A background tab's prompts wait.
func (a *app) modal() bool {
	t := a.active
	return a.settingsOpen || a.closeAsk || a.stopAsk || a.editOpen || a.addOpen || a.credOpen || t != nil && (t.menuOpen || t.authOpen || t.keyOpen || t.warnOpen || t.certOpen || t.sessOpen || t.dlOpen || t.xfers.Asking() != nil)
}

// wantRemoteKeys reports whether the active remote session (non-RDP,
// non-view-only, no modal dialog open) currently owns keyboard input.
func (a *app) wantRemoteKeys() bool {
	if a.modal() || a.cfg.ViewOnly {
		return false
	}
	t := a.active
	return t != nil && t.rdp == nil && t.sess != nil
}

// wantKeyboardGrab reports whether the Windows low-level system-key grab
// should be active right now.
func (a *app) wantKeyboardGrab() bool {
	return a.wantRemoteKeys() && a.focused && !a.active.ungrabbed
}

// syncKeyboardCapture reconciles the low-level system-key grab and remote
// modifier state with the current app, focus, tab, and modal state.
func (a *app) syncKeyboardCapture() {
	remote := a.wantRemoteKeys()
	if a.remoteKeyOwned && !remote && a.sc != nil {
		if t := a.active; t != nil && t.sess != nil {
			a.sendKeys(a.sc.Reset())
		} else {
			a.sc.Reset()
		}
	}
	a.remoteKeyOwned = remote

	wantGrab := a.wantKeyboardGrab()
	if wantGrab != a.grabbed {
		a.grabbed = wantGrab
		if a.setGrab != nil {
			a.setGrab(wantGrab)
		}
	}
}

func (a *app) focus() {
	a.focused = true
	a.syncKeyboardCapture()
	t := a.active
	if t == nil || t.sess == nil || a.cfg.ViewOnly {
		return
	}
	a.sendClipboard(t)
	if a.localLED != nil {
		a.sendKeys(keymap.LEDSync(a.localLED(), t.srvLED)) // past the shortcuts
	}
}

func (a *app) blur() {
	if a.sc != nil {
		a.sendKeys(a.sc.Reset())
	}
	a.focused = false
	a.syncKeyboardCapture()
	// The user may be about to paste elsewhere.
	a.requestClipboard()
}

// serverLED follows the server's lock key LEDs, as TigerVNC's
// Viewport::setLEDState: the first state brings the server in line with
// the local keys, later ones the local keys with the server.
func (a *app) serverLED(t *tab, state uint32) {
	first := t.srvLED == keymap.LEDUnknown
	t.srvLED = state
	if t != a.active || a.cfg.ViewOnly || !a.focused || a.localLED == nil {
		return
	}
	if first {
		a.sendKeys(keymap.LEDSync(a.localLED(), state))
		return
	}
	if err := a.setLED(state); err != nil {
		a.log.Debug("setting the LEDs", "err", err)
	}
}

// hookKey takes a key message of the window for the active tab before
// mygo sees it; true drops the message.
func (a *app) hookKey(k keymap.WinKey) bool {
	if a.modal() {
		return false
	}
	t := a.active
	if t != nil && t.rdp != nil {
		// The control gets every key but two: Ctrl+Alt+Shift+Q closes
		// its tab, and the tab shortcuts switch tabs.
		if k.VK == 'Q' && !k.Up && k.State[keymap.VK_CONTROL]&0x80 != 0 &&
			k.State[keymap.VK_MENU]&0x80 != 0 && k.State[keymap.VK_SHIFT]&0x80 != 0 {
			a.post(func() { a.closeTab(t) })
			return true
		}
		if act := hookTabAction(k, a.mods); act != keymap.ActionNone {
			a.post(func() { a.tabAction(act) })
			return true
		}
		return false
	}
	if !a.wantRemoteKeys() {
		return false
	}
	// A tab change forgets the keys held for the shortcut handler, and a
	// Remote Desktop tab never gave them to it: with the modifiers still
	// down, the next tab shortcut is read from the key state.
	if act := hookTabAction(k, a.mods); act != keymap.ActionNone && (a.sc == nil || !a.sc.Bypass()) {
		a.tabAction(act)
		return true
	}
	a.keys(a.kb.Handle(k))
	if id, ok := a.kb.AltGrTimer(); ok {
		time.AfterFunc(100*time.Millisecond, func() {
			if a.post != nil {
				a.post(func() { a.keys(a.kb.ExpireAltGr(id)) })
			}
		})
	}
	return true
}

// hookText forwards a direct Unicode character (posted WM_CHAR) to the active
// remote session as a keysym press+release pair while the window is focused.
func (a *app) hookText(r rune) bool {
	if !a.wantRemoteKeys() || !a.focused {
		return false
	}
	ks := keymap.UCSToKeysym(uint32(r))
	if ks == keymap.NoSymbol {
		return false
	}
	a.keys([]keymap.Event{
		{Down: true, KeySym: ks},
		{Down: false, KeySym: ks},
	})
	return true
}

// wireKeyboard sends the window's keys to the session while one runs,
// before mygo sees them.
func wireKeyboard(a *app, win *mygo.Window) {
	a.kb = keymap.NewKeyboard(&win32.Layout{})
	a.sc = keymap.NewShortcuts(a.kb, a.mods)
	a.localLED, a.setLED = win32.LEDState, win32.SetLEDState
	hwnd := win.NativeHandle()
	hook, err := win32.InstallKeyboard(hwnd, win32.KeyboardCallbacks{
		OnKey: func(k keymap.WinKey) bool {
			took := a.hookKey(k)
			if took {
				a.refresh() // a shortcut can change what shows
			}
			return took
		},
		WantsText: func() bool { return a.wantRemoteKeys() && a.focused },
		OnText: func(r rune) bool {
			took := a.hookText(r)
			if took {
				a.refresh()
			}
			return took
		},
	})
	if err != nil {
		a.log.Warn("keyboard hook", "err", err)
		return
	}
	a.winHooked = true
	a.closeKeyboard = hook.Close
	// Only while connected, so that Alt+Tab works in the connect view.
	a.setGrab = func(on bool) {
		if err := hook.SetGrab(on); err != nil {
			a.grabbed = false
			if on {
				a.setGrab = nil // no retrying each frame after grab fails
			}
			a.log.Warn("keyboard grab", "err", err)
		}
	}
	a.focused = win.IsFocused()
	a.syncKeyboardCapture()
	win.OnFocus(func() {
		a.focus()
		a.refresh()
	})
	win.OnBlur(func() {
		a.blur()
		a.refresh()
	})
}
