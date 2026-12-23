// Settings pages, sidebar navigation, controls, and credential rows.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo/i18n"
	s "github.com/egoist/mygo/style"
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
	a.autoUpdateLoaded = false
	if a.hd != nil {
		a.hd.portText = strconv.Itoa(a.cfg.HiddenDesktopPort)
	}
	if a.mh != nil {
		a.mh.portText = strconv.Itoa(a.cfg.MacHostPort)
		a.mh.adaptiveFPS = a.cfg.EffectiveMacHostAdaptiveFPS()
		a.mh.curtain = a.cfg.EffectiveMacHostCurtain()
	}
	if a.settingsPage == "" {
		a.settingsPage = "interface"
	}
	a.settingsSnap = cfgSnapshot(a.cfg)
	a.settingsOpen = true
}

// syncSettings applies every control's value to a.cfg and saves changes:
// discrete toggles/selects save immediately; continuous video sliders debounce
// (~250ms) and flush on close/discrete change.
func (a *app) syncSettings() {
	prev := a.settingsSnap
	a.cfg.Quality, a.cfg.Compress = int(a.quality), int(a.compress)
	if a.videoMode != a.videoMode0 {
		a.cfg.SetVideoMode(a.videoMode)
		a.videoMode0 = a.videoMode
	} else if a.cfg.HighPerformance != prev.HighPerformance || a.cfg.Encoding != prev.Encoding {
		a.videoMode = a.cfg.VideoMode()
		a.videoMode0 = a.videoMode
	}
	a.cfg.MaxFPS, a.cfg.MaxKbps = int(a.maxFPS), int(a.maxKbps/100)*100
	a.cfg.GOP = int(a.gop)
	a.cfg.Orientation = a.orient * 90
	if a.orient != a.orient0 {
		for _, t := range a.tabs {
			if t.sess != nil {
				t.sess.SetRotation(a.cfg.Orientation)
			}
		}
		a.orient0 = a.orient
	}
	if a.cfg.DynamicResolution != prev.DynamicResolution {
		for _, t := range a.tabs {
			if t.sess != nil {
				t.dyn.Forget()
				t.dynUrgent = true
			}
		}
	}
	if t := a.active; t != nil && t.sess != nil {
		if a.cfg.FullScreen != prev.FullScreen {
			t.dynUrgent = true
			a.fullScreen(a.cfg.FullScreen)
		}
		if a.cfg.ViewOnly && !prev.ViewOnly && a.sc != nil {
			a.sendKeys(a.sc.Reset())
		}
	}
	a.cfg.Zoom, a.cfg.ClipboardKiB = int(a.zoom), int(a.clipKiB)
	a.cfg.WheelLines = int(a.wheelLines)

	cur := cfgSnapshot(a.cfg)
	if cur == prev {
		return
	}
	a.settingsSnap = cur
	if withoutSliders(cur) != withoutSliders(prev) {
		a.saveConfig()
	} else {
		a.scheduleConfigSave()
	}
}

// closeSettings leaves Settings after flushing any debounced config edits.
func (a *app) closeSettings() {
	a.syncSettings()
	a.flushConfigSave()
	a.settingsOpen = false
}

// settingsView is the settings page, in place of the home: a sidebar of
// pages and the one chosen beside it, as GoRex's. The values of the
// controls hold as they are changed, and leaving applies them all.
func (a *app) settingsView() {
	k := colorsOf()
	size := ui.Current().Size()
	narrow := func() bool { return size.Get().Width < 640 }
	pages := a.settingsPages()
	a.page(k, func() {
		iconButton(k, "chevron-left", locales.Back(), 30, 18).Tooltip(locales.Back()).OnClick(a.on(a.closeSettings))
		ui.Icon(icon("settings")).Style(s.Width(18), s.Height(18), s.TextColor(k.textMuted), s.NoShrink(true))
		ui.Text(locales.Settings()).Style(s.FontSize(14), s.FontWeight(700), s.TextColor(k.text.Alpha(0.85)), s.SingleLine(true), s.Grow(1), s.MinWidth(0))
		// Escape leaves, after the overlays over the page take theirs.
		ui.Shortcut(0, ui.KeyEscape, a.on(a.closeSettings))
	}, func() {
		ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Gap(8), s.Padding(0, 8, 8, 8), s.Align(s.Stretch)).Children(func() {
			side := ui.Column().Style(s.NoShrink(true), s.Padding(8), s.Gap(2), s.Width(200), s.When(narrow, s.Width(52), s.Padding(6)))
			card(side, k).Children(func() {
				for _, p := range pages {
					a.sidebarItem(k, p, narrow)
				}
			})
			ui.ScrollView().Style(s.Grow(1), s.MinWidth(0), s.Padding(14, 18, 18, 18)).Children(func() {
				ui.Column().Style(s.Gap(10), s.MaxWidth(720)).Children(func() {
					keyed(a, func() string { return a.settingsPage }, func(id string) {
						for _, p := range pages {
							if p.id == id {
								ui.Text(p.title).Style(s.FontSize(17), s.FontWeight(700), s.TextColor(k.text), s.Padding(0, 0, 2, 4))
								p.build(k)
							}
						}
					})
				})
			})
		})
	})
}

// settingsPage is a page of the settings: its sidebar item and its rows.
type settingsPage struct {
	id, glyph, title string
	build            func(k *colors)
}

// sidebarItem is a keyboard-accessible page chip in the settings sidebar.
func (a *app) sidebarItem(k *colors, p settingsPage, narrow func() bool) {
	active := func() bool { return a.settingsPage == p.id }
	e := ui.ButtonBase().Key(p.id).Style(s.Direction(s.Horizontal), s.Height(34), s.Padding(0, 12, 0, 10), s.Gap(9), s.Align(s.Center), s.Justify(s.Start),
		s.Radius(17), s.Cursor(s.CursorPointer), buttonStates(k),
		s.When(narrow, s.Padding(0), s.Justify(s.Center)),
		a.when(active, s.Background(k.tabActive), s.Hover(s.Background(k.tabActive)), s.FocusVisible(s.Background(k.tabActive)), s.Pressed(s.Background(k.tabActive)),
			s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: k.shadow}, s.BoxShadow{Y: 2, Blur: 8, Color: k.shadow})),
		ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}})).
		Role(ui.RoleTab).AccessSelected(a.is(active)).Label(p.title).
		Tooltip(func() string {
			if narrow() {
				return p.title
			}
			return ""
		})
	e.OnClick(a.on(func() { a.settingsPage = p.id }))
	e.Children(func() {
		ui.Icon(icon(p.glyph)).Style(s.Width(16), s.Height(16), s.TextColor(k.iconMuted), s.NoShrink(true), a.when(active, s.TextColor(k.text)))
		ui.Show(func() bool { return !narrow() }, func() {
			ui.Text(p.title).Style(s.FontSize(13.5), s.FontWeight(500), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…"))
		})
	})
}

// settingRow lays out a setting on a card: its label and hint, and its
// control beside them.
func settingRow[H ui.StringValue](k *colors, label string, hint H, control func()) {
	settingRowState(k, label, hint, nil, control)
}

// settingRowState is settingRow, turned off while disabled, nil for never,
// says so.
func settingRowState[H ui.StringValue](k *colors, label string, hint H, disabled func() bool, control func()) {
	row := card(ui.Row().Style(s.Gap(16), s.Align(s.Center), s.Padding(11, 14)), k)
	if disabled != nil {
		row.Disabled(disabled)
	}
	row.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(label).Style(s.FontSize(13.5), s.FontWeight(600), s.TextColor(k.text))
			if !unset(hint) {
				ui.Text(hint).Style(s.FontSize(12), s.TextColor(k.textFaint), s.LineHeight(1.3))
			}
		})
		ui.Row().Style(s.Gap(8), s.Align(s.Center), s.NoShrink(true)).Children(control)
	})
}

// settingNote is a page's explanation on a card, above its rows.
func settingNote(k *colors, text string) {
	card(ui.Row().Style(s.Gap(10), s.Padding(11, 14), s.Align(s.Start)), k).Children(func() {
		ui.Icon(icon("info")).Style(s.Width(16), s.Height(16), s.TextColor(k.iconMuted), s.NoShrink(true))
		ui.Text(text).Style(s.FontSize(12.5), s.TextColor(k.textMuted), s.LineHeight(1.35), s.Grow(1), s.MinWidth(0))
	})
}

// settingAction is a setting that acts rather than holds a value: a card
// that runs act when clicked, its icon and label, then a chevron.
func settingAction(k *colors, glyph, label string, act func()) {
	row := hoverCard(ui.ButtonBase().Label(label).Style(s.Direction(s.Horizontal), s.Cursor(s.CursorPointer), s.Padding(11, 14), s.Gap(12), s.Align(s.Center)), k)
	row.Children(func() {
		ui.Icon(icon(glyph)).Style(s.Width(16), s.Height(16), s.TextColor(k.iconMuted), s.NoShrink(true))
		ui.Text(label).Style(s.FontSize(13.5), s.FontWeight(600), s.TextColor(k.text), s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"))
		ui.Icon(icon("chevron-right")).Style(s.Width(15), s.Height(15), s.TextColor(k.iconMuted), s.NoShrink(true))
	})
	row.OnClick(act)
}

// settingStackState lays out a setting whose control is too wide to sit
// beside its label, as a slider or a segmented control, below it; it is
// turned off while disabled, nil for never, says so.
func settingStackState[L ui.StringValue](k *colors, label L, hint string, disabled func() bool, control func()) {
	col := card(ui.Column().Style(s.Gap(8), s.Padding(11, 14)), k)
	if disabled != nil {
		col.Disabled(disabled)
	}
	col.Children(func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text(label).Style(s.FontSize(13.5), s.FontWeight(600), s.TextColor(k.text), s.Grow(1), s.MinWidth(0))
			if hint != "" {
				ui.Text(hint).Style(s.FontSize(11.5), s.TextColor(k.textFaint), s.SingleLine(true))
			}
		})
		control()
	})
}

// settingSwitch is a setting of a switch bound to v; a click anywhere on
// its card flips it. changed runs after the user flips it.
func (a *app) settingSwitch(k *colors, label, hint string, v *bool, changed func()) {
	on := bind(a, v)
	flipped := func() {
		*v = on.Peek()
		if changed != nil {
			changed()
		}
		a.bump()
	}
	row := card(ui.Row().Style(s.Gap(16), s.Align(s.Center), s.Padding(11, 14), s.Cursor(s.CursorPointer)), k)
	row.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(label).Style(s.FontSize(13.5), s.FontWeight(600), s.TextColor(k.text))
			if hint != "" {
				ui.Text(hint).Style(s.FontSize(12), s.TextColor(k.textFaint), s.LineHeight(1.3))
			}
		})
		ui.Switch(on, "").Label(label).OnChange(flipped)
	})
	row.OnClick(func() {
		on.Set(!on.Peek())
		flipped()
	})
}

// selectOf is ui.Select choosing one of values into *value, each shown as
// label says; changed runs after the user chooses another.
func selectOf[T comparable](a *app, value *T, values []T, label func(T) string, changed func()) ui.Element {
	labels := make([]string, len(values))
	for i, v := range values {
		labels[i] = label(v)
	}
	labelOf := func(v T) string {
		if i := slices.Index(values, v); i >= 0 {
			return labels[i]
		}
		return ""
	}
	shown := ui.NewSignal(labelOf(*value))
	ui.Watch(func() string {
		a.rev.Get()
		return labelOf(*value)
	}, func(v, _ string) { shown.Set(v) })
	ui.Watch(shown.Get, func(v, _ string) {
		i := slices.Index(labels, v)
		if i < 0 || values[i] == *value {
			return
		}
		*value = values[i]
		if changed != nil {
			changed()
		}
		a.bump()
	})
	size := ui.Current().Size()
	return ui.Select(shown, labels).Style(s.Width(func() float32 { return min(200, max(size.Get().Width-280, 120)) }))
}

// Outcome-first video presets mapped cleanly onto viewer.Config without extra
// persisted schema fields.
type videoPreset uint8

const (
	presetAuto videoPreset = iota
	presetCrisp
	presetSmooth
	presetLowData
	presetCustom
)

func detectVideoPreset(cfg viewer.Config) videoPreset {
	if !cfg.HighPerformance || cfg.Encoding != "Auto" {
		return presetCustom
	}
	switch {
	case cfg.Quality == 8 && cfg.Compress == 2 && cfg.MaxFPS == 0 && cfg.MaxKbps == 0 && cfg.GOP == 0:
		return presetAuto
	case cfg.Quality == 9 && cfg.Compress == 1 && cfg.MaxFPS == 0 && cfg.MaxKbps == 0 && cfg.GOP == 0:
		return presetCrisp
	case cfg.Quality == 6 && cfg.Compress == 4 && cfg.MaxFPS == 30 && cfg.MaxKbps == 15000 && cfg.GOP == 60:
		return presetSmooth
	case cfg.Quality == 4 && cfg.Compress == 6 && cfg.MaxFPS == 30 && cfg.MaxKbps == 8000 && cfg.GOP == 120:
		return presetLowData
	default:
		return presetCustom
	}
}

func (a *app) applyVideoPreset(p videoPreset) {
	switch p {
	case presetAuto:
		a.cfg.ApplyProfile("LAN")
	case presetCrisp:
		a.cfg.ApplyProfile("LAN")
		a.cfg.Quality, a.cfg.Compress = 9, 1
	case presetSmooth:
		a.cfg.ApplyProfile("WAN")
	case presetLowData:
		a.cfg.ApplyProfile("Mobile")
	default:
		return
	}
	a.quality, a.compress = float64(a.cfg.Quality), float64(a.cfg.Compress)
	a.maxFPS, a.maxKbps, a.gop = float64(a.cfg.MaxFPS), float64(a.cfg.MaxKbps), float64(a.cfg.GOP)
	a.videoMode, a.videoMode0 = a.cfg.VideoMode(), a.cfg.VideoMode()
	a.saveConfig()
}

func videoPresetLabel(p videoPreset) string {
	switch p {
	case presetAuto:
		return locales.PresetAutomatic()
	case presetCrisp:
		return locales.PresetCrisperText()
	case presetSmooth:
		return locales.PresetSmoother()
	case presetLowData:
		return locales.PresetLowData()
	default:
		return locales.ProfileCustom()
	}
}

func videoModeName(mode int) string {
	switch mode {
	case 0:
		return locales.ModeWebRTC()
	case 1:
		return locales.ModeDirect()
	default:
		return locales.ModeLegacy()
	}
}

func presetOptionCard(k *colors, title, desc string, selected func() bool, onSelect func()) {
	accent := toneOf(toneAccent)
	el := ui.ButtonBase().Label(title).Style(s.Direction(s.Horizontal), s.Grow(1), s.MinWidth(0), s.Padding(9, 11), s.Radius(10), s.Gap(9),
		s.Align(s.Start), s.Justify(s.Start), s.Cursor(s.CursorPointer),
		s.Background(k.hover.Alpha(0.35)), s.BorderWidth(1), s.BorderColor(k.panelBorder), buttonStates(k),
		s.When(selected, s.Background(accent.bg), s.BorderColor(accent.border), s.Hover(s.Background(accent.bg)), s.FocusVisible(s.Background(accent.bg)), s.Pressed(s.Background(accent.bg))),
		colorsTo(140, false))
	el.Children(func() {
		ui.Box().Style(s.Width(16), s.Height(16), s.Radius(8), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true), s.Margin(2, 0, 0, 0),
			s.BorderWidth(1.5), s.BorderColor(k.panelBorder), s.When(selected, s.Background(k.accent), s.BorderColor(k.accent))).
			Children(func() {
				ui.Show(selected, func() {
					ui.Icon(icon("check")).Style(s.Width(10), s.Height(10), s.TextColor(s.Hex("#ffffff")))
				})
			})
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(title).Style(s.FontSize(13), s.FontWeight(600), s.TextColor(k.text))
			ui.Text(desc).Style(s.FontSize(11.5), s.TextColor(k.textMuted), s.LineHeight(1.28))
		})
	})
	el.OnClick(onSelect)
}

// settingsPages are the settings: one page per category, one card per
// setting.
func (a *app) settingsPages() []settingsPage {
	liveSession := func() bool { return a.active != nil && a.active.sess != nil }
	interfacePage := settingsPage{"interface", "sliders-horizontal", locales.Interface(), func(k *colors) {
		settingsSummaryCard("sliders-horizontal", locales.SummaryInterfaceTitle(),
			a.str(func() string {
				return locales.SummaryInterfaceDetail(themeName(a.cfg.Theme), scalingName(a.cfg.Scaling))
			}), false)
		settingRow(k, locales.Appearance(), locales.AppliesImmediately(), func() {
			selectOf(a, &a.cfg.Theme, []string{"", "light", "dark"}, themeName, func() {
				setThemeSource(a.cfg.Theme)
				a.saveConfig()
			})
		})
		settingRow(k, locales.Language(), locales.AppliesImmediately(), func() {
			selectOf(a, &a.cfg.Language, languages, languageName, func() {
				a.saveConfig()
				if a.setLocale != nil {
					a.setLocale(a.cfg.Language)
				}
			})
		})
		scalingHint := a.str(func() string {
			if a.cfg.DynamicResolution {
				return locales.DynamicResolutionScalingNote()
			}
			return locales.AppliesImmediately()
		})
		settingRow(k, locales.Scaling(), scalingHint, func() {
			selectOf(a, &a.cfg.Scaling, viewer.Scalings, scalingName, nil)
		})
		settingRowState(k, locales.ZoomPercent(), locales.AppliesImmediately(), a.is(func() bool { return a.cfg.Scaling != "Zoom" }), func() {
			ui.NumberInput(bind(a, &a.zoom), 50, 200, 10).Label(locales.ZoomPercent())
		})
	}}
	videoPage := settingsPage{"video", "monitor-play", locales.Video(), func(k *colors) {
		activePreset := func() videoPreset { return detectVideoPreset(a.cfg) }
		custom := a.is(func() bool { return activePreset() == presetCustom })
		settingsSummaryCard("monitor-play", locales.SummaryVideoTitle(),
			a.str(func() string {
				return locales.SummaryVideoDetail(videoPresetLabel(activePreset()), videoModeName(a.videoMode))
			}), liveSession())
		card(ui.Column().Style(s.Gap(8), s.Padding(11, 14)), k).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(locales.Profile()).Style(s.FontSize(13.5), s.FontWeight(600), s.TextColor(k.text), s.Grow(1), s.MinWidth(0))
				ui.Show(custom, func() {
					pillBadge("", locales.ProfileCustom(), toneAccent)
				})
				ui.Text(locales.AppliesNextConnection()).Style(s.FontSize(11.5), s.TextColor(k.textFaint), s.SingleLine(true))
			})
			presets := []struct {
				id          videoPreset
				title, desc string
			}{
				{presetAuto, locales.PresetAutomatic(), locales.PresetAutomaticDesc()},
				{presetCrisp, locales.PresetCrisperText(), locales.PresetCrisperTextDesc()},
				{presetSmooth, locales.PresetSmoother(), locales.PresetSmootherDesc()},
				{presetLowData, locales.PresetLowData(), locales.PresetLowDataDesc()},
			}
			option := func(i int) {
				pr := presets[i]
				presetOptionCard(k, pr.title, pr.desc, a.is(func() bool { return activePreset() == pr.id }), a.on(func() {
					a.applyVideoPreset(pr.id)
				}))
			}
			size := ui.Current().Size()
			ui.DynamicOn(func() bool { return size.Get().Width < 640 }, func(narrow bool) {
				if narrow {
					for i := range presets {
						option(i)
					}
					return
				}
				for i := 0; i < len(presets); i += 2 {
					ui.Row().Key(i).Style(s.Gap(8), s.Align(s.Stretch)).Children(func() {
						for j := i; j < min(i+2, len(presets)); j++ {
							option(j)
						}
					})
				}
			})
			ui.Show(custom, func() {
				ui.Text(locales.PresetCustomDesc()).Style(s.FontSize(12), s.TextColor(k.textMuted), s.Padding(2, 2, 0, 2))
			})
		})
		settingStackState(k, locales.VideoMode(), locales.AppliesNextConnection(), nil, func() {
			ui.Segmented(bind(a, &a.videoMode), locales.ModeWebRTC(), locales.ModeDirect(), locales.ModeLegacy()).Label(locales.VideoMode())
			a.show(func() bool { return a.videoMode == 2 }, func() {
				ui.Text(locales.LegacyBandwidthWarning()).Style(s.FontSize(12.5), s.TextColor(k.warn))
			})
		})
		settingStackState(k, locales.Orientation(), locales.AppliesImmediately(), nil, func() {
			ui.Segmented(bind(a, &a.orient), locales.Default(), "90°", "180°", "270°").Label(locales.Orientation())
		})
		legacyJPEG := a.is(func() bool { return a.videoMode == 2 })
		directH264 := a.is(func() bool { return a.videoMode == 1 })
		notHP := a.is(func() bool { return a.videoMode != 0 })
		card(ui.Column().Style(s.Gap(6), s.Padding(11, 14)), k).Children(func() {
			ui.Collapsible(locales.Advanced(), bind(a, &a.videoAdvanced), func() {
				ui.Column().Style(s.Gap(10), s.Padding(6, 0, 2, 0)).Children(func() {
					settingRow(k, locales.PreferredEncoding(), locales.AppliesNextConnection(), func() {
						selectOf(a, &a.cfg.Encoding, viewer.Encodings(), encodingLabel, nil)
					})
					settingStackState(k, a.str(func() string { return locales.JpegQuality() + ": " + strconv.Itoa(int(a.quality)*10) + " %" }),
						locales.AppliesNextConnection(), directH264, func() {
							ui.StepSlider(bind(a, &a.quality), 0, 9, 1).Label(locales.JpegQuality())
						})
					settingRow(k, locales.CompressionLevel(), locales.AppliesNextConnection(), func() {
						ui.NumberInput(bind(a, &a.compress), 0, 9, 1).Label(locales.CompressionLevel())
					})
					settingStackState(k, a.str(func() string { return locales.MaxFPS() + ": " + fpsText(a.maxFPS) }),
						locales.AppliesNextConnection(), legacyJPEG, func() {
							ui.StepSlider(bind(a, &a.maxFPS), 0, 60, 1).Label(locales.MaxFPS())
						})
					settingStackState(k, a.str(func() string { return locales.H264Kbps() + ": " + kbpsText(a.maxKbps) }),
						locales.AppliesNextConnection(), legacyJPEG, func() {
							ui.StepSlider(bind(a, &a.maxKbps), 0, 60000, 500).Label(locales.H264Kbps())
						})
					settingStackState(k, a.str(func() string { return locales.H264GOP() + ": " + gopText(a.gop) }),
						locales.AppliesNextConnection(), legacyJPEG, func() {
							ui.StepSlider(bind(a, &a.gop), 0, 300, 1).Label(locales.H264GOP())
						})
					settingRowState(k, locales.VideoDecoding(), locales.AppliesNextConnection(), legacyJPEG, func() {
						selectOf(a, &a.cfg.VideoDecoding, viewer.VideoDecodings, videoDecodingName, nil)
					})
					settingRowState(k, locales.ArdCodec(), locales.AppliesNextConnection(), notHP, func() {
						selectOf(a, &a.cfg.ARDCodec, viewer.ARDCodecs, ardCodecName, nil)
					})
					settingRow(k, locales.CompanionMode(), locales.AppliesNextConnection(), func() {
						selectOf(a, &a.cfg.CompanionMode, viewer.CompanionModes, companionModeName, nil).Label(locales.CompanionMode())
					})
					settingRow(k, locales.CompanionMaxFPS(), locales.AppliesNextConnection(), func() {
						selectOf(a, &a.cfg.CompanionFPS, viewer.CompanionFPSOptions, companionFPSName, nil).Label(locales.CompanionMaxFPS())
					})
				})
			})
			a.show(func() bool { return !a.videoAdvanced }, func() {
				ui.Text(locales.AdvancedVideoHint()).Style(s.FontSize(12), s.TextColor(k.textFaint), s.Padding(0, 0, 0, 22))
			})
		})
	}}
	clipboardPage := settingsPage{"clipboard", "clipboard", locales.Clipboard(), func(k *colors) {
		settingRow(k, locales.ClipboardLimit(), locales.AppliesNextConnection(), func() {
			ui.NumberInput(bind(a, &a.clipKiB), 1, 64*1024, 64).Label(locales.ClipboardLimit())
		})
		a.settingSwitch(k, locales.AcceptClipboard(), locales.AppliesImmediately(), &a.cfg.AcceptClipboard, nil)
		a.settingSwitch(k, locales.SendClipboard(), locales.AppliesImmediately(), &a.cfg.SendClipboard, nil)
	}}
	inputPage := settingsPage{"input", "keyboard", locales.Input(), func(k *colors) {
		a.settingSwitch(k, locales.ViewOnly(), locales.AppliesImmediately(), &a.cfg.ViewOnly, nil)
		a.settingSwitch(k, locales.EmulateMiddleButton(), locales.AppliesNextConnection(), &a.cfg.EmulateMiddleButton, nil)
		settingRow(k, locales.WheelLines(), locales.AppliesImmediately(), func() {
			ui.NumberInput(bind(a, &a.wheelLines), 0, 15, 1).Label(locales.WheelLines())
		})
	}}
	connectionPage := settingsPage{"connection", "plug", locales.Connection(), func(k *colors) {
		settingsSummaryCard("plug", locales.SummaryConnectionTitle(), a.str(func() string {
			rcText := locales.SummaryReconnectOff()
			if a.cfg.Reconnect {
				rcText = locales.SummaryReconnectOn()
			}
			secText := locales.SummarySecurityStandard()
			if a.cfg.SecureOnly {
				secText = locales.SummarySecurityStrict()
			}
			return locales.SummaryConnectionDetail(rcText, secText)
		}), liveSession())
		a.settingSwitch(k, locales.Shared(), locales.AppliesNextConnection(), &a.cfg.Shared, nil)
		a.settingSwitch(k, locales.Reconnect(), locales.AppliesImmediately(), &a.cfg.Reconnect, nil)
		a.settingSwitch(k, locales.HighPerformance(), locales.AppliesNextConnection(), &a.cfg.HighPerformance, nil)
		a.settingSwitch(k, locales.SecureOnly(), locales.AppliesNextConnection(), &a.cfg.SecureOnly, nil)
	}}
	credentialsPage := settingsPage{"credentials", "lock", locales.Credentials(), a.credentialsView}
	windowPage := settingsPage{"window", "app-window", locales.Window(), func(k *colors) {
		a.settingSwitch(k, locales.FullScreen(), locales.AppliesImmediately(), &a.cfg.FullScreen, nil)
		a.settingSwitch(k, locales.DynamicResolution(), locales.AppliesImmediately(), &a.cfg.DynamicResolution, nil)
		if a.displays != nil {
			if ds := a.displays(); len(ds) > 1 {
				settingRow(k, locales.FullScreenOn(), locales.AppliesNextConnection(), func() {
					selectOf(a, &a.cfg.FullScreenDisplay, append([]string{""}, ds...), func(d string) string {
						if d == "" {
							return locales.DisplayCurrent()
						}
						return d
					}, nil)
				})
			}
		}
	}}
	agentPage := settingsPage{"agent", "bot", locales.AgentMCP(), func(k *colors) {
		a.settingSwitch(k, locales.AllowMCP(), locales.McpHelp(), &a.cfg.MCPEnabled, a.saveConfig)
	}}
	updatesPage := settingsPage{"updates", "refresh-cw", locales.Updates(), a.updatesView}
	tigerPage := settingsPage{"tigervnc", "file-input", locales.TigerVNC(), func(k *colors) {
		settingNote(k, locales.TigerHelp())
		if a.importFile != nil {
			settingAction(k, "file-input", locales.ImportTiger(), a.on(func() {
				a.closeSettings()
				a.importFile()
			}))
		}
		if a.exportFile != nil {
			settingAction(k, "file-output", locales.ExportTiger(), a.on(func() {
				a.closeSettings()
				a.exportFile()
			}))
		}
	}}
	pages := []settingsPage{interfacePage, videoPage, clipboardPage, inputPage, connectionPage, credentialsPage, windowPage}
	if a.hd != nil && a.hd.supported {
		pages = append(pages, settingsPage{"hidden", "monitor-play", locales.HiddenDesktop(), a.hiddenDesktopView})
	}
	if a.mh != nil && a.mh.supported {
		pages = append(pages, settingsPage{"machost", "monitor-play", locales.MacHost(), a.macHostView})
	}
	return append(pages, agentPage, updatesPage, tigerPage)
}

// credentialsView is the settings page of the accounts kept for servers:
// one row per saved computer, with its account name and whether the system
// credential store has its password.
func (a *app) credentialsView(k *colors) {
	settingNote(k, locales.CredentialsHelp())
	a.settingSwitch(k, locales.RememberPassword(), "", &a.cfg.Remember, a.applyRemember)
	// The rows are read from the store as the page opens and after an edit.
	ui.Watch(a.is(func() bool { return a.credRows == nil }), func(none, _ bool) {
		if none {
			a.refreshCreds()
			a.bump()
		}
	})
	ui.For(func() []credRow {
		a.rev.Get()
		return a.credRows
	}, func(r credRow) credRow { return r }, func(r credRow) {
		a.credentialRow(k, r)
	})
}

// credentialRow is one server on the credentials page.
func (a *app) credentialRow(k *colors, r credRow) {
	card(ui.Row().Style(s.Gap(12), s.Align(s.Center), s.Padding(11, 14)), k).Children(func() {
		ui.Icon(icon("lock")).Style(s.Width(16), s.Height(16), s.TextColor(k.iconMuted), s.NoShrink(true))
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(r.server).Style(s.FontSize(13.5), s.FontWeight(600), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…"))
			user := r.user
			if user == "" {
				user = locales.NoUsername()
			}
			pass := locales.NoSavedPassword()
			if r.hasPass {
				pass = locales.PasswordSaved()
			}
			ui.Text(user+" · "+pass).Style(s.FontSize(12), s.TextColor(k.textFaint), s.SingleLine(true), s.Ellipsis("…"))
		})
		ui.Button(locales.Edit()).OnClick(a.on(func() { a.editCredential(r) }))
		ui.Button(locales.Forget()).OnClick(a.on(func() {
			a.forgetAllCredentials(r.addr)
			if t, err := viewer.ParseURL(r.server); err == nil && t.Scheme != viewer.SchemeCompanion && t.Scheme != viewer.SchemeRDP {
				a.forgetCredential(net.JoinHostPort(t.Host, strconv.Itoa(a.cfg.EffectiveCompanionPort())), credCompanion)
			}
			comp := a.cfg.Computers[r.server]
			comp.Username = ""
			a.cfg.Computers[r.server] = comp
			a.saveConfig()
			a.credRows = nil
		}))
	})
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

func ardCodecName(s string) string {
	switch s {
	case "hevc":
		return locales.ArdCodecHEVC()
	case "h264":
		return locales.ArdCodecH264()
	default:
		return locales.ArdCodecAuto()
	}
}

func companionModeName(s string) string {
	switch viewer.NormalizeCompanionMode(s) {
	case "off":
		return locales.CompanionModeOff()
	case "only":
		return locales.CompanionModeOnly()
	default:
		return locales.CompanionModeAuto()
	}
}

func companionFPSName(fps int) string {
	if fps <= 60 {
		return locales.CompanionFPS60()
	}
	return locales.CompanionFPS120()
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
