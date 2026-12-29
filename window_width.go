// The window's width while Settings show.

package main

import "github.com/egoist/mygo/ui"

// windowMode is what decides whether the window's width is limited.
type windowMode struct{ settings, maximized, full bool }

// watchWidth keeps the user from dragging the window wider while Settings
// show in it: their controls gain nothing from it. least is the width they
// can use, which a smaller window may still grow to.
func (a *app) watchWidth(size ui.Reader[ui.Size]) {
	least := scaled(settingsMaxW)
	mode := func() windowMode {
		a.rev.Get()
		size.Get() // the window is maximized or restored
		m := windowMode{settings: a.settingsOpen}
		if a.windowState != nil {
			_, m.maximized, m.full = a.windowState()
		}
		return m
	}
	ui.Watch(mode, func(m, _ windowMode) { a.limitWidth(m, int(least())) })
}

// limitWidth limits the window to the width it has as Settings open, or to
// least where that is more, and lifts the limit as they close. A window
// maximized or in full screen has none: it could not fill its screen.
func (a *app) limitWidth(m windowMode, least int) {
	if a.setWidthLimit == nil {
		return
	}
	limit := 0
	switch {
	case !m.settings || m.full:
	case a.widthLimit != 0:
		// macOS calls a window as large as its limits maximized too.
		return
	case !m.maximized:
		width, _, _ := a.windowState()
		limit = max(width+1, least) // +1: a width in DIPs is rounded, and must not shrink
	}
	a.applyWidthLimit(limit)
}

func (a *app) applyWidthLimit(limit int) {
	if a.setWidthLimit != nil && limit != a.widthLimit {
		a.widthLimit = limit
		a.setWidthLimit(limit)
	}
}
