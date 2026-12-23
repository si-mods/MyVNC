// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	_ "embed"
	"slices"

	"github.com/egoist/mygo"
	"github.com/si-mods/MyVNC/locales"
)

// trayPNG is black on transparent, for macOS to tint.
//
//go:embed resources/tray.png
var trayPNG []byte

// macBackground keeps the app, and with it the Mac Companion host, running
// without its window: other devices stay connected when somebody at the Mac
// closes MyVNC. The menu bar icon brings the window back and holds the only
// Quit that ends the sharing. All of it belongs to the main thread.
type macBackground struct {
	hidden   bool // the window is put away
	quitting bool // a real quit is under way

	// The platform's side; tests replace it.
	setWindow func(shown bool)    // the window and the Dock icon
	setTray   func(status string) // "" removes the icon
	status    string              // what setTray was last given
}

// sharing reports whether other devices can connect to this Mac, or soon can.
func (a *app) sharing() bool {
	return a.mh != nil && a.mh.supported && (a.mh.running || a.mh.starting)
}

// toBackground puts the window away in place of closing it, and reports
// whether it did: only while the Mac is shared, and not in a quit. The
// connections to other computers end, as they do when the window closes.
func (a *app) toBackground() bool {
	if a.bg == nil || a.bg.quitting || !a.sharing() {
		return false
	}
	for _, t := range slices.Clone(a.tabs) {
		a.closeTab(t)
	}
	a.closeAsk, a.closeOK = false, false
	a.settingsOpen = false
	a.flushConfigSave()
	a.bg.hidden = true
	a.bg.setWindow(false)
	a.log.Info("window closed; the Mac stays shared in the background")
	a.bump()
	return true
}

// toFront shows the window again.
func (a *app) toFront() {
	if a.bg == nil {
		return
	}
	a.bg.hidden = false
	a.bg.setWindow(true)
	a.bump()
}

// syncTray shows the menu bar icon while the Mac is shared, and also while
// the window is away: without it nothing would lead back to the app.
func (a *app) syncTray() {
	if a.bg == nil {
		return
	}
	status := ""
	if a.sharing() || a.bg.hidden {
		switch {
		case a.mh.running:
			status = locales.MacHostRunningDetail(a.macHostDisplayAddr())
		case a.mh.starting:
			status = locales.MacHostStarting()
		default:
			status = locales.MacHostStoppedTitle()
		}
	}
	if status != a.bg.status {
		a.bg.status = status
		a.bg.setTray(status)
	}
}

// quitItem is ⌘Q in the menu bar. It is pressed by mistake as easily as the
// window is closed, so it does the same while the Mac is shared.
func (a *app) quitItem() {
	if a.win != nil && a.sharing() {
		a.win.Close()
		return
	}
	mygo.App.Quit()
}

// wireBackground connects macBackground to the system. On macOS only.
func (a *app) wireBackground(win *mygo.Window, hidden bool) {
	var tray *mygo.Tray
	a.bg = &macBackground{hidden: hidden}
	a.bg.setWindow = func(shown bool) {
		if shown {
			mygo.App.Dock.Show()
			win.Show()
			mygo.App.Focus()
			return
		}
		win.Hide()
		mygo.App.Dock.Hide()
	}
	a.bg.setTray = func(status string) {
		if status == "" {
			if tray != nil {
				tray.Destroy()
				tray = nil
			}
			return
		}
		if tray == nil {
			t, err := mygo.NewTray(mygo.TrayOptions{ID: "host", Icon: trayPNG, IconIsTemplate: true, ToolTip: appName})
			if err != nil {
				a.log.Warn("menu bar icon", "err", err)
				return
			}
			tray = t
		}
		tray.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Label: status, Disabled: true},
			mygo.Separator(),
			{Label: locales.TrayOpen(), Click: func(*mygo.MenuItem, *mygo.Window) { a.toFront() }},
			mygo.Separator(),
			{Label: locales.TrayQuit(), Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
		}))
	}
	mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu, Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleAbout},
			mygo.Separator(),
			{Role: mygo.RoleServices},
			mygo.Separator(),
			{Role: mygo.RoleHide},
			{Role: mygo.RoleHideOthers},
			{Role: mygo.RoleUnhide},
			mygo.Separator(),
			{Label: locales.QuitApp(), Accelerator: "Cmd+Q", Click: func(*mygo.MenuItem, *mygo.Window) { a.quitItem() }},
		}},
		{Role: mygo.RoleFileMenu},
		{Role: mygo.RoleEditMenu},
		{Role: mygo.RoleViewMenu},
		{Role: mygo.RoleWindowMenu},
	}))
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { a.bg.quitting = true })
	mygo.App.OnQuitCanceled(func() { a.bg.quitting = false })
	mygo.App.OnActivate(func(visible bool) { // the Dock, Finder or Spotlight
		if !visible {
			a.toFront()
		}
	})
}
