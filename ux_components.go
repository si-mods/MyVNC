// Reusable Yosei-inspired UI components: calm summary cards, centered empty
// states, connecting step progress, actionable notice cards, and sleek
// compact progress bars.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"math"
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"
)

// noticeAction is an action button shown inside calmNoticeCard.
type noticeAction struct {
	Label   string
	Primary bool
	OnClick func()
}

// settingsSummaryCard draws a compact header summary card for Settings pages
// or the Session popover, showing an icon medallion, title, concise status
// detail, and an optional live status indicator dot.
func settingsSummaryCard(c *ui.Context, iconName, title, detail string, live bool) ui.Element {
	k := colorsOf(c)
	accent := toneOf(c, toneAccent)
	tileBg, tileBorder, tileFg := k.hover, k.panelBorder, k.textMuted
	if live {
		tileBg, tileBorder, tileFg = accent.bg, accent.border, accent.fg
	}
	el := card(ui.Row(c).Gap(12).Padding(12, 14).AlignItems(ui.Center), k).
		Transition(ui.ElementTransition{Colors: true, Shadows: true, Duration: 160 * time.Millisecond})
	el.Children(func() {
		ui.Box(c).Size(34, 34).Radius(10).Center().Shrink(0).
			Background(tileBg).Border(1, tileBorder).
			Transition(ui.ElementTransition{Colors: true, Duration: 150 * time.Millisecond}).
			Children(func() {
				if iconName != "" {
					ui.Icon(c, icon(iconName)).Size(17, 17).TextColor(tileFg)
				}
			})
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Row(c).Gap(7).AlignItems(ui.Center).MinWidth(0).Children(func() {
				ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(k.text).SingleLine().Ellipsis("…")
				if live {
					ui.Box(c).Size(12, 12).Radius(6).Center().Shrink(0).Background(k.ok.Alpha(0.20)).Children(func() {
						ui.Box(c).Size(6, 6).Radius(3).Background(k.ok)
					})
				}
			})
			if detail != "" {
				ui.Text(c, detail).FontSize(12.5).TextColor(k.textMuted).Wrap()
			}
		})
	})
	return el
}

// emptyStateCard draws a warm, calm centered empty-state card with an icon
// medallion, title, subtitle, and optional primary action button.
func emptyStateCard(c *ui.Context, iconName, title, subtitle, actionLabel string, onAction func()) ui.Element {
	k := colorsOf(c)
	accent := toneOf(c, toneAccent)
	el := card(ui.Column(c).MaxWidth(420).WidthPercent(100).AlignSelf(ui.Center).
		Padding(36, 28).Gap(12).AlignItems(ui.Center), k).
		Transition(ui.ElementTransition{Colors: true, Shadows: true, Duration: 180 * time.Millisecond})
	el.Children(func() {
		if iconName != "" {
			ui.Box(c).Size(52, 52).Radius(16).Center().Shrink(0).
				Background(accent.bg).Border(1, accent.border).
				Children(func() {
					ui.Icon(c, icon(iconName)).Size(24, 24).TextColor(accent.fg)
				})
		}
		if title != "" {
			ui.Text(c, title).FontSize(16).FontWeight(600).TextColor(k.text).TextAlign(ui.Center).Wrap()
		}
		if subtitle != "" {
			ui.Text(c, subtitle).FontSize(13).TextColor(k.textMuted).TextAlign(ui.Center).MaxWidth(320).Wrap()
		}
		if actionLabel != "" {
			b := ui.PrimaryButton(c, actionLabel).Margin(6, 0, 0, 0)
			if onAction != nil {
				b.OnClick(onAction)
			}
		}
	})
	return el
}

// stepProgress draws a calm horizontal connecting progress indicator with
// checkmarks for completed steps (< activeIdx) and a highlighted active step.
func stepProgress(c *ui.Context, steps []string, activeIdx int) ui.Element {
	k := colorsOf(c)
	accent := toneOf(c, toneAccent)
	good := toneOf(c, toneGood)
	row := ui.Row(c).WidthPercent(100).AlignItems(ui.Center).Justify(ui.Center).Gap(6)
	row.Children(func() {
		for i, step := range steps {
			done := i < activeIdx
			active := i == activeIdx
			ui.Column(c).Key(i).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
				var circleBg, circleBorder, labelCol ui.Color
				var borderW float32 = 1
				weight := 400
				switch {
				case done:
					circleBg, circleBorder, labelCol = good.bg, good.border, k.textMuted
					weight = 500
				case active:
					circleBg, circleBorder, labelCol = accent.bg, k.accent, k.text
					borderW, weight = 1.5, 600
				default:
					circleBg, circleBorder, labelCol = k.hover, k.panelBorder, k.textFaint
				}
				ui.Box(c).Size(22, 22).Radius(11).Center().Shrink(0).
					Background(circleBg).Border(borderW, circleBorder).
					Transition(ui.ElementTransition{Colors: true, Duration: 160 * time.Millisecond}).
					Children(func() {
						if done {
							ui.Icon(c, icon("check")).Size(12, 12).TextColor(good.fg)
						} else {
							numCol := k.textFaint
							if active {
								numCol = accent.fg
							}
							ui.Text(c, strconv.Itoa(i+1)).FontSize(11).FontWeight(600).TextColor(numCol).SingleLine()
						}
					})
				ui.Text(c, step).FontSize(11.5).FontWeight(weight).TextColor(labelCol).SingleLine()
			})
			if i < len(steps)-1 {
				lineCol := k.tabSep
				if i < activeIdx {
					lineCol = k.ok.Alpha(0.55)
				}
				ui.Box(c).Height(1.5).Grow(1).MinWidth(18).MaxWidth(48).Radius(1).
					Margin(0, 2, 18, 2).Background(lineCol).
					Transition(ui.ElementTransition{Colors: true, Duration: 180 * time.Millisecond})
			}
		}
	})
	return row
}

// calmNoticeCard draws a structured, calm actionable error, reconnect, or
// status card with an icon medallion, title, detail copy, and action buttons.
func calmNoticeCard(c *ui.Context, tone badgeTone, iconName, title, detail string, actions ...noticeAction) ui.Element {
	k := colorsOf(c)
	t := toneOf(c, tone)
	mixRatio := float32(0.055)
	if c.Theme().Dark {
		mixRatio = 0.095
	}
	surfaceBg := k.panel
	if tone != toneNeutral {
		surfaceBg = k.panel.MixOklab(t.dot, mixRatio)
	}
	el := ui.Column(c).Radius(cardR).Background(surfaceBg).Border(1, t.border).
		Shadow(0, 2, 10, -2, k.shadow).Padding(14, 16).Gap(10).
		Transition(ui.ElementTransition{Colors: true, Shadows: true, Duration: 160 * time.Millisecond})
	el.Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Start).Children(func() {
			ui.Box(c).Size(28, 28).Radius(8).Center().Shrink(0).
				Background(t.bg).Border(1, t.border).
				Children(func() {
					if iconName != "" {
						ui.Icon(c, icon(iconName)).Size(15, 15).TextColor(t.fg)
					} else {
						ui.Box(c).Size(8, 8).Radius(4).Background(t.dot)
					}
				})
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				if title != "" {
					ui.Text(c, title).FontSize(13.5).FontWeight(600).TextColor(k.text).Wrap()
				}
				if detail != "" {
					ui.Text(c, detail).FontSize(12.5).TextColor(k.textMuted).Wrap()
				}
			})
		})
		if len(actions) > 0 {
			leftPad := float32(38)
			if w, _ := c.Size(); w > 0 && w < 520 {
				leftPad = 0
			}
			ui.Row(c).Wrap().Gap(8).Padding(2, 0, 0, leftPad).AlignItems(ui.Center).Children(func() {
				for i, act := range actions {
					if act.Label == "" {
						continue
					}
					var btn ui.Element
					if act.Primary {
						btn = ui.PrimaryButton(c.Key(i), act.Label)
					} else {
						btn = ui.Button(c.Key(i), act.Label)
					}
					if act.OnClick != nil {
						btn.OnClick(act.OnClick)
					}
				}
			})
		}
	})
	return el
}

// compactProgressBar draws a sleek, rounded horizontal progress bar for file
// transfer chips and compact rows. progress is clamped to [0, 1].
func compactProgressBar(c *ui.Context, progress float32, tone badgeTone) ui.Element {
	k := colorsOf(c)
	t := toneOf(c, tone)
	clamped := progress
	if math.IsNaN(float64(clamped)) || clamped < 0 {
		clamped = 0
	} else if clamped > 1 {
		clamped = 1
	}
	fillCol := t.dot
	if tone == toneNeutral {
		fillCol = k.textMuted
	}
	track := ui.Box(c).Height(5).WidthPercent(100).Radius(999).Clip().Background(k.hover).
		Transition(ui.ElementTransition{Colors: true, Duration: 150 * time.Millisecond})
	track.Children(func() {
		ui.Box(c).Height(5).WidthPercent(clamped * 100).Radius(999).Background(fillCol).
			Transition(ui.ElementTransition{Width: true, Colors: true, Duration: 160 * time.Millisecond})
	})
	return track
}
