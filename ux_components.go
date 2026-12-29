// Reusable Yosei-inspired UI components: calm summary cards, centered empty
// states, connecting step progress, actionable notice cards, and sleek
// compact progress bars.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"math"
	"strconv"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// noticeAction is an action button shown inside calmNoticeCard.
type noticeAction struct {
	Label   string
	Primary bool
	OnClick func()
	// Disabled turns the button off while it is true, nil for never.
	Disabled func() bool
	// Focus gives the button the focus as the card appears.
	Focus bool
}

// tnum gives figures one width, so that a number that changes moves nothing.
var tnum = s.FontFeatures("tnum")

// colorsTo animates an element's colors, and its shadows with shadows,
// over d milliseconds.
func colorsTo(d time.Duration, shadows bool) s.Attr {
	return ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: d * time.Millisecond, Ease: ui.EaseOut}, Colors: true, Shadow: shadows})
}

// unset tells whether v is a plain empty string, which a component leaves
// out; a function or a signal of one it shows.
func unset[V ui.StringValue](v V) bool {
	str, ok := any(v).(string)
	return ok && str == ""
}

// settingsSummaryCard draws a compact header summary card for Settings pages,
// showing an icon medallion, title, concise status detail, and an optional
// live status indicator dot. The icon keeps its own color, as in the
// settings' sidebar.
func settingsSummaryCard[T, D ui.StringValue](iconName string, title T, detail D, live bool) ui.Element {
	var dot func() s.Color
	if live {
		dot = func() s.Color { return colorsOf().ok }
	}
	return summaryCard(func() {
		if iconName != "" {
			contentIcon(iconName, 18, nil)
		}
	}, title, detail, dot)
}

// summaryCard is settingsSummaryCard with the medallion's icon as medal
// draws it and the dot in the color of dot, nil for no dot.
func summaryCard[T, D ui.StringValue](medal func(), title T, detail D, dot func() s.Color) ui.Element {
	k := colorsOf()
	el := card(ui.Row().Style(s.Gap(12), s.Padding(12, 14), s.Align(s.Center)), k).Style(colorsTo(160, true))
	el.Children(func() {
		ui.Box().Style(s.Width(34), s.Height(34), s.Radius(10), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
			s.Background(k.hover), s.BorderWidth(1), s.BorderColor(k.panelBorder)).
			Children(medal)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Gap(7), s.Align(s.Center), s.MinWidth(0)).Children(func() {
				ui.Text(title).Style(s.FontSize(scaled(14)), s.FontWeight(600), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…"))
				if dot != nil {
					ui.Box().Style(s.Width(12), s.Height(12), s.Radius(6), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
						s.Background(func() s.Color { return dot().Alpha(0.20) })).Children(func() {
						ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(dot))
					})
				}
			})
			if !unset(detail) {
				ui.Text(detail).Style(s.FontSize(scaled(12.5)), s.TextColor(k.textMuted), tnum)
			}
		})
	})
	return el
}

// emptyStateCard draws a warm, calm centered empty-state card with an icon
// medallion, title, subtitle, and optional primary action button.
func emptyStateCard[T ui.StringValue](iconName string, title T, subtitle, actionLabel string, onAction func()) ui.Element {
	k := colorsOf()
	accent := toneOf(toneAccent)
	el := card(ui.Column().Style(s.MaxWidth(420), s.Width(s.Percent(100)), s.AlignSelf(s.Center), s.Padding(36, 28), s.Gap(12), s.Align(s.Center)), k).
		Style(colorsTo(180, true))
	el.Children(func() {
		if iconName != "" {
			ui.Box().Style(s.Width(52), s.Height(52), s.Radius(16), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
				s.Background(accent.bg), s.BorderWidth(1), s.BorderColor(accent.border)).
				Children(func() {
					contentIcon(iconName, 24, nil)
				})
		}
		if !unset(title) {
			ui.Text(title).Style(s.FontSize(scaled(16)), s.FontWeight(600), s.TextColor(k.text), s.TextAlign(s.Center))
		}
		if subtitle != "" {
			ui.Text(subtitle).Style(s.FontSize(scaled(13)), s.TextColor(k.textMuted), s.TextAlign(s.Center), s.MaxWidth(320))
		}
		if actionLabel != "" {
			b := ui.PrimaryButton(actionLabel).Style(s.Margin(6, 0, 0, 0))
			if onAction != nil {
				b.OnClick(onAction)
			}
		}
	})
	return el
}

// stepProgress draws a calm horizontal connecting progress indicator with
// checkmarks for completed steps (< active()) and a highlighted active step.
func stepProgress(steps []string, active func() int) ui.Element {
	k := colorsOf()
	accent := toneOf(toneAccent)
	good := toneOf(toneGood)
	const (
		stepTodo = iota
		stepActive
		stepDone
	)
	row := ui.Row().Style(s.Width(s.Percent(100)), s.Align(s.Center), s.Justify(s.Center), s.Gap(6))
	row.Children(func() {
		for i, step := range steps {
			state := func() int {
				switch n := active(); {
				case i < n:
					return stepDone
				case i == n:
					return stepActive
				}
				return stepTodo
			}
			ui.Column().Key(i).Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
				ui.Box().Style(s.Width(22), s.Height(22), s.Radius(11), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
					s.Background(k.hover), s.BorderWidth(1), s.BorderColor(k.panelBorder),
					s.When(func() bool { return state() == stepDone }, s.Background(good.bg), s.BorderColor(good.border)),
					s.When(func() bool { return state() == stepActive }, s.Background(accent.bg), s.BorderColor(k.accent), s.BorderWidth(1.5)),
					colorsTo(160, false)).
					Children(func() {
						ui.Show(func() bool { return state() == stepDone }, func() {
							ui.Icon(icon("check")).Style(s.Width(12), s.Height(12), s.TextColor(good.fg))
						}, func() {
							ui.Text(strconv.Itoa(i+1)).Style(s.FontSize(scaled(11)), s.FontWeight(600), s.TextColor(k.textFaint), s.SingleLine(true),
								s.When(func() bool { return state() == stepActive }, s.TextColor(accent.fg)))
						})
					})
				ui.Text(step).Style(s.FontSize(scaled(11.5)), s.FontWeight(400), s.TextColor(k.textFaint), s.SingleLine(true),
					s.When(func() bool { return state() == stepDone }, s.FontWeight(500), s.TextColor(k.textMuted)),
					s.When(func() bool { return state() == stepActive }, s.FontWeight(600), s.TextColor(k.text)))
			})
			if i < len(steps)-1 {
				ui.Box().Style(s.Height(1.5), s.Grow(1), s.MinWidth(18), s.MaxWidth(48), s.Radius(1), s.Margin(0, 2, 18, 2), s.Background(k.tabSep),
					s.When(func() bool { return i < active() }, s.Background(k.ok.Alpha(0.55))), colorsTo(180, false))
			}
		}
	})
	return row
}

// noticeSurfaces are the faces of calmNoticeCard by tone: the panel's,
// tinted toward the tone's dot.
var noticeSurfaces = func() (out [toneDanger + 1]s.Color) {
	for tone := range out {
		if badgeTone(tone) == toneNeutral {
			out[tone] = colorsOf().panel
			continue
		}
		l, d := tonePalette(false, badgeTone(tone)), tonePalette(true, badgeTone(tone))
		out[tone] = pair(lightColors.panel.MixOklab(l.dot, 0.055), darkColors.panel.MixOklab(d.dot, 0.095))
	}
	return out
}()

// calmNoticeCard draws a structured, calm actionable error, reconnect, or
// status card with an icon medallion, title, detail copy, and action buttons.
func calmNoticeCard[T, D ui.StringValue](tone badgeTone, iconName string, title T, detail D, actions ...noticeAction) ui.Element {
	c := ui.Current()
	k := colorsOf()
	t := toneOf(tone)
	el := ui.Column().Style(s.Radius(cardR), s.Background(noticeSurfaces[tone]), s.BorderWidth(1), s.BorderColor(t.border),
		s.Shadow(s.BoxShadow{Y: 2, Blur: 10, Spread: -2, Color: k.shadow}), s.Padding(14, 16), s.Gap(10), colorsTo(160, true))
	el.Children(func() {
		ui.Row().Style(s.Gap(10), s.Align(s.Start)).Children(func() {
			ui.Box().Style(s.Width(28), s.Height(28), s.Radius(8), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
				s.Background(t.bg), s.BorderWidth(1), s.BorderColor(t.border)).
				Children(func() {
					if iconName != "" {
						toneIcon(iconName, 16, tone)
					} else {
						ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(t.dot))
					}
				})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
				if !unset(title) {
					ui.Text(title).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text))
				}
				if !unset(detail) {
					ui.Text(detail).Style(s.FontSize(scaled(12.5)), s.TextColor(k.textMuted))
				}
			})
		})
		if len(actions) > 0 {
			size := c.Size()
			ui.Row().Style(s.Wrap(true), s.Gap(8), s.Align(s.Center), s.Padding(func() s.Edges {
				leftPad := float32(38)
				if w := size.Get().Width; w > 0 && w < 520 {
					leftPad = 0
				}
				return s.Pad(2, 0, 0, leftPad)
			})).Children(func() {
				for i, act := range actions {
					if act.Label == "" {
						continue
					}
					var btn ui.Element
					if act.Primary {
						btn = ui.PrimaryButton(act.Label).Key(i)
					} else {
						btn = ui.Button(act.Label).Key(i)
					}
					if act.OnClick != nil {
						btn.OnClick(act.OnClick)
					}
					if act.Focus {
						btn.AutoFocus()
					}
					if act.Disabled != nil {
						btn.Disabled(act.Disabled)
					}
				}
			})
		}
	})
	return el
}

// compactProgressBar draws a sleek, rounded horizontal progress bar for file
// transfer chips and compact rows. progress is clamped to [0, 1].
func compactProgressBar(progress func() float32, tone badgeTone) ui.Element {
	k := colorsOf()
	t := toneOf(tone)
	fillCol := t.dot
	if tone == toneNeutral {
		fillCol = k.textMuted
	}
	return progressBar(progress, k.hover, func() s.Color { return fillCol })
}

// progressBar is a rounded bar of the colors track and fill, fill followed
// as it changes.
func progressBar(progress func() float32, back s.Color, fill func() s.Color) ui.Element {
	track := ui.Box().Style(s.Height(5), s.Width(s.Percent(100)), s.Radius(999), s.Overflow(s.Clip), s.Background(back), colorsTo(150, false))
	track.Children(func() {
		ui.Box().Style(s.Height(5), s.Radius(999), s.Background(fill),
			s.Width(func() s.Length {
				clamped := progress()
				if math.IsNaN(float64(clamped)) || clamped < 0 {
					clamped = 0
				} else if clamped > 1 {
					clamped = 1
				}
				return s.Percent(clamped * 100)
			}),
			ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}, Width: true, Colors: true}))
	})
	return track
}
