// The app's look, after GoRex and Yosei: a soft warm-neutral gradient behind
// translucent cards, in light and dark palettes of its own; the stock widgets
// take the same colors. The font is Segoe UI Variable on Windows and the
// platform's native system UI font elsewhere.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"runtime"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// badgeTone selects the semantic color role of a pill badge, notice card, or
// compact progress bar.
type badgeTone uint8

const (
	toneNeutral badgeTone = iota
	toneAccent
	toneGood
	toneWarn
	toneDanger
)

// toneColors are the background, border, foreground, and dot colors for a
// semantic badgeTone in the active appearance.
type toneColors struct {
	bg     s.Color
	border s.Color
	fg     s.Color
	dot    s.Color
}

// colors are the app's own, in light and dark windows.
type colors struct {
	// The window's background: a gradient from top through mid to bottom,
	// and a tint toward the right.
	bgTop, bgMid, bgLow, bgBottom, bgTint s.Color

	card, cardFocused, cardBorder, cardBorderFocused s.Color
	shadow, shadowFocused                            s.Color

	text, textMuted, textFaint, iconMuted s.Color
	hover, pressed                        s.Color

	tabActive, tabSep s.Color

	// The security levels and banners: ok, warn and danger as dots and
	// text on the cards.
	ok, warn, danger s.Color

	panel, panelBorder, backdrop s.Color

	// accent is the color of what is chosen or on.
	accent, accentHover, accentPressed s.Color
	// surface is the face of controls, opaque as the popovers' panel.
	surface, surfaceHover, surfacePressed s.Color
}

var lightColors = colors{
	bgTop:    s.Hex("#f6e7f6"),
	bgMid:    s.Hex("#efe1e6"),
	bgLow:    s.Hex("#eee0d3"),
	bgBottom: s.Hex("#ece1bd"),
	bgTint:   s.RGBA(242, 214, 222, 0.35),

	card:              s.RGBA(255, 255, 255, 0.68),
	cardFocused:       s.RGBA(255, 255, 255, 0.96),
	cardBorder:        s.RGBA(255, 255, 255, 0.76),
	cardBorderFocused: s.RGBA(255, 255, 255, 1),
	shadow:            s.RGBA(60, 40, 50, 0.065),
	shadowFocused:     s.RGBA(60, 40, 50, 0.12),

	text:      s.Hex("#1d1d1f"),
	textMuted: s.Hex("#5c5c60"),
	textFaint: s.Hex("#66666b"),
	iconMuted: s.Hex("#828287"),
	hover:     s.RGBA(0, 0, 0, 0.055),
	pressed:   s.RGBA(0, 0, 0, 0.1),

	tabActive: s.RGBA(255, 255, 255, 0.97),
	tabSep:    s.RGBA(0, 0, 0, 0.12),

	ok:     s.Hex("#1e8e3e"),
	warn:   s.Hex("#b45309"),
	danger: s.Hex("#d93025"),

	panel:       s.Hex("#fcfcfd"),
	panelBorder: s.RGBA(0, 0, 0, 0.085),
	backdrop:    s.RGBA(0, 0, 0, 0.40),

	accent: s.Hex("#2e6fd0"), accentHover: s.Hex("#2a64bd"), accentPressed: s.Hex("#2459a8"),
	surface: s.Hex("#fcfcfd"), surfaceHover: s.Hex("#efeff2"), surfacePressed: s.Hex("#e3e3e8"),
}

var darkColors = colors{
	bgTop:    s.Hex("#2c2131"),
	bgMid:    s.Hex("#231e27"),
	bgLow:    s.Hex("#221f22"),
	bgBottom: s.Hex("#2a2619"),
	bgTint:   s.RGBA(80, 40, 60, 0.25),

	card:              s.RGBA(22, 22, 26, 0.54),
	cardFocused:       s.RGBA(38, 38, 43, 0.94),
	cardBorder:        s.RGBA(255, 255, 255, 0.065),
	cardBorderFocused: s.RGBA(255, 255, 255, 0.15),
	shadow:            s.RGBA(0, 0, 0, 0.25),
	shadowFocused:     s.RGBA(0, 0, 0, 0.42),

	text:      s.Hex("#f2f2f7"),
	textMuted: s.Hex("#aeaeb2"),
	textFaint: s.Hex("#8e8e93"),
	iconMuted: s.Hex("#98989d"),
	hover:     s.RGBA(255, 255, 255, 0.08),
	pressed:   s.RGBA(255, 255, 255, 0.14),

	tabActive: s.RGBA(255, 255, 255, 0.14),
	tabSep:    s.RGBA(255, 255, 255, 0.14),

	ok:     s.Hex("#4ade80"),
	warn:   s.Hex("#fbbf24"),
	danger: s.Hex("#ff6b6b"),

	panel:       s.Hex("#262629"),
	panelBorder: s.RGBA(255, 255, 255, 0.11),
	backdrop:    s.RGBA(0, 0, 0, 0.40),

	accent: s.Hex("#6cb2ff"), accentHover: s.Hex("#82bfff"), accentPressed: s.Hex("#5aa2f0"),
	surface: s.Hex("#262629"), surfaceHover: s.Hex("#303035"), surfacePressed: s.Hex("#3a3a40"),
}

// palette is the colors of a light or dark window.
func palette(dark bool) *colors {
	if dark {
		return &darkColors
	}
	return &lightColors
}

// themeColors are the app's colors as pairs of LightDark: a style holding
// them shows the light or the dark one as the window's appearance is, and
// follows it without a binding.
var themeColors = pairs(&lightColors, &darkColors)

// pairs is l and d as pairs of LightDark.
func pairs(l, d *colors) colors {
	return colors{
		bgTop: pair(l.bgTop, d.bgTop), bgMid: pair(l.bgMid, d.bgMid),
		bgLow: pair(l.bgLow, d.bgLow), bgBottom: pair(l.bgBottom, d.bgBottom),
		bgTint: pair(l.bgTint, d.bgTint),

		card: pair(l.card, d.card), cardFocused: pair(l.cardFocused, d.cardFocused),
		cardBorder:        pair(l.cardBorder, d.cardBorder),
		cardBorderFocused: pair(l.cardBorderFocused, d.cardBorderFocused),
		shadow:            pair(l.shadow, d.shadow),
		shadowFocused:     pair(l.shadowFocused, d.shadowFocused),

		text: pair(l.text, d.text), textMuted: pair(l.textMuted, d.textMuted),
		textFaint: pair(l.textFaint, d.textFaint), iconMuted: pair(l.iconMuted, d.iconMuted),
		hover: pair(l.hover, d.hover), pressed: pair(l.pressed, d.pressed),

		tabActive: pair(l.tabActive, d.tabActive), tabSep: pair(l.tabSep, d.tabSep),

		ok: pair(l.ok, d.ok), warn: pair(l.warn, d.warn),
		danger: pair(l.danger, d.danger),

		panel: pair(l.panel, d.panel), panelBorder: pair(l.panelBorder, d.panelBorder),
		backdrop: pair(l.backdrop, d.backdrop),

		accent: pair(l.accent, d.accent), accentHover: pair(l.accentHover, d.accentHover),
		accentPressed: pair(l.accentPressed, d.accentPressed),
		surface:       pair(l.surface, d.surface), surfaceHover: pair(l.surfaceHover, d.surfaceHover),
		surfacePressed: pair(l.surfacePressed, d.surfacePressed),
	}
}

// pair is s.LightDark, named short for the table above.
func pair(light, dark s.Color) s.Color { return s.LightDark(light, dark) }

// highContrast is whether the desktop asks for more contrast, as
// windowView last saw it: a view made then has the stronger colors.
var highContrast bool

// contrastColors are themeColors for a desktop asking for more contrast.
var contrastColors = func() colors {
	l, d := moreContrast(lightColors), moreContrast(darkColors)
	return pairs(&l, &d)
}()

// moreContrast is k with its faint texts, icons and borders nearer to the
// color of the text.
func moreContrast(k colors) colors {
	for _, c := range []*s.Color{&k.textMuted, &k.textFaint, &k.iconMuted} {
		*c = c.Mix(k.text, 0.5)
	}
	line := k.text.Alpha(0.55)
	k.cardBorder, k.cardBorderFocused, k.panelBorder, k.tabSep = line, k.text.Alpha(0.8), line, line
	return k
}

// colorsOf is the app's colors, which follow the appearance in force.
func colorsOf() *colors {
	if highContrast {
		return &contrastColors
	}
	return &themeColors
}

// themeTones are tonePalette's colors as pairs of LightDark, by tone.
var themeTones = func() (out [toneDanger + 1]toneColors) {
	for tone := range out {
		l, d := tonePalette(false, badgeTone(tone)), tonePalette(true, badgeTone(tone))
		out[tone] = toneColors{bg: pair(l.bg, d.bg), border: pair(l.border, d.border), fg: pair(l.fg, d.fg), dot: pair(l.dot, d.dot)}
	}
	return out
}()

// tonePalette returns accessible semantic colors for tone in light or dark mode.
func tonePalette(dark bool, tone badgeTone) toneColors {
	k := palette(dark)
	if dark {
		switch tone {
		case toneAccent:
			return toneColors{
				bg:     k.accent.Alpha(0.16),
				border: k.accent.Alpha(0.32),
				fg:     s.Hex("#93c8ff"),
				dot:    k.accent,
			}
		case toneGood:
			return toneColors{
				bg:     k.ok.Alpha(0.15),
				border: k.ok.Alpha(0.30),
				fg:     s.Hex("#86efac"),
				dot:    k.ok,
			}
		case toneWarn:
			return toneColors{
				bg:     k.warn.Alpha(0.15),
				border: k.warn.Alpha(0.32),
				fg:     s.Hex("#fcd34d"),
				dot:    k.warn,
			}
		case toneDanger:
			return toneColors{
				bg:     k.danger.Alpha(0.16),
				border: k.danger.Alpha(0.32),
				fg:     s.Hex("#fca5a5"),
				dot:    k.danger,
			}
		default:
			return toneColors{
				bg:     s.RGBA(255, 255, 255, 0.08),
				border: s.RGBA(255, 255, 255, 0.13),
				fg:     k.textMuted,
				dot:    k.iconMuted,
			}
		}
	}
	switch tone {
	case toneAccent:
		return toneColors{
			bg:     k.accent.Alpha(0.11),
			border: k.accent.Alpha(0.24),
			fg:     s.Hex("#1f57ad"),
			dot:    k.accent,
		}
	case toneGood:
		return toneColors{
			bg:     k.ok.Alpha(0.11),
			border: k.ok.Alpha(0.24),
			fg:     s.Hex("#166b30"),
			dot:    k.ok,
		}
	case toneWarn:
		return toneColors{
			bg:     k.warn.Alpha(0.11),
			border: k.warn.Alpha(0.26),
			fg:     s.Hex("#92400e"),
			dot:    k.warn,
		}
	case toneDanger:
		return toneColors{
			bg:     k.danger.Alpha(0.10),
			border: k.danger.Alpha(0.24),
			fg:     s.Hex("#b42318"),
			dot:    k.danger,
		}
	default:
		return toneColors{
			bg:     s.RGBA(0, 0, 0, 0.055),
			border: s.RGBA(0, 0, 0, 0.095),
			fg:     k.textMuted,
			dot:    k.iconMuted,
		}
	}
}

// toneOf returns the semantic colors for tone, which follow the appearance
// in force.
func toneOf(tone badgeTone) toneColors { return themeTones[tone] }

// themeFont returns the UI font family for goos: Segoe UI Variable on Windows,
// and "" elsewhere so MyGo uses the platform's clean native system UI font.
func themeFont(goos string) string {
	if goos == "windows" {
		return "Segoe UI Variable Text"
	}
	return ""
}

// paintBackground paints the window's background, in the colors of the
// appearance the painter's theme is.
func paintBackground(p *ui.Painter, r ui.Rect) {
	k := palette(p.Theme().Dark)
	h1, h2 := r.H*0.38, r.H*0.32
	p.FillGradient(ui.Rect{X: r.X, Y: r.Y, W: r.W, H: h1 + 1}, ui.LinearGradient{From: k.bgTop, To: k.bgMid, Angle: 180, Oklab: true}, 0)
	p.FillGradient(ui.Rect{X: r.X, Y: r.Y + h1, W: r.W, H: h2 + 1}, ui.LinearGradient{From: k.bgMid, To: k.bgLow, Angle: 180, Oklab: true}, 0)
	p.FillGradient(ui.Rect{X: r.X, Y: r.Y + h1 + h2, W: r.W, H: r.H - h1 - h2}, ui.LinearGradient{From: k.bgLow, To: k.bgBottom, Angle: 180, Oklab: true}, 0)
	clear := k.bgTint
	clear.A = 0
	p.FillGradient(r, ui.LinearGradient{From: clear, To: k.bgTint, Angle: 90, Start: 0.35, End: 1, Oklab: true}, 0)
}

// setAppThemes gives the window the app's light and dark themes, the
// window's appearance choosing between them, and gives them again as the
// desktop's text size or contrast changes.
func setAppThemes(c *ui.Context) {
	type wants struct {
		scale    float32
		contrast bool
	}
	ui.Watch(func() wants {
		p := c.Preferences()
		return wants{p.TextScale, p.HighContrast}
	}, func(w, _ wants) {
		light, dark := themeFor(false, w.scale), themeFor(true, w.scale)
		if w.contrast {
			more := ui.Preferences{TextScale: 1, HighContrast: true}
			light, dark = light.WithPreferences(more), dark.WithPreferences(more)
		}
		c.SetThemes(light, dark)
	})
}

// textScale is how many times larger than usual the desktop wants text, for
// a binding to follow.
func textScale(c *ui.Context) float32 {
	if v := c.Preferences().TextScale; v > 0 {
		return v
	}
	return 1
}

// scaled is size, as large as the desktop's text size makes it: the app's
// own texts take their FontSize from it, as the stock widgets take the
// theme's, and so does what has to grow with them, as a row's MinHeight.
func scaled(size float32) func() float32 {
	c := ui.Current()
	return func() float32 { return size * textScale(c) }
}

// themeFor is the app's theme of a light or dark window, its text scale
// times larger than usual.
func themeFor(dark bool, textScale float32) *ui.Theme {
	if textScale <= 0 {
		textScale = 1
	}
	base := ui.Theme{
		Dark:            dark,
		Spacing:         4,
		FontSize:        14 * textScale,
		Font:            themeFont(runtime.GOOS),
		FocusRingWidth:  2,
		FocusRingOffset: 1,
	}
	k := palette(dark)
	t := widgetTheme(&base, k)
	t.Danger, t.Warning, t.Success = k.danger, k.warn, k.ok
	t.Inverse, t.InverseText = s.Hex("#2b2b2e"), s.Hex("#ffffff")
	t.Scrollbar = s.RGBA(0, 0, 0, 0.28)
	if dark {
		t.Inverse, t.InverseText = s.Hex("#f2f2f7"), s.Hex("#1d1d1f")
		t.Scrollbar = s.RGBA(255, 255, 255, 0.28)
	}
	return t
}

// widgetTheme is the stock widgets' theme in the app's colors, so that the
// buttons, switches, selects and dialogs look as the rest of the app. Its
// Background is the face of dialogs and a segmented control's chosen
// part, not the window's.
func widgetTheme(base *ui.Theme, k *colors) *ui.Theme {
	t := *base
	t.Background, t.Surface, t.SurfaceHover, t.SurfacePressed = k.surface, k.surface, k.surfaceHover, k.surfacePressed
	t.Border, t.Text, t.TextMuted = k.panelBorder, k.text, k.textMuted
	t.Accent, t.AccentHover, t.AccentPressed, t.AccentText = k.accent, k.accentHover, k.accentPressed, s.Hex("#ffffff")
	if t.Dark {
		t.AccentText = s.Hex("#10151c")
	}
	// The focus ring has to stand out from cards, panels and the gradient.
	t.Selection, t.Focus = k.accent.Alpha(0.3), k.accent
	if t.Dark {
		t.Focus = k.accent.Alpha(0.8)
	}
	t.Radius = 9
	return &t
}
