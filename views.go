// Top-level view routing, titlebar tab strip, and shared dialog helper.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	_ "embed"
	"image/png"
	"slices"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

// The app keeps its state in plain fields, the main thread's, as it did
// when its view ran in every frame. rev counts their changes: what the
// view shows of them reads rev in a binding (str, is, dyn, keyed), and
// whatever changes them, a handler, a post or a hook, calls bump.

// bump tells the view that the app's state changed: the bindings reading
// it run again. Open settings take their controls' values first, as they
// did in every frame.
func (a *app) bump() {
	if a.settingsOpen {
		a.syncSettings()
	}
	if a.rev != nil {
		a.rev.Set(a.rev.Peek() + 1)
	}
	a.syncKeyboardCapture()
	a.syncTray()
}

// bumpFrame tells the session canvas that a remote frame arrived without
// invalidating unrelated UI bindings that follow rev.
func (a *app) bumpFrame() {
	if a.frameRev != nil {
		a.frameRev.Set(a.frameRev.Peek() + 1)
	}
}

// framePost returns the UI poster for steady-state remote frames, falling
// back safely in tests that only inject post or leave both nil.
func (a *app) framePost() func(func()) {
	if a.postFrame != nil {
		return a.postFrame
	}
	if a.post != nil {
		return func(f func()) {
			a.post(func() {
				f()
				a.bumpFrame()
			})
		}
	}
	return func(f func()) {
		f()
		a.bumpFrame()
	}
}

// refresh is bump for what runs outside the window's handlers, as the
// system's hooks and callbacks: the change shows in the next frame.
func (a *app) refresh() {
	if a.win != nil {
		a.win.Update(a.bump)
		return
	}
	a.bump()
}

// on is fn as a handler: it runs fn, then bumps.
func (a *app) on(fn func()) func() {
	return func() {
		fn()
		a.bump()
	}
}

// str, is and num are bindings of the app's state: fn runs again as it
// changes.
func (a *app) str(fn func() string) func() string {
	return func() string {
		a.rev.Get()
		return fn()
	}
}

func (a *app) is(fn func() bool) func() bool {
	return func() bool {
		a.rev.Get()
		return fn()
	}
}

func (a *app) num(fn func() float32) func() float32 {
	return func() float32 {
		a.rev.Get()
		return fn()
	}
}

// dyn is a style of the app's state: fn runs again as it changes.
func (a *app) dyn(fn func() s.Attr) s.Attr {
	return s.Dynamic(func() s.Attr {
		a.rev.Get()
		return fn()
	})
}

// when applies attrs while cond, of the app's state, holds.
func (a *app) when(cond func() bool, attrs ...s.Attr) s.Attr {
	return s.When(a.is(cond), attrs...)
}

// show makes then's elements while cond, of the app's state, holds, and
// otherwise's while it does not.
func (a *app) show(cond func() bool, then func(), otherwise ...func()) {
	ui.Show(a.is(cond), then, otherwise...)
}

// keyed makes fn's elements anew when key, of the app's state, changes.
func keyed[K comparable](a *app, key func() K, fn func(K)) {
	ui.DynamicOn(func() K {
		a.rev.Get()
		return key()
	}, fn)
}

// bind is a signal following *p, for a control: the control's changes go
// to *p, and bump, and the app's changes of *p go to the control.
func bind[T comparable](a *app, p *T) *ui.Signal[T] {
	sig := ui.NewSignal(*p)
	ui.Watch(func() T {
		a.rev.Get()
		return *p
	}, func(v, _ T) { sig.Set(v) })
	ui.Watch(sig.Get, func(v, _ T) {
		if *p != v {
			*p = v
			a.bump()
		}
	})
	return sig
}

// changed is a control's OnChange of a value bound to *p: *p takes the
// value the user gave, then fn runs.
func changed[T comparable](a *app, sig *ui.Signal[T], p *T, fn func()) func() {
	return func() {
		*p = sig.Peek()
		if fn != nil {
			fn()
		}
		a.bump()
	}
}

// colorsAnim animates an element's colors over ms milliseconds, as the
// transitions of the buttons and cards.
func colorsAnim(ms time.Duration) s.Attr {
	return ui.Animate(&ui.Transition{Colors: true, Animation: ui.Animation{Duration: ms * time.Millisecond, Ease: ui.EaseOut}})
}

// screen is what the window shows: a kind of view, and its tab.
type screen struct {
	kind int
	t    *tab
}

const (
	screenHome = iota
	screenRDP
	screenSession
	screenConnecting
	screenFailed
)

func (a *app) screen() screen {
	switch t := a.active; {
	case t == nil:
		return screen{screenHome, nil}
	case t.rdp != nil:
		return screen{screenRDP, t}
	case t.sess != nil && t.sess.Screen != nil:
		return screen{screenSession, t}
	case t.connecting || t.sess != nil || t.rc.active:
		return screen{screenConnecting, t}
	default:
		return screen{screenFailed, t}
	}
}

// windowView starts the view of a window: its themes, its menus, and the
// toasts queued while the user is in it.
func (a *app) windowView(settings bool) (*ui.Context, *colors) {
	c := ui.Current()
	setAppThemes(c)
	c.SetMenuPresentation(ui.PopoverMenus)
	ui.Watch(a.rev.Get, func(int, int) {
		if a.inSettings == settings {
			a.flushPendingToasts(c)
		}
	})
	return c, colorsOf()
}

// view is the main window's.
func (a *app) view() {
	c, k := a.windowView(false)
	a.svc = services{c}
	size := c.Size()
	a.winSize = size.Peek()
	ui.Watch(size.Get, func(sz, _ ui.Size) { a.winSize = sz })
	c.Root().Style(s.Background(k.bgBottom)).Draw(func(p *ui.Painter, _ ui.Rect) {
		if sc := p.Scale(); sc > 0 {
			a.rootScale = sc
		}
	})
	inContrast(c, func() {
		a.tabKeys()
		keyed(a, a.screen, func(sc screen) {
			switch sc.kind {
			case screenHome:
				a.homeView()
			case screenRDP:
				a.rdpView(sc.t)
			case screenSession:
				a.sessionView(sc.t)
			case screenConnecting:
				a.connectingView(sc.t)
			default:
				a.failedView(sc.t)
			}
		})
		a.prompts()
		a.toastViewport(colorsOf(), false)
	})
}

// inContrast makes fn's elements in the colors of the contrast the desktop
// wants, and anew as it changes.
func inContrast(c *ui.Context, fn func()) {
	ui.DynamicOn(func() bool { return c.Preferences().HighContrast }, func(more bool) {
		highContrast = more
		fn()
	})
}

// services are a window's clipboard, toasts and announcements, for what is
// not a view.
type services struct{ c *ui.Context }

// front are the services of the window the user is in.
func (a *app) front() services {
	if a.inSettings {
		return a.settingsSvc
	}
	return a.svc
}

// textScale is how many times larger than usual the desktop wants text.
func (sv services) textScale() float32 {
	if sv.c == nil {
		return 1
	}
	return ui.Untrack(func() float32 { return textScale(sv.c) })
}

func (sv services) WriteClipboard(text string) {
	if sv.c != nil {
		sv.c.WriteClipboard(text)
	}
}

func (sv services) ReadClipboard() string {
	if sv.c == nil {
		return ""
	}
	return sv.c.Clipboard().Text()
}

// Announce has screen readers read text out.
func (sv services) Announce(text string) {
	if sv.c != nil {
		sv.c.Announce(text)
	}
}

// AddToast shows a toast of the app's look.
func (sv services) AddToast(t ui.Toast) {
	if sv.c != nil {
		sv.c.AddToast(t)
	}
}

// CloseToast closes the toast with id, if it shows.
func (sv services) CloseToast(id string) {
	if sv.c != nil {
		sv.c.CloseToast(id)
	}
}

// errorToast is the Type of a toast that says what failed, which MyGo has
// screen readers read out at once, and errorToastTime how long it shows:
// long enough to read a reason the system gave.
const (
	errorToast     = "error"
	errorToastTime = 10 * time.Second
)

// flushPendingToasts shows the toasts queued by what is not a view.
func (a *app) flushPendingToasts(c *ui.Context) {
	if len(a.pendingToasts) == 0 {
		return
	}
	queued := a.pendingToasts
	a.pendingToasts = nil
	for _, t := range queued {
		switch {
		case t.failed:
			c.AddToast(ui.Toast{ID: t.msg, Title: t.msg, Type: errorToast, Timeout: errorToastTime, Action: t.action, OnAction: t.onAct})
		case t.action != "" && t.onAct != nil:
			c.ToastAction(t.msg, t.action, a.on(t.onAct))
		default:
			c.Toast(t.msg)
		}
	}
}

// toastViewport shows a window's toasts, in the app's look.
func (a *app) toastViewport(k *colors, settings bool) {
	c := ui.Current()
	ui.ToastViewportBase(func(viewport ui.Element) {
		// At the bottom, in the middle; the pointer goes through to the
		// window but for the toasts. They would cover an open menu's items:
		// they step aside for it.
		viewport.Style(s.When(c.PopoverMenuOpen, s.Invisible(true)))
		viewport.Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(0),
			s.Padding(func() s.Edges {
				a.rev.Get()
				bottom := float32(16)
				if h := a.chipRect.H; h > 0 && !settings {
					bottom += h + 8 // above the transfer chip
				}
				return s.Pad(16, 16, bottom, 16)
			}), s.Align(s.Center), s.Gap(8)).PassThrough(true)
	}, func(toast ui.ToastParts) {
		// The whole toast takes the pointer, not its buttons alone: a click on
		// its text stays off what is under it, and resting there holds it.
		// Typing stays where it was, as with the remote screen.
		toast.Root.KeepFocus().OnPointer(func(ui.PointerEvent) {})
		if !settings { // touches on the remote screen go around them
			box, root := &ui.Rect{}, toast.Root
			a.toastRects = append(a.toastRects, box)
			ui.OnCleanup(func() { a.toastRects = slices.DeleteFunc(a.toastRects, func(r *ui.Rect) bool { return r == box }) })
			root.Draw(trackRect(&root, box, nil))
		}
		panelLook(toast.Root, k).Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(10), s.Padding(10, 14), s.Radius(12), s.MaxWidth(scaled(480)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Position: true,
				Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}, ExitDuration: 120 * time.Millisecond}),
			s.Enter(s.Y(12), s.Opacity(0)),
			s.Exit(s.Y(8), s.Opacity(0)))
		if toast.Type == errorToast {
			toast.Root.Style(s.Background(noticeSurfaces[toneDanger]), s.BorderColor(toneOf(toneDanger).border))
			toneIcon("circle-alert", 16, toneDanger)
		}
		ui.Text(toast.Title).Style(s.FontSize(scaled(13)), s.FontWeight(500), s.TextColor(k.text), s.Grow(1), s.MinWidth(0))
		if toast.Action != "" {
			toast.ActionButton().Label(toast.Action).Style(s.Padding(4, 10), s.Radius(8), s.NoShrink(true), s.Cursor(s.CursorPointer),
				s.Hover(s.Background(k.hover)), s.FocusVisible(s.Background(k.hover)), s.Pressed(s.Background(k.pressed)), colorsAnim(130)).
				Children(func() {
					ui.Text(toast.Action).Style(s.FontSize(scaled(13)), s.FontWeight(600), s.TextColor(k.accent), s.SingleLine(true))
				})
		}
		toast.CloseButton().Label(locales.Dismiss()).Style(iconButtonLook(k, 24)).
			Children(func() {
				ui.Icon(icon("x")).Style(s.Width(13), s.Height(13), s.TextColor(k.iconMuted))
			})
	})
}

// page lays out a view on the window's gradient, under the title bar.
func (a *app) page(k *colors, bar, body func()) { a.pageOf(a.win, k, bar, body) }

// pageOf is page in the window win.
func (a *app) pageOf(win *mygo.Window, k *colors, bar, body func()) {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(paintBackground).Children(func() {
		a.titleBar(win, k, bar)
		body()
	})
}

//go:embed resources/icon.png
var appIconPNG []byte

var appIconBitmap *ui.Bitmap

// appIcon is the app's icon, for the title bar.
func appIcon() *ui.Bitmap {
	if appIconBitmap == nil {
		img, err := png.Decode(bytes.NewReader(appIconPNG))
		if err != nil {
			return nil
		}
		appIconBitmap = ui.NewBitmap(img)
	}
	return appIconBitmap
}

// appTitle is the title bar's left: the app's icon, name and version.
func (a *app) appTitle(k *colors) {
	ui.Row().Style(s.Gap(9), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		if b := appIcon(); b != nil {
			ui.Image(b).Style(s.Width(22), s.Height(22))
		}
		ui.Text(appName).Style(s.FontSize(scaled(14)), s.FontWeight(700), s.TextColor(k.text.Alpha(0.85)), s.SingleLine(true))
		a.show(func() bool { return a.version != "" }, func() {
			ui.Text(a.str(func() string { return "v" + a.version })).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.SingleLine(true))
		})
	})
}

// tabsBar is the title bar's left while tabs are open: the app's icon,
// the tabs and the home tab. The tabs share the width down to tabMinW,
// then they scroll, and a narrow window leaves the icon out for them.
// beside places the tooltips beside the tabs, as over a Remote Desktop
// control.
func (a *app) tabsBar(k *colors, beside bool) {
	if b := appIcon(); b != nil {
		ui.Show(barWide(), func() {
			ui.Image(b).Style(s.Width(22), s.Height(22), s.NoShrink(true))
		})
	}
	// Pressing a tab leaves the focus with the remote screen, for typing.
	strip := ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Gap(tabGap), s.Align(s.Center)).
		Role(ui.RoleTabList).FocusGroup(ui.Horizontal).KeepFocus()
	size := strip.Size()
	tw := a.num(func() float32 {
		w := size.Get().Width
		if w == 0 {
			w = a.tabsRoom // not laid out yet: as wide as the last title bar's
		} else {
			a.tabsRoom = w
		}
		n := float32(max(len(a.tabs), 1))
		return min(max((w-homeTabW-n*tabGap)/n, tabMinW), tabMaxW)
	})
	strip.Children(func() {
		// The home tab stays beside the strip: it never scrolls away.
		tabs := ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.MinWidth(0), s.Gap(tabGap), s.Align(s.Center)).
			TrackScroll(a.tabsScroll).
			OnScroll(func(ev ui.ScrollEvent) bool {
				if ev.DX != 0 || ev.DY == 0 || a.tabsScroll.MaxX() <= 0 {
					return false
				}
				a.tabsScroll.ScrollTo(a.tabsScroll.X()+ev.DY, 0) // a plain wheel turns down only
				return true
			}).Children(func() {
			ui.For(func() []*tab {
				a.rev.Get()
				return slices.Clone(a.tabs)
			}, func(t *tab) int { return t.id }, func(t *tab) {
				a.tabChip(k, t, tw, beside)
			})
		})
		fadeMore(tabs, a.tabsScroll, false)
		home := barTip(iconButton(k, "plus", locales.HomeTab(), homeTabW, 16), locales.HomeTab(), beside, true).Role(ui.RoleTab)
		onHome := a.is(func() bool { return a.active == nil })
		home.AccessSelected(onHome).Checked(onHome).
			Style(a.when(func() bool { return a.active == nil }, s.Background(k.tabActive), s.Hover(s.Background(k.tabActive)),
				s.FocusVisible(s.Background(k.tabActive)), s.Pressed(s.Background(k.tabActive)))).
			OnClick(a.on(func() { a.activate(nil) }))
	})
}

// The widths of a tab in the title bar.
const tabMinW, tabMaxW = 110, 220

// The home tab's width, and the gap between the tabs.
const homeTabW, tabGap = 30, 4

// tabChip is a tab of the title bar: its state, its computer's name and
// its close button.
func (a *app) tabChip(k *colors, t *tab, w func() float32, beside bool) {
	active := func() bool { return t == a.active }
	name := a.str(t.sessionName)
	e := ui.Row().Style(s.Width(w), s.MinHeight(30), s.NoShrink(true), s.Padding(0, 4, 0, 10), s.Gap(7), s.Align(s.Center), s.Radius(9),
		s.Cursor(s.CursorPointer), s.Hover(s.Background(k.hover)), s.FocusVisible(s.Background(k.hover)), colorsAnim(160),
		a.when(active, s.Background(k.tabActive), s.Hover(s.Background(k.tabActive)), s.FocusVisible(s.Background(k.tabActive)), s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: k.shadow}))).
		Role(ui.RoleTab).AccessSelected(a.is(active)).Checked(a.is(active)).Focusable().Label(name)
	barTip(e, a.str(t.tip), beside, true) // describes it too
	e.Children(func() {
		tabMark(a, k, t)
		ui.Text(name).Style(s.FontSize(scaled(13)), s.FontWeight(600), s.TextColor(k.text.Alpha(0.85)), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
		closes := a.str(func() string { return locales.CloseTab(t.sessionName()) })
		barTip(iconButton(k, "x", closes, 22, 13), closes, beside, true).
			OnClick(a.on(func() { a.askCloseTab(t) }))
	})
	e.OnClick(a.on(func() { a.activate(t) }))
	ui.Watch(a.is(active), func(on, _ bool) {
		if on {
			e.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true,
				Animation: &ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}})
		}
	})
}

// stateText says what t's mark shows, "" for a Remote Desktop session,
// whose protection is not known.
func (t *tab) stateText() string {
	switch {
	case t.waiting():
		return locales.TabNeedsAnswer()
	case t.failed():
		return locales.TabFailed()
	case t.sess != nil:
		_, _, level := t.levelOf(colorsOf())
		return level
	case t.rc.active:
		return locales.TabReconnecting()
	case t.rdp != nil:
		return ""
	}
	return locales.StepConnecting()
}

// tip is the tooltip of t's tab: its computer's name and its state.
func (t *tab) tip() string {
	if state := t.stateText(); state != "" {
		return t.sessionName() + " · " + state
	}
	return t.sessionName()
}

// tabMark is a tab's state: the protection color while connected, an
// alert sign while it waits for an answer or failed, so that it is not
// taken for a protection color, and a spinner while it connects.
func tabMark(a *app, k *colors, t *tab) {
	const (
		markAsks = iota
		markFailed
		markLevel
		markRDP
		markSpin
	)
	keyed(a, func() int {
		switch {
		case t.waiting():
			return markAsks
		case t.failed():
			return markFailed
		case t.sess != nil && t.sess.Screen != nil:
			return markLevel
		case t.rdp != nil:
			return markRDP
		default:
			return markSpin
		}
	}, func(mark int) {
		dot := s.Of(s.Width(8), s.Height(8), s.Radius(4), s.NoShrink(true))
		switch mark {
		case markAsks:
			toneIcon("circle-alert", 12, toneWarn)
		case markFailed:
			toneIcon("circle-alert", 12, toneDanger)
		case markLevel:
			ui.Box().Style(dot, s.Background(func() s.Color {
				a.rev.Get()
				if t.sess == nil {
					return k.textMuted // it goes: the tab's state changed
				}
				color, _, _ := t.levelOf(k)
				return color
			}))
		case markRDP:
			ui.Box().Style(dot, s.Background(k.textMuted))
		default:
			ui.Spinner().Style(s.Width(12), s.Height(12), s.NoShrink(true))
		}
	})
}

// shortcutMods are the modifiers of the shortcut keys, 0 with none.
func (a *app) shortcutMods() (m ui.Modifiers) {
	for _, x := range [...]struct {
		k keymap.Modifier
		u ui.Modifiers
	}{{keymap.ModControl, ui.Ctrl}, {keymap.ModShift, ui.Shift}, {keymap.ModAlt, ui.Alt}, {keymap.ModSuper, ui.Super}} {
		if a.mods&x.k != 0 {
			m |= x.u
		}
	}
	return m
}

// tabKeys takes the tab shortcuts that reach the window: those the
// keyboard hook leaves to it on the home tab and on a tab without a
// session, and Ctrl+Tab and Ctrl+Shift+Tab, which step through the tabs.
// They hold while there are tabs and settings are closed.
func (a *app) tabKeys() {
	m := a.shortcutMods()
	type shortcut struct {
		mods ui.Modifiers
		key  ui.Key
		act  keymap.Action
	}
	list := []shortcut{{ui.Ctrl, ui.KeyTab, keymap.ActionNextTab}, {ui.Ctrl | ui.Shift, ui.KeyTab, keymap.ActionPrevTab}}
	if m != 0 {
		list = append(list, shortcut{m, ui.KeyPageDown, keymap.ActionNextTab},
			shortcut{m, ui.KeyPageUp, keymap.ActionPrevTab}, shortcut{m, ui.KeyT, keymap.ActionHomeTab})
		for i, key := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9} {
			list = append(list, shortcut{m, key, keymap.ActionTab1 + keymap.Action(i)})
		}
	}
	a.show(func() bool { return len(a.tabs) > 0 }, func() {
		for _, sc := range list {
			ui.Shortcut(sc.mods, sc.key, a.on(func() { a.tabAction(sc.act) }))
		}
	})
}

// overlayMotion has a dialog or the session panel appear and go in a
// moment, a dialog's backdrop with it.
var overlayMotion = s.Of(
	ui.Animate(&ui.Transition{Opacity: true, Pose: true,
		Animation: ui.Animation{Duration: 140 * time.Millisecond, Ease: ui.EaseOut}, ExitDuration: 100 * time.Millisecond}),
	s.Enter(s.Opacity(0), s.Scale(0.98)),
	s.Exit(s.Opacity(0), s.Scale(0.98)),
)

// dialogButtons is a dialog's last row.
func dialogButtons(fn func()) {
	ui.Row().Style(s.Wrap(true), s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(fn)
}

// dialog shows a dialog of the app's look while open is true, headed by
// title; clicking outside it or pressing Escape closes it. body scrolls
// where the window has no room for all of it, and foot, as the buttons,
// stays below it. with adds to its panel.
func dialog(k *colors, open *ui.Signal[bool], title func() string, width float32, body, foot func(), with ...func(panel ui.Element)) {
	ui.DialogBase(open, func(back, panel ui.Element) {
		back.Style(s.Background(k.backdrop))
		size := ui.Current().Size()
		width := scaled(width)
		for _, fn := range with {
			fn(panel)
		}
		panelLook(panel, k).Label(title).Style(s.Radius(12), overlayMotion,
			s.Width(func() float32 { return min(width(), size.Get().Width-32) }),
			s.MaxHeight(func() float32 { return size.Get().Height - 32 }),
			s.Padding(20, 0), s.Gap(14))
		// The body reaches the panel's sides, so that it does not cut the
		// focus rings of what is in it.
		sides := s.Padding(0, 20)
		ui.Text(title()).Style(s.FontSize(scaled(18)), s.FontWeight(700), s.TextColor(k.text), sides)
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Gap(12), sides).Children(body)
		ui.Column().Style(s.NoShrink(true), s.Gap(14), sides).Children(foot)
	})
}
