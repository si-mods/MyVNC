package main

import (
	"math"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestAppTheme(t *testing.T) {
	wantFont := themeFont(runtime.GOOS)
	dark := themeFor(true, 1)
	if !dark.Dark || dark.Background != darkColors.surface || dark.Text != darkColors.text ||
		dark.Accent != ui.Hex("#6cb2ff") || dark.Radius != 9 || dark.Spacing != 4 ||
		dark.Font != wantFont || dark.FontSize != 14 ||
		dark.FocusRingWidth != 2 || dark.FocusRingOffset != 1 {
		t.Errorf("dark theme %+v", dark)
	}
	light := themeFor(false, 1.25)
	if light.Dark || light.Background != lightColors.surface || light.Text != lightColors.text ||
		light.Accent != ui.Hex("#2e6fd0") || light.Font != wantFont || light.FontSize != 17.5 ||
		light.FocusRingWidth != 2 || light.FocusRingOffset != 1 {
		t.Errorf("light theme %+v", light)
	}
	if light.Danger != lightColors.danger || light.Warning != lightColors.warn || light.Success != lightColors.ok {
		t.Errorf("light levels %v %v %v", light.Danger, light.Warning, light.Success)
	}
	if themeFor(false, 0).FontSize != 14 {
		t.Error("no text scale is not 1")
	}
	if got := themeFont("windows"); got != "Segoe UI Variable Text" {
		t.Errorf("windows font = %q, want Segoe UI Variable Text", got)
	}
	for _, goos := range []string{"darwin", "linux"} {
		if got := themeFont(goos); got != "" {
			t.Errorf("%s font = %q, want empty system default", goos, got)
		}
	}
}

func relLuminance(col ui.Color) float64 {
	lin := func(u uint8) float64 {
		s := float64(u) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(col.R) + 0.7152*lin(col.G) + 0.0722*lin(col.B)
}

func contrastRatio(a, b ui.Color) float64 {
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

func TestAllEmbeddedIconsParse(t *testing.T) {
	entries, err := iconFiles.ReadDir("assets/icons")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".svg") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".svg")
		s := icon(name)
		w, h := s.Size()
		if w <= 0 || h <= 0 {
			t.Errorf("icon %q has non-positive size %vx%v", name, w, h)
		}
		count++
	}
	if count < 40 {
		t.Errorf("expected at least 40 embedded SVG icons, got %d", count)
	}
	for _, want := range []string{
		"search", "pencil", "trash-2", "maximize-2", "minimize-2",
		"activity", "power", "log-out", "rotate-ccw", "alert-circle",
		"check", "chevron-down", "chevron-right", "undo-2", "sliders-horizontal",
		"eye", "wifi-off", "key-round",
	} {
		if s := icon(want); s == nil {
			t.Errorf("required icon %q is nil", want)
		}
	}
}

func TestIconButtonKeyboardAccessible(t *testing.T) {
	clicks := 0
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(themeFor(false, 1))
		k := colorsOf(c)
		ui.Row(c).Fill().Padding(16).Gap(8).Children(func() {
			if iconButton(c, k, "settings", "Settings", 30, 17).Clicked() {
				clicks++
			}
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
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(themeFor(true, 1))
		ui.Row(c).Fill().Padding(12).Gap(8).AlignItems(ui.Center).Children(func() {
			sessionToolButton(c, "activity", "Connection stats", "Connection stats  Ctrl+Alt+S", active, func() {
				active = !active
				toggles++
			})
			pillBadge(c, "", "RDP", toneAccent)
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
	dark := false
	live := true
	step := 1
	progress := float32(0.45)
	emptyClicks := 0
	retryClicks := 0
	editClicks := 0
	toolActive := false
	toolClicks := 0

	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(themeFor(dark, 1))
		ui.Column(c).Fill().Padding(16).Gap(12).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				sessionToolButton(c, "activity", "Connection stats", "", toolActive, func() {
					toolActive = !toolActive
					toolClicks++
				})
				pillBadge(c, "monitor", "VNC", toneNeutral)
				pillBadge(c, "eye", "View only", toneWarn)
				pillBadge(c, "check", "Encrypted", toneGood)
				pillBadge(c, "alert-circle", "Error", toneDanger)
				pillBadge(c, "sliders-horizontal", "Custom", toneAccent)
			})
			settingsSummaryCard(c, "sliders-horizontal", "Video", "Automatic · Smooth & crisp", live)
			stepProgress(c, []string{"Connect", "Authenticate", "First frame"}, step)
			calmNoticeCard(c, toneDanger, "wifi-off", "Could not reach host", "Your saved computers and credentials are kept.",
				noticeAction{Label: "Try again", Primary: true, OnClick: func() { retryClicks++ }},
				noticeAction{Label: "Edit connection", OnClick: func() { editClicks++ }},
			)
			compactProgressBar(c, progress, toneAccent)
			emptyStateCard(c, "monitor", "No computers yet", "Add a Mac, Linux, or Windows computer to get started.", "Add computer", func() {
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

	// Exercise dark mode, step progression, live toggle, and progress clamping across frames.
	dark = true
	live = false
	for _, tc := range []struct {
		s int
		p float32
	}{
		{0, -0.5},
		{2, 0.0},
		{3, 1.5},
		{1, float32(math.NaN())},
	} {
		step, progress = tc.s, tc.p
		tt.Frame()
	}
}
