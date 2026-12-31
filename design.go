// The app's design tokens: the corners of what nests in what, and how long
// and along which curve things move. Views take theirs from here.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// The corners. What sits in a corner of something else shares its center:
// its radius is the outer one less the gap between them, as a row 8 inside
// a card.
const (
	radiusCard    = 16 // cards and dialogs; a card's picture is 8 inside it
	radiusFloat   = 12 // what floats: the session menu, its rows 4 inside it, toasts, banners
	radiusControl = 8  // buttons, rows, tabs, and pictures in a card
	radiusSmall   = 6  // buttons under 28 high, and tooltips
)

// How long things take. What leaves is quicker than what comes.
const (
	hoverTime = 130 * time.Millisecond // a color under the pointer
	smallIn   = 180 * time.Millisecond // a popover, a toast, a card
	smallOut  = 120 * time.Millisecond
	largeIn   = 220 * time.Millisecond // a dialog
	largeOut  = 140 * time.Millisecond
	moveTime  = 220 * time.Millisecond // what stays and changes place
)

// The curves, by what they are for.
var (
	easeEnter = ui.CubicBezier(0.22, 1, 0.36, 1) // comes, or answers a click
	easeLeave = ui.CubicBezier(0.42, 0, 1, 1)    // goes
	easeMove  = ui.CubicBezier(0.42, 0, 0.58, 1) // stays, and changes place
)

// colorsAnim animates an element's colors, as the hover of a button.
func colorsAnim() s.Attr {
	return ui.Animate(&ui.Transition{Colors: true, Animation: ui.Animation{Duration: hoverTime, Ease: ui.EaseOut}})
}

// shadowsAnim is colorsAnim with the element's shadows.
func shadowsAnim() s.Attr {
	return ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: ui.Animation{Duration: hoverTime, Ease: ui.EaseOut}})
}

// opacityAnim fades an element's opacity.
func opacityAnim() s.Attr {
	return ui.Animate(&ui.Transition{Opacity: true, Animation: ui.Animation{Duration: hoverTime, Ease: ui.EaseOut}})
}

// popoverMotion has a popover grow out of what opened it, which MyGo makes
// its origin, and go back there.
var popoverMotion = s.Of(
	ui.Animate(&ui.Transition{Opacity: true, Pose: true, Flip: true,
		Animation: ui.Animation{Duration: smallIn, Ease: easeEnter}, ExitDuration: smallOut, ExitEase: easeLeave}),
	s.Enter(s.Opacity(0), s.Scale(0.96), s.Y(-6)),
	s.Exit(s.Opacity(0), s.Scale(0.96), s.Y(-6)),
)

// dialogMotion has a dialog, which nothing on the page holds, rise a little
// into its place.
var dialogMotion = s.Of(
	ui.Animate(&ui.Transition{Opacity: true, Pose: true,
		Animation: ui.Animation{Duration: largeIn, Ease: easeEnter}, ExitDuration: largeOut, ExitEase: easeLeave}),
	s.Enter(s.Opacity(0), s.Scale(0.97), s.Y(8)),
	s.Exit(s.Opacity(0), s.Scale(0.98), s.Y(4)),
)
