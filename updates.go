// The Settings → Updates page, and the hooks the updater plugin gives it.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
)

// updateHooks is what the Updates page asks of the updater plugin; nil
// when this build has none, as in the tests and in --perftest runs.
type updateHooks struct {
	check   func()           // opens the update window and checks
	auto    func() bool      // whether checks run in the background
	setAuto func(on bool)    // turns them on or off
	last    func() time.Time // when the app last checked, zero for never
}

// updatesView is the Updates page: checking now, the automatic check, and
// when the app last checked. The page says why when the build cannot
// update itself.
func (a *app) updatesView(k *colors) {
	h := a.upds
	if h == nil {
		settingRow(k, locales.CheckForUpdates(), locales.UpdatesUnavailable(), func() {})
		return
	}
	settingRow(k, locales.CheckForUpdates(), locales.UpdateHint(), func() {
		ui.Button(locales.CheckNow()).OnClick(a.on(h.check))
	})
	if h.auto != nil && h.setAuto != nil {
		if !a.autoUpdateLoaded {
			a.autoUpdate = h.auto()
			a.autoUpdateLoaded = true
		}
		a.settingSwitch(k, locales.AutoUpdate(), locales.AutoUpdateHint(), &a.autoUpdate, func() {
			h.setAuto(a.autoUpdate)
			a.autoUpdate = h.auto() // the switch's own state is the plugin's
		})
	}
	if h.last != nil {
		settingRow(k, locales.LastCheckLabel(), "", func() {
			ui.Text(a.str(func() string {
				if when := h.last(); !when.IsZero() {
					return locales.LastChecked(when.Local())
				}
				return locales.NeverChecked()
			})).Style(s.FontSize(12.5), s.TextColor(k.textMuted), s.SingleLine(true))
		})
	}
}
