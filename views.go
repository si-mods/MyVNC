// Top-level view routing, titlebar tab strip, and shared dialog helper.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	_ "embed"
	"image/png"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

func (a *app) view(c *ui.Context) {
	c.SetTheme(appTheme(c))
	c.SetMenuPresentation(ui.PopoverMenus)
	a.svc = c.Services()
	k := colorsOf(c)
	c.Root().Background(k.bgBottom)
	a.flushPendingToasts(c)
	if !a.settingsOpen {
		a.tabKeys(c)
	}
	switch t := a.active; {
	case a.settingsOpen:
		if t != nil && t.rdp != nil && a.win != nil {
			t.rdp.Show(false)
			t.rdpAside = true
		}
		a.settingsView(c)
	case t == nil:
		a.homeView(c)
	case t.rdp != nil:
		a.rdpView(c, t)
	case t.sess != nil && t.sess.Screen != nil:
		a.sessionView(c, t)
	case t.connecting || t.sess != nil || t.rc.active:
		a.connectingView(c, t)
	default:
		a.failedView(c, t)
	}
	a.prompts(c, a.active)
	a.toastViewport(c, k)
	a.updateGrab()
}

// flushPendingToasts drains non-view toast notifications into the current frame.
func (a *app) flushPendingToasts(c *ui.Context) {
	if len(a.pendingToasts) == 0 {
		return
	}
	queued := a.pendingToasts
	a.pendingToasts = nil
	for _, t := range queued {
		if t.action != "" && t.onAct != nil {
			c.ToastAction(t.msg, t.action, t.onAct)
		} else {
			c.Toast(t.msg)
		}
	}
}

// toastViewport renders non-blocking app-styled toasts across all screens.
func (a *app) toastViewport(c *ui.Context, k *colors) {
	ui.ToastViewportBase(c, func(viewport ui.Element, toasts []ui.Toast) {
		viewport.Padding(16).AlignItems(ui.Center).Gap(8)
		for _, t := range toasts {
			toast := ui.ToastBase(c, t)
			panelLook(toast.Root.Row().AlignItems(ui.Center).Gap(10).Padding(10, 14).Radius(12).MaxWidth(480), k).
				Transition(ui.ElementTransition{
					Colors:   true,
					Duration: 180 * time.Millisecond,
					Enter:    &ui.Motion{Y: 12, Opacity: 0},
					Exit:     &ui.Motion{Y: 8, Opacity: 0},
				}).
				Children(func() {
					ui.Text(c, t.Title).FontSize(13).FontWeight(500).TextColor(k.text).Grow(1).MinWidth(0).Wrap()
					if t.Action != "" {
						act := toast.ActionButton().Label(t.Action).Padding(4, 10).Radius(8).Shrink(0).Cursor(ui.CursorPointer)
						if act.Pressed() {
							act.Background(k.pressed)
						} else if act.Hovered() || act.FocusVisible() {
							act.Background(k.hover)
						}
						act.Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
						act.Children(func() {
							ui.Text(c, t.Action).FontSize(13).FontWeight(600).TextColor(k.accent).SingleLine()
						})
					}
					cl := toast.CloseButton().Label(locales.Dismiss()).Size(24, 24).Radius(7).Center().Shrink(0).Cursor(ui.CursorPointer)
					if cl.Pressed() {
						cl.Background(k.pressed)
					} else if cl.Hovered() || cl.FocusVisible() {
						cl.Background(k.hover)
					}
					cl.Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
					cl.Children(func() {
						ui.Icon(c, icon("x")).Size(13, 13).TextColor(k.iconMuted)
					})
				})
		}
	})
}

// page lays out a view on the window's gradient, under the title bar.
func (a *app) page(c *ui.Context, k *colors, bar, body func()) {
	ui.Column(c).Fill().Draw(func(p *ui.Painter, r ui.Rect) { paintBackground(p, r, k) }).Children(func() {
		a.titleBar(c, k, bar)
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
func (a *app) appTitle(c *ui.Context, k *colors) {
	ui.Row(c).Gap(9).AlignItems(ui.Center).Shrink(0).Children(func() {
		if b := appIcon(); b != nil {
			ui.Image(c, b).Size(22, 22)
		}
		ui.Text(c, appName).FontSize(14).FontWeight(700).TextColor(k.text.Alpha(0.85)).SingleLine()
		if a.version != "" {
			ui.Text(c, "v"+a.version).FontSize(12).TextColor(k.textFaint).SingleLine()
		}
	})
}

// tabsBar is the title bar's left while tabs are open: the app's icon,
// the tabs and the home tab. The tabs share the width down to tabMinW,
// then the strip scrolls.
func (a *app) tabsBar(c *ui.Context, k *colors) {
	if b := appIcon(); b != nil {
		ui.Image(c, b).Size(22, 22).Shrink(0)
	}
	w, _ := c.Size()
	// The rest of the title bar: the icon, the session panel's button and
	// the window's controls.
	room := w - 300 - 34
	tw := min(max(room/float32(len(a.tabs)), tabMinW), tabMaxW)
	ui.ScrollHorizontal(c).Grow(1).MinWidth(0).Gap(4).AlignItems(ui.Center).Role(ui.RoleTabList).Children(func() {
		for _, t := range slices.Clone(a.tabs) { // a click can close one
			a.tabChip(c.Key(t.id), k, t, tw)
		}
		home := barTip(c, iconButton(c, k, "plus", locales.HomeTab(), 30, 16), locales.HomeTab(), a.rdpShown(), true).Role(ui.RoleTab).Selected(a.active == nil)
		if a.active == nil {
			home.Background(k.tabActive)
		}
		if home.Clicked() {
			a.activate(nil)
		}
	})
}

// The widths of a tab in the title bar.
const tabMinW, tabMaxW = 110, 220

// tabChip is a tab of the title bar: its state, its computer's name and
// its close button.
func (a *app) tabChip(c *ui.Context, k *colors, t *tab, w float32) {
	active := t == a.active
	name := t.sessionName()
	e := ui.Row(c).Width(w).Height(30).Shrink(0).Padding(0, 4, 0, 10).Gap(7).AlignItems(ui.Center).Radius(9).
		Cursor(ui.CursorPointer).Role(ui.RoleTab).Selected(active).Label(name)
	barTip(c, e, name, a.rdpShown(), true)
	if active {
		e.Background(k.tabActive).Shadow(0, 1, 2, 0, k.shadow)
	} else if e.Hovered() {
		e.Background(k.hover)
	}
	e.Transition(ui.ElementTransition{Colors: true, Duration: 160 * time.Millisecond})
	closed := false
	e.Children(func() {
		tabMark(c, k, t)
		ui.Text(c, name).FontSize(13).FontWeight(600).TextColor(k.text.Alpha(0.85)).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
		closed = iconButton(c, k, "x", locales.CloseTab(name), 22, 13).Clicked()
	})
	switch {
	case closed:
		a.closeTab(t)
	case e.Clicked():
		a.activate(t)
	}
}

// tabMark is a tab's state: the protection color while connected, a
// warning dot while it waits for an answer or failed, a spinner while it
// connects.
func tabMark(c *ui.Context, k *colors, t *tab) {
	switch {
	case t.waiting() || t.failed():
		ui.Box(c).Size(8, 8).Radius(4).Background(k.warn).Shrink(0)
	case t.sess != nil && t.sess.Screen != nil:
		color, _, _ := t.levelOf(k)
		ui.Box(c).Size(8, 8).Radius(4).Background(color).Shrink(0)
	case t.rdp != nil:
		ui.Box(c).Size(8, 8).Radius(4).Background(k.textMuted).Shrink(0)
	default:
		ui.Spinner(c).Size(12, 12).Shrink(0)
	}
}

// tabKeys takes the tab shortcuts that reach the window: those the
// keyboard hook leaves to it on the home tab and on a tab without a
// session, and Ctrl+Tab and Ctrl+Shift+Tab, which step through the tabs.
func (a *app) tabKeys(c *ui.Context) {
	if len(a.tabs) == 0 {
		return
	}
	var m ui.Modifiers
	for _, x := range [...]struct {
		k keymap.Modifier
		u ui.Modifiers
	}{{keymap.ModControl, ui.Ctrl}, {keymap.ModShift, ui.Shift}, {keymap.ModAlt, ui.Alt}, {keymap.ModSuper, ui.Super}} {
		if a.mods&x.k != 0 {
			m |= x.u
		}
	}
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
	for _, s := range list {
		if c.Shortcut(s.mods, s.key) {
			a.tabAction(s.act)
			return
		}
	}
}

// dialog shows a dialog of the app's look while *open is true; clicking
// outside it or pressing Escape closes it.
func dialog(c *ui.Context, k *colors, open *bool, label string, width float32, fn func()) ui.Element {
	return ui.DialogBase(c, open, func(back, panel ui.Element) {
		back.Background(k.backdrop)
		w, h := c.Size()
		panelLook(panel, k).Label(label).Width(min(width, w-32)).MaxHeight(h - 32).Padding(20).Gap(14)
		fn()
	})
}
