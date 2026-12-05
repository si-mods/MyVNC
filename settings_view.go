// Settings pages, sidebar navigation, controls, and credential rows.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

func (a *app) openSettings() {
	a.quality, a.compress = float64(a.cfg.Quality), float64(a.cfg.Compress)
	a.maxFPS, a.maxKbps, a.gop = float64(a.cfg.MaxFPS), float64(a.cfg.MaxKbps), float64(a.cfg.GOP)
	a.videoMode, a.videoMode0 = a.cfg.VideoMode(), a.cfg.VideoMode()
	a.orient, a.orient0 = a.cfg.Orientation/90, a.cfg.Orientation/90
	a.zoom, a.clipKiB = float64(a.cfg.Zoom), float64(a.cfg.ClipboardKiB)
	a.wheelLines = float64(a.cfg.WheelLines)
	if a.settingsPage == "" {
		a.settingsPage = "interface"
	}
	a.settingsOpen = true
}

// syncSettings applies the values of the settings' controls to the config
// and saves them when they changed, as the settings have no OK button.
// Those a session takes at once, as its rotation, it takes here.
func (a *app) syncSettings() {
	changed := a.cfg.Quality != int(a.quality) || a.cfg.Compress != int(a.compress) ||
		a.cfg.MaxFPS != int(a.maxFPS) || a.cfg.MaxKbps != int(a.maxKbps/100)*100 ||
		a.cfg.GOP != int(a.gop) || a.cfg.Orientation != a.orient*90 ||
		a.cfg.Zoom != int(a.zoom) || a.cfg.ClipboardKiB != int(a.clipKiB) ||
		a.cfg.WheelLines != int(a.wheelLines) || a.videoMode != a.videoMode0
	a.cfg.Quality, a.cfg.Compress = int(a.quality), int(a.compress)
	if a.videoMode != a.videoMode0 {
		a.cfg.SetVideoMode(a.videoMode)
		a.videoMode0 = a.videoMode
	}
	a.cfg.MaxFPS, a.cfg.MaxKbps = int(a.maxFPS), int(a.maxKbps/100)*100
	a.cfg.GOP = int(a.gop)
	a.cfg.Orientation = a.orient * 90
	if t := a.active; t != nil && t.sess != nil && a.cfg.Orientation != a.orient0*90 {
		t.sess.SetRotation(a.cfg.Orientation)
		a.orient0 = a.orient
	}
	a.cfg.Zoom, a.cfg.ClipboardKiB = int(a.zoom), int(a.clipKiB)
	a.cfg.WheelLines = int(a.wheelLines)
	if changed {
		a.saveConfig()
	}
}

// closeSettings returns to the home view; the settings are applied as
// they are changed.
func (a *app) closeSettings() {
	a.syncSettings()
	a.settingsOpen = false
}

// settingsView is the settings page, in place of the home: a sidebar of
// pages and the one chosen beside it, as GoRex's. The values of the
// controls hold as they are changed, and leaving applies them all.
func (a *app) settingsView(c *ui.Context) {
	k := colorsOf(c)
	w, _ := c.Size()
	narrow := w < 640
	pages := a.settingsPages()
	a.page(c, k, func() {
		b := iconButton(c, k, "chevron-left", locales.Back(), 30, 18).Tooltip(locales.Back())
		if b.Clicked() {
			a.closeSettings()
		}
		ui.Icon(c, icon("settings")).Size(18, 18).TextColor(k.textMuted).Shrink(0)
		ui.Text(c, locales.Settings()).FontSize(14).FontWeight(700).TextColor(k.text.Alpha(0.85)).SingleLine().Grow(1).MinWidth(0)
		if ui.Box(c).Size(0, 0).OverlayShortcut(0, ui.KeyEscape) {
			a.closeSettings()
		}
	}, func() {
		ui.Row(c).Grow(1).MinHeight(0).Gap(8).Padding(0, 8, 8, 8).AlignItems(ui.Stretch).Children(func() {
			side := ui.Column(c).Shrink(0).Padding(8).Gap(2)
			if narrow {
				side.Width(52).Padding(6)
			} else {
				side.Width(200)
			}
			card(side, k).Children(func() {
				for _, p := range pages {
					a.sidebarItem(c, k, p, narrow)
				}
			})
			ui.Scroll(c).Grow(1).MinWidth(0).Padding(14, 18, 18, 18).Children(func() {
				ui.Column(c).Gap(10).MaxWidth(720).Children(func() {
					for _, p := range pages {
						if p.id == a.settingsPage {
							ui.Text(c, p.title).FontSize(17).FontWeight(700).TextColor(k.text).Padding(0, 0, 2, 4)
							p.build(c, k)
						}
					}
				})
			})
		})
	})
	// The controls set their values as the frame builds them: they hold
	// at once, without a button to commit them.
	a.syncSettings()
}

// settingsPage is a page of the settings: its sidebar item and its rows.
type settingsPage struct {
	id, glyph, title string
	build            func(c *ui.Context, k *colors)
}

// sidebarItem is a page's chip in the settings' sidebar; the chosen one
// has a face of its own.
func (a *app) sidebarItem(c *ui.Context, k *colors, p settingsPage, narrow bool) {
	active := a.settingsPage == p.id
	e := ui.Row(c.Key(p.id)).Height(34).Padding(0, 12, 0, 10).Gap(9).AlignItems(ui.Center).Radius(17).
		Cursor(ui.CursorPointer).Role(ui.RoleTab).Selected(active).Label(p.title)
	if narrow {
		e.Padding(0).Justify(ui.Center).Tooltip(p.title)
	}
	if active {
		e.Background(k.tabActive).Shadow(0, 1, 2, 0, k.shadow).Shadow(0, 2, 8, 0, k.shadow)
	} else if e.Hovered() {
		e.Background(k.hover)
	}
	e.Transition(ui.ElementTransition{Colors: true, Duration: 160 * time.Millisecond})
	if e.Clicked() {
		a.settingsPage = p.id
	}
	e.Children(func() {
		col := k.iconMuted
		if active {
			col = k.text
		}
		ui.Icon(c, icon(p.glyph)).Size(16, 16).TextColor(col).Shrink(0)
		if !narrow {
			ui.Text(c, p.title).FontSize(13.5).FontWeight(500).TextColor(k.text).SingleLine().Ellipsis("…")
		}
	})
}

// settingRow lays out a setting on a card: its label and hint, and its
// control beside them.
func settingRow(c *ui.Context, k *colors, label, hint string, control func()) {
	card(ui.Row(c).Gap(16).AlignItems(ui.Center).Padding(11, 14), k).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, label).FontSize(13.5).FontWeight(600).TextColor(k.text).Wrap()
			if hint != "" {
				ui.Text(c, hint).FontSize(12).TextColor(k.textFaint).LineHeight(1.3).Wrap()
			}
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(control)
	})
}

// settingNote is a page's explanation on a card, above its rows.
func settingNote(c *ui.Context, k *colors, text string) {
	card(ui.Row(c).Gap(10).Padding(11, 14).AlignItems(ui.Start), k).Children(func() {
		ui.Icon(c, icon("info")).Size(16, 16).TextColor(k.iconMuted).Shrink(0)
		ui.Text(c, text).FontSize(12.5).TextColor(k.textMuted).LineHeight(1.35).Wrap().Grow(1).MinWidth(0)
	})
}

// settingAction is a setting that acts rather than holds a value: a card
// that runs act when clicked, its icon and label, then a chevron.
func settingAction(c *ui.Context, k *colors, glyph, label string, act func()) {
	row := hoverCard(ui.ButtonBase(c).Label(label).Cursor(ui.CursorPointer).Padding(11, 14).Gap(12).AlignItems(ui.Center), k)
	row.Children(func() {
		ui.Icon(c, icon(glyph)).Size(16, 16).TextColor(k.iconMuted).Shrink(0)
		ui.Text(c, label).FontSize(13.5).FontWeight(600).TextColor(k.text).Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
		ui.Icon(c, icon("chevron-right")).Size(15, 15).TextColor(k.iconMuted).Shrink(0)
	})
	if row.Clicked() {
		act()
	}
}

// settingStack lays out a setting whose control is too wide to sit beside
// its label, as a slider or a segmented control, below it.
func settingStack(c *ui.Context, k *colors, label string, control func()) {
	card(ui.Column(c).Gap(10).Padding(11, 14), k).Children(func() {
		ui.Text(c, label).FontSize(13.5).FontWeight(600).TextColor(k.text).Wrap()
		control()
	})
}

// settingSwitch is a setting of a switch bound to v; a click anywhere on
// its card flips it. It reports whether this build flipped it.
func settingSwitch(c *ui.Context, k *colors, label, hint string, v *bool) bool {
	row := card(ui.Row(c).Gap(16).AlignItems(ui.Center).Padding(11, 14).Cursor(ui.CursorPointer), k)
	changed := false
	row.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, label).FontSize(13.5).FontWeight(600).TextColor(k.text).Wrap()
			if hint != "" {
				ui.Text(c, hint).FontSize(12).TextColor(k.textFaint).LineHeight(1.3).Wrap()
			}
		})
		changed = ui.Switch(c, v).Label(label).Changed()
	})
	if !changed && row.Clicked() {
		*v = !*v
		changed = true
	}
	return changed
}

// selectValue is a select of values, each shown as label says; it
// reports whether it chose another.
func selectValue[T comparable](c *ui.Context, value *T, values []T, label func(T) string) bool {
	return selectOf(c, value, values, label).Changed()
}

// selectOf is ui.Select choosing one of values into *value, each shown as
// label says.
func selectOf[T comparable](c *ui.Context, value *T, values []T, label func(T) string) ui.Element {
	labels := make([]string, len(values))
	shown := ""
	for i, v := range values {
		labels[i] = label(v)
		if v == *value {
			shown = labels[i]
		}
	}
	e := ui.Select(c, &shown, labels).Width(200)
	if i := slices.Index(labels, shown); i >= 0 {
		*value = values[i]
	}
	return e
}

// settingsPages are the settings: one page per category, one card per
// setting.
func (a *app) settingsPages() []settingsPage {
	interfacePage := settingsPage{"interface", "sliders-horizontal", locales.Interface(), func(c *ui.Context, k *colors) {
		settingRow(c, k, locales.Appearance(), "", func() {
			if selectValue(c, &a.cfg.Theme, []string{"", "light", "dark"}, themeName) {
				setThemeSource(a.cfg.Theme)
				a.saveConfig()
			}
		})
		settingRow(c, k, locales.Language(), "", func() {
			if selectValue(c, &a.cfg.Language, languages, languageName) {
				a.saveConfig()
				if a.setLocale != nil {
					a.setLocale(a.cfg.Language)
				}
			}
		})
		settingRow(c, k, locales.Scaling(), "", func() {
			if selectValue(c, &a.cfg.Scaling, viewer.Scalings, scalingName) {
				a.saveConfig()
			}
		})
		settingRow(c, k, locales.ZoomPercent(), "", func() {
			ui.NumberInput(c, &a.zoom, 50, 200, 10).Label(locales.ZoomPercent())
		})
	}}
	videoPage := settingsPage{"video", "monitor-play", locales.Video(), func(c *ui.Context, k *colors) {
		settingRow(c, k, locales.Profile(), "", func() {
			if selectValue(c, &a.cfg.Profile, viewer.Profiles, profileName) {
				a.cfg.ApplyProfile(a.cfg.Profile)
				a.quality, a.compress = float64(a.cfg.Quality), float64(a.cfg.Compress)
				a.maxFPS, a.maxKbps, a.gop = float64(a.cfg.MaxFPS), float64(a.cfg.MaxKbps), float64(a.cfg.GOP)
				a.videoMode, a.videoMode0 = a.cfg.VideoMode(), a.cfg.VideoMode()
				a.saveConfig()
			}
		})
		settingStack(c, k, locales.VideoMode(), func() {
			ui.Segmented(c, &a.videoMode, locales.ModeWebRTC(), locales.ModeDirect(), locales.ModeLegacy()).Label(locales.VideoMode())
			if a.videoMode == 2 {
				ui.Text(c, locales.LegacyBandwidthWarning()).FontSize(12.5).TextColor(k.warn).Wrap()
			}
		})
		settingRow(c, k, locales.PreferredEncoding(), "", func() {
			if selectValue(c, &a.cfg.Encoding, viewer.Encodings(), encodingLabel) {
				a.saveConfig()
			}
		})
		settingStack(c, k, locales.JpegQuality()+": "+strconv.Itoa(int(a.quality)*10)+" %", func() {
			ui.Slider(c, &a.quality, 0, 9).Step(1).Label(locales.JpegQuality())
		})
		settingRow(c, k, locales.CompressionLevel(), "", func() {
			ui.NumberInput(c, &a.compress, 0, 9, 1).Label(locales.CompressionLevel())
		})
		settingStack(c, k, locales.MaxFPS()+": "+fpsText(a.maxFPS), func() {
			ui.Slider(c, &a.maxFPS, 0, 60).Step(1).Label(locales.MaxFPS())
		})
		settingStack(c, k, locales.H264Kbps()+": "+kbpsText(a.maxKbps), func() {
			ui.Slider(c, &a.maxKbps, 0, 60000).Step(500).Label(locales.H264Kbps())
		})
		settingStack(c, k, locales.H264GOP()+": "+gopText(a.gop), func() {
			ui.Slider(c, &a.gop, 0, 300).Step(1).Label(locales.H264GOP())
		})
		settingStack(c, k, locales.Orientation(), func() {
			ui.Segmented(c, &a.orient, locales.Default(), "90°", "180°", "270°").Label(locales.Orientation())
		})
		settingRow(c, k, locales.VideoDecoding(), "", func() {
			if selectValue(c, &a.cfg.VideoDecoding, viewer.VideoDecodings, videoDecodingName) {
				a.saveConfig()
			}
		})
	}}
	clipboardPage := settingsPage{"clipboard", "clipboard", locales.Clipboard(), func(c *ui.Context, k *colors) {
		settingRow(c, k, locales.ClipboardLimit(), "", func() {
			ui.NumberInput(c, &a.clipKiB, 1, 64*1024, 64).Label(locales.ClipboardLimit())
		})
		if settingSwitch(c, k, locales.AcceptClipboard(), "", &a.cfg.AcceptClipboard) {
			a.saveConfig()
		}
		if settingSwitch(c, k, locales.SendClipboard(), "", &a.cfg.SendClipboard) {
			a.saveConfig()
		}
	}}
	inputPage := settingsPage{"input", "keyboard", locales.Input(), func(c *ui.Context, k *colors) {
		if settingSwitch(c, k, locales.ViewOnly(), "", &a.cfg.ViewOnly) {
			a.saveConfig()
		}
		if settingSwitch(c, k, locales.EmulateMiddleButton(), "", &a.cfg.EmulateMiddleButton) {
			a.saveConfig()
		}
		settingRow(c, k, locales.WheelLines(), "", func() {
			ui.NumberInput(c, &a.wheelLines, 0, 15, 1).Label(locales.WheelLines())
		})
	}}
	connectionPage := settingsPage{"connection", "plug", locales.Connection(), func(c *ui.Context, k *colors) {
		if settingSwitch(c, k, locales.Shared(), "", &a.cfg.Shared) {
			a.saveConfig()
		}
		if settingSwitch(c, k, locales.Reconnect(), "", &a.cfg.Reconnect) {
			a.saveConfig()
		}
		if settingSwitch(c, k, locales.HighPerformance(), "", &a.cfg.HighPerformance) {
			a.saveConfig()
		}
		if settingSwitch(c, k, locales.SecureOnly(), "", &a.cfg.SecureOnly) {
			a.saveConfig()
		}
	}}
	credentialsPage := settingsPage{"credentials", "lock", locales.Credentials(), a.credentialsView}
	windowPage := settingsPage{"window", "app-window", locales.Window(), func(c *ui.Context, k *colors) {
		if settingSwitch(c, k, locales.FullScreen(), "", &a.cfg.FullScreen) {
			a.saveConfig()
		}
		if settingSwitch(c, k, locales.DynamicResolution(), "", &a.cfg.DynamicResolution) {
			a.saveConfig()
		}
		if a.displays != nil {
			if ds := a.displays(); len(ds) > 1 {
				settingRow(c, k, locales.FullScreenOn(), "", func() {
					if selectValue(c, &a.cfg.FullScreenDisplay, append([]string{""}, ds...), func(d string) string {
						if d == "" {
							return locales.DisplayCurrent()
						}
						return d
					}) {
						a.saveConfig()
					}
				})
			}
		}
	}}
	agentPage := settingsPage{"agent", "bot", locales.AgentMCP(), func(c *ui.Context, k *colors) {
		if settingSwitch(c, k, locales.AllowMCP(), locales.McpHelp(), &a.cfg.MCPEnabled) {
			a.saveConfig()
		}
	}}
	updatesPage := settingsPage{"updates", "refresh-cw", locales.Updates(), a.updatesView}
	tigerPage := settingsPage{"tigervnc", "file-input", locales.TigerVNC(), func(c *ui.Context, k *colors) {
		settingNote(c, k, locales.TigerHelp())
		if a.importFile != nil {
			settingAction(c, k, "file-input", locales.ImportTiger(), func() {
				a.closeSettings()
				a.importFile()
			})
		}
		if a.exportFile != nil {
			settingAction(c, k, "file-output", locales.ExportTiger(), func() {
				a.closeSettings()
				a.exportFile()
			})
		}
	}}
	return []settingsPage{interfacePage, videoPage, clipboardPage, inputPage, connectionPage, credentialsPage, windowPage, agentPage, updatesPage, tigerPage}
}

// credentialsView is the settings page of the accounts kept for servers:
// one row per saved computer, with its account name and whether the system
// credential store has its password.
func (a *app) credentialsView(c *ui.Context, k *colors) {
	settingNote(c, k, locales.CredentialsHelp())
	if settingSwitch(c, k, locales.RememberPassword(), "", &a.cfg.Remember) {
		a.applyRemember()
	}
	if a.credRows == nil {
		a.refreshCreds()
	}
	for _, r := range a.credRows {
		a.credentialRow(c, k, r)
	}
}

// credentialRow is one server on the credentials page.
func (a *app) credentialRow(c *ui.Context, k *colors, r credRow) {
	card(ui.Row(c).Gap(12).AlignItems(ui.Center).Padding(11, 14), k).Children(func() {
		ui.Icon(c, icon("lock")).Size(16, 16).TextColor(k.iconMuted).Shrink(0)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, r.server).FontSize(13.5).FontWeight(600).TextColor(k.text).SingleLine().Ellipsis("…")
			user := r.user
			if user == "" {
				user = locales.NoUsername()
			}
			pass := locales.NoSavedPassword()
			if r.hasPass {
				pass = locales.PasswordSaved()
			}
			ui.Text(c, user+" · "+pass).FontSize(12).TextColor(k.textFaint).SingleLine().Ellipsis("…")
		})
		if ui.Button(c, locales.Edit()).Clicked() {
			a.editCredential(r)
		}
		if ui.Button(c, locales.Forget()).Clicked() {
			a.forgetAllCredentials(r.addr)
			comp := a.cfg.Computers[r.server]
			comp.Username = ""
			a.cfg.Computers[r.server] = comp
			a.saveConfig()
			a.credRows = nil
		}
	})
}

func profileName(s string) string {
	switch s {
	case "WAN":
		return locales.ProfileWAN()
	case "Mobile":
		return locales.ProfileMobile()
	}
	return locales.ProfileLAN()
}

func encodingLabel(s string) string {
	if s == "Auto" {
		return locales.EncodingAuto()
	}
	return s
}

func videoDecodingName(s string) string {
	switch s {
	case "Auto":
		return locales.EncodingAuto()
	case "Hardware":
		return locales.VideoDecodingHardware()
	case "Software":
		return locales.VideoDecodingSoftware()
	}
	return s
}

func scalingName(s string) string {
	switch s {
	case "Fit":
		return locales.ScalingFit()
	case "1:1":
		return locales.ScalingOneToOne()
	case "Zoom":
		return locales.ScalingZoom()
	}
	return s
}

// languages are the choices of the language setting: the system's, then
// the catalogs'.
var languages = []string{"", "en", "zh-Hans"}

// languageName is a language in itself, as language menus show them.
func languageName(tag string) string {
	if tag == "" {
		return locales.LanguageSystem()
	}
	return i18n.Autonym(tag)
}

// fpsText, kbpsText and gopText label a video setting's value; zero
// means the automatic choice.
func fpsText(v float64) string {
	if v < 1 {
		return locales.Unlimited()
	}
	return strconv.Itoa(int(v))
}

func kbpsText(v float64) string {
	if v < 1 {
		return locales.Auto()
	}
	return strconv.Itoa(int(v/100) * 100)
}

func gopText(v float64) string {
	if v < 1 {
		return locales.Auto()
	}
	return strconv.Itoa(int(v))
}

// themeName is an appearance choice in the language shown.
func themeName(s string) string {
	switch s {
	case "light":
		return locales.ThemeLight()
	case "dark":
		return locales.ThemeDark()
	default:
		return locales.ThemeSystem()
	}
}
