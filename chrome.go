// The window's own chrome, after GoRex and Yosei: a title bar drawn by the app
// with the window's controls, keyboard-accessible icon buttons, session tool
// buttons, semantic pills, cards, and banners.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"runtime"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
)

const (
	titleH = 44 // the title bar
	cardR  = 12 // the cards' corners

	// trafficInset puts macOS's window buttons, 14 high, on the title bar's
	// center line, as far from the window's top as from its left edge. The
	// last icon button's glyph is within 1 of that from the right edge.
	trafficInset = (titleH - 14) / 2
)

// ownControls tells that the title bar draws the window's controls: on
// Windows, whose own would look like none of the rest of it.
var ownControls = runtime.GOOS == "windows"

// windowBackground shows until a window draws its first frame.
const windowBackground = "light-dark(#efe1e6, #231e27)"

// closeRed is the face of the close button under the pointer: Windows 11's.
var closeRed = s.Hex("#c42b1c")

// titleBar draws a title bar that drags the window: fn's elements, then
// the controls of the window, win.
func (a *app) titleBar(win *mygo.Window, k *colors, fn func()) {
	bar := ui.Current().TitleBar()
	ui.Row().Style(s.Height(titleH), s.NoShrink(true), s.Gap(10), s.Align(s.Center),
		s.Padding(func() s.Edges {
			b := bar.Get()
			left := b.Left
			if left == 0 {
				left = 12 // in full screen, or beside no controls
			} else {
				left += 14
			}
			return s.Pad(0, max(b.Right, 8), 0, left)
		})).DragWindow().Children(func() {
		fn()
		a.windowControls(win, k)
	})
}

// rdpShown reports whether a Remote Desktop control covers the window
// under the title bar.
func (a *app) rdpShown() bool {
	return a.active != nil && a.active.rdp != nil && !a.modal()
}

// barTip is e's tooltip in the title bar. Under the title bar a Remote
// Desktop control, a native window, would cover it: then it goes beside
// e, before it or, with after, after it.
func barTip[V ui.StringValue](e ui.Element, text V, beside, after bool) ui.Element {
	if !beside {
		return e.Tooltip(text)
	}
	e.Description(text)
	ui.TooltipBase(e, text, func(tip ui.Element) {
		place := s.Of(s.Attach(s.AnchorEnd, s.AnchorStart), s.MarginStart(6))
		if !after {
			place = s.Of(s.Attach(s.AnchorStart, s.AnchorEnd), s.MarginEnd(6))
		}
		tip.Style(place, s.Padding(5, 8), s.Radius(5), s.Background(s.Palette.Inverse), s.TextColor(s.Palette.InverseText), s.FontSize(scaled(12)),
			s.Shadow(s.BoxShadow{Y: 2, Blur: 8, Color: s.RGBA(0, 0, 0, 0.2)}))
		ui.Text(text)
	})
	return e
}

// windowControls draws the buttons that minimize, maximize and close the
// window, when it has none of its own; close's face turns red, as
// Windows has it.
func (a *app) windowControls(win *mygo.Window, k *colors) {
	if !ownControls || win == nil {
		return
	}
	beside := win == a.win && a.rdpShown()
	a.show(func() bool { return !win.IsFullScreen() }, func() {
		ui.Row().Style(s.Gap(2), s.Align(s.Center), s.NoShrink(true)).Children(func() {
			ui.Box().Style(s.Width(1), s.Height(16), s.Margin(0, 6), s.Background(k.tabSep))
			barTip(captionButton(k, "minus", locales.WindowMinimize(), 16), locales.WindowMinimize(), beside, false).OnClick(win.Minimize)
			keyed(a, win.IsMaximized, func(maximized bool) {
				if !win.IsMaximizable() {
					return
				}
				glyph, label := "square", locales.WindowMaximize()
				if maximized {
					glyph, label = "copy", locales.WindowRestore()
				}
				// MaximizeButton shows Windows 11's snap layouts over the button.
				barTip(captionButton(k, glyph, label, 13), label, beside, false).MaximizeButton().OnClick(a.on(func() {
					if maximized {
						win.Unmaximize()
					} else {
						win.Maximize()
					}
				}))
			})
			white := s.TextColor(s.Hex("#ffffff"))
			b := ui.ButtonBase().Style(s.Width(30), s.Height(30), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Radius(30/2.6),
				s.Cursor(s.CursorPointer), s.TextColor(k.iconMuted),
				s.Hover(s.Background(closeRed), white), s.FocusVisible(s.Background(closeRed), white),
				s.Pressed(s.Background(closeRed.Alpha(0.8)), white), colorsAnim(130)).
				Role(ui.RoleButton).Label(locales.WindowClose())
			barTip(b, locales.WindowClose(), beside, false)
			b.Children(func() {
				ui.Icon(icon("x")).Style(s.Width(17), s.Height(17))
			})
			b.OnClick(win.Close)
		})
	})
}

// buttonStates are the hover, press and focus looks of the app's borderless
// buttons.
func buttonStates(k *colors) s.Attr {
	return s.Of(s.Hover(s.Background(k.hover)), s.FocusVisible(s.Background(k.hover)), s.Pressed(s.Background(k.pressed)))
}

// iconButton is a borderless, keyboard-accessible button of an icon, with a
// calm hover, press, and focus state; label names it for screen readers.
func iconButton[V ui.StringValue](k *colors, name string, label V, size, iconSize float32) ui.Element {
	b := iconButtonBase(k, label, size)
	hover := hoverOf(b)
	b.Children(func() {
		movingIcon(name, iconSize, k.text, hover).Style(mutedIcon())
	})
	return b
}

// captionButton is an iconButton that minimizes or maximizes the window:
// its icon stays still, as the system's do.
func captionButton(k *colors, name, label string, iconSize float32) ui.Element {
	b := iconButtonBase(k, label, 30)
	b.Children(func() {
		ui.Icon(icon(name)).Style(s.Width(iconSize), s.Height(iconSize), s.TextColor(k.iconMuted),
			s.GroupHover(s.TextColor(k.text)), s.GroupPressed(s.TextColor(k.text)), s.GroupFocusWithin(s.TextColor(k.text)))
	})
	return b
}

// iconButtonBase is an icon button without its icon.
func iconButtonBase[V ui.StringValue](k *colors, label V, size float32) ui.Element {
	return ui.ButtonBase().Style(iconButtonLook(k, size)).Role(ui.RoleButton).Label(label).Group()
}

// iconButtonLook is the look of an icon button without its icon.
func iconButtonLook(k *colors, size float32) s.Attr {
	radius := float32(9)
	if size < 28 {
		radius = 7
	}
	return s.Of(s.Width(size), s.Height(size), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Radius(radius),
		s.Cursor(s.CursorPointer), buttonStates(k), colorsAnim(130))
}

// sessionToolButton is a compact, tactile icon button for the session title
// bar with an active accent tint, keyboard focus support, and tooltip.
func sessionToolButton[V ui.StringValue](iconName string, label, tip V, active func() bool, onClick func()) ui.Element {
	k := colorsOf()
	b := iconButtonBase(k, label, 30)
	if t, ok := any(tip).(string); !ok || t != "" {
		b.Tooltip(tip)
	} else {
		b.Tooltip(label)
	}
	t := toneOf(toneAccent)
	b.Style(s.BorderWidth(1), s.BorderColor(s.Transparent),
		s.When(active, s.Background(t.bg), s.BorderColor(t.border),
			s.Hover(s.Background(toolHover)), s.FocusVisible(s.Background(toolHover)), s.Pressed(s.Background(toolPressed))))
	hover := hoverOf(b)
	b.Children(func() {
		if iconName == "" {
			return
		}
		// Both colors of the icon stay, one fading into the other.
		ui.Box().Style(s.Width(16), s.Height(16)).Children(func() {
			face := func(shown func() bool, fn func()) {
				ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), opacityAnim(130), s.Opacity(func() float32 {
					if shown() {
						return 1
					}
					return 0
				})).Children(fn)
			}
			face(active, func() { movingIcon(iconName, 16, t.fg, hover) })
			face(func() bool { return !active() }, func() { movingIcon(iconName, 16, k.text, hover).Style(mutedIcon()) })
		})
	})
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

// The faces of an active session tool button under the pointer and
// pressed: its accent tint mixed toward the accent.
var (
	toolHover   = toneOf(toneAccent).bg.MixOklab(colorsOf().accent, 0.12)
	toolPressed = toneOf(toneAccent).bg.MixOklab(colorsOf().accent, 0.24)
)

// pillBadge draws a crisp, compact semantic status pill (for protocol tags,
// View only, Ungrabbed, and similar compact indicators).
func pillBadge(iconName, label string, tone badgeTone) ui.Element {
	return pillBadgeWhen(iconName, label, tone, func() bool { return true })
}

// barWide reports whether the window has room for more than what the title
// bar needs. Larger text takes the room sooner.
func barWide() func() bool {
	size, least := ui.Current().Size(), scaled(640)
	return func() bool { return size.Get().Width >= least() }
}

// barBadge is a pillBadge of the title bar, which keeps only its icon in a
// narrow window: its words would push the window's controls out. Its
// tooltip says them then, and hint, if any.
func barBadge(iconName, label string, tone badgeTone, hint string) ui.Element {
	wide := barWide()
	return pillBadgeWhen(iconName, label, tone, wide).Role(ui.RoleStatus).Label(label).Tooltip(func() string {
		if wide() {
			return hint
		}
		return tipWithShortcut(label, hint)
	})
}

// pillBadgeWhen is a pillBadge that shows its label while words reports
// true.
func pillBadgeWhen(iconName, label string, tone badgeTone, words func() bool) ui.Element {
	t := toneOf(tone)
	el := ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Gap(5), s.Padding(2.5, 8), s.Radius(999), s.Background(t.bg),
		s.BorderWidth(1), s.BorderColor(t.border), colorsAnim(150))
	el.Children(func() {
		if iconName != "" {
			toneIcon(iconName, 12, tone)
		}
		if label != "" {
			ui.Show(words, func() {
				ui.Text(label).Style(s.FontSize(scaled(11.5)), s.FontWeight(600), s.TextColor(t.fg), s.SingleLine(true))
			})
		}
	})
	return el
}

// fadeMore fades out the ends of el, which scrolls as scroll tells, where
// more of it is out of view: across, or down with down.
func fadeMore(el ui.Element, scroll *ui.ScrollState, down bool) {
	size := el.Size()
	type ends struct {
		before, after bool
		room          float32
	}
	ui.Watch(func() ends {
		at, end, room := scroll.X(), scroll.MaxX(), size.Get().Width
		if down {
			at, end, room = scroll.Y(), scroll.MaxY(), size.Get().Height
		}
		return ends{at > 1, at < end-1, room}
	}, func(e, _ ends) {
		if !e.before && !e.after || e.room <= 0 {
			el.Mask()
			return
		}
		fade, clear, solid := min(16/e.room, 0.5), s.RGBA(0, 0, 0, 0), s.RGBA(0, 0, 0, 1)
		first, last := solid, solid
		if e.before {
			first = clear
		}
		if e.after {
			last = clear
		}
		angle := float32(90)
		if down {
			angle = 180
		}
		el.Mask(ui.Mask{Image: ui.LinearGradient{Angle: angle, Stops: []ui.GradientStop{
			{Color: first}, {Color: solid, At: fade}, {Color: solid, At: 1 - fade}, {Color: last, At: 1},
		}}})
	})
}

// cardLook is the look of a card: translucent white on the gradient.
func cardLook(k *colors) s.Attr {
	return s.Of(s.Radius(cardR), s.Background(k.card), s.BorderWidth(1), s.BorderColor(k.cardBorder),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: k.shadow}, s.BoxShadow{Y: 6, Blur: 22, Spread: -2, Color: k.shadow}))
}

// card gives e the look of a card.
func card(e ui.Element, k *colors) ui.Element { return e.Style(cardLook(k)) }

// hoverCard gives e the look of a clickable card, which rises under the
// pointer and settles when pressed.
func hoverCard(e ui.Element, k *colors) ui.Element {
	up := s.Of(s.Background(k.cardFocused), s.BorderColor(k.cardBorderFocused),
		s.Shadow(s.BoxShadow{Y: 8, Blur: 26, Spread: -2, Color: k.shadowFocused}))
	return card(e, k).Style(s.Hover(up), s.FocusVisible(up),
		s.Pressed(s.Background(k.cardFocused), s.BorderColor(k.cardBorderFocused), s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: k.shadow})),
		ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}}))
}

// panelLook gives e the look of a popover's or dialog's panel.
func panelLook(e ui.Element, k *colors) ui.Element {
	return e.Style(s.Radius(14), s.Background(k.panel), s.BorderWidth(1), s.BorderColor(k.panelBorder),
		s.Shadow(s.BoxShadow{Y: 12, Blur: 32, Color: k.shadowFocused}))
}

// textButton is a borderless button of text in the accent color, as a
// banner's or a transfer's.
func textButton(k *colors, label string) ui.Element {
	b := ui.ButtonBase().Label(label).Style(s.Padding(4, 10), s.Radius(8), s.NoShrink(true), s.Cursor(s.CursorPointer), buttonStates(k), colorsAnim(130))
	b.Children(func() {
		ui.Text(label).Style(s.FontSize(scaled(13)), s.FontWeight(600), s.TextColor(k.accent), s.SingleLine(true))
	})
	return b
}

// menuItem is a row of the session panel that does something: an icon
// and its label, which is in color when it is not the text's.
func menuItem(k *colors, glyph, label string, color s.Color) ui.Element {
	b := ui.ButtonBase().Label(label).Style(s.Direction(s.Horizontal), s.Padding(7, 10), s.Radius(9), s.Gap(10), s.Align(s.Center),
		s.Justify(s.Start), s.Cursor(s.CursorPointer), buttonStates(k), colorsAnim(130))
	if !color.IsSet() {
		color = k.text
	}
	hover := hoverOf(b)
	b.Children(func() {
		contentIcon(glyph, 16, hover)
		ui.Text(label).Style(s.FontSize(scaled(13.5)), s.TextColor(color), s.Grow(1), s.MinWidth(0))
	})
	return b
}

// switchRow is a label beside a switch bound to *v; a click anywhere on
// the row flips it. changed runs after the user flips it.
func (a *app) switchRow(k *colors, label string, v *bool, changed func()) {
	on := bind(a, v)
	flipped := func() {
		*v = on.Peek()
		if changed != nil {
			changed()
		}
		a.bump()
	}
	row := ui.Row().Style(s.Gap(12), s.Padding(5, 2), s.Align(s.Center), s.Cursor(s.CursorPointer))
	row.Children(func() {
		ui.Text(label).Style(s.FontSize(scaled(13.5)), s.TextColor(k.text), s.Grow(1), s.MinWidth(0))
		ui.Switch(on, "").Label(label).OnChange(flipped)
	})
	row.OnClick(func() {
		on.Set(!on.Peek())
		flipped()
	})
}

// banner is a message on a card, its color's dot before it, and a button.
func banner[V ui.StringValue](k *colors, color s.Color, text V, button string, act func()) {
	panelLook(ui.Row().Style(s.Gap(10), s.Padding(8, 8, 8, 14), s.Align(s.Center)), k).Style(s.Radius(cardR)).Children(func() {
		ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(color), s.NoShrink(true))
		ui.Text(text).Style(s.FontSize(scaled(13)), s.TextColor(k.text), s.Grow(1), s.MinWidth(0))
		textButton(k, button).OnClick(act)
	})
}
