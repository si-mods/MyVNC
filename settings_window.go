// The window Settings show in, beside the main one.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
)

// Settings have a window of their own, of one width: the sidebar and a page
// need no more, and the main window is sized for remote screens. Both show
// the same state (app.rev), and sessions go on beside it.
const (
	settingsW    = 880
	settingsH    = 720
	settingsMinH = 480
)

// wireSettings has openSettings and closeSettings show and close the window,
// and tracks which of the two windows the user is in.
func (a *app) wireSettings(main *mygo.Window) {
	main.OnFocus(func() { a.inSettings = false })
	a.focusMain = main.Focus
	a.hideSettings = func() {
		if a.settingsWin != nil {
			a.settingsWin.Close()
		}
	}
	a.showSettings = func() {
		if a.settingsWin != nil {
			a.settingsWin.Restore()
			a.settingsWin.Focus()
			return
		}
		b := settingsBounds(main.Bounds(), mygo.Screen.DisplayMatching(main.Bounds()).WorkArea, a.svc.textScale())
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:                locales.Settings(),
			Position:             &mygo.Point{X: b.X, Y: b.Y},
			Width:                b.Width,
			Height:               b.Height,
			MinWidth:             b.Width,
			MaxWidth:             b.Width,
			MinHeight:            min(settingsMinH, b.Height),
			DisableMaximize:      true,
			DisableFullScreen:    true,
			TitleBarStyle:        mygo.TitleBarHidden,
			HideWindowButtons:    ownControls,
			TrafficLightPosition: &mygo.Point{X: trafficInset, Y: trafficInset},
			BackgroundColor:      a.firstBackground(),
			Content:              ui.View(a.settingsWindow),
		})
		a.settingsWin = win
		a.showAppIcon()
		win.OnFocus(func() { a.inSettings = true })
		win.OnClosed(func() {
			a.settingsWin = nil
			a.closeSettings()
			a.refresh()
		})
	}
}

// settingsBounds puts the window over the middle of the main one, inside its
// display's work area. Text larger than usual makes it as much larger.
func settingsBounds(main, work mygo.Rectangle, textScale float32) mygo.Rectangle {
	b := mygo.Rectangle{
		Width:  min(int(settingsW*textScale), work.Width),
		Height: min(int(settingsH*textScale), work.Height),
	}
	b.X = min(max(main.X+(main.Width-b.Width)/2, work.X), work.X+work.Width-b.Width)
	b.Y = min(max(main.Y+(main.Height-b.Height)/2, work.Y), work.Y+work.Height-b.Height)
	return b
}

// settingsWindow is the window's view.
func (a *app) settingsWindow() {
	c := a.windowView(true)
	a.settingsSvc = services{c}
	c.Root().Style(s.Background(a.rootBackground()))
	inContrast(c, func() {
		a.settingsView()
		a.settingsPrompts()
		a.toastViewport(colorsOf(), true)
	})
}
