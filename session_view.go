// Session canvas, RDP host view, connecting/failed states, floating pill,
// session panel, stats HUD, and file transfer UI.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"errors"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

// rdpView is the title bar over the embedded Remote Desktop control; the
// native window covers the rest.
func (a *app) rdpView(c *ui.Context, t *tab) {
	k := colorsOf(c)
	full := a.win != nil && a.win.IsFullScreen()
	ui.Column(c).Fill().Draw(func(p *ui.Painter, r ui.Rect) { paintBackground(p, r, k) }).Children(func() {
		if !full {
			a.titleBar(c, k, func() {
				a.tabsBar(c, k)
				if barTip(c, iconButton(c, k, "unplug", locales.Disconnect(), 30, 16), locales.Disconnect()+"  Ctrl+Alt+Shift+Q", true, false).Clicked() {
					a.closeTab(t)
				}
			})
		}
		ui.Box(c).Grow(1).MinHeight(0).Background(ui.RGBA(0, 0, 0, 1))
	})
	if t.rdp != nil && t == a.active && a.win != nil {
		// A dialog of the window, as the close question, would be under
		// the control: it steps aside while one shows.
		if a.modal() {
			t.rdp.Show(false)
			t.rdpAside = true
			return
		}
		w, h := win32.ClientRect(a.win.NativeHandle())
		if ww, _ := c.Size(); ww > 0 && w > 0 {
			a.winScale = float32(w) / ww
		}
		top := a.rdpTop(full)
		t.rdp.Fit(0, top, w, h-top)
		t.rdp.Show(true)
		t.rdp.Raise()
		if t.rdpAside {
			// Back from the dialog: the keyboard returns to the remote.
			t.rdp.Focus()
			t.rdpAside = false
		}
		a.scheduleRDPResize(t, w, h-top)
	}
}

// rdpTop is the height of the title bar over the Remote Desktop control,
// in the window's pixels.
func (a *app) rdpTop(full bool) int32 {
	if full {
		return 0
	}
	s := a.winScale
	if s <= 0 {
		s = 1
	}
	return int32(math.Round(float64(titleH * s)))
}

// connectingView is a tab getting its session: connecting, waiting for
// the first frame, or reconnecting after a drop.
func (a *app) connectingView(c *ui.Context, t *tab) {
	k := colorsOf(c)
	cancelConnect := func() {
		switch {
		case t.rc.active:
			// The tab stays, with the error and Retry.
			t.cancelReconnect()
			if t.cancel != nil {
				t.cancel()
			}
		default:
			a.closeTab(t)
		}
	}
	if !a.modal() && c.Shortcut(0, ui.KeyEscape) {
		cancelConnect()
	}
	a.page(c, k, func() { a.tabsBar(c, k) }, func() {
		w, _ := c.Size()
		ui.Column(c).Grow(1).Center().Padding(0, 16, titleH, 16).Children(func() {
			if t.rc.active && !t.connecting {
				detail := locales.ReconnectingCalmDetail(t.rc.attempt+1, viewer.ReconnectAttempts)
				if t.errText != "" {
					detail += "\n" + t.errText
				}
				var actions []noticeAction
				if !a.modal() {
					actions = []noticeAction{
						{Label: locales.ReconnectNow(), Primary: true, OnClick: func() { a.reconnectNow(t) }},
						{Label: locales.Cancel(), OnClick: cancelConnect},
					}
				}
				calmNoticeCard(c, toneWarn, "rotate-ccw",
					locales.ReconnectingCalmTitle(t.rc.server),
					detail,
					actions...,
				).Width(min(440, w-32))
				return
			}
			card(ui.Column(c).Width(min(420, w-32)).Padding(28, 24).Gap(12).AlignItems(ui.Center), k).Children(func() {
				stepProgress(c, []string{
					locales.StepLabelConnect(),
					locales.StepLabelAuthenticate(),
					locales.StepLabelFirstFrame(),
				}, t.stage)
				ui.Spinner(c).Margin(6, 0, 2, 0)
				ui.Text(c, t.step()).FontSize(17).FontWeight(700).TextColor(k.text).TextAlign(ui.Center)
				ui.Text(c, t.target).FontSize(13).TextColor(k.textMuted).TextAlign(ui.Center).Wrap()
				if t.stage == stageFirstFrame {
					ui.Text(c, locales.WaitingFirstFrameNote()).FontSize(12.5).TextColor(k.textMuted).TextAlign(ui.Center).Wrap()
				}
				if t.rc.active && t.errText != "" {
					ui.Text(c, t.errText).FontSize(12.5).TextColor(k.textMuted).TextAlign(ui.Center).Wrap()
				}
				if !a.modal() {
					if ui.Button(c, locales.Cancel()).Margin(6, 0, 0, 0).Clicked() {
						cancelConnect()
					}
					ui.Text(c, locales.EscToCancel()).FontSize(11.5).TextColor(k.textFaint).SingleLine()
				}
			})
		})
	})
}

// failedView is a tab whose connection failed or ended: calm recovery copy
// with Retry, Edit connection (when saved), and Close.
func (a *app) failedView(c *ui.Context, t *tab) {
	k := colorsOf(c)
	a.page(c, k, func() { a.tabsBar(c, k) }, func() {
		w, _ := c.Size()
		ui.Column(c).Grow(1).Center().Padding(0, 16, titleH, 16).Children(func() {
			glyph, title, hint := errorCopy(t.errKind)
			detail := hint + " " + locales.ErrReassurance()
			if t.errText != "" {
				detail += "\n" + t.errText
			}
			var actions []noticeAction
			if t.target != "" {
				actions = append(actions, noticeAction{
					Label:   locales.Retry(),
					Primary: true,
					OnClick: func() { a.retry(t) },
				})
			}
			if t.server != "" && slices.Contains(a.cfg.Servers, t.server) {
				srv := t.server
				actions = append(actions, noticeAction{
					Label:   locales.EditConnection(),
					OnClick: func() { a.editComputer(srv) },
				})
			}
			actions = append(actions, noticeAction{
				Label:   locales.Close(),
				OnClick: func() { a.closeTab(t) },
			})
			calmNoticeCard(c, toneDanger, glyph, title, detail, actions...).Width(min(440, w-32))
		})
	})
	a.editView(c, k)
}

// Session.

const pillW, pillH = 84, 20

// shortcutHint formats a session shortcut with the active modifier mask,
// e.g. "Ctrl+Alt+M", or "" when shortcuts are disabled.
func (a *app) shortcutHint(key string) string {
	prefix := keymap.ModifierPrefix(a.mods, false)
	if prefix == "" {
		return ""
	}
	return prefix + key
}

// tipWithShortcut joins a tooltip label with an optional shortcut chord.
func tipWithShortcut(label, shortcut string) string {
	if shortcut == "" {
		return label
	}
	return label + "  " + shortcut
}

func (a *app) sessionView(c *ui.Context, t *tab) {
	k := colorsOf(c)
	full := a.cfg.FullScreen
	chipShown := false
	bannerShown := false
	screenArea := func() {
		ww, _ := c.Size()
		ui.Box(c).Grow(1).MinHeight(0).Background(ui.RGBA(0, 0, 0, 1)).Children(func() {
			if t.sess == nil {
				return // the title bar's panel disconnected
			}
			a.screenView(c, t)
			if t.hpNote != "" {
				bannerShown = true
				top := float32(8)
				if full {
					top += pillH
				}
				ui.Box(c).Absolute().Top(top).Left(16).Width(max(ww-32, 0)).Bind(&a.hpBannerBox).Children(func() {
					banner(c, k, k.warn, t.hpNote, locales.Dismiss(), func() { t.hpNote = "" })
				})
			}
			if a.cfg.Stats {
				a.statsView(c, t)
			}
			activeXfer := t.activeTransfer()
			if activeXfer != nil && !t.menuOpen {
				chipShown = true
				a.transferChip(c, activeXfer)
			}
			if full {
				a.fullscreenPill(c, k, t, ww, activeXfer != nil)
			}
		})
	}
	if full {
		ui.Column(c).Fill().Background(ui.RGBA(0, 0, 0, 1)).Children(screenArea)
	} else {
		a.page(c, k, func() { a.sessionTitle(c, k, t) }, screenArea)
	}
	a.screenRect = t.screen.Bounds(c)
	if full && t.sess != nil {
		a.pillRect = a.pillBox.Bounds(c)
	} else {
		a.pillRect = ui.Rect{}
	}
	if bannerShown && t.sess != nil {
		a.hpBannerRect = a.hpBannerBox.Bounds(c)
	} else {
		a.hpBannerRect = ui.Rect{}
	}
	if chipShown && t.sess != nil {
		a.chipRect = a.chipBox.Bounds(c)
	} else {
		a.chipRect = ui.Rect{}
	}
}

// levelOf is the color, icon and words of the session's protection.
func (t *tab) levelOf(k *colors) (color ui.Color, glyph, text string) {
	level, kind := t.security()
	color, glyph, text = k.danger, "lock-open", locales.LevelUnencrypted()
	switch level {
	case viewer.LevelSecure:
		color, glyph, text = k.ok, "shield-check", locales.LevelSecure()
	case viewer.LevelEncrypted:
		color, glyph, text = k.warn, "lock", locales.LevelEncrypted()
	}
	return color, glyph, text + " · " + kind
}

// sessionName is the computer's name, or its address until it says one.
func (t *tab) sessionName() string {
	if t.name != "" {
		return t.name
	}
	return t.server
}

// sessionTitle is the title bar of a windowed session: the tabs, contextual
// state badges, and compact quick actions for the active tab.
func (a *app) sessionTitle(c *ui.Context, k *colors, t *tab) {
	a.tabsBar(c, k)
	if a.cfg.ViewOnly {
		pillBadge(c, "eye", locales.BadgeViewOnly(), toneWarn)
	}
	if t.ungrabbed && !a.cfg.ViewOnly {
		b := pillBadge(c, "key-round", locales.BadgeKeyboardUngrabbed(), toneNeutral)
		if sc := a.shortcutHint("G"); sc != "" {
			b.Tooltip(sc)
		}
	}
	ui.Row(c).Gap(4).AlignItems(ui.Center).Shrink(0).Children(func() {
		sessionToolButton(c, "activity", locales.TipConnectionStats(), "", a.cfg.Stats, func() {
			a.cfg.Stats = !a.cfg.Stats
			a.saveConfig()
		})
		fsIcon, fsTip := "maximize-2", locales.TipFullscreen()
		if a.cfg.FullScreen {
			fsIcon, fsTip = "minimize-2", locales.TipExitFullscreen()
		}
		sessionToolButton(c, fsIcon, fsTip, tipWithShortcut(fsTip, a.shortcutHint("Enter")), a.cfg.FullScreen, func() {
			a.toggleFullScreen()
		})
		menuBtn := sessionToolButton(c, "ellipsis", locales.SessionMenu(), tipWithShortcut(locales.SessionMenu(), a.shortcutHint("M")), t.menuOpen, func() {
			a.toggleMenu(t)
		})
		a.panelPopover(c, k, menuBtn, t)
		ui.Box(c).Size(1, 16).Margin(0, 3).Background(k.tabSep)
		sessionToolButton(c, "power", locales.TipDisconnect(), "", false, func() {
			a.disconnect()
		})
	})
}

// fullscreenPill draws a compact Yosei-style translucent edge handle along
// the top edge in fullscreen mode: live status dot, subtle grip bar, horizontal
// drag to reposition, and click to toggle the session popover.
func (a *app) fullscreenPill(c *ui.Context, k *colors, t *tab, ww float32, transferActive bool) {
	left := float32(a.cfg.PillPos) * max(ww-pillW, 0)
	dotColor, _, _ := t.levelOf(k)
	if transferActive {
		dotColor = k.accent
	}
	pill := ui.Row(c).Label(locales.SessionMenu()).Absolute().Top(0).Left(left).Size(pillW, pillH).
		Radius(0, 0, 10, 10).Center().Gap(7).Cursor(ui.CursorPointer).
		Tooltip(tipWithShortcut(locales.SessionMenu(), a.shortcutHint("M"))).
		Bind(&a.pillBox)
	active := pill.Hovered() || a.pill.on || t.menuOpen
	tint := ui.RGBA(18, 18, 22, 0.50)
	gripColor := ui.RGBA(255, 255, 255, 0.46)
	borderColor := ui.RGBA(255, 255, 255, 0.12)
	opacity := float32(0.74)
	if active {
		tint = ui.RGBA(18, 18, 22, 0.70)
		gripColor = ui.RGBA(255, 255, 255, 0.88)
		borderColor = ui.RGBA(255, 255, 255, 0.22)
		opacity = 1
	}
	pill.Material(glass.Glass{Style: glass.Regular, Tint: tint, Interactive: true}).
		Border(1, borderColor).
		Opacity(pill.Animate(pillOpacityKey{}, opacity, 150*time.Millisecond)).
		Transition(ui.ElementTransition{Colors: true, Duration: 150 * time.Millisecond})
	pill.Children(func() {
		halo := ui.Color{}
		if transferActive || active {
			halo = dotColor.Alpha(0.24)
		}
		ui.Box(c).Size(10, 10).Radius(5).Center().Shrink(0).Background(halo).
			Transition(ui.ElementTransition{Colors: true, Duration: 150 * time.Millisecond}).
			Children(func() {
				ui.Box(c).Size(6, 6).Radius(3).Background(dotColor)
			})
		ui.Box(c).Size(28, 3).Radius(1.5).Background(gripColor).Shrink(0).
			Transition(ui.ElementTransition{Colors: true, Duration: 150 * time.Millisecond})
		if a.cfg.ViewOnly {
			ui.Icon(c, icon("eye")).Size(11, 11).TextColor(k.warn).Shrink(0)
		}
	})
	pill.HandleInput(func(ev ui.InputEvent) bool { return a.dragPill(ev, t, left, ww) })
	a.panelPopover(c, k, pill, t)
}

// panelPopover shows the scrollable session panel below anchor while open.
func (a *app) panelPopover(c *ui.Context, k *colors, anchor ui.Element, t *tab) {
	ui.PopoverBase(c, anchor, &t.menuOpen, func(panel ui.Element) {
		_, wh := c.Size()
		margin := float32(titleH + 32)
		if a.cfg.FullScreen {
			margin = pillH + 32
		}
		maxH := min(max(wh-margin, 180), 520)
		panelLook(panel.Margin(8, 0, 0, 0).Width(332).Padding(6).Clip(), k)
		ui.Scroll(c).MaxHeight(maxH).WidthPercent(100).Children(func() {
			a.panel(c, k, t)
		})
	})
}

// toggleMenu opens the session panel for t when closed, or closes it when open.
func (a *app) toggleMenu(t *tab) {
	if t == nil {
		return
	}
	if t.menuOpen {
		t.menuOpen = false
		return
	}
	a.openMenu()
}

// dragPill moves the handle along the top edge; a click toggles the panel.
func (a *app) dragPill(ev ui.InputEvent, t *tab, left, ww float32) bool {
	switch ev.Kind {
	case ui.InputPointerDown:
		a.pill = pillDrag{on: true, grabX: ev.X, from: a.cfg.PillPos}
	case ui.InputPointerMove:
		if !a.pill.on {
			return false
		}
		if d := ev.X - a.pill.grabX; d > 3 || d < -3 || a.pill.moved {
			a.pill.moved = true
			if span := ww - pillW; span > 0 {
				a.cfg.PillPos = float64(min(max((left+d)/span, 0), 1))
			}
		}
	case ui.InputPointerUp:
		if !a.pill.on {
			return false
		}
		switch {
		case ev.Canceled:
			// The system took the press: no tap, and the drag goes back.
			a.cfg.PillPos = a.pill.from
		case a.pill.moved:
			a.saveConfig()
		default:
			a.toggleMenu(t)
		}
		a.pill = pillDrag{}
	default:
		return false
	}
	return true
}

type pillOpacityKey struct{}

type pillDrag struct {
	on, moved bool
	grabX     float32
	from      float64 // PillPos when the press began
}

// panelDivider is a faint line between the panel's groups.
func panelDivider(c *ui.Context, k *colors) {
	ui.Box(c).Height(1).Margin(4, 6).Background(k.panelBorder)
}

// sessionSummaryDetail formats the live status line for the session popover's
// header summary card: security level plus compact live FPS/RTT/codec metrics.
func (a *app) sessionSummaryDetail(t *tab, level string) string {
	var metrics []string
	if t.stats.fps > 0 {
		metrics = append(metrics, strconv.FormatFloat(t.stats.fps, 'f', 0, 64)+" fps")
	}
	if t.stats.link.RTT > 0 {
		metrics = append(metrics, strconv.FormatFloat(float64(t.stats.link.RTT.Microseconds())/1000, 'f', 1, 64)+" ms")
	}
	if t.mediaLive() {
		metrics = append(metrics, t.sess.Media)
	} else if !t.stats.at.IsZero() && t.stats.last.Encoding != 0 {
		metrics = append(metrics, viewer.EncodingName(t.stats.last.Encoding))
	}
	if len(metrics) == 0 {
		return level
	}
	return level + "\n" + strings.Join(metrics, " · ")
}

// panel is the session's menu, TigerVNC's F8 menu: opened from the title
// bar, the handle in full screen, or with the active shortcut keys.
func (a *app) panel(c *ui.Context, k *colors, t *tab) {
	if !a.cfg.Stats {
		a.sampleStats(c, t)
	}
	ui.Column(c).Padding(4).Gap(2).Children(func() {
		if a.cfg.FullScreen {
			a.panelTabs(c, k)
			if a.active != t {
				return // another tab shows, or t closed
			}
			panelDivider(c, k)
		}
		_, glyph, level := t.levelOf(k)
		settingsSummaryCard(c, glyph, t.sessionName(), a.sessionSummaryDetail(t, level), true)
		if t.sess.HighPerformance() {
			ui.Text(c, locales.StatsMode(t.mediaMode())).FontSize(12).TextColor(k.textMuted).Padding(4, 8, 2, 8).Wrap()
			if t.hpFailed && menuItem(c, k, "refresh-cw", locales.RetryHighPerformance(), k.accent).Clicked() {
				t.retryMedia()
				t.menuOpen = false
			}
		}
		panelDivider(c, k)
		ui.Row(c).Gap(12).Padding(4, 8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, locales.Scaling()).FontSize(13.5).TextColor(k.text).Grow(1)
			sel := selectOf(c, &a.cfg.Scaling, viewer.Scalings, scalingName).Width(140).Label(locales.Scaling())
			sel.Disabled(a.cfg.DynamicResolution)
			if sel.Changed() {
				a.saveConfig()
			}
		})
		if a.cfg.DynamicResolution {
			ui.Text(c, locales.DynamicResolutionScalingNote()).FontSize(11.5).TextColor(k.textMuted).Padding(0, 8, 4, 8).Wrap()
		}
		ui.Column(c).Padding(0, 6).Children(func() {
			if switchRow(c, k, locales.DynamicResolution(), &a.cfg.DynamicResolution) {
				t.dyn.Forget()
				t.dynUrgent = true
				a.saveConfig()
			}
			if t.dynHint {
				ui.Row(c).Gap(8).Padding(2, 2).AlignItems(ui.Center).Children(func() {
					ui.Text(c, locales.DynamicResolutionRefused()).FontSize(12.5).TextColor(k.warn).Wrap().Grow(1).MinWidth(0)
					if textButton(c, k, locales.Dismiss()).Clicked() {
						t.dynHint = false
					}
				})
			}
			if switchRow(c, k, locales.ViewOnly(), &a.cfg.ViewOnly) {
				if a.cfg.ViewOnly && a.sc != nil {
					a.sendKeys(a.sc.Reset())
				}
				a.saveConfig()
			}
			if switchRow(c, k, locales.FullScreen(), &a.cfg.FullScreen) {
				a.applyFullScreen()
			}
			if switchRow(c, k, locales.ShowStats(), &a.cfg.Stats) {
				a.saveConfig()
			}
			if switchRow(c, k, locales.AcceptClipboard(), &a.cfg.AcceptClipboard) {
				a.saveConfig()
			}
			if switchRow(c, k, locales.SendClipboard(), &a.cfg.SendClipboard) {
				a.saveConfig()
			}
		})
		fetch := a.cfg.AcceptClipboard && !a.cfg.ViewOnly
		files := t.sess.FileCopyAvailable()
		if fetch || files {
			panelDivider(c, k)
		}
		if fetch && menuItem(c, k, "clipboard-paste", locales.FetchClipboard(), ui.Color{}).Clicked() {
			a.requestClipboard()
			t.menuOpen = false
		}
		if files && menuItem(c, k, "download", locales.DownloadFile(), ui.Color{}).Clicked() {
			if t.dlPath == "" {
				t.dlPath = "/Users/" + a.tabUser(t) + "/"
			}
			t.dlOpen = true
			t.menuOpen = false
		}
		if len(t.xfers.List) > 0 {
			a.transfersView(c, k, t)
		}
		panelDivider(c, k)
		if menuItem(c, k, "sliders-horizontal", locales.TipSettings(), ui.Color{}).Clicked() {
			a.openSettingsFromSession()
		}
		if menuItem(c, k, "keyboard", locales.SendCtrlAltDel(), ui.Color{}).Clicked() {
			a.ctrlAltDel()
			t.menuOpen = false
		}
		if menuItem(c, k, "power", locales.Disconnect(), k.danger).Clicked() {
			t.menuOpen = false
			a.disconnect()
		}
		if scMenu, scFS := a.shortcutHint("M"), a.shortcutHint("Enter"); scMenu != "" {
			ui.Row(c).Padding(4, 10, 2, 10).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icon("keyboard")).Size(11, 11).TextColor(k.textFaint).Shrink(0)
				ui.Text(c, scMenu+" · "+scFS).FontSize(11).TextColor(k.textFaint).SingleLine().Ellipsis("…")
			})
		}
	})
}

// panelTabs lists the tabs at the top of the session panel in full
// screen, where the title bar with the tab strip is hidden: a click shows
// a tab, and its button closes it. The home tab leaves full screen.
func (a *app) panelTabs(c *ui.Context, k *colors) {
	ui.Column(c).Gap(2).Role(ui.RoleTabList).Children(func() {
		for _, t := range slices.Clone(a.tabs) { // a click can close one
			c := c.Key(t.id)
			name := t.sessionName()
			row := ui.Row(c).Padding(3, 4, 3, 10).Gap(9).AlignItems(ui.Center).Radius(9).Cursor(ui.CursorPointer).
				Role(ui.RoleTab).Selected(t == a.active).Label(name)
			if t == a.active {
				row.Background(k.tabActive)
			} else if row.Hovered() {
				row.Background(k.hover)
			}
			closed := false
			row.Children(func() {
				tabMark(c, k, t)
				ui.Text(c, name).FontSize(13.5).TextColor(k.text).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
				closed = iconButton(c, k, "x", locales.CloseTab(name), 24, 13).Clicked()
			})
			switch {
			case closed:
				a.closeTab(t)
			case row.Clicked():
				a.activate(t)
			}
		}
		if menuItem(c, k, "plus", locales.HomeTab(), ui.Color{}).Role(ui.RoleTab).Clicked() {
			a.activate(nil)
		}
	})
}

// transfersView lists the file transfers in the session panel, newest
// first (#43).
func (a *app) transfersView(c *ui.Context, k *colors, t *tab) {
	panelDivider(c, k)
	ui.Text(c, locales.Transfers()).FontSize(12).FontWeight(700).TextColor(k.textMuted).Padding(2, 8)
	for i := len(t.xfers.List) - 1; i >= 0; i-- {
		a.transferRow(c, k, t, t.xfers.List[i])
	}
}

func (a *app) transferRow(c *ui.Context, k *colors, t *tab, j *viewer.Transfer) {
	ui.Column(c).Key(j.ID).Gap(4).Padding(4, 8).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icon(transferGlyph(j))).Size(14, 14).TextColor(k.textMuted).Shrink(0)
			ui.Text(c, transferName(j)).FontSize(13).TextColor(k.text).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
			if t.xfers.CanResume(j) {
				label := locales.TransferResume()
				if j.State == viewer.TransferFailed {
					label = locales.TransferRetry()
				}
				if textButton(c, k, label).Clicked() {
					t.xfers.Resume(j)
				}
			}
			switch j.State {
			case viewer.TransferQueued, viewer.TransferRunning, viewer.TransferAsking, viewer.TransferInterrupted:
				if textButton(c, k, locales.Cancel()).Clicked() {
					t.xfers.Cancel(j)
				}
			default:
				if textButton(c, k, locales.Dismiss()).Clicked() {
					t.xfers.Dismiss(j)
				}
			}
		})
		if j.State != viewer.TransferDone && j.State != viewer.TransferCanceled && j.State != viewer.TransferFailed {
			tone := toneAccent
			switch j.State {
			case viewer.TransferQueued:
				tone = toneNeutral
			case viewer.TransferAsking, viewer.TransferInterrupted:
				tone = toneWarn
			}
			compactProgressBar(c, float32(j.Progress()), tone)
		}
		if d := transferDetail(j); d != "" {
			ui.Text(c, d).FontSize(11.5).TextColor(k.textFaint)
		}
		color := k.textMuted
		switch j.State {
		case viewer.TransferFailed:
			color = k.danger
		case viewer.TransferInterrupted:
			color = k.warn
		}
		ui.Text(c, transferState(j)).FontSize(11.5).TextColor(color).Wrap()
		for _, n := range transferNotes(j) {
			ui.Text(c, n).FontSize(11.5).TextColor(k.textMuted).Wrap()
		}
	})
}

// transferGlyph is the icon of a transfer's direction.
func transferGlyph(j *viewer.Transfer) string {
	if j.Dir == viewer.Download {
		return "download"
	}
	return "upload"
}

// transferDirectionLabel is the concise directional verb for a transfer chip.
func transferDirectionLabel(j *viewer.Transfer) string {
	if j.Dir == viewer.Download {
		return locales.TransferDownloading()
	}
	return locales.TransferSending()
}

// transferNotes says what an upload left on the Mac besides the files
// asked for: names it took instead, partial copies it could not remove.
func transferNotes(j *viewer.Transfer) []string {
	var notes []string
	switch r := j.Renamed(); len(r) {
	case 0:
	case 1:
		notes = append(notes, locales.TransferRenamed(path.Base(r[0].Made)))
	default:
		notes = append(notes, locales.TransferRenamedMore(len(r)))
	}
	switch len(j.Partials) {
	case 0:
	case 1:
		notes = append(notes, locales.TransferPartial(path.Base(j.Partials[0])))
	default:
		notes = append(notes, locales.TransferPartialMore(len(j.Partials)))
	}
	return notes
}

// transferChip shows the transfer under way while the panel is closed;
// a click opens the panel.
func (a *app) transferChip(c *ui.Context, j *viewer.Transfer) {
	pct := ""
	p := j.Progress()
	if p >= 0 && j.State == viewer.TransferRunning {
		pct = strconv.Itoa(int(p*100)) + "%"
	}
	chip := ui.ButtonBase(c).Label(locales.Transfers()).Absolute().Bottom(16).Right(16).
		MinWidth(210).MaxWidth(300).Padding(8, 12).Radius(12).Cursor(ui.CursorPointer).
		Bind(&a.chipBox)
	bg := ui.RGBA(22, 22, 26, 0.86)
	border := ui.RGBA(255, 255, 255, 0.12)
	shadow := ui.RGBA(0, 0, 0, 0.34)
	switch {
	case chip.Pressed():
		bg = ui.RGBA(34, 34, 40, 0.94)
		border = ui.RGBA(255, 255, 255, 0.22)
		shadow = ui.RGBA(0, 0, 0, 0.24)
	case chip.Hovered() || chip.FocusVisible():
		bg = ui.RGBA(30, 30, 36, 0.92)
		border = ui.RGBA(255, 255, 255, 0.20)
		shadow = ui.RGBA(0, 0, 0, 0.44)
	}
	chip.Background(bg).Border(1, border).Shadow(0, 6, 18, 0, shadow).
		Transition(ui.ElementTransition{Colors: true, Shadows: true, Duration: 140 * time.Millisecond})
	chip.Children(func() {
		ui.Column(c).WidthPercent(100).Gap(6).Children(func() {
			ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icon(transferGlyph(j))).Size(13, 13).TextColor(ui.Hex("#93c8ff")).Shrink(0)
				ui.Text(c, transferDirectionLabel(j)).FontSize(11.5).FontWeight(600).TextColor(ui.RGBA(255, 255, 255, 0.72)).SingleLine().Shrink(0)
				ui.Text(c, transferName(j)).FontSize(12).FontWeight(500).TextColor(ui.RGBA(255, 255, 255, 0.96)).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
				if pct != "" {
					ui.Text(c, pct).FontSize(11.5).FontWeight(600).TextColor(ui.Hex("#93c8ff")).SingleLine().Shrink(0)
				}
			})
			tone := toneAccent
			if j.State == viewer.TransferAsking {
				tone = toneWarn
			} else if j.State == viewer.TransferQueued {
				tone = toneNeutral
			}
			compactProgressBar(c, float32(p), tone)
		})
	})
	if chip.Clicked() {
		a.openMenu()
	}
}

// activeTransfer is the transfer the chip shows: the one under way, else
// the next waiting.
func (t *tab) activeTransfer() *viewer.Transfer {
	var queued *viewer.Transfer
	for _, j := range t.xfers.List {
		switch j.State {
		case viewer.TransferRunning, viewer.TransferAsking:
			return j
		case viewer.TransferQueued:
			if queued == nil {
				queued = j
			}
		}
	}
	return queued
}

func transferName(j *viewer.Transfer) string {
	if j.Count > 1 {
		return locales.TransferMore(j.Name, j.Count-1)
	}
	return j.Name
}

// transferDetail is "12.3 MB / 80.0 MB · 4.5 MB/s · 0:13 left".
func transferDetail(j *viewer.Transfer) string {
	if j.Total <= 0 || j.State == viewer.TransferDone || j.State == viewer.TransferCanceled {
		return ""
	}
	parts := []string{locales.TransferBytes(bytesText(j.Done), bytesText(j.Total))}
	if j.State == viewer.TransferRunning {
		if r := j.Rate(); r > 0 {
			parts = append(parts, locales.TransferRate(bytesText(int64(r))))
		}
		if d, ok := j.Left(); ok {
			parts = append(parts, locales.TransferLeft(viewer.FormatLeft(d)))
		}
	}
	return strings.Join(parts, " · ")
}

func transferState(j *viewer.Transfer) string {
	switch j.State {
	case viewer.TransferQueued:
		return locales.TransferQueued()
	case viewer.TransferRunning:
		if n, total := j.FileIndex(); n > 0 && total > 1 {
			return locales.TransferFile(n, total)
		}
		return locales.TransferRunning()
	case viewer.TransferAsking:
		return locales.TransferAsking()
	case viewer.TransferInterrupted:
		return locales.TransferInterrupted()
	case viewer.TransferDone:
		if j.Dir == viewer.Upload {
			return locales.TransferSent(j.Remote)
		}
		if len(j.Paths) == 0 {
			return locales.TransferNothingSaved()
		}
		return locales.DownloadDone(j.Paths[0])
	case viewer.TransferCanceled:
		return locales.TransferCanceled()
	}
	var fe *viewer.FilesError
	switch {
	case errors.Is(j.Err, viewer.ErrNoFiles):
		return locales.TransferNoFiles()
	case errors.Is(j.Err, viewer.ErrTransferClosed):
		return locales.TransferFailed(locales.TransferClosed())
	case errors.As(j.Err, &fe):
		return locales.TransferFilesFailed(fe.Failed, fe.Total, fe.First.Error())
	case j.Err != nil:
		return locales.TransferFailed(j.Err.Error())
	}
	return locales.TransferFailed("")
}

// sampleStats refreshes the per-second telemetry snapshot for t and
// schedules the next tick.
func (a *app) sampleStats(c *ui.Context, t *tab) {
	now := c.Now()
	if d := now.Sub(t.stats.at); d >= time.Second {
		s := t.sess.Stats()
		t.stats.link = t.sess.Link()
		if !t.stats.at.IsZero() {
			p, sec := t.stats.last, d.Seconds()
			n, ns, bytes := s.Updates-p.Updates, s.DecodeNs-p.DecodeNs, s.Bytes-p.Bytes
			if t.mediaLive() { // the media stream's pictures, not the framebuffer's
				shown := s.MediaShown - p.MediaShown
				n, ns, bytes = s.MediaDecoded-p.MediaDecoded, s.MediaDecodeNs-p.MediaDecodeNs, s.MediaBytes-p.MediaBytes
				t.stats.fps = float64(shown) / sec
				t.stats.dropped = float64(max(n-shown, 0)) / sec
			} else {
				t.stats.fps = float64(n) / sec
			}
			t.stats.decodeMs = 0
			if n > 0 {
				t.stats.decodeMs = float64(ns) / float64(n) / 1e6
			}
			t.stats.mbps = float64(bytes) * 8 / sec / 1e6
			t.stats.keys = float64(s.MediaKeys - p.MediaKeys)
			t.stats.keyMB = float64(s.MediaKeyBytes-p.MediaKeyBytes) / 1e6
			t.stats.recovery = s.MediaRecoveryMs
		}
		t.stats.at, t.stats.last = now, s
	}
	c.After(time.Second)
}

// statsTopOffset keeps the stats HUD clear of the High Performance fallback
// banner and the fullscreen edge handle pill.
func (a *app) statsTopOffset(t *tab) float32 {
	if t != nil && t.hpNote != "" {
		if a.hpBannerRect.H > 0 {
			bannerTop := float32(8)
			if a.cfg.FullScreen {
				bannerTop += pillH
			}
			return bannerTop + a.hpBannerRect.H + 8
		}
		top := float32(68)
		if a.cfg.FullScreen {
			top += pillH
		}
		return top
	}
	if a.cfg.FullScreen {
		return pillH + 8
	}
	return 10
}

// statsView is the non-blocking top-left telemetry HUD, refreshed each second
// from the session's counters. It passes all pointer and keyboard input through
// to the remote canvas underneath.
func (a *app) statsView(c *ui.Context, t *tab) {
	a.sampleStats(c, t)
	k := colorsOf(c)
	enc := "no"
	if t.sess.Encrypted() {
		enc = "yes"
	}
	n := func(f float64, prec int) string { return strconv.FormatFloat(f, 'f', prec, 64) }
	l := t.stats.link
	rtt, q, auto, colour := "—", "—", "no", "low"
	if l.RTT > 0 {
		rtt = n(float64(l.RTT.Microseconds())/1000, 1)
	}
	if l.Quality >= 0 {
		q = strconv.Itoa(l.Quality)
	}
	if l.Auto {
		auto = "yes"
	}
	if l.FullColour {
		colour = "full"
	}
	dotCol, _, _ := t.levelOf(k)
	modeText := t.statsMode()
	encodingText := ""
	requestedText := ""
	droppedText := ""
	if t.mediaLive() {
		droppedText = locales.StatsDropped(n(t.stats.dropped, 0))
	} else {
		encodingText = locales.StatsEncoding(viewer.EncodingName(t.stats.last.Encoding))
		requestedText = locales.StatsRequested(auto, colour, viewer.EncodingName(l.Encoding), q)
	}
	keysText := ""
	if t.mediaLive() && t.stats.keys > 0 {
		keysText = locales.StatsKeys(strconv.FormatInt(int64(t.stats.keys), 10), n(t.stats.keyMB, 1))
	}
	if t.mediaLive() && t.stats.recovery > 0 {
		if keysText != "" {
			keysText += " · "
		}
		keysText += locales.StatsRecovery(strconv.FormatInt(t.stats.recovery, 10))
	}
	cacheText := ""
	if hits, misses := l.CacheHits, l.CacheMisses; hits+misses > 0 {
		cacheText = locales.StatsCache(strconv.FormatInt(hits, 10), strconv.FormatInt(misses, 10),
			strconv.FormatInt(l.CopyRects, 10), strconv.FormatInt(l.CursorHits, 10))
	}
	mixedText := ""
	if len(l.Encodings) > 1 {
		mixedText = locales.StatsEncodings(encodingSummary(l.Encodings))
	}
	limitedText := ""
	if s := t.stats.last; t.mediaLive() && s.MediaFrameRate30 {
		limitedText = locales.StatsFrameRate30()
	} else if t.mediaLive() && s.MediaDecodeCapKbps > 0 {
		limitedText = locales.StatsDecodeCap(strconv.Itoa(s.MediaDecodeCapKbps))
	}

	hud := ui.Column(c).Absolute().Top(a.statsTopOffset(t)).Left(10).MaxWidth(440).
		Padding(8, 11).Radius(11).Gap(5).
		Background(ui.RGBA(18, 18, 22, 0.78)).Border(1, ui.RGBA(255, 255, 255, 0.12)).
		Shadow(0, 4, 16, 0, ui.RGBA(0, 0, 0, 0.30)).
		PassThrough().IgnoreInput(true)

	hud.Children(func() {
		// Primary scannable telemetry strip: live dot · FPS · Bitrate · Decode · Mode/Encoding.
		primary := []string{
			locales.StatsFps(n(t.stats.fps, 0)),
			locales.StatsBitrate(n(t.stats.mbps, 1)),
			locales.StatsDecode(n(t.stats.decodeMs, 1)),
		}
		if modeText != "" {
			primary = append(primary, modeText)
		} else if encodingText != "" {
			primary = append(primary, encodingText)
		}
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(6, 6).Radius(3).Background(dotCol).Shrink(0)
			ui.Text(c, strings.Join(primary, " · ")).FontSize(11.5).FontWeight(600).
				TextColor(ui.RGBA(255, 255, 255, 0.96)).Wrap().Grow(1).MinWidth(0)
		})

		ui.Box(c).Height(1).Background(ui.RGBA(255, 255, 255, 0.09))

		// Secondary link & session line: Resolution · Line/RTT · Encryption.
		secParts := []string{
			locales.StatsResolution(sizeText(t.sess.Size())),
			locales.StatsLink(strconv.FormatInt(l.Kbps, 10), rtt),
			locales.StatsEncrypted(enc),
		}
		if st := l.State.String(); st != "" {
			secParts = append(secParts, locales.StatsLinkState(st))
		}
		ui.Text(c, strings.Join(secParts, " · ")).FontSize(10.5).TextColor(ui.RGBA(255, 255, 255, 0.74)).Wrap()

		// Stream / codec detail line (only non-empty relevant fields).
		var streamParts []string
		if modeText != "" && encodingText != "" {
			streamParts = append(streamParts, encodingText)
		}
		if dec := t.statsDecoder(); dec != "" {
			streamParts = append(streamParts, dec)
		}
		if droppedText != "" {
			streamParts = append(streamParts, droppedText)
		}
		if keysText != "" {
			streamParts = append(streamParts, keysText)
		}
		if requestedText != "" {
			streamParts = append(streamParts, requestedText)
		}
		if len(streamParts) > 0 {
			ui.Text(c, strings.Join(streamParts, " · ")).FontSize(10.5).TextColor(ui.RGBA(255, 255, 255, 0.64)).Wrap()
		}

		// Optional cache / mixed-encoding detail when non-zero.
		var extraParts []string
		if cacheText != "" {
			extraParts = append(extraParts, cacheText)
		}
		if mixedText != "" {
			extraParts = append(extraParts, mixedText)
		}
		if len(extraParts) > 0 {
			ui.Text(c, strings.Join(extraParts, " · ")).FontSize(10).TextColor(ui.RGBA(255, 255, 255, 0.56)).Wrap()
		}

		// Decoder-limited throttle notice highlighted calmly in amber.
		if limitedText != "" {
			ui.Text(c, limitedText).FontSize(10.5).FontWeight(600).TextColor(ui.Hex("#fcd34d")).Wrap()
		}
	})
}

// mediaLive says High Performance's pictures are the ones on screen.
func (t *tab) mediaLive() bool { return t.sess.HighPerformance() && t.sess.Media != "" }

// statsMode is the HUD's mode line, empty without High Performance.
func (t *tab) statsMode() string {
	if !t.sess.HighPerformance() {
		return ""
	}
	return locales.StatsMode(t.mediaMode())
}

// statsDecoder is the HUD's line on the H.264 decoder, empty unless the
// last rectangle was H.264 (High Performance's is on the mode line).
func (t *tab) statsDecoder() string {
	if t.stats.last.Encoding != rfb.EncodingH264 {
		return ""
	}
	return locales.StatsDecoder(decoderName(t.sess.H264Decoder()))
}

type statsSample struct {
	at                           time.Time
	last                         viewer.Stats
	link                         rfb.LinkStats
	fps, decodeMs, mbps, dropped float64
	keys, keyMB                  float64
	recovery                     int64
}

// encodingSummary compacts per-encoding traffic for the HUD.
func encodingSummary(stats []rfb.EncodingStat) string {
	var b strings.Builder
	for _, e := range stats {
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString(viewer.EncodingName(e.Encoding))
		b.WriteByte(' ')
		b.WriteString(bytesText(e.Bytes))
		b.WriteString("/")
		b.WriteString(strconv.FormatInt(e.Rects, 10))
	}
	return b.String()
}

func bytesText(n int64) string {
	switch {
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	case n >= 1<<10:
		return strconv.FormatFloat(float64(n)/(1<<10), 'f', 1, 64) + " KB"
	default:
		return strconv.FormatInt(n, 10) + " B"
	}
}

func (a *app) screenView(c *ui.Context, t *tab) {
	s := t.sess
	var box ui.Element
	scaling := a.scaling()
	if scaling == "Fit" {
		box = ui.Box(c).Fill().Bind(&t.screen)
	} else {
		ui.ScrollBoth(c).Fill().Children(func() {
			box = ui.Box(c).Bind(&t.screen)
			w, h := s.Size()
			f := viewer.Place(scaling, a.cfg.Zoom, a.pxScale, 0, 0, w, h)
			box.Width(f.W).Height(f.H)
		})
	}
	// The remote cursor is a sprite of its own, drawn over the screen at
	// the latest local pointer position in every frame, so that it needs
	// no framebuffer update to move. The system cursor is hidden only over
	// the remote image.
	showCursor := s.CursorImage != nil && !a.cfg.ViewOnly
	w, h := s.Size()
	hovered := box.Hovered()
	if showCursor && hovered && t.overImage(viewer.Place(scaling, a.cfg.Zoom, a.pxScale, a.screenRect.W, a.screenRect.H, w, h)) {
		box.Cursor(ui.CursorNone)
	}
	if !a.winHooked {
		// Without the keyboard hook (macOS) the toolkit delivers typed
		// characters as InputText only to an element that takes text. The
		// remote desktop's own IME composes, so the local one stays off.
		box.Focusable().TextCaret(ui.Rect{}).InputMethod(false)
	}
	box.HandleInput(func(ev ui.InputEvent) bool { return a.pointer(t, c, ev) })
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		if p.Scale() != a.pxScale {
			// Another monitor, or its scale changed: the desktop follows at once.
			a.pxScale, t.dynUrgent = p.Scale(), true
			a.svc.Invalidate() // 1:1 and zoom sizes depend on it
		}
		a.followWindow(t, p, r)
		w, h := s.Size()
		f := viewer.Place(scaling, a.cfg.Zoom, a.pxScale, r.W, r.H, w, h)
		p.Image(s.Screen, ui.Rect{X: r.X + f.X, Y: r.Y + f.Y, W: f.W, H: f.H}, ui.FillBox)
		// The frame is the pointer's clock: the moves since the last one
		// go out as one, and one wheel pair goes with them.
		a.flushPointer(t, f, w, h)
		if a.perf != nil {
			a.painted(t, s.Shown)
		}
	})
	box.DrawOver(func(p *ui.Painter, r ui.Rect) {
		w, h := s.Size()
		f := viewer.Place(scaling, a.cfg.Zoom, a.pxScale, r.W, r.H, w, h)
		if !showCursor || !hovered || !t.overImage(f) {
			return
		}
		k := f.W / float32(w)
		cw, ch := s.CursorImage.Size()
		p.Image(s.CursorImage, ui.Rect{
			X: r.X + t.ptrX - float32(s.Hotspot.X)*k, Y: r.Y + t.ptrY - float32(s.Hotspot.Y)*k,
			W: float32(cw) * k, H: float32(ch) * k,
		}, ui.FillBox)
	})
}

// overImage reports whether the pointer is over the remote image shown at
// f in the screen box, not the bars around it.
func (t *tab) overImage(f ui.Rect) bool {
	return t.ptrX >= f.X && t.ptrY >= f.Y && t.ptrX < f.X+f.W && t.ptrY < f.Y+f.H
}
