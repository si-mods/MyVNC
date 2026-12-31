// Settings pages, sidebar navigation, controls, and credential rows.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

// openSettings shows the Settings window, or brings it to the front.
func (a *app) openSettings() {
	if !a.settingsOpen {
		if a.settingsPage == "" {
			a.settingsPage = "interface"
		}
		a.autoUpdateLoaded = false
		for _, f := range a.portFields() {
			f.reset()
		}
		if a.mh != nil {
			a.mh.adaptiveFPS = a.cfg.EffectiveMacHostAdaptiveFPS()
			a.mh.curtain = a.cfg.EffectiveMacHostCurtain()
		}
		a.loadSettings()
		a.settingsOpen = true
	}
	a.inSettings = true
	if a.showSettings != nil {
		a.showSettings()
	}
}

// loadSettings gives the controls that keep values of their own a.cfg's, as
// Settings open or the config changes under them.
func (a *app) loadSettings() {
	a.quality, a.compress = float64(a.cfg.Quality), float64(a.cfg.Compress)
	a.maxFPS, a.maxKbps, a.gop = float64(a.cfg.MaxFPS), float64(a.cfg.MaxKbps), float64(a.cfg.GOP)
	a.videoMode, a.videoMode0 = a.cfg.VideoMode(), a.cfg.VideoMode()
	a.orient, a.orient0 = a.cfg.Orientation/90, a.cfg.Orientation/90
	a.zoom, a.clipKiB = float64(a.cfg.Zoom), float64(a.cfg.ClipboardKiB)
	a.wheelLines = float64(a.cfg.WheelLines)
	a.settingsSnap = cfgSnapshot(a.cfg)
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

// closeSettings closes the Settings window after flushing any debounced
// config edits. A port typed but not applied is kept too, when it is one.
func (a *app) closeSettings() {
	if !a.settingsOpen {
		return
	}
	for _, f := range a.portFields() {
		if _, ok := parsePort(f.text); ok {
			f.apply()
		}
	}
	a.syncSettings()
	a.flushConfigSave()
	a.settingsOpen, a.inSettings = false, false
	a.settingsForget, a.credOpen, a.credPass = forgetQuestion{}, false, ""
	if a.hideSettings != nil {
		a.hideSettings()
	}
}

// toMain brings the main window to the front, for what Settings start there.
func (a *app) toMain() {
	a.inSettings = false
	if a.focusMain != nil {
		a.focusMain()
	}
}

// settingsView is what the Settings window shows: a sidebar of
// pages and the one chosen beside it. The values of the
// controls hold as they are changed, and leaving applies them all.
func (a *app) settingsView() {
	k := colorsOf()
	size := ui.Current().Size()
	// Larger text takes the sidebar's titles away sooner.
	least := scaled(640)
	narrow := func() bool { return size.Get().Width < least() }
	pages := a.settingsPages()
	a.pageOf(a.settingsWin, k, func() {
		contentIcon("settings", 18, nil)
		ui.Text(locales.Settings()).Style(s.FontSize(scaled(14)), s.FontWeight(700), s.TextColor(k.text.Alpha(0.85)), s.SingleLine(true), s.Grow(1), s.MinWidth(0))
		// Escape closes them, after the overlays over the page take theirs.
		ui.Shortcut(0, ui.KeyEscape, a.on(a.closeSettings))
	}, func() {
		ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Gap(8), s.Padding(0, 8, 8, 8), s.Align(s.Stretch)).Children(func() {
			pageOf := func() int {
				return slices.IndexFunc(pages, func(p settingsPage) bool { return p.id == a.settingsPage })
			}
			chosen := ui.NewSignal(pageOf())
			ui.Watch(func() int { a.rev.Get(); return pageOf() }, func(i, _ int) { chosen.Set(i) })
			ui.Watch(chosen.Get, func(i, _ int) {
				if i != pageOf() {
					a.settingsPage = pages[i].id
					a.bump()
				}
			})
			side := ui.TabsBase(chosen)
			card(side.List.Label(locales.Settings()), k).Style(s.Direction(s.Vertical), s.Align(s.Stretch), s.Padding(sidebarPad), s.Gap(sidebarGap), s.Width(scaled(200)),
				s.When(narrow, s.Width(52))).Children(func() {
				var sizes []ui.Reader[ui.Size]
				made := ui.NewSignal(false) // the items below
				top := func(i int) float32 {
					y := float32(sidebarPad)
					for j := range i {
						y += sizes[j].Get().Height + sidebarGap
						if pages[j].group != pages[j+1].group {
							y += sidebarGroupGap + sidebarGap
						}
					}
					return y
				}
				// The mark of the page chosen, under the items, slides from one to
				// the next. It waits for the items' places, not to come from the top.
				ui.Show(func() bool { return made.Get() && sizes[0].Get().Height > 0 && chosen.Get() >= 0 }, func() {
					ui.Box().Style(s.Position(s.Absolute), s.Left(sidebarPad), s.Right(sidebarPad), s.Radius(radiusControl), s.Background(k.tabActive),
						s.Top(func() float32 { return top(chosen.Get()) }), s.Height(func() float32 { return sizes[chosen.Get()].Get().Height }),
						s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: k.shadow}, s.BoxShadow{Y: 2, Blur: 8, Color: k.shadow}),
						ui.Animate(&ui.Transition{Position: true, Animation: ui.Animation{Duration: moveTime, Ease: easeMove}})).
						PassThrough(true)
				})
				for i, p := range pages {
					if i > 0 && p.group != pages[i-1].group {
						ui.Box().Style(s.Height(sidebarGroupGap), s.NoShrink(true))
					}
					item := side.Tab()
					sizes = append(sizes, item.Size())
					a.sidebarItem(k, item, p, narrow)
				}
				made.Set(true)
			})
			// Each page scrolls by itself, and so opens at its top.
			keyed(a, pageOf, func(i int) {
				if i < 0 {
					return
				}
				ui.ScrollView().Style(s.Grow(1), s.MinWidth(0), s.Padding(14, 16, 16, 16)).Children(func() {
					ui.Column().Style(s.Gap(16)).Children(func() {
						ui.Text(pages[i].title).Style(s.FontSize(scaled(17)), s.FontWeight(700), s.TextColor(k.text), s.Padding(0, 4))
						pages[i].build(k)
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
	group            int // the sidebar has a gap where it changes
}

// The sidebar's padding, and the gaps between its items and its groups.
const sidebarPad, sidebarGap, sidebarGroupGap = 8, 2, 10

// sidebarItem makes e, a tab of the settings sidebar, the one of page p.
func (a *app) sidebarItem(k *colors, e ui.Element, p settingsPage, narrow func() bool) {
	active := func() bool { return a.settingsPage == p.id }
	e.Key(p.id).Style(s.Direction(s.Horizontal), s.MinHeight(34), s.Padding(0, 12, 0, 10), s.Gap(9), s.Align(s.Center), s.Justify(s.Start),
		s.Radius(radiusControl), s.Cursor(s.CursorPointer), buttonStates(k),
		s.When(narrow, s.Padding(0), s.Justify(s.Center)),
		// The mark under it is its look.
		a.when(active, s.Hover(s.Background(s.Transparent)), s.FocusVisible(s.Background(s.Transparent)), s.Pressed(s.Background(s.Transparent))),
		colorsAnim()).
		AccessSelected(a.is(active)).Label(p.title).
		Tooltip(func() string {
			if narrow() {
				return p.title
			}
			return ""
		})
	if active() {
		e.AutoFocus() // the page opens: the keyboard starts at its item
	}
	hover := hoverOf(e)
	e.Children(func() {
		contentIcon(p.glyph, 16, hover)
		ui.Show(func() bool { return !narrow() }, func() {
			ui.Text(p.title).Style(s.FontSize(scaled(13.5)), s.FontWeight(500), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…"))
		})
	})
}

// The padding of a setting in its group.
const rowPadX, rowPadY = 16, 12

// settingGroup is a card of settings that belong together, a hairline
// between them. note, below it, says once what holds for all of them, as
// when they apply; "" for nothing.
func settingGroup(k *colors, note string, fn func()) {
	ui.Column().Style(s.Gap(6)).Children(func() {
		card(ui.Column(), k).Children(func() {
			ui.Column().Style(s.Overflow(s.Clip), s.Radius(radiusCard-1)).Children(func() {
				// Every row has its line at its top. The first one's is out of
				// the card, whichever row is the first.
				ui.Column().Style(s.Margin(-1, 0, 0, 0)).Children(fn)
			})
		})
		if note != "" {
			ui.Text(note).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.Padding(0, rowPadX))
		}
	})
}

// groupRow makes e a row of a settingGroup: its padding, and the line that
// parts it from the row above.
func groupRow(e ui.Element, k *colors) ui.Element {
	return e.Style(s.Padding(rowPadY, rowPadX), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(ui.Rect{X: r.X + rowPadX, Y: r.Y, W: r.W - rowPadX, H: 1}, k.panelBorder, 0)
	})
}

// settingRow lays out a setting of a group: its label and hint, and its
// control beside them.
func settingRow[H ui.StringValue](k *colors, label string, hint H, control func()) {
	settingRowState(k, label, hint, nil, control)
}

// labelMinW is the least width of a setting's label beside its control: a
// row with less room puts the control on a line of its own.
const labelMinW = 180

// settingRowState is settingRow, turned off while disabled, nil for never,
// says so; hintStyle adds to the hint's look.
func settingRowState[H ui.StringValue](k *colors, label string, hint H, disabled func() bool, control func(), hintStyle ...s.Attr) {
	row := groupRow(ui.Row().Style(s.Wrap(true), s.GapX(16), s.GapY(8), s.Align(s.Center)), k)
	if disabled != nil {
		row.Disabled(disabled)
	}
	row.Children(func() {
		ui.Column().Style(s.Width(0), s.Grow(1), s.MinWidth(labelMinW), s.Gap(2)).Children(func() {
			ui.Text(label).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text))
			if !unset(hint) {
				ui.Text(hint).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.LineHeight(1.3)).Style(hintStyle...)
			}
		})
		ui.Row().Style(s.Wrap(true), s.Gap(8), s.Align(s.Center), s.NoShrink(true), s.MaxWidth(s.Percent(100))).Children(control)
	})
}

// settingNote is a page's explanation, under its title.
func settingNote(k *colors, text string) {
	ui.Text(text).Style(s.FontSize(scaled(12.5)), s.TextColor(k.textMuted), s.LineHeight(1.35), s.Padding(0, 4), s.Margin(-8, 0, 0, 0))
}

// settingAction is a setting that acts rather than holds a value: a row
// that runs act when clicked, its icon and label, then a chevron.
func settingAction(k *colors, glyph, label string, act func()) {
	row := groupRow(ui.ButtonBase().Label(label).Style(s.Direction(s.Horizontal), s.Cursor(s.CursorPointer), s.Gap(12), s.Align(s.Center), buttonStates(k), colorsAnim()), k)
	hover := hoverOf(row)
	row.Children(func() {
		contentIcon(glyph, 16, hover)
		ui.Text(label).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text), s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"))
		ui.Icon(icon("chevron-right")).Style(s.Width(15), s.Height(15), s.TextColor(k.iconMuted), s.NoShrink(true))
	})
	row.OnClick(act)
}

// settingDisclosure is a row that shows the settings fn makes below it, as
// rows of the same group, while *open.
func (a *app) settingDisclosure(k *colors, label, hint string, open *bool, fn func()) {
	shown := bind(a, open)
	co := ui.CollapsibleBase(shown)
	groupRow(co.Trigger.Label(label).Style(s.Direction(s.Horizontal), s.Gap(12), s.Align(s.Center), s.Cursor(s.CursorPointer), buttonStates(k), colorsAnim()), k).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(label).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text))
			ui.Text(hint).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.LineHeight(1.3))
		})
		ui.Icon(icon("chevron-right")).Style(s.Width(15), s.Height(15), s.TextColor(k.iconMuted), s.NoShrink(true),
			s.When(shown.Get, s.Rotate(90)), ui.Animate(&ui.Transition{Pose: true, Animation: ui.Animation{Duration: moveTime, Ease: easeEnter}}))
	})
	co.Panel(func(panel ui.Element) {
		panel.Style(ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: moveTime, Ease: easeEnter}, ExitDuration: smallIn}),
			s.Enter(s.Collapse(true)), s.Exit(s.Collapse(true)))
		fn()
	})
}

// settingStackState lays out a setting whose control is too wide to sit
// beside its label, as a slider or a segmented control, below it; it is
// turned off while disabled, nil for never, says so.
func settingStackState[L ui.StringValue](k *colors, label L, hint string, disabled func() bool, control func()) {
	col := groupRow(ui.Column().Style(s.Gap(8)), k)
	if disabled != nil {
		col.Disabled(disabled)
	}
	col.Children(func() {
		// The hint goes below the label where both do not fit on a line.
		ui.Row().Style(s.Wrap(true), s.GapX(8), s.GapY(2), s.Align(s.Center)).Children(func() {
			ui.Text(label).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text), s.Grow(1), s.MinWidth(labelMinW))
			if hint != "" {
				ui.Text(hint).Style(s.FontSize(scaled(11.5)), s.TextColor(k.textFaint), s.MinWidth(0))
			}
		})
		control()
	})
}

// settingSwitch is a setting of a switch bound to v; a click anywhere on
// its row flips it. changed runs after the user flips it, and may set v
// back, which the switch then shows.
func (a *app) settingSwitch(k *colors, label, hint string, v *bool, changed func()) {
	a.settingSwitchOf(k, label, func() string { return hint }, v, changed)
}

// settingSwitchOf is settingSwitch with a hint that follows the app's state.
func (a *app) settingSwitchOf(k *colors, label string, hint func() string, v *bool, changed func()) {
	on := bind(a, v)
	flipped := func() {
		*v = on.Peek()
		if changed != nil {
			changed()
			on.Set(*v)
		}
		a.bump()
	}
	row := groupRow(ui.Row().Style(s.Gap(16), s.Align(s.Center), s.Cursor(s.CursorPointer)), k)
	row.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(label).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text))
			ui.Show(func() bool { return hint() != "" }, func() {
				ui.Text(hint).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.LineHeight(1.3))
			})
		})
		ui.Switch(on, "").Label(label).OnChange(flipped)
	})
	row.OnClick(func() {
		on.Set(!on.Peek())
		flipped()
	})
}

// parsePort reads a port a user typed, from 1024 to 65535.
func parsePort(text string) (int, bool) {
	p, err := strconv.Atoi(strings.TrimSpace(text))
	return p, err == nil && p >= 1024 && p <= 65535
}

// portField is the port a service of this computer listens on, as typed.
type portField struct {
	text    string // what the field holds
	refused string // the text Apply refused, "" for none
	setting *int
}

// portFields are the port fields of the settings.
func (a *app) portFields() (fs []*portField) {
	if a.hd != nil && a.hd.supported {
		fs = append(fs, &a.hd.portIn)
	}
	if a.mh != nil && a.mh.supported {
		fs = append(fs, &a.mh.portIn)
	}
	return fs
}

func (f *portField) reset() { f.text, f.refused = strconv.Itoa(*f.setting), "" }

func (f *portField) changed() bool { return f.text != strconv.Itoa(*f.setting) }

// apply takes the port typed, or keeps the text and marks it refused.
func (f *portField) apply() {
	p, ok := parsePort(f.text)
	if !ok {
		f.refused = f.text
		return
	}
	*f.setting = p
	f.reset()
}

// portRow is the setting of f: a port typed there holds once applied, as
// one half typed would be another port, and Escape puts the saved one back
// before it leaves the settings.
func (a *app) portRow(k *colors, label, hint string, f *portField) {
	c := ui.Current()
	refused := a.is(func() bool { return f.refused != "" && f.refused == f.text })
	apply := a.on(func() {
		if f.apply(); f.refused != "" {
			c.Announce(locales.PortRange())
		}
		a.saveConfig()
	})
	settingRowState(k, label, a.str(func() string {
		if refused() {
			return locales.PortRange()
		}
		return hint
	}), nil, func() {
		ui.TextInput(bind(a, &f.text)).
			OnSubmit(apply).
			OnTextKey(func(key ui.TextKey) bool {
				if key.Key != ui.KeyEscape || !f.changed() {
					return false
				}
				f.reset()
				a.bump()
				return true
			}).
			Label(label).
			Invalid(refused).
			Style(s.Width(96))
		ui.Button(locales.Apply()).OnClick(apply).Disabled(a.is(func() bool { return !f.changed() }))
	}, s.When(refused, s.TextColor(k.danger)))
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
	size, width := ui.Current().Size(), scaled(200)
	return ui.Select(shown, labels).Style(s.Width(func() float32 { return min(width(), max(size.Get().Width-280, 120)) }))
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

// presetOptionCard is a radio button of a ui.RadioGroup choosing value into
// chosen.
func presetOptionCard(k *colors, title, desc string, chosen *ui.Signal[videoPreset], value videoPreset) {
	accent := toneOf(toneAccent)
	selected := func() bool { return chosen.Get() == value }
	el := ui.RadioBase(chosen, value).Label(title).Style(s.Direction(s.Horizontal), s.Grow(1), s.MinWidth(0), s.Padding(8, 12), s.Radius(radiusControl), s.Gap(9),
		s.Align(s.Start), s.Justify(s.Start), s.Cursor(s.CursorPointer),
		s.Background(k.hover.Alpha(0.35)), s.BorderWidth(1), s.BorderColor(k.panelBorder), buttonStates(k),
		s.When(selected, s.Background(accent.bg), s.BorderColor(accent.border), s.Hover(s.Background(accent.bg)), s.FocusVisible(s.Background(accent.bg)), s.Pressed(s.Background(accent.bg))),
		colorsAnim())
	el.Children(func() {
		ui.Box().Style(s.Width(16), s.Height(16), s.Radius(8), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true), s.Margin(2, 0, 0, 0),
			s.BorderWidth(1.5), s.BorderColor(s.Palette.BorderStrong), s.When(selected, s.Background(k.accent), s.BorderColor(k.accent))).
			Children(func() {
				ui.Show(selected, func() {
					ui.Icon(icon("check")).Style(s.Width(10), s.Height(10), s.TextColor(s.Palette.AccentText))
				})
			})
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(title).Style(s.FontSize(scaled(13)), s.FontWeight(600), s.TextColor(k.text))
			ui.Text(desc).Style(s.FontSize(scaled(11.5)), s.TextColor(k.textMuted), s.LineHeight(1.28))
		})
	})
}

// settingsPages are the settings: one page per category, what belongs
// together in a group. A change applies at once unless its group's note says
// otherwise.
func (a *app) settingsPages() []settingsPage {
	interfacePage := settingsPage{id: "interface", glyph: "sliders", title: locales.Interface(), build: func(k *colors) {
		settingGroup(k, "", func() {
			settingRow(k, locales.Appearance(), "", func() {
				selectOf(a, &a.cfg.Theme, []string{"", "light", "dark"}, themeName, func() {
					setThemeSource(a.cfg.Theme)
					a.saveConfig()
				}).Label(locales.Appearance())
			})
			settingRow(k, locales.Language(), "", func() {
				selectOf(a, &a.cfg.Language, languages, languageName, func() {
					a.saveConfig()
					if a.setLocale != nil {
						a.setLocale(a.cfg.Language)
					}
				}).Label(locales.Language())
			})
			a.appIconSetting(k)
		})
		settingGroup(k, "", func() {
			settingRowState(k, locales.Scaling(), a.str(func() string {
				if a.cfg.DynamicResolution {
					return locales.DynamicResolutionScalingNote()
				}
				return ""
			}), a.is(func() bool { return a.cfg.DynamicResolution }), func() {
				selectOf(a, &a.cfg.Scaling, viewer.Scalings, scalingName, nil).Label(locales.Scaling())
			})
			settingRowState(k, locales.ZoomPercent(), "", a.is(func() bool { return a.cfg.DynamicResolution || a.cfg.Scaling != "Zoom" }), func() {
				ui.NumberInput(bind(a, &a.zoom), 50, 200, 10).Label(locales.ZoomPercent())
			})
		})
	}}
	videoPage := settingsPage{id: "video", glyph: "monitor-play", title: locales.Video(), build: func(k *colors) {
		activePreset := func() videoPreset { return detectVideoPreset(a.cfg) }
		custom := a.is(func() bool { return activePreset() == presetCustom })
		settingGroup(k, locales.AppliesNextConnection(), func() {
			groupRow(ui.Column().Style(s.Gap(8)), k).Children(func() {
				ui.Row().Style(s.Wrap(true), s.GapX(8), s.GapY(2), s.Align(s.Center)).Children(func() {
					ui.Text(locales.Profile()).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text), s.Grow(1), s.MinWidth(labelMinW))
					ui.Show(custom, func() {
						pillBadge("", locales.ProfileCustom(), toneAccent)
					})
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
				chosen := ui.NewSignal(activePreset())
				ui.Watch(func() videoPreset { a.rev.Get(); return activePreset() }, func(p, _ videoPreset) { chosen.Set(p) })
				ui.Watch(chosen.Get, func(p, _ videoPreset) {
					if p != activePreset() {
						a.applyVideoPreset(p)
						a.bump()
					}
				})
				size := ui.Current().Size()
				least := scaled(640)
				ui.RadioGroup(func() {
					ui.DynamicOn(func() bool { return size.Get().Width < least() }, func(narrow bool) {
						inRow := 2
						if narrow {
							inRow = 1
						}
						for i := 0; i < len(presets); i += inRow {
							ui.Row().Key(i).Style(s.Gap(8), s.Align(s.Stretch)).Children(func() {
								for _, pr := range presets[i:min(i+inRow, len(presets))] {
									presetOptionCard(k, pr.title, pr.desc, chosen, pr.id)
								}
							})
						}
					})
				}).Label(locales.Profile()).Style(s.Gap(8))
				ui.Show(custom, func() {
					ui.Text(locales.PresetCustomDesc()).Style(s.FontSize(scaled(12)), s.TextColor(k.textMuted), s.Padding(2, 2, 0, 2))
				})
			})
			settingStackState(k, locales.VideoMode(), "", nil, func() {
				// The names are long: a card too narrow for them has a menu.
				room, need := ui.Column().Style(s.Align(s.Start)), scaled(400)
				size := room.Size()
				room.Children(func() {
					ui.Show(func() bool { w := size.Get().Width; return w > 0 && w < need() }, func() {
						selectOf(a, &a.videoMode, []int{0, 1, 2}, videoModeName, nil).Label(locales.VideoMode()).Style(s.Width(s.Fill))
					}, func() {
						ui.Segmented(bind(a, &a.videoMode), videoModeName(0), videoModeName(1), videoModeName(2)).Label(locales.VideoMode())
					})
				})
				a.show(func() bool { return a.videoMode == 2 }, func() {
					ui.Text(locales.LegacyBandwidthWarning()).Style(s.FontSize(scaled(12.5)), s.TextColor(k.warn))
				})
			})
		})
		settingGroup(k, "", func() {
			settingStackState(k, locales.Orientation(), "", nil, func() {
				ui.Segmented(bind(a, &a.orient), locales.Default(), "90°", "180°", "270°").Label(locales.Orientation()).Style(s.AlignSelf(s.Start))
			})
		})
		legacyJPEG := a.is(func() bool { return a.videoMode == 2 })
		directH264 := a.is(func() bool { return a.videoMode == 1 })
		notHP := a.is(func() bool { return a.videoMode != 0 })
		settingGroup(k, locales.AppliesNextConnection(), func() {
			a.settingDisclosure(k, locales.Advanced(), locales.AdvancedVideoHint(), &a.videoAdvanced, func() {
				settingRow(k, locales.PreferredEncoding(), "", func() {
					selectOf(a, &a.cfg.Encoding, viewer.Encodings(), encodingLabel, nil).Label(locales.PreferredEncoding())
				})
				settingStackState(k, a.str(func() string { return locales.JpegQuality() + ": " + strconv.Itoa(int(a.quality)*10) + " %" }),
					"", directH264, func() {
						ui.StepSlider(bind(a, &a.quality), 0, 9, 1).Label(locales.JpegQuality())
					})
				settingRow(k, locales.CompressionLevel(), "", func() {
					ui.NumberInput(bind(a, &a.compress), 0, 9, 1).Label(locales.CompressionLevel())
				})
				settingRowState(k, locales.MaxFPS(), "", notHP, func() {
					selectOf(a, &a.maxFPS, withValue(a.maxFPS, 0, 15, 24, 30, 60), fpsText, nil).Label(locales.MaxFPS())
				})
				settingStackState(k, a.str(func() string { return locales.VideoBitrateLimit() + ": " + kbpsText(a.maxKbps) }),
					locales.VideoBitrateHint(), nil, func() {
						ui.StepSlider(bind(a, &a.maxKbps), 0, 60000, 500).Label(locales.VideoBitrateLimit())
					})
				settingRowState(k, locales.KeyframeInterval(), "", notHP, func() {
					selectOf(a, &a.gop, withValue(a.gop, 0, 30, 60, 120, 300), gopText, nil).Label(locales.KeyframeInterval())
				})
				settingRowState(k, locales.VideoDecoding(), "", legacyJPEG, func() {
					selectOf(a, &a.cfg.VideoDecoding, viewer.VideoDecodings, videoDecodingName, nil).Label(locales.VideoDecoding())
				})
				settingRowState(k, locales.ArdCodec(), "", notHP, func() {
					selectOf(a, &a.cfg.ARDCodec, viewer.ARDCodecs, ardCodecName, nil).Label(locales.ArdCodec())
				})
				settingRow(k, locales.CompanionMode(), "", func() {
					selectOf(a, &a.cfg.CompanionMode, viewer.CompanionModes, companionModeName, nil).Label(locales.CompanionMode())
				})
				settingRow(k, locales.CompanionMaxFPS(), "", func() {
					selectOf(a, &a.cfg.CompanionFPS, viewer.CompanionFPSOptions, companionFPSName, nil).Label(locales.CompanionMaxFPS())
				})
			})
		})
	}}
	clipboardPage := settingsPage{id: "clipboard", glyph: "clipboard", title: locales.Clipboard(), build: func(k *colors) {
		settingGroup(k, "", func() {
			a.settingSwitch(k, locales.AcceptClipboard(), "", &a.cfg.AcceptClipboard, nil)
			a.settingSwitch(k, locales.SendClipboard(), "", &a.cfg.SendClipboard, nil)
		})
		settingGroup(k, locales.AppliesNextConnection(), func() {
			settingRow(k, locales.ClipboardLimit(), "", func() {
				ui.NumberInput(bind(a, &a.clipKiB), 1, 64*1024, 64).Label(locales.ClipboardLimit())
			})
		})
	}}
	inputPage := settingsPage{id: "input", glyph: "keyboard", title: locales.Input(), build: func(k *colors) {
		settingGroup(k, "", func() {
			a.settingSwitch(k, locales.ViewOnly(), "", &a.cfg.ViewOnly, nil)
			settingRow(k, locales.WheelLines(), "", func() {
				ui.NumberInput(bind(a, &a.wheelLines), 0, 15, 1).Label(locales.WheelLines())
			})
		})
		settingGroup(k, locales.AppliesNextConnection(), func() {
			a.settingSwitch(k, locales.EmulateMiddleButton(), "", &a.cfg.EmulateMiddleButton, nil)
		})
	}}
	connectionPage := settingsPage{id: "connection", glyph: "plug", title: locales.Connection(), build: func(k *colors) {
		settingGroup(k, "", func() {
			a.settingSwitch(k, locales.Reconnect(), "", &a.cfg.Reconnect, nil)
		})
		settingGroup(k, locales.AppliesNextConnection(), func() {
			a.settingSwitch(k, locales.Shared(), "", &a.cfg.Shared, nil)
			a.settingSwitch(k, locales.SecureOnly(), "", &a.cfg.SecureOnly, nil)
		})
	}}
	credentialsPage := settingsPage{id: "credentials", glyph: "lock", title: locales.Credentials(), build: a.credentialsView}
	windowPage := settingsPage{id: "window", glyph: "app-window", title: locales.Window(), build: func(k *colors) {
		settingGroup(k, "", func() {
			a.settingSwitchOf(k, locales.FullScreen(), a.str(func() string {
				if a.active != nil && a.active.sess != nil {
					return ""
				}
				return locales.FullScreenHint()
			}), &a.cfg.FullScreen, nil)
			if a.displays != nil {
				if ds := a.displays(); len(ds) > 1 {
					settingRow(k, locales.FullScreenOn(), locales.FullScreenOnHint(), func() {
						selectOf(a, &a.cfg.FullScreenDisplay, append([]string{""}, ds...), func(d string) string {
							if d == "" {
								return locales.DisplayCurrent()
							}
							return d
						}, nil).Label(locales.FullScreenOn())
					})
				}
			}
			a.settingSwitch(k, locales.DynamicResolution(), "", &a.cfg.DynamicResolution, nil)
		})
	}}
	agentPage := settingsPage{id: "agent", glyph: "bot", title: locales.AgentMCP(), group: 1, build: func(k *colors) {
		settingGroup(k, "", func() {
			a.settingSwitch(k, locales.AllowMCP(), locales.McpHelp(), &a.cfg.MCPEnabled, a.saveConfig)
		})
	}}
	tigerPage := settingsPage{id: "tigervnc", glyph: "file-down", title: locales.TigerVNC(), group: 2, build: func(k *colors) {
		settingNote(k, locales.TigerHelp())
		if a.importFile == nil && a.exportFile == nil {
			return
		}
		settingGroup(k, "", func() {
			if a.importFile != nil {
				settingAction(k, "file-down", locales.ImportTiger(), a.on(a.importFile))
			}
			if a.exportFile != nil {
				settingAction(k, "file-up", locales.ExportTiger(), a.on(a.exportFile))
			}
		})
	}}
	aboutPage := settingsPage{id: "about", glyph: "info", title: locales.About(), group: 2, build: a.aboutView}
	updatesPage := settingsPage{id: "updates", glyph: "sync", title: locales.Updates(), group: 2, build: a.updatesView}
	pages := []settingsPage{interfacePage, videoPage, clipboardPage, inputPage, connectionPage, credentialsPage, windowPage}
	if a.hd != nil && a.hd.supported {
		pages = append(pages, settingsPage{id: "hidden", glyph: "eye-off", title: locales.HiddenDesktop(), group: 1, build: a.hiddenDesktopView})
	}
	if a.mh != nil && a.mh.supported {
		pages = append(pages, settingsPage{id: "machost", glyph: "screen-share", title: locales.MacHost(), group: 1, build: a.macHostView})
	}
	return append(pages, agentPage, tigerPage, aboutPage, updatesPage)
}

// credentialsView is the settings page of the accounts kept for servers:
// one row per saved computer, with its account name and whether the system
// credential store has its password.
func (a *app) credentialsView(k *colors) {
	settingNote(k, locales.CredentialsHelp())
	settingGroup(k, "", func() {
		a.settingSwitch(k, locales.RememberPassword(), locales.RememberPasswordOffHint(), &a.cfg.Remember, a.rememberSwitched)
	})
	// The rows are read from the store as the page opens and after an edit.
	ui.Watch(a.is(func() bool { return a.credRows == nil }), func(none, _ bool) {
		if none {
			a.refreshCreds()
			a.bump()
		}
	})
	settingGroup(k, "", func() {
		ui.For(func() []credRow {
			a.rev.Get()
			return a.credRows
		}, func(r credRow) credRow { return r }, func(r credRow) {
			a.credentialRow(k, r)
		})
		a.show(func() bool { return len(a.credRows) == 0 }, func() {
			groupRow(ui.Row(), k).Children(func() {
				ui.Text(locales.NoSavedComputers()).Style(s.FontSize(scaled(12.5)), s.TextColor(k.textMuted), s.Grow(1), s.MinWidth(0), s.TextAlign(s.Center))
			})
		})
	})
}

// credentialRow is one server on the credentials page.
func (a *app) credentialRow(k *colors, r credRow) {
	groupRow(ui.Row().Style(s.Gap(12), s.Align(s.Center)), k).Children(func() {
		contentIcon("lock", 16, nil)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(r.server).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…")).TooltipTruncated()
			user := r.user
			if user == "" {
				user = locales.NoUsername()
			}
			pass := locales.NoSavedPassword()
			if r.hasPass {
				pass = locales.PasswordSaved()
			}
			ui.Text(user+" · "+pass).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.SingleLine(true), s.Ellipsis("…")).TooltipTruncated()
		})
		ui.Button(locales.Edit()).Label(locales.EditCredentialsFor(r.server)).OnClick(a.on(func() { a.editCredential(r) }))
		ui.Button(locales.Forget()).Label(locales.ForgetCredentialsFor(r.server)).
			Disabled(r.user == "" && !r.stored).
			OnClick(a.on(func() { a.forgetServerWithUndo(r.server) }))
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
	if viewer.NormalizeCompanionMode(s) == "off" {
		return locales.CompanionModeOff()
	}
	return locales.CompanionModeAuto()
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
// withValue is the choices of a setting, in order, with v among them: a
// value saved before or imported is not lost.
func withValue(v float64, choices ...float64) []float64 {
	if !slices.Contains(choices, v) {
		choices = append(choices, v)
		slices.Sort(choices)
	}
	return choices
}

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
