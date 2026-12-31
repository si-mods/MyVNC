// The app's icon in the colors the user chose: in the title bar, on the
// taskbar and in the Dock, and the setting that chooses them.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"runtime"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/appicon"
	"github.com/si-mods/MyVNC/locales"
)

var iconBitmaps = map[string]*ui.Bitmap{}

// iconBitmap is the icon in the palette called id, for the views.
func iconBitmap(id string) *ui.Bitmap {
	b := iconBitmaps[id]
	if b == nil {
		b = ui.NewBitmap(appicon.Mark(appicon.ByID(id), 160))
		iconBitmaps[id] = b
	}
	return b
}

// appMark is the app's icon in the title bar.
func (a *app) appMark() {
	keyed(a, func() string { return a.cfg.AppIcon }, func(id string) {
		ui.Image(iconBitmap(id)).Style(s.Width(28), s.Height(28), s.NoShrink(true))
	})
}

// showAppIcon gives the windows and the Dock the icon in the user's palette.
// The packaged icon, which the system shows by itself, is the default one.
func (a *app) showAppIcon() {
	var png []byte
	if a.cfg.AppIcon != appicon.Default {
		png = appicon.PNG(appicon.Draw(appicon.ByID(a.cfg.AppIcon), a.iconSize()))
	}
	var err error
	if runtime.GOOS == "darwin" {
		err = mygo.App.Dock.SetIcon(png)
	} else {
		for _, win := range []*mygo.Window{a.win, a.settingsWin} {
			if win != nil && err == nil {
				err = win.SetIcon(png)
			}
		}
	}
	if err != nil {
		a.log.Warn("app icon", "err", err)
	}
}

// iconSize is the size of the icon the system gets: the Dock's grows large,
// and Windows makes its small ones from it, better the nearer it is to them.
func (a *app) iconSize() int {
	if runtime.GOOS == "darwin" {
		return 512
	}
	return 64
}

func iconPaletteName(id string) string {
	switch id {
	case "berry":
		return locales.IconBerry()
	case "brand":
		return locales.IconBrand()
	case "sunset":
		return locales.IconSunset()
	case "ocean":
		return locales.IconOcean()
	case "forest":
		return locales.IconForest()
	case "night":
		return locales.IconNight()
	case "ink":
		return locales.IconInk()
	}
	return locales.IconCandy()
}

// appIconSetting is the setting of the icon's colors: the icon in each.
func (a *app) appIconSetting(k *colors) {
	hint := locales.AppIconHintWindows()
	if runtime.GOOS == "darwin" {
		hint = locales.AppIconHintMac()
	}
	settingStackState(k, locales.AppIcon(), hint, nil, func() {
		chosen := bind(a, &a.cfg.AppIcon)
		shown := a.cfg.AppIcon
		ui.Watch(chosen.Get, func(id, _ string) {
			if id == shown {
				return // as the control is made
			}
			shown = id
			a.saveConfig()
			if a.setAppIcon != nil {
				a.setAppIcon()
			}
		})
		ui.RadioGroup(func() {
			for _, p := range appicon.Palettes {
				selected := func() bool { return chosen.Get() == p.ID }
				ui.RadioBase(chosen, p.ID).Label(iconPaletteName(p.ID)).Tooltip(iconPaletteName(p.ID)).
					Style(s.Padding(5), s.Radius(radiusFloat), s.Cursor(s.CursorPointer), s.BorderWidth(2), s.BorderColor(s.Transparent),
						buttonStates(k), s.When(selected, s.BorderColor(k.accent)), colorsAnim()).
					Children(func() { ui.Image(iconBitmap(p.ID)).Style(s.Width(40), s.Height(40)) })
			}
		}).Label(locales.AppIcon()).Style(s.Direction(s.Horizontal), s.Wrap(true), s.Gap(4), s.Margin(0, -7))
	})
}
