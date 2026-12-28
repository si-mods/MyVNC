// The Settings → Updates page, and the hooks the updater plugin gives it.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

// updateHooks is what the Updates page asks of the updater plugin; nil
// when this build has none, as in the tests and in --perftest runs.
type updateHooks struct {
	check   func()           // opens the update window and checks
	auto    func() bool      // whether checks run in the background
	setAuto func(on bool)    // turns them on or off
	last    func() time.Time // when the app last checked, zero for never
	// setChannel sets which releases a check offers: betas too, and one
	// older than the running version.
	setChannel func(beta, downgrade bool)
}

// applyUpdateChannel tells the updater the user's channel. A beta that the
// user moves to stable is offered the newest stable version, though it is
// older; without that it would stay a beta until the next stable one.
func (a *app) applyUpdateChannel() {
	if a.upds == nil || a.upds.setChannel == nil {
		return
	}
	beta := a.cfg.EffectiveUpdateChannel(a.version) == "beta"
	a.upds.setChannel(beta, !beta && viewer.IsPrerelease(a.version))
}

func updateChannelName(c string) string {
	if c == "beta" {
		return locales.UpdateChannelBeta()
	}
	return locales.UpdateChannelStable()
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
	if h.setChannel != nil {
		a.updChan = a.cfg.EffectiveUpdateChannel(a.version)
		settingRow(k, locales.UpdateChannel(), locales.UpdateChannelHint(), func() {
			selectOf(a, &a.updChan, viewer.UpdateChannels, updateChannelName, func() {
				a.cfg.UpdateChannel = a.updChan
				a.saveConfig()
				a.applyUpdateChannel()
			}).Label(locales.UpdateChannel())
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
