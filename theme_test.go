// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/appicon"
)

func TestAppTheme(t *testing.T) {
	const wantFont = fontFamily
	if appFont() != wantFont || !slices.ContainsFunc(ui.FontFamilies(), func(f ui.FontFamily) bool { return f.Registered && f.Name == wantFont }) {
		t.Errorf("%q is not registered", wantFont)
	}
	dark := themeFor(true, 1)
	if !dark.Dark || dark.Background != darkColors.surface || dark.Text != darkColors.text ||
		dark.Accent != style.Hex("#6cb2ff") || dark.Radius != radiusControl || dark.Spacing != 4 ||
		dark.Font != wantFont || dark.FontSize != 14 ||
		dark.FocusRingWidth != 2 || dark.FocusRingOffset != 1 {
		t.Errorf("dark theme %+v", dark)
	}
	light := themeFor(false, 1.25)
	if light.Dark || light.Background != lightColors.surface || light.Text != lightColors.text ||
		light.Accent != style.Hex("#2e6fd0") || light.Font != wantFont || light.FontSize != 17.5 ||
		light.FocusRingWidth != 2 || light.FocusRingOffset != 1 {
		t.Errorf("light theme %+v", light)
	}
	if light.Danger != lightColors.danger || light.Warning != lightColors.warn || light.Success != lightColors.ok {
		t.Errorf("light levels %v %v %v", light.Danger, light.Warning, light.Success)
	}
	if themeFor(false, 0).FontSize != 14 {
		t.Error("no text scale is not 1")
	}
}

func relLuminance(col style.Color) float64 {
	lin := func(u uint8) float64 {
		s := float64(u) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(col.R) + 0.7152*lin(col.G) + 0.0722*lin(col.B)
}

func contrastRatio(a, b style.Color) float64 {
	l1, l2 := relLuminance(a), relLuminance(b)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func TestBadgeToneContrast(t *testing.T) {
	tones := []badgeTone{toneNeutral, toneAccent, toneGood, toneWarn, toneDanger}
	for _, dark := range []bool{false, true} {
		base := palette(dark).surface
		for _, tone := range tones {
			tc := tonePalette(dark, tone)
			if tc.bg.A == 0 || tc.border.A == 0 || tc.fg.A == 0 || tc.dot.A == 0 {
				t.Errorf("dark=%v tone=%v has transparent color: %+v", dark, tone, tc)
			}
			bg := tc.bg.Over(base)
			ratio := contrastRatio(tc.fg, bg)
			if ratio < 4.5 {
				t.Errorf("dark=%v tone=%v contrast %.2f < 4.5 (fg=%+v bg=%+v)", dark, tone, ratio, tc.fg, bg)
			}
		}
	}
}

// Everything that has to be read stands out from what it is on: the cards
// and panels over each part of the window's gradient, and the title bar.
func TestTextContrast(t *testing.T) {
	for _, dark := range []bool{false, true} {
		k := palette(dark)
		on := map[string]style.Color{}
		for _, p := range appicon.Palettes {
			b := backdropOf(p.ID, dark)
			on[p.ID+" title bar"] = style.Hex(b[0])
			for i, hex := range b {
				bg, at := style.Hex(hex), fmt.Sprint(p.ID, " ", i)
				on["card on "+at] = k.card.Over(bg)
				on["panel on "+at] = k.panel.Over(bg)
				on["hovered panel on "+at] = k.hover.Over(k.panel.Over(bg))
			}
		}
		for where, bg := range on {
			for name, fg := range map[string]style.Color{"text": k.text, "textMuted": k.textMuted, "textFaint": k.textFaint} {
				if name == "textFaint" && strings.HasPrefix(where, "hovered") {
					continue // the panels' rows have none
				}
				if r := contrastRatio(fg, bg); r < 4.5 {
					t.Errorf("dark=%v: %s on the %s has the contrast %.2f, want 4.5", dark, name, where, r)
				}
			}
			ring := themeFor(dark, 1).Focus.Over(bg)
			if r := contrastRatio(ring, bg); r < 3 {
				t.Errorf("dark=%v: the focus ring on the %s has the contrast %.2f, want 3", dark, where, r)
			}
		}
	}
}

// A duotone icon's details stand out from its body, as a keyhole from its
// lock, and the icon from the card it is on.
func TestIconContrast(t *testing.T) {
	inks := map[string]iconColor{}
	for name, art := range icons {
		if art.duo != nil {
			inks[name] = art.color
		}
	}
	for tone, c := range toneInks {
		inks[fmt.Sprint("tone ", tone)] = c
	}
	for name, c := range inks {
		for _, dark := range []bool{false, true} {
			ink, body := themeFor(dark, 1).Resolve(c.ink), themeFor(dark, 1).Resolve(c.body)
			if r := contrastRatio(ink, body); r < 2.5 {
				t.Errorf("dark=%v: the details of %q have the contrast %.2f to its body, want 2.5", dark, name, r)
			}
			k := palette(dark)
			for _, p := range appicon.Palettes {
				for _, hex := range backdropOf(p.ID, dark) {
					if r := contrastRatio(ink, k.card.Over(style.Hex(hex))); r < 3 {
						t.Errorf("dark=%v: %q has the contrast %.2f to its card on %s, want 3", dark, name, r, p.ID)
					}
				}
			}
		}
	}
}

func TestIconsDraw(t *testing.T) {
	for name, art := range icons {
		if art.line == nil && art.duo == nil {
			t.Errorf("icon %q has no drawing", name)
		}
		if art.line != nil {
			if w, h := icon(name).Size(); w <= 0 || h <= 0 {
				t.Errorf("icon %q has the size %vx%v", name, w, h)
			}
		}
		if art.duo != nil && (!art.color.ink.IsSet() || art.duo().Name() != name) {
			t.Errorf("icon %q draws %q in the color %v", name, art.duo().Name(), art.color.ink)
		}
	}
}

// An icon moves while the pointer is anywhere over its button, comes to
// rest by itself, and stays still under reduced motion.
func TestIconMovesWithItsButton(t *testing.T) {
	for name, button := range map[string]func(k *colors){
		"line":    func(k *colors) { iconButton(k, "settings", "Settings", 60, 24) },
		"duotone": func(k *colors) { menuItem(k, "settings", "Settings", style.Color{}) },
	} {
		t.Run(name, func(t *testing.T) { testIconMoves(t, button) })
	}
}

func testIconMoves(t *testing.T, button func(k *colors)) {
	for _, reduce := range []bool{false, true} {
		tt := ui.NewTester(func() {
			ui.Current().SetTheme(themeFor(false, 1))
			k := colorsOf()
			ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16)).Children(func() {
				button(k)
			})
		}, 160, 100)
		tt.SetReduceMotion(reduce)
		tt.Frame()
		r, ok := tt.Find("Settings")
		if !ok {
			t.Fatal("no button")
		}
		// The colors settle once the pointer has been over it a while, so what
		// differs after that is the icon's motion.
		pixels := func() []byte { return bytes.Clone(tt.Image().Pix) }
		tt.MoveTo(ui.Point{X: r.X + 4, Y: r.Y + r.H/2})
		tt.Advance(200 * time.Millisecond)
		early := pixels()
		tt.Advance(5 * time.Second)
		rest := pixels()
		if moved := !bytes.Equal(early, rest); moved == reduce {
			t.Errorf("reduced motion %v: moved %v", reduce, moved)
		}
		if tt.FrameRequested() {
			t.Errorf("reduced motion %v: still drawing frames at rest", reduce)
		}
		tt.Close()
	}
}

func TestIconButtonKeyboardAccessible(t *testing.T) {
	clicks := 0
	tt := ui.NewTester(func() {
		c := ui.Current()
		c.SetTheme(themeFor(false, 1))
		k := colorsOf()
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16), style.Gap(8)).Children(func() {
			iconButton(k, "settings", "Settings", 30, 17).OnClick(func() {
				clicks++
			})
		})
	}, 320, 120)
	tt.Frame()

	// Tab focuses the ButtonBase-backed iconButton.
	tt.Key(0, ui.KeyTab)
	if !tt.Focused("Settings") {
		t.Fatal("iconButton did not receive keyboard focus on Tab")
	}
	tt.Key(0, ui.KeyEnter)
	if clicks != 1 {
		t.Fatalf("after Enter: clicks = %d, want 1", clicks)
	}
	tt.Key(0, ui.KeySpace)
	if clicks != 2 {
		t.Fatalf("after Space: clicks = %d, want 2", clicks)
	}
	if err := tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	if clicks != 3 {
		t.Fatalf("after Click: clicks = %d, want 3", clicks)
	}
}

func TestSessionToolButtonKeyboard(t *testing.T) {
	active := false
	toggles := 0
	tt := ui.NewTester(func() {
		c := ui.Current()
		c.SetTheme(themeFor(true, 1))
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(12), style.Gap(8), style.Align(style.Center)).Children(func() {
			sessionToolButton("activity", "Connection stats", "Connection stats  Ctrl+Alt+S", func() bool { return active }, func() {
				active = !active
				toggles++
			})
			pillBadge("", "RDP", toneAccent)
		})
	}, 420, 100)
	tt.Frame()

	tt.Key(0, ui.KeyTab)
	if !tt.Focused("Connection stats") {
		t.Fatal("sessionToolButton did not receive focus on Tab")
	}
	tt.Key(0, ui.KeyEnter)
	if !active || toggles != 1 {
		t.Fatalf("after Enter: active=%v toggles=%d, want true, 1", active, toggles)
	}
	tt.Key(0, ui.KeySpace)
	if active || toggles != 2 {
		t.Fatalf("after Space: active=%v toggles=%d, want false, 2", active, toggles)
	}
	if !tt.HasText("RDP") {
		t.Errorf("pillBadge missing label; texts %q", tt.Texts())
	}
}

func TestUXComponents(t *testing.T) {
	live := true
	step := ui.NewSignal(1)
	progress := ui.NewSignal(float32(0.45))
	emptyClicks := 0
	retryClicks := 0
	editClicks := 0
	toolActive := false
	toolClicks := 0

	tt := ui.NewTester(func() {
		c := ui.Current()
		c.SetThemes(themeFor(false, 1), themeFor(true, 1))
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				sessionToolButton("activity", "Connection stats", "", func() bool { return toolActive }, func() {
					toolActive = !toolActive
					toolClicks++
				})
				pillBadge("monitor", "VNC", toneNeutral)
				pillBadge("eye", "View only", toneWarn)
				pillBadge("check", "Encrypted", toneGood)
				pillBadge("circle-alert", "Error", toneDanger)
				pillBadge("sliders", "Custom", toneAccent)
			})
			settingsSummaryCard("sliders", "Video", "Automatic · Smooth & crisp", live)
			stepProgress([]string{"Connect", "Authenticate", "First frame"}, step.Get)
			calmNoticeCard(toneDanger, "wifi-off", "Could not reach host", "Your saved computers and credentials are kept.",
				noticeAction{Label: "Try again", Primary: true, OnClick: func() { retryClicks++ }},
				noticeAction{Label: "Edit connection", OnClick: func() { editClicks++ }},
			)
			compactProgressBar(progress.Get, toneAccent)
			emptyStateCard("monitor", "No computers yet", "Add a Mac, Linux, or Windows computer to get started.", "Add computer", func() {
				emptyClicks++
			})
		})
	}, 720, 680)
	tt.Frame()

	for _, want := range []string{"VNC", "View only", "Encrypted", "Video", "Connect", "Authenticate", "First frame", "Could not reach host", "No computers yet"} {
		if !tt.HasText(want) {
			t.Errorf("missing expected text %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("Connection stats"); err != nil {
		t.Fatal(err)
	}
	if !toolActive || toolClicks != 1 {
		t.Fatalf("sessionToolButton: active=%v clicks=%d", toolActive, toolClicks)
	}

	if err := tt.Click("Try again"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Edit connection"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Add computer"); err != nil {
		t.Fatal(err)
	}
	if retryClicks != 1 || editClicks != 1 || emptyClicks != 1 {
		t.Fatalf("callbacks: retry=%d edit=%d empty=%d", retryClicks, editClicks, emptyClicks)
	}

	// Exercise dark mode, step progression, and progress clamping across frames.
	tt.SetDark(true)
	for _, tc := range []struct {
		s int
		p float32
	}{
		{0, -0.5},
		{2, 0.0},
		{3, 1.5},
		{1, float32(math.NaN())},
	} {
		step.Set(tc.s)
		progress.Set(tc.p)
		tt.Frame()
	}
}
