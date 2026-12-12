// The window's own chrome, after GoRex and Yosei: a title bar drawn by the app
// with the window's controls, keyboard-accessible icon buttons, session tool
// buttons, semantic pills, cards, and banners.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
)

const (
	titleH = 44 // the title bar
	cardR  = 12 // the cards' corners
)

// ownControls tells that the title bar draws the window's controls: on
// Windows, whose own would look like none of the rest of it.
var ownControls = runtime.GOOS == "windows"

// closeRed is the face of the close button under the pointer: Windows 11's.
var closeRed = ui.Hex("#c42b1c")

// titleBar draws a title bar that drags the window: fn's elements, then
// the window's controls.
func (a *app) titleBar(c *ui.Context, k *colors, fn func()) {
	bar := c.TitleBar()
	left := bar.Left
	if left == 0 {
		left = 12 // in full screen, or beside no controls
	} else {
		left += 14
	}
	ui.Row(c).Height(titleH).Shrink(0).Padding(0, max(bar.Right, 8), 0, left).Gap(10).AlignItems(ui.Center).DragWindow().Children(func() {
		fn()
		windowControls(c, k, a.win, a.rdpShown())
	})
}

// rdpShown reports whether a Remote Desktop control covers the window
// under the title bar.
func (a *app) rdpShown() bool {
	return a.active != nil && a.active.rdp != nil && !a.settingsOpen && !a.modal()
}

// barTip is e's tooltip in the title bar. Under the title bar a Remote
// Desktop control, a native window, would cover it: then it goes beside
// e, before it or, with after, after it.
func barTip(c *ui.Context, e ui.Element, s string, beside, after bool) ui.Element {
	if !beside {
		return e.Tooltip(s)
	}
	e.Description(s)
	t := c.Theme()
	ui.TooltipBase(c, e, func(tip ui.Element) {
		if after {
			tip.AttachTo(e, ui.AnchorEnd, ui.AnchorStart).MarginStart(6)
		} else {
			tip.AttachTo(e, ui.AnchorStart, ui.AnchorEnd).MarginEnd(6)
		}
		tip.Padding(5, 8).Radius(5).Background(t.Inverse).TextColor(t.InverseText).FontSize(12).
			Shadow(0, 2, 8, 0, ui.RGBA(0, 0, 0, 0.2))
		tip.Children(func() { ui.Text(c, s) })
	})
	return e
}

// windowControls draws the buttons that minimize, maximize and close the
// window, when it has none of its own; close's face turns red, as
// Windows has it.
func windowControls(c *ui.Context, k *colors, win *mygo.Window, beside bool) {
	if !ownControls || win == nil || win.IsFullScreen() {
		return
	}
	maximized := win.IsMaximized()
	ui.Row(c).Gap(2).AlignItems(ui.Center).Shrink(0).Children(func() {
		ui.Box(c).Size(1, 16).Margin(0, 6).Background(k.tabSep)
		if barTip(c, iconButton(c, k, "minus", locales.WindowMinimize(), 30, 16), locales.WindowMinimize(), beside, false).Clicked() {
			win.Minimize()
		}
		glyph, label := "square", locales.WindowMaximize()
		if maximized {
			glyph, label = "copy", locales.WindowRestore()
		}
		// MaximizeButton shows Windows 11's snap layouts over the button.
		if barTip(c, iconButton(c, k, glyph, label, 30, 13), label, beside, false).MaximizeButton().Clicked() {
			if maximized {
				win.Unmaximize()
			} else {
				win.Maximize()
			}
		}
		b := ui.ButtonBase(c).Size(30, 30).Shrink(0).Center().Radius(30 / 2.6).Cursor(ui.CursorPointer).Role(ui.RoleButton).
			Label(locales.WindowClose())
		barTip(c, b, locales.WindowClose(), beside, false)
		col := k.iconMuted
		if b.Pressed() {
			b.Background(closeRed.Alpha(0.8))
			col = ui.Hex("#ffffff")
		} else if b.Hovered() || b.FocusVisible() {
			b.Background(closeRed)
			col = ui.Hex("#ffffff")
		}
		b.Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
		b.Children(func() {
			ui.Icon(c, icon("x")).Size(17, 17).TextColor(col)
		})
		if b.Clicked() {
			win.Close()
		}
	})
}

// iconButton is a borderless, keyboard-accessible button of an icon, with a
// calm hover, press, and focus state; label names it for screen readers.
func iconButton(c *ui.Context, k *colors, name, label string, size, iconSize float32) ui.Element {
	b := ui.ButtonBase(c).Size(size, size).Shrink(0).Center().Radius(size / 2.6).
		Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(label)
	switch {
	case b.Pressed():
		b.Background(k.pressed)
	case b.Hovered() || b.FocusVisible():
		b.Background(k.hover)
	}
	b.Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
	col := k.iconMuted
	if b.Hovered() || b.Pressed() || b.FocusVisible() {
		col = k.text
	}
	b.Children(func() {
		ui.Icon(c, icon(name)).Size(iconSize, iconSize).TextColor(col)
	})
	return b
}

// sessionToolButton is a compact, tactile icon button for the session title
// bar with an active accent tint, keyboard focus support, and tooltip.
func sessionToolButton(c *ui.Context, iconName, label, tip string, active bool, onClick func()) ui.Element {
	k := colorsOf(c)
	b := ui.ButtonBase(c).Size(30, 30).Shrink(0).Center().Radius(9).
		Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(label)
	if tip == "" {
		tip = label
	}
	if tip != "" {
		b.Tooltip(tip)
	}
	var bg, border, fg ui.Color
	if active {
		t := toneOf(c, toneAccent)
		bg, border, fg = t.bg, t.border, t.fg
		switch {
		case b.Pressed():
			bg = bg.MixOklab(k.accent, 0.24)
		case b.Hovered() || b.FocusVisible():
			bg = bg.MixOklab(k.accent, 0.12)
		}
	} else {
		fg = k.iconMuted
		switch {
		case b.Pressed():
			bg, fg = k.pressed, k.text
		case b.Hovered() || b.FocusVisible():
			bg, fg = k.hover, k.text
		}
	}
	b.Background(bg).Border(1, border).Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
	b.Children(func() {
		if iconName != "" {
			ui.Icon(c, icon(iconName)).Size(16, 16).TextColor(fg)
		}
	})
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

// pillBadge draws a crisp, compact semantic status pill (for protocol tags,
// View only, Ungrabbed, and similar compact indicators).
func pillBadge(c *ui.Context, iconName, label string, tone badgeTone) ui.Element {
	t := toneOf(c, tone)
	el := ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(5).Padding(2.5, 8).Radius(999).
		Background(t.bg).Border(1, t.border).
		Transition(ui.ElementTransition{Colors: true, Duration: 150 * time.Millisecond})
	el.Children(func() {
		if iconName != "" {
			ui.Icon(c, icon(iconName)).Size(12, 12).TextColor(t.fg).Shrink(0)
		}
		if label != "" {
			ui.Text(c, label).FontSize(11.5).FontWeight(600).TextColor(t.fg).SingleLine()
		}
	})
	return el
}

// card gives e the look of a card: translucent white on the gradient.
func card(e ui.Element, k *colors) ui.Element {
	return e.Radius(cardR).Background(k.card).Border(1, k.cardBorder).
		Shadow(0, 1, 2, 0, k.shadow).Shadow(0, 6, 22, -2, k.shadow)
}

// hoverCard gives e the look of a clickable card, which rises under the
// pointer and settles when pressed.
func hoverCard(e ui.Element, k *colors) ui.Element {
	card(e, k)
	switch {
	case e.Pressed():
		e.Background(k.cardFocused).Border(1, k.cardBorderFocused).Shadow(0, 1, 2, 0, k.shadow)
	case e.Hovered() || e.FocusVisible():
		e.Background(k.cardFocused).Border(1, k.cardBorderFocused).Shadow(0, 8, 26, -2, k.shadowFocused)
	}
	return e.Transition(ui.ElementTransition{Colors: true, Shadows: true, Duration: 160 * time.Millisecond})
}

// panelLook gives e the look of a popover's or dialog's panel.
func panelLook(e ui.Element, k *colors) ui.Element {
	return e.Radius(14).Background(k.panel).Border(1, k.panelBorder).Shadow(0, 12, 32, 0, k.shadowFocused)
}

// textButton is a borderless button of text in the accent color, as a
// banner's or a transfer's.
func textButton(c *ui.Context, k *colors, label string) ui.Element {
	b := ui.ButtonBase(c).Label(label).Padding(4, 10).Radius(8).Shrink(0).Cursor(ui.CursorPointer)
	if b.Pressed() {
		b.Background(k.pressed)
	} else if b.Hovered() || b.FocusVisible() {
		b.Background(k.hover)
	}
	b.Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
	b.Children(func() {
		ui.Text(c, label).FontSize(13).FontWeight(600).TextColor(k.accent).SingleLine()
	})
	return b
}

// menuItem is a row of the session panel that does something: an icon
// and its label, in color when it is not the text's.
func menuItem(c *ui.Context, k *colors, glyph, label string, color ui.Color) ui.Element {
	b := ui.ButtonBase(c).Label(label).Padding(7, 10).Radius(9).Gap(10).AlignItems(ui.Center).Cursor(ui.CursorPointer)
	if b.Pressed() {
		b.Background(k.pressed)
	} else if b.Hovered() || b.FocusVisible() {
		b.Background(k.hover)
	}
	b.Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
	if color.A == 0 {
		color = k.text
	}
	b.Children(func() {
		ui.Icon(c, icon(glyph)).Size(16, 16).TextColor(color)
		ui.Text(c, label).FontSize(13.5).TextColor(color).Grow(1).MinWidth(0)
	})
	return b
}

// switchRow is a label beside a switch bound to v; a click anywhere on
// the row flips it. It reports whether this build flipped it.
func switchRow(c *ui.Context, k *colors, label string, v *bool) bool {
	row := ui.Row(c).Gap(12).Padding(5, 2).AlignItems(ui.Center).Cursor(ui.CursorPointer)
	changed := false
	row.Children(func() {
		ui.Text(c, label).FontSize(13.5).TextColor(k.text).Grow(1).MinWidth(0).Wrap()
		changed = ui.Switch(c, v).Label(label).Changed()
	})
	if !changed && row.Clicked() {
		*v = !*v
		changed = true
	}
	return changed
}

// banner is a message on a card, its color's dot before it, and a button.
func banner(c *ui.Context, k *colors, color ui.Color, text, button string, act func()) {
	panelLook(ui.Row(c).Gap(10).Padding(8, 8, 8, 14).AlignItems(ui.Center), k).Radius(cardR).Children(func() {
		ui.Box(c).Size(8, 8).Radius(4).Background(color).Shrink(0)
		ui.Text(c, text).FontSize(13).TextColor(k.text).Wrap().Grow(1).MinWidth(0)
		if textButton(c, k, button).Clicked() {
			act()
		}
	})
}
