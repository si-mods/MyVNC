// Session canvas, RDP host view, connecting/failed states, floating pill,
// session panel, stats HUD, and file transfer UI.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"cmp"
	"errors"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

// black is the screen's surround.
var black = s.RGBA(0, 0, 0, 1)

// trackRect keeps *el's box in window DIPs in *dst as it paints, for the
// touch input; changed runs when it moved or resized. It forgets the box
// as the element goes.
func trackRect(el *ui.Element, dst *ui.Rect, changed func()) func(*ui.Painter, ui.Rect) {
	ui.OnCleanup(func() { *dst = ui.Rect{} })
	return func(*ui.Painter, ui.Rect) {
		if r := el.Bounds(); r != *dst {
			*dst = r
			if changed != nil {
				changed()
			}
		}
	}
}

// rdpView is the title bar over the embedded Remote Desktop control; the
// native window covers the rest.
func (a *app) rdpView(t *tab) {
	c := ui.Current()
	k := colorsOf()
	size := c.Size()
	keyed(a, func() bool { return a.win != nil && a.win.IsFullScreen() }, func(full bool) {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(a.paintBackground).Children(func() {
			if !full {
				a.titleBar(a.win, k, func() {
					a.tabsBar(k, true)
					barTip(iconButton(k, "unplug", locales.Disconnect(), 30, 16), locales.Disconnect()+"  Ctrl+Alt+Shift+Q", true, false).
						OnClick(a.on(func() { a.closeTab(t) }))
				})
			}
			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Background(black))
		})
		// The control follows the window's state and size as they change.
		type placing struct {
			rev  int
			w, h float32
		}
		ui.Watch(func() placing {
			sz := size.Get()
			return placing{a.rev.Get(), sz.Width, sz.Height}
		}, func(pl, _ placing) { a.placeRDP(t, full, pl.w) })
	})
}

// placeRDP shows the Remote Desktop control of t over the window under the
// title bar, ww DIPs wide, or hides it while a dialog shows.
func (a *app) placeRDP(t *tab, full bool, ww float32) {
	if t.rdp == nil || t != a.active || a.win == nil {
		return
	}
	// A dialog of the window, as the close question, would be under
	// the control: it steps aside while one shows.
	if a.modal() {
		t.rdp.Show(false)
		t.rdpAside = true
		return
	}
	w, h := win32.ClientRect(a.win.NativeHandle())
	if ww > 0 && w > 0 {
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

// slowConnect is how long a computer may take to answer before the wait
// says that it is long.
const slowConnect = 10 * time.Second

// connectingView is a tab getting its session: connecting, waiting for
// the first frame, or reconnecting after a drop.
func (a *app) connectingView(t *tab) {
	c := ui.Current()
	k := colorsOf()
	size := c.Size()
	cancelConnect := func() {
		switch {
		case t.mdp.isSwitching() && t.cancel != nil:
			t.cancel() // switchBack restores the previous connection
		case t.rc.active:
			// The tab stays, with the error and Retry.
			a.endReconnect(t)
			if t.cancel != nil {
				t.cancel()
			}
		default:
			a.closeTab(t)
		}
	}
	ui.Shortcut(0, ui.KeyEscape, a.on(func() {
		if !a.modal() {
			cancelConnect()
		}
	}))
	width := func(w float32) func() float32 { return func() float32 { return min(w, size.Get().Width-32) } }
	slow := ui.NewSignal(false)
	ui.Watch(a.is(t.waiting), func(waiting, was bool) {
		slow.Set(false)
		if waiting {
			return // for the user, not for the computer
		}
		if was {
			t.since = time.Now()
		}
		ui.OnCleanup(c.After(max(slowConnect-time.Since(t.since), 0), func() { slow.Set(true) }))
	})
	a.page(k, func() { a.tabsBar(k, false) }, func() {
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Padding(0, 16, titleH, 16)).Children(func() {
			// A dialog over the card takes nothing out of it, so that the card
			// keeps its size.
			keyed(a, func() bool { return t.rc.active }, func(reconnect bool) {
				if reconnect {
					a.ticker(func() {}) // counts down to the next try
					actions := []noticeAction{
						{Label: locales.ReconnectNow(), Primary: true, OnClick: a.on(func() { a.reconnectNow(t) }), Disabled: a.is(func() bool { return t.connecting || a.modal() })},
						{Label: locales.Cancel(), OnClick: a.on(cancelConnect), Disabled: a.is(a.modal)},
					}
					calmNoticeCard(toneWarn, "rotate-ccw",
						a.str(func() string { return locales.ReconnectingCalmTitle(t.rc.server) }),
						a.str(func() string {
							// One line either way, so that the buttons stay where
							// they are.
							detail := locales.ReconnectingNow(t.rc.attempt, viewer.ReconnectAttempts)
							if !t.connecting {
								left := math.Ceil(time.Until(t.rc.due).Seconds())
								detail = locales.ReconnectingCalmDetail(t.rc.attempt+1, viewer.ReconnectAttempts, int(max(left, 1)))
							}
							if t.errText != "" {
								detail += "\n" + t.errText
							}
							return detail
						}),
						actions...,
					).Style(s.Width(width(440)))
					return
				}
				card(ui.Column().Style(s.Width(width(420)), s.Padding(28, 24), s.Gap(12), s.Align(s.Center)), k).Children(func() {
					// A switch to MDP is one short step from a live session, not
					// a new connection to follow stage by stage.
					a.show(func() bool { return !t.mdp.isSwitching() }, func() {
						stepProgress([]string{
							locales.StepLabelConnect(),
							locales.StepLabelAuthenticate(),
							locales.StepLabelFirstFrame(),
						}, func() int {
							a.rev.Get()
							return t.stage
						})
					})
					ui.Spinner().Style(s.Margin(6, 0, 2, 0))
					ui.Text(a.str(func() string {
						if t.mdp.isSwitching() {
							return locales.MdpSwitching()
						}
						return t.step()
					})).Style(s.FontSize(scaled(17)), s.FontWeight(700), s.TextColor(k.text), s.TextAlign(s.Center))
					ui.Text(a.str(func() string {
						if t.mdp.isSwitching() {
							return t.sessionName()
						}
						return t.target
					})).Style(s.FontSize(scaled(13)), s.TextColor(k.textMuted), s.TextAlign(s.Center))
					a.show(func() bool { return t.stage == stageFirstFrame && !t.mdp.isSwitching() }, func() {
						ui.Text(locales.WaitingFirstFrameNote()).Style(s.FontSize(scaled(12.5)), s.TextColor(k.textMuted), s.TextAlign(s.Center))
					})
					a.show(func() bool { return slow.Get() && t.stage == stageConnect && !t.mdp.isSwitching() }, func() {
						ui.Text(locales.ConnectingSlow()).Style(s.FontSize(scaled(12.5)), s.TextColor(k.textMuted), s.TextAlign(s.Center))
					})
					aside := a.when(a.modal, s.Invisible(true))
					ui.Button(locales.Cancel()).Style(s.Margin(6, 0, 0, 0), aside).OnClick(a.on(cancelConnect))
					ui.Text(locales.EscToCancel()).Style(s.FontSize(scaled(11.5)), s.TextColor(k.textFaint), s.SingleLine(true), aside)
				})
			})
		})
	})
}

// failedView is a tab whose connection failed or ended: calm recovery copy
// with Retry, Edit connection (when saved), and Close.
func (a *app) failedView(t *tab) {
	c := ui.Current()
	k := colorsOf()
	size := c.Size()
	// Escape is the card's Close. One held down since it canceled the
	// connection does not close what it left.
	ui.Shortcut(0, ui.KeyEscape, a.on(func() {
		if !a.modal() && !c.ShortcutRepeated() {
			a.closeTab(t)
		}
	}))
	a.page(k, func() { a.tabsBar(k, false) }, func() {
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Padding(0, 16, titleH, 16)).Children(func() {
			type shown struct {
				kind        connErrorKind
				text        string
				takenOverBy string
				retry, edit bool
			}
			keyed(a, func() shown {
				return shown{t.errKind, t.errText, t.takenOverBy, t.target != "", t.server != "" && slices.Contains(a.cfg.Servers, t.server)}
			}, func(sh shown) {
				if sh.takenOverBy != "" {
					var actions []noticeAction
					if sh.retry {
						actions = append(actions, noticeAction{
							Label:   locales.SessionUseHere(),
							Primary: true,
							Focus:   true,
							OnClick: a.on(func() { a.retry(t) }),
						})
					}
					actions = append(actions, noticeAction{
						Label:   locales.Close(),
						OnClick: a.on(func() { a.closeTab(t) }),
					})
					calmNoticeCard(
						toneAccent,
						"monitor-play",
						locales.SessionTakenOverTitle(sh.takenOverBy),
						locales.SessionTakenOverDetail(),
						actions...,
					).Role(ui.RoleAlert).Style(s.Width(func() float32 { return min(440, size.Get().Width-32) }))
					return
				}
				glyph, title, hint := errorCopy(sh.kind)
				detail, tone := hint, toneDanger
				if sh.kind == errKindCanceled {
					tone = toneNeutral // nothing went wrong
				} else if sh.kind != errKindIdentity {
					detail += " " + locales.ErrReassurance()
				}
				if sh.text != "" {
					detail = strings.TrimPrefix(detail+"\n"+sh.text, "\n")
				}
				var actions []noticeAction
				closeTab := noticeAction{Label: locales.Close(), OnClick: a.on(func() { a.closeTab(t) })}
				if sh.kind == errKindIdentity {
					// The safe answer to what may be an attack leads.
					closeTab.Primary, closeTab.Focus = true, true
					actions = append(actions, closeTab)
				}
				if sh.retry {
					actions = append(actions, noticeAction{
						Label:   locales.Retry(),
						Primary: sh.kind != errKindIdentity,
						Focus:   sh.kind != errKindIdentity,
						OnClick: a.on(func() { a.retry(t) }),
					})
				}
				if sh.edit {
					srv := t.server
					actions = append(actions, noticeAction{
						Label:   locales.EditConnection(),
						OnClick: a.on(func() { a.editComputer(srv) }),
					})
				}
				if sh.kind != errKindIdentity {
					actions = append(actions, closeTab)
				}
				calmNoticeCard(tone, glyph, title, detail, actions...).Role(ui.RoleAlert).Style(s.Width(func() float32 { return min(440, size.Get().Width-32) }))
			})
		})
	})
	a.editView(k)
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

func (a *app) sessionView(t *tab) {
	c := ui.Current()
	k := colorsOf()
	size := c.Size()
	keyed(a, func() bool { return a.cfg.FullScreen }, func(full bool) {
		screenArea := func() {
			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Background(black)).Children(func() {
				a.show(func() bool { return t.sess != nil }, func() { // nil: the title bar's panel disconnected
					a.screenView(t)
					// Pressing what is over the screen leaves the focus with it, for
					// typing (KeepFocus).
					a.show(func() bool { return t.hpNote != "" }, func() {
						top := float32(8)
						if full {
							top += pillH
						}
						var el ui.Element
						ui.Box().Style(s.Position(s.Absolute), s.Top(top), s.Left(16), s.Width(func() float32 { return max(size.Get().Width-32, 0) })).
							Ref(&el).KeepFocus().Draw(trackRect(&el, &a.hpBannerRect, func() { c.Post(a.bump) })).Children(func() { // the stats move below it
							banner(k, k.warn, a.str(func() string { return t.hpNote }), locales.Dismiss(), a.on(func() { t.hpNote = "" }))
						})
					})
					a.show(func() bool { return t.hpNote == "" && t.ardConflictNote != "" }, func() {
						top := float32(8)
						if full {
							top += pillH
						}
						var el ui.Element
						ui.Box().Style(s.Position(s.Absolute), s.Top(top), s.Left(16), s.Width(func() float32 { return max(size.Get().Width-32, 0) })).
							Ref(&el).KeepFocus().Draw(trackRect(&el, &a.hpBannerRect, func() { c.Post(a.bump) })).Children(func() {
							banner(k, k.warn, a.str(func() string { return t.ardConflictNote }), locales.Dismiss(), a.on(func() { t.ardConflictNote = "" }))
						})
					})
					a.show(func() bool {
						return t.hpNote == "" && t.ardConflictNote == "" && t.mdp.showOfferBanner()
					}, func() {
						top := float32(8)
						if full {
							top += pillH
						}
						var el ui.Element
						ui.Box().Style(s.Position(s.Absolute), s.Top(top), s.Left(16), s.Width(func() float32 { return min(max(size.Get().Width-32, 0), 560) })).
							Ref(&el).KeepFocus().Draw(trackRect(&el, &a.hpBannerRect, func() { c.Post(a.bump) })).Children(func() {
							calmNoticeCard(
								toneAccent,
								"monitor-play",
								locales.MdpUpgradeAvailableTitle(),
								a.str(func() string {
									if t.mdp.offerPaired() {
										return locales.MdpUpgradeAvailableDetail()
									}
									return locales.MdpUpgradeAvailableDetail() + "\n" + locales.MdpUpgradePairingNote()
								}),
								noticeAction{Label: locales.MdpUpgradeNow(), Primary: true, OnClick: a.on(func() { a.upgradeTabToMDP(t) })},
								noticeAction{Label: locales.MdpUpgradeLater(), OnClick: a.on(func() { t.mdp.dismissOffer() })},
							)
						})
					})
					a.show(func() bool { return a.cfg.Stats }, func() { a.statsView(t) })
					keyed(a, func() *viewer.Transfer {
						if t.menuOpen {
							return nil
						}
						return t.chipTransfer()
					}, func(j *viewer.Transfer) {
						if j != nil {
							a.transferChip(t, j)
						}
					})
					if full {
						a.fullscreenPill(k, t)
					}
				})
			})
		}
		if full {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(black)).Children(screenArea)
		} else {
			a.page(k, func() { a.sessionTitle(k, t) }, screenArea)
		}
	})
}

// levelOf is the color, icon and words of the session's protection.
func (t *tab) levelOf(k *colors) (color s.Color, glyph, text string) {
	level, kind := t.security()
	color, glyph, text = k.danger, "lock-open", locales.LevelUnencrypted()
	switch level {
	case viewer.LevelSecure:
		color, glyph, text = k.ok, "shield", locales.LevelSecure()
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
func (a *app) sessionTitle(k *colors, t *tab) {
	a.tabsBar(k, false)
	a.show(func() bool { return a.cfg.ViewOnly }, func() {
		barBadge("eye", locales.BadgeViewOnly(), toneWarn, "")
	})
	a.show(func() bool { return t.ungrabbed && !a.cfg.ViewOnly }, func() {
		barBadge("key-round", locales.BadgeKeyboardUngrabbed(), toneNeutral, locales.KeyboardUngrabbedTip(cmp.Or(a.shortcutHint("G"), "none"))).
			Role(ui.RoleButton).Focusable().KeepFocus().Style(s.Cursor(s.CursorPointer), s.Hover(s.BorderColor(k.textMuted)), s.FocusVisible(s.BorderColor(k.textMuted))).
			OnClick(a.on(func() {
				t.ungrabbed = false
				a.syncKeyboardCapture()
			}))
	})
	// Pressing a tool leaves the focus with the remote screen, for typing.
	ui.Row().Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).KeepFocus().Children(func() {
		sessionToolButton("activity", locales.TipConnectionStats(), "", a.is(func() bool { return a.cfg.Stats }), a.on(func() {
			a.cfg.Stats = !a.cfg.Stats
			a.saveConfig()
		}))
		fsIcon, fsTip := "maximize", locales.TipFullscreen()
		if a.cfg.FullScreen {
			fsIcon, fsTip = "minimize", locales.TipExitFullscreen()
		}
		sessionToolButton(fsIcon, fsTip, tipWithShortcut(fsTip, a.shortcutHint("Enter")), a.is(func() bool { return a.cfg.FullScreen }), a.on(a.toggleFullScreen))
		menuBtn := sessionToolButton("more-horizontal", locales.SessionMenu(), tipWithShortcut(locales.SessionMenu(), a.shortcutHint("M")),
			a.is(func() bool { return t.menuOpen }), a.on(func() { a.toggleMenu(t) }))
		a.panelPopover(k, menuBtn, t)
		ui.Box().Style(s.Width(1), s.Height(16), s.Margin(0, 3), s.Background(k.tabSep))
		sessionToolButton("power", locales.TipDisconnect(), "", func() bool { return false }, a.on(func() { a.askCloseTab(t) }))
	})
}

// pillInk is the color of the state icons on the handle and of a transfer
// that needs a look on its chip, which are dark in a light window too.
var pillInk = darkInk(s.Hex("#fcd34d"))

// darkInk is the color of a duotone icon in ink on a dark surface.
func darkInk(ink s.Color) iconColor { return iconColor{ink: ink, body: iconBody(ink, true)} }

// fullscreenPill draws a compact Yosei-style translucent edge handle along
// the top edge in fullscreen mode: live status dot, subtle grip bar, horizontal
// drag to reposition, and click to toggle the session popover.
func (a *app) fullscreenPill(k *colors, t *tab) {
	size := ui.Current().Size()
	ww := func() float32 { return size.Get().Width }
	left := func() float32 { return float32(a.cfg.PillPos) * max(ww()-pillW, 0) }
	hover := ui.NewSignal(false)
	active := func() bool { return hover.Get() || a.is(func() bool { return a.pill.on || t.menuOpen })() }
	transferActive := a.is(func() bool { return t.activeTransfer() != nil })
	dotColor := func() s.Color {
		a.rev.Get()
		if t.activeTransfer() != nil || t.sess == nil {
			return k.accent
		}
		color, _, _ := t.levelOf(k)
		return color
	}
	fade := ui.Animate(&ui.Transition{Colors: true, Opacity: true, Animation: ui.Animation{Duration: hoverTime, Ease: ui.EaseOut}})
	var pill ui.Element
	pill = ui.Row().Label(locales.SessionMenu()).Style(s.Position(s.Absolute), s.Top(0), s.Left(a.num(left)), s.Width(pillW), s.Height(pillH),
		s.Radius(0, 0, 10, 10), s.Align(s.Center), s.Justify(s.Center), s.Gap(7), s.Cursor(s.CursorPointer),
		s.BorderWidth(1), s.BorderColor(s.RGBA(255, 255, 255, 0.12)), s.Opacity(0.74),
		s.When(active, s.BorderColor(s.RGBA(255, 255, 255, 0.22)), s.Opacity(1)), fade).
		Tooltip(tipWithShortcut(locales.SessionMenu(), a.shortcutHint("M"))).
		Ref(&pill).KeepFocus()
	pill.Draw(trackRect(&pill, &a.pillRect, nil))
	pill.OnHover(func(in bool) { hover.Set(in) })
	ui.Watch(active, func(on, _ bool) {
		tint := s.RGBA(18, 18, 22, 0.50)
		if on {
			tint = s.RGBA(18, 18, 22, 0.70)
		}
		pill.Material(glass.Glass{Style: glass.Regular, Tint: tint, Interactive: true})
	})
	pill.Children(func() {
		ui.Box().Style(s.Width(10), s.Height(10), s.Radius(5), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true), fade,
			s.Background(func() s.Color {
				if transferActive() || active() {
					return dotColor().Alpha(0.24)
				}
				return s.Transparent
			})).
			Children(func() {
				ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(dotColor))
			})
		ui.Box().Style(s.Width(28), s.Height(3), s.Radius(1.5), s.NoShrink(true), fade,
			s.Background(s.RGBA(255, 255, 255, 0.46)), s.When(active, s.Background(s.RGBA(255, 255, 255, 0.88))))
		a.show(func() bool { return a.cfg.ViewOnly }, func() {
			drawIcon("eye", 12, pillInk, nil)
		})
		a.show(func() bool { return t.ungrabbed && !a.cfg.ViewOnly }, func() {
			drawIcon("key-round", 12, pillInk, nil)
		})
	})
	pill.OnPointer(func(pe ui.PointerEvent) {
		ev := ptrEvent{X: pe.X, Y: pe.Y, Button: pe.Button}
		switch pe.Kind {
		case ui.PointerPress:
			ev.Kind = ptrDown
		case ui.PointerMove:
			ev.Kind = ptrMove
		case ui.PointerRelease:
			ev.Kind = ptrUp
		case ui.PointerCancel:
			ev.Kind, ev.Canceled = ptrUp, true
		default:
			return
		}
		if a.dragPill(ev, t, left(), ww()) {
			a.bump()
		}
	})
	a.panelPopover(k, pill, t)
}

// panelPopover shows the scrollable session panel below anchor while open.
func (a *app) panelPopover(k *colors, anchor ui.Element, t *tab) {
	c := ui.Current()
	size, width := c.Size(), scaled(332)
	open := bind(a, &t.menuOpen)
	ui.Watch(open.Get, func(on, was bool) {
		if on {
			t.ended = nil // the panel lists it
		}
		if was && !on {
			// A press outside closes the panel and then reaches what is
			// under it: it is not for the remote computer (pointer).
			t.menuShut = true
			c.Post(func() { t.menuShut = false })
		}
	})
	ui.PopoverBase(anchor, open, func(panel ui.Element) {
		// The panel takes the focus, for Tab to go through it, and gives it
		// back to the remote screen as it closes. The shortcut keys that
		// opened it work in it too.
		panel.Label(locales.SessionMenu()).Focusable().TabStop(false).AutoFocus(ui.FocusOptions{NoRing: true})
		if mods := a.shortcutMods(); mods != 0 {
			once := func(fn func()) func() {
				return a.on(func() {
					if !c.ShortcutRepeated() {
						fn()
					}
				})
			}
			panel.OverlayShortcut(mods, ui.KeyM, once(func() { t.menuOpen = false }))
			panel.OverlayShortcut(mods, ui.KeyEnter, once(a.toggleFullScreen))
		}
		maxH := func() float32 {
			margin := float32(titleH + 32)
			if a.cfg.FullScreen {
				margin = pillH + 32
			}
			return max(size.Get().Height-margin, 180)
		}
		panelLook(panel, k).Style(popoverMotion, s.Width(func() float32 { return min(width(), size.Get().Width-16) }), s.Padding(4), s.Overflow(s.Clip))
		ui.Column().Style(s.MaxHeight(maxH), s.Width(s.Percent(100))).Children(func() {
			scroll := ui.NewScrollState()
			fadeMore(ui.ScrollView().TrackScroll(scroll).Style(s.MinHeight(0)).Children(func() {
				a.panel(k, t)
			}), scroll, true)
			a.panelFooter(k, t)
		})
	}, ui.Placement{Offset: 8})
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
func (a *app) dragPill(ev ptrEvent, t *tab, left, ww float32) bool {
	switch ev.Kind {
	case ptrDown:
		a.pill = pillDrag{on: true, grabX: ev.X, from: a.cfg.PillPos}
	case ptrMove:
		if !a.pill.on {
			return false
		}
		if d := ev.X - a.pill.grabX; d > 3 || d < -3 || a.pill.moved {
			a.pill.moved = true
			if span := ww - pillW; span > 0 {
				a.cfg.PillPos = float64(min(max((left+d)/span, 0), 1))
			}
		}
	case ptrUp:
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

type pillDrag struct {
	on, moved bool
	grabX     float32
	from      float64 // PillPos when the press began
}

// panelDivider is a faint line between the panel's groups.
func panelDivider(k *colors) {
	ui.Box().Style(s.Height(1), s.Margin(4, 6), s.Background(k.panelBorder))
}

// sessionSummaryDetail formats the live status line for the session popover's
// header summary card: security level plus compact live FPS/RTT/codec metrics.
func (a *app) sessionSummaryDetail(t *tab, level string) string {
	// The line is there before the first measure, so that what is below
	// it stays where it is.
	fps, ms := "—", "—"
	if t.stats.fps > 0 {
		fps = strconv.FormatFloat(t.stats.fps, 'f', 0, 64)
	}
	if t.stats.link.RTT > 0 {
		ms = strconv.FormatFloat(float64(t.stats.link.RTT.Microseconds())/1000, 'f', 1, 64)
	}
	metrics := []string{fps + " fps", ms + " ms"}
	if t.mediaLive() {
		metrics = append(metrics, t.sess.Media)
	} else if !t.stats.at.IsZero() && t.stats.last.Encoding != 0 {
		metrics = append(metrics, viewer.EncodingName(t.stats.last.Encoding))
	}
	return level + "\n" + strings.Join(metrics, " · ")
}

// panel is the session's menu, TigerVNC's F8 menu: opened from the title
// bar, the handle in full screen, or with the active shortcut keys.
func (a *app) panel(k *colors, t *tab) {
	c := ui.Current()
	a.show(func() bool { return !a.cfg.Stats && t.sess != nil }, func() { a.statsTicker(t) })
	live := func(fn func() bool) func() bool { return func() bool { return t.sess != nil && fn() } }
	ui.Column().Style(s.Padding(4), s.Gap(2)).Children(func() {
		if a.cfg.FullScreen {
			a.panelTabs(k)
			panelDivider(k)
		}
		level := func() (color s.Color, glyph string) {
			a.rev.Get()
			if t.sess == nil {
				return k.textMuted, "lock-open" // it goes: the session ended
			}
			color, glyph, _ = t.levelOf(k)
			return color, glyph
		}
		summaryCard(func() {
			keyed(a, func() string { _, glyph := level(); return glyph }, func(glyph string) { contentIcon(glyph, 18, nil) })
		}, a.str(t.sessionName), a.str(func() string {
			if t.sess == nil {
				return ""
			}
			_, _, level := t.levelOf(k)
			return a.sessionSummaryDetail(t, level)
		}), func() s.Color { color, _ := level(); return color }).
			// The panel is a card already.
			Style(s.BorderWidth(0), s.Shadow(s.BoxShadow{}), s.Radius(radiusControl), s.Background(k.hover))
		a.show(live(func() bool { return t.sess.HighPerformance() || t.sess.IsCompanion() }), func() {
			ui.Text(a.str(func() string {
				if t.sess == nil {
					return ""
				}
				return locales.StatsMode(t.mediaMode())
			})).Style(s.FontSize(scaled(12)), s.TextColor(k.textMuted), s.Padding(4, 8, 2, 8))
			a.show(live(func() bool {
				return t.sess.IsCompanion() && t.sess.CompanionCaps()&companion.CapCoreHIDTouch != 0
			}), func() {
				ui.Row().Style(s.Gap(6), s.Padding(0, 8, 2, 8), s.Align(s.Center)).Children(func() {
					pillBadge("", locales.BadgeCoreHIDTouch(), toneGood)
				})
			})
			a.show(live(func() bool { return t.hpFailed && !t.sess.IsCompanion() }), func() {
				menuItem(k, "sync", locales.RetryHighPerformance(), k.accent).OnClick(a.on(func() {
					t.retryMedia()
					t.menuOpen = false
				}))
			})
		})
		a.show(live(func() bool { return !t.sess.IsCompanion() && t.mdp.hasOffer() }), func() {
			menuItem(k, "monitor-play", locales.MdpUpgradeNow(), k.accent).OnClick(a.on(func() {
				a.upgradeTabToMDP(t)
			}))
		})
		panelDivider(k)
		ui.Row().Style(s.Gap(12), s.Padding(4, 8), s.Align(s.Center)).Children(func() {
			ui.Text(locales.Scaling()).Style(s.FontSize(scaled(13.5)), s.TextColor(k.text), s.Grow(1))
			selectOf(a, &a.cfg.Scaling, viewer.Scalings, scalingName, a.saveConfig).Style(s.Width(scaled(140))).Label(locales.Scaling()).
				Disabled(a.is(func() bool { return a.cfg.DynamicResolution }))
		})
		ui.Column().Style(s.Padding(0, 6)).Children(func() {
			a.switchRow(k, locales.DynamicResolution(), &a.cfg.DynamicResolution, func() {
				t.dyn.Forget()
				t.dynUrgent = true
				a.saveConfig()
			})
			a.show(func() bool { return a.cfg.DynamicResolution && !t.dynHint }, func() {
				ui.Text(locales.DynamicResolutionScalingNote()).Style(s.FontSize(scaled(11.5)), s.TextColor(k.textMuted), s.Padding(0, 2, 4, 2))
			})
			a.show(func() bool { return t.dynHint }, func() {
				ui.Row().Style(s.Gap(8), s.Padding(2, 2), s.Align(s.Center)).Children(func() {
					ui.Text(locales.DynamicResolutionRefused()).Style(s.FontSize(scaled(12.5)), s.TextColor(k.warn), s.Grow(1), s.MinWidth(0))
					textButton(k, locales.Dismiss()).OnClick(a.on(func() { t.dynHint = false }))
				})
			})
			a.switchRow(k, locales.ViewOnly(), &a.cfg.ViewOnly, func() {
				if a.cfg.ViewOnly && a.sc != nil {
					a.sendKeys(a.sc.Reset())
				}
				a.saveConfig()
			})
			a.switchRow(k, locales.FullScreen(), &a.cfg.FullScreen, a.applyFullScreen)
			a.switchRow(k, locales.ShowStats(), &a.cfg.Stats, a.saveConfig)
			a.switchRow(k, locales.AcceptClipboard(), &a.cfg.AcceptClipboard, a.saveConfig)
			a.switchRow(k, locales.SendClipboard(), &a.cfg.SendClipboard, a.saveConfig)
		})
		// The others send their clipboard by themselves.
		fetch := live(func() bool {
			return a.cfg.AcceptClipboard && !a.cfg.ViewOnly && !t.sess.IsCompanion() && !t.sess.IsRDP()
		})
		files := live(func() bool { return t.sess.FileCopyAvailable() })
		gather := live(func() bool {
			return t.sess.IsCompanion() && t.sess.CompanionCaps()&companion.CapWindowGather != 0
		})
		a.show(func() bool { return fetch() || files() || gather() }, func() { panelDivider(k) })
		a.show(gather, func() {
			keyed(a, func() bool { return t.sess != nil && t.sess.CompanionGathered() }, func(gathered bool) {
				label := locales.GatherWindows()
				if gathered {
					label = locales.RestoreWindows()
				}
				menuItem(k, "app-window", label, s.Color{}).OnClick(a.on(func() {
					sess := t.sess
					if sess == nil {
						return
					}
					restore := gathered
					t.menuOpen, t.gatherAsked = false, true
					go func() {
						if err := sess.GatherWindows(restore); err != nil {
							a.post(func() { a.notifyError(locales.GatherFailed(err.Error())) })
						}
					}()
				}))
			})
		})
		a.show(fetch, func() {
			menuItem(k, "clipboard-paste", locales.FetchClipboard(), s.Color{}).OnClick(a.on(func() {
				a.fetchClipboard(c, t)
				t.menuOpen = false
			}))
		})
		a.show(files, func() {
			a.controlItem(k, "download", locales.DownloadFile()).OnClick(a.on(func() {
				if t.dlPath == "" {
					t.dlPath = a.remoteHome(t)
				}
				t.dlOpen = true
				t.menuOpen = false
			}))
		})
		a.show(func() bool { return len(t.xfers.List) > 0 }, func() { a.transfersView(k, t) })
	})
}

// controlItem is a menuItem that acts on the remote computer: View only
// turns it off, and its tooltip says so.
func (a *app) controlItem(k *colors, glyph, label string) ui.Element {
	viewOnly := a.is(func() bool { return a.cfg.ViewOnly })
	return menuItem(k, glyph, label, s.Color{}).Disabled(viewOnly).Tooltip(func() string {
		if viewOnly() {
			return locales.TurnOffViewOnly()
		}
		return ""
	})
}

// panelFooter is the end of the session panel, which stays in view while
// the rest scrolls.
func (a *app) panelFooter(k *colors, t *tab) {
	ui.Column().Style(s.Padding(0, 4, 4, 4), s.Gap(2), s.NoShrink(true)).Children(func() {
		panelDivider(k)
		menuItem(k, "sliders", locales.TipSettings(), s.Color{}).OnClick(a.on(a.openSettingsFromSession))
		a.controlItem(k, "keyboard", locales.SendCtrlAltDel()).OnClick(a.on(func() {
			a.ctrlAltDel()
			t.menuOpen = false
		}))
		menuItem(k, "power", locales.Disconnect(), k.danger).OnClick(a.on(func() {
			t.menuOpen = false
			a.askCloseTab(t)
		}))
		type hints struct{ menu, fs string }
		keyed(a, func() hints { return hints{a.shortcutHint("M"), a.shortcutHint("Enter")} }, func(h hints) {
			if h.menu == "" {
				return
			}
			ui.Row().Style(s.Padding(4, 10, 2, 10), s.Gap(6), s.Align(s.Center)).Children(func() {
				contentIcon("keyboard", 12, nil)
				ui.Text(h.menu+" · "+h.fs).Style(s.FontSize(scaled(11)), s.TextColor(k.textFaint), s.SingleLine(true), s.Ellipsis("…"))
			})
		})
	})
}

// panelTabs lists the tabs at the top of the session panel in full
// screen, where the title bar with the tab strip is hidden: a click shows
// a tab, and its button closes it. The home tab leaves full screen.
func (a *app) panelTabs(k *colors) {
	ui.Column().Style(s.Gap(2)).Role(ui.RoleTabList).FocusGroup(ui.Vertical).Children(func() {
		ui.For(func() []*tab {
			a.rev.Get()
			return slices.Clone(a.tabs)
		}, func(t *tab) int { return t.id }, func(t *tab) {
			active := func() bool { return t == a.active }
			name := a.str(t.sessionName)
			row := ui.Row().Style(s.Padding(3, 4, 3, 10), s.Gap(9), s.Align(s.Center), s.Radius(radiusControl), s.Cursor(s.CursorPointer),
				s.Hover(s.Background(k.hover)), s.FocusVisible(s.Background(k.hover)),
				a.when(active, s.Background(k.tabActive), s.Hover(s.Background(k.tabActive)), s.FocusVisible(s.Background(k.tabActive)))).
				Role(ui.RoleTab).AccessSelected(a.is(active)).Checked(a.is(active)).Focusable().Label(name).Description(a.str(t.stateText))
			row.Children(func() {
				tabMark(a, k, t)
				ui.Text(name).Style(s.FontSize(scaled(13.5)), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
				closes := a.str(func() string { return locales.CloseTab(t.sessionName()) })
				iconButton(k, "x", closes, 24, 13).Tooltip(closes).
					OnClick(a.on(func() { a.askCloseTab(t) }))
			})
			row.OnClick(a.on(func() { a.activate(t) }))
		})
		menuItem(k, "plus", locales.HomeTab(), s.Color{}).Role(ui.RoleTab).OnClick(a.on(func() { a.activate(nil) }))
	})
}

// transfersView lists the file transfers in the session panel, newest
// first (#43).
func (a *app) transfersView(k *colors, t *tab) {
	panelDivider(k)
	title := ui.Text(locales.Transfers()).Style(s.FontSize(scaled(12)), s.FontWeight(700), s.TextColor(k.textMuted), s.Padding(2, 8))
	if t.toXfers {
		t.toXfers = false
		title.ScrollIntoView(ui.ScrollIntoViewOptions{Align: s.Start, NearestContainer: true})
	}
	ui.For(func() []*viewer.Transfer {
		a.rev.Get()
		list := slices.Clone(t.xfers.List)
		slices.Reverse(list)
		return list
	}, func(j *viewer.Transfer) *viewer.Transfer { return j }, func(j *viewer.Transfer) {
		a.transferRow(k, t, j)
	})
}

// transferTone is the color of a transfer's progress in state st.
func transferTone(st viewer.TransferState) badgeTone {
	switch st {
	case viewer.TransferQueued:
		return toneNeutral
	case viewer.TransferAsking, viewer.TransferInterrupted:
		return toneWarn
	}
	return toneAccent
}

func (a *app) transferRow(k *colors, t *tab, j *viewer.Transfer) {
	ui.Column().Style(s.Gap(4), s.Padding(4, 8)).Children(func() {
		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			contentIcon(transferGlyph(j), 14, nil)
			ui.Text(a.str(func() string { return transferName(j) })).Style(s.FontSize(scaled(13)), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
			type buttons struct {
				state  viewer.TransferState
				resume bool
			}
			keyed(a, func() buttons { return buttons{j.State, t.xfers.CanResume(j)} }, func(b buttons) {
				if b.state == viewer.TransferDone && j.Dir == viewer.Download && len(j.Paths) > 0 {
					textButton(k, locales.ShowInFolder()).OnClick(a.on(func() { a.showFile(j.Paths[0]) }))
				}
				if b.resume {
					label := locales.TransferResume()
					if b.state == viewer.TransferFailed {
						label = locales.TransferRetry()
					}
					textButton(k, label).OnClick(a.on(func() { t.xfers.Resume(j) }))
				}
				switch b.state {
				case viewer.TransferQueued, viewer.TransferRunning, viewer.TransferAsking, viewer.TransferInterrupted:
					textButton(k, locales.Cancel()).OnClick(a.on(func() { t.xfers.Cancel(j) }))
				default:
					textButton(k, locales.Dismiss()).OnClick(a.on(func() { t.xfers.Dismiss(j) }))
				}
			})
		})
		keyed(a, func() viewer.TransferState { return j.State }, func(st viewer.TransferState) {
			if st != viewer.TransferDone && st != viewer.TransferCanceled && st != viewer.TransferFailed {
				compactProgressBar(a.num(func() float32 { return float32(j.Progress()) }), transferTone(st))
			}
		})
		a.show(func() bool { return transferDetail(j) != "" }, func() {
			ui.Text(a.str(func() string { return transferDetail(j) })).Style(s.FontSize(scaled(11.5)), s.TextColor(k.textFaint), tnum)
		})
		ui.Text(a.str(func() string { return transferState(j) })).Style(s.FontSize(scaled(11.5)), s.TextColor(func() s.Color {
			a.rev.Get()
			switch j.State {
			case viewer.TransferFailed:
				return k.danger
			case viewer.TransferInterrupted:
				return k.warn
			}
			return k.textMuted
		}))
		keyed(a, func() string { return strings.Join(transferNotes(j), "\n") }, func(string) {
			for _, n := range transferNotes(j) {
				ui.Text(n).Style(s.FontSize(scaled(11.5)), s.TextColor(k.textMuted))
			}
		})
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

// endedTime is how long the chip says that a transfer is done.
const endedTime = 5 * time.Second

// chipTransfer is the transfer the chip shows: the one under way, else the
// one that ended last.
func (t *tab) chipTransfer() *viewer.Transfer {
	if j := t.activeTransfer(); j != nil {
		return j
	}
	return t.ended
}

// transferEnded tells of a transfer of t that is done, failed or was
// interrupted: on its chip, or in a toast while t does not show.
func (a *app) transferEnded(t *tab, j *viewer.Transfer) {
	if !a.has(t) {
		return
	}
	if t == a.active {
		if t.menuOpen {
			return // the panel lists it
		}
		if e := t.ended; e != nil && e != j && e.State != viewer.TransferDone && j.State == viewer.TransferDone {
			return // a failure stays until it is seen
		}
		t.ended = j
		return
	}
	toast := pendingToast{msg: transferEnd(j), action: locales.View(), onAct: a.on(func() {
		if a.has(t) {
			a.toMain()
			a.activate(t)
			a.openTransfers(t)
		}
	})}
	if j.State != viewer.TransferDone {
		toast.msg, toast.failed = transferName(j)+" · "+transferState(j), j.State == viewer.TransferFailed
	}
	a.pendingToasts = append(a.pendingToasts, toast)
	a.refresh()
}

// transferEnd says in short how j, which is done, ended.
func transferEnd(j *viewer.Transfer) string {
	switch {
	case j.Dir == viewer.Upload:
		return locales.TransferSentName(transferName(j))
	case len(j.Paths) == 0:
		return transferState(j)
	}
	return locales.TransferSavedName(transferName(j))
}

// The face and border of what lies over the remote screen, dark in a light
// window too.
var (
	hudFace   = s.RGBA(22, 22, 26, 0.86)
	hudBorder = s.RGBA(255, 255, 255, 0.12)
)

// transferChip shows the transfer under way while the panel is closed, and
// then how it ended: for a while when it is done, else until the panel
// opens. A click opens the panel.
func (a *app) transferChip(t *tab, j *viewer.Transfer) {
	c := ui.Current()
	ended := a.is(func() bool { return j == t.ended && t.activeTransfer() != j })
	keyed(a, func() bool { return ended() && j.State == viewer.TransferDone }, func(done bool) {
		if done {
			ui.OnCleanup(c.After(endedTime, a.on(func() {
				if t.ended == j {
					t.ended = nil
				}
			})))
		}
	})
	var chip ui.Element
	chip = ui.ButtonBase().Label(locales.Transfers()).Style(s.Position(s.Absolute), s.Bottom(16), s.Right(16),
		s.MinWidth(210), s.MaxWidth(300), s.Padding(8, 12), s.Radius(radiusFloat), s.Cursor(s.CursorPointer),
		s.Background(hudFace), s.BorderWidth(1), s.BorderColor(hudBorder),
		s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, 0.34)}),
		s.Hover(s.Background(s.RGBA(30, 30, 36, 0.92)), s.BorderColor(s.RGBA(255, 255, 255, 0.20)), s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, 0.44)})),
		s.FocusVisible(s.Background(s.RGBA(30, 30, 36, 0.92)), s.BorderColor(s.RGBA(255, 255, 255, 0.20)), s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, 0.44)})),
		s.Pressed(s.Background(s.RGBA(34, 34, 40, 0.94)), s.BorderColor(s.RGBA(255, 255, 255, 0.22)), s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, 0.24)})),
		shadowsAnim()).
		Ref(&chip)
	moved := func() { c.Post(a.bump) } // the toasts stay above it
	ui.OnCleanup(moved)
	chip.Draw(trackRect(&chip, &a.chipRect, moved))
	white := func(alpha float32) s.Attr { return s.TextColor(s.RGBA(255, 255, 255, alpha)) }
	chip.Children(func() {
		a.show(ended, func() { a.endedTransfer(j, white) }, func() { a.runningTransfer(j, white) })
	})
	chip.OnClick(a.on(func() { a.openTransfers(t) }))
}

// openTransfers opens the session panel of t, the active tab, at its
// transfers.
func (a *app) openTransfers(t *tab) {
	t.toXfers = true
	a.openMenu()
}

// endedTransfer is what the chip of j shows once it ended, white being the
// chip's text colors.
func (a *app) endedTransfer(j *viewer.Transfer, white func(alpha float32) s.Attr) {
	keyed(a, func() viewer.TransferState { return j.State }, func(st viewer.TransferState) {
		ui.Row().Style(s.Width(s.Percent(100)), s.Gap(8), s.Align(s.Start)).Children(func() {
			if st == viewer.TransferDone {
				ui.Icon(icon("check")).Style(s.Width(14), s.Height(14), s.Margin(1, 0, 0, 0), s.NoShrink(true), s.TextColor(s.Hex("#69db7c")))
				ui.Text(transferEnd(j)).Style(s.FontSize(scaled(12)), s.FontWeight(500), white(0.96), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
				return
			}
			ink := pillInk
			if st == viewer.TransferFailed {
				ink = darkInk(s.Hex("#ff8787"))
			}
			drawIcon("circle-alert", 14, ink, nil).Style(s.Margin(1, 0, 0, 0), s.NoShrink(true))
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Text(transferName(j)).Style(s.FontSize(scaled(12)), s.FontWeight(500), white(0.96), s.SingleLine(true), s.Ellipsis("…")).TooltipTruncated()
				ui.Text(transferState(j)).Style(s.FontSize(scaled(11.5)), white(0.72), s.MaxLines(2), s.Ellipsis("…"))
			})
		})
	})
}

// runningTransfer is what the chip of j shows while it is under way.
func (a *app) runningTransfer(j *viewer.Transfer, white func(alpha float32) s.Attr) {
	ui.Column().Style(s.Width(s.Percent(100)), s.Gap(6)).Children(func() {
		ui.Row().Style(s.Gap(7), s.Align(s.Center)).Children(func() {
			keyed(a, func() string { return transferGlyph(j) }, func(glyph string) {
				drawIcon(glyph, 13, darkInk(s.Hex("#93c8ff")), nil)
			})
			ui.Text(a.str(func() string {
				if j.State != viewer.TransferRunning {
					return transferState(j) // what it waits for
				}
				return transferDirectionLabel(j)
			})).Style(s.FontSize(scaled(11.5)), s.FontWeight(600), white(0.72), s.SingleLine(true), s.NoShrink(true))
			ui.Text(a.str(func() string { return transferName(j) })).Style(s.FontSize(scaled(12)), s.FontWeight(500), white(0.96),
				s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
			ui.Text(a.str(func() string {
				if p := j.Progress(); p >= 0 && j.State == viewer.TransferRunning {
					return strconv.Itoa(int(p*100)) + "%"
				}
				return ""
			})).Style(s.FontSize(scaled(11.5)), s.FontWeight(600), s.TextColor(s.Hex("#93c8ff")), s.SingleLine(true), s.NoShrink(true), tnum)
			a.show(func() bool { return j.State == viewer.TransferRunning && j.Progress() < 0 }, func() {
				ui.Spinner().Style(s.Width(12), s.Height(12), s.TextColor(s.Hex("#93c8ff"))) // its size is not known
			})
		})
		progressBar(a.num(func() float32 { return float32(j.Progress()) }), s.RGBA(255, 255, 255, 0.14), func() s.Color {
			a.rev.Get()
			switch j.State {
			case viewer.TransferAsking:
				return darkColors.warn
			case viewer.TransferQueued:
				return s.RGBA(255, 255, 255, 0.6)
			}
			return darkColors.accent
		})
	})
}

// activeTransfer is the transfer under way, else the next waiting.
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

// sampleStats refreshes the per-second telemetry snapshot for t, now.
func (a *app) sampleStats(t *tab, now time.Time) {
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
}

// statsTopOffset keeps the stats HUD clear of the banner that shows and
// the fullscreen edge handle pill.
func (a *app) statsTopOffset(t *tab) float32 {
	if t != nil && (t.hpNote != "" || t.ardConflictNote != "" || t.mdp.showOfferBanner()) {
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

// statsTicker samples t's statistics once a second while it shows, and
// shows them.
func (a *app) statsTicker(t *tab) {
	c := ui.Current()
	a.sampleStats(t, c.Now())
	a.ticker(func() {
		if t.sess != nil {
			a.sampleStats(t, c.Now())
		}
	})
}

// ticker runs fn once a second while the elements being made last, and
// shows what changed.
func (a *app) ticker(fn func()) {
	c := ui.Current()
	var cancel func()
	var tick func()
	tick = func() {
		fn()
		a.bump()
		cancel = c.After(time.Second, tick)
	}
	cancel = c.After(time.Second, tick)
	ui.OnCleanup(func() { cancel() })
}

// hudText is what the stats HUD says: it is made anew as it changes.
type hudText struct {
	dot                                     s.Color
	primary, secondary, stream, extra, warn string
}

// hud is what the stats HUD of t says now.
func (a *app) hud(t *tab, k *colors) hudText {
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
	var h hudText
	h.dot, _, _ = t.levelOf(k)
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
	if st := t.stats.last; t.mediaLive() && st.MediaFrameRate30 {
		h.warn = locales.StatsFrameRate30()
	} else if t.mediaLive() && st.MediaDecodeCapKbps > 0 {
		h.warn = locales.StatsDecodeCap(strconv.Itoa(st.MediaDecodeCapKbps))
	}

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
	h.primary = strings.Join(primary, " · ")

	// Secondary link & session line: Resolution · Line/RTT · Encryption.
	secParts := []string{
		locales.StatsResolution(sizeText(t.sess.Size())),
		locales.StatsLink(strconv.FormatInt(l.Kbps, 10), rtt),
		locales.StatsEncrypted(enc),
	}
	if st := l.State.String(); st != "" {
		secParts = append(secParts, locales.StatsLinkState(st))
	}
	h.secondary = strings.Join(secParts, " · ")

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
	h.stream = strings.Join(streamParts, " · ")

	// Optional cache / mixed-encoding detail when non-zero.
	var extraParts []string
	if cacheText != "" {
		extraParts = append(extraParts, cacheText)
	}
	if mixedText != "" {
		extraParts = append(extraParts, mixedText)
	}
	h.extra = strings.Join(extraParts, " · ")
	return h
}

// statsView is the non-blocking top-left telemetry HUD, refreshed each second
// from the session's counters. It passes all pointer and keyboard input through
// to the remote canvas underneath.
func (a *app) statsView(t *tab) {
	a.statsTicker(t)
	k := colorsOf()
	hud := ui.Column().Style(s.Position(s.Absolute), s.Top(a.num(func() float32 { return a.statsTopOffset(t) })), s.Left(10), s.MaxWidth(440),
		s.Padding(8, 12), s.Radius(radiusFloat), s.Gap(5),
		s.Background(hudFace), s.BorderWidth(1), s.BorderColor(hudBorder),
		s.Shadow(s.BoxShadow{Y: 4, Blur: 16, Color: s.RGBA(0, 0, 0, 0.30)})).
		PassThrough(true).IgnoreInput(true)
	hud.Children(func() {
		keyed(a, func() hudText {
			if t.sess == nil {
				return hudText{}
			}
			return a.hud(t, k)
		}, func(h hudText) {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(h.dot), s.NoShrink(true))
				ui.Text(h.primary).Style(tnum, s.FontSize(scaled(11.5)), s.FontWeight(600), s.TextColor(s.RGBA(255, 255, 255, 0.96)), s.Grow(1), s.MinWidth(0))
			})
			ui.Box().Style(s.Height(1), s.Background(s.RGBA(255, 255, 255, 0.09)))
			ui.Text(h.secondary).Style(tnum, s.FontSize(scaled(10.5)), s.TextColor(s.RGBA(255, 255, 255, 0.74)))
			if h.stream != "" {
				ui.Text(h.stream).Style(tnum, s.FontSize(scaled(10.5)), s.TextColor(s.RGBA(255, 255, 255, 0.64)))
			}
			if h.extra != "" {
				ui.Text(h.extra).Style(tnum, s.FontSize(scaled(10)), s.TextColor(s.RGBA(255, 255, 255, 0.56)))
			}
			// Decoder-limited throttle notice highlighted calmly in amber.
			if h.warn != "" {
				ui.Text(h.warn).Style(s.FontSize(scaled(10.5)), s.FontWeight(600), s.TextColor(s.Hex("#fcd34d")))
			}
		})
	})
}

// mediaLive says High Performance's or Mac Companion's pictures are the ones on screen.
func (t *tab) mediaLive() bool {
	return t.sess != nil && (t.sess.HighPerformance() || t.sess.IsCompanion()) && t.sess.Media != ""
}

// statsMode is the HUD's mode line, empty without High Performance or Mac Companion.
func (t *tab) statsMode() string {
	if t.sess == nil || (!t.sess.HighPerformance() && !t.sess.IsCompanion()) {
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

// screenText is the session screen as a text input client, for the
// window to type into without the keyboard hook. It keeps no text: what is
// typed reaches the session through the screen's ObserveInput, and input
// methods stay off (NoInputMethod), so keys type their characters.
type screenText struct{}

func (screenText) TextForRange(ui.TextInputRange) (string, ui.TextInputRange) {
	return "", ui.TextInputRange{}
}
func (screenText) Selection() ui.TextInputSelection                            { return ui.TextInputSelection{} }
func (screenText) MarkedRange() (ui.TextInputRange, bool)                      { return ui.TextInputRange{}, false }
func (screenText) ReplaceText(*ui.TextInputRange, string)                      {}
func (screenText) SetMarkedText(*ui.TextInputRange, string, ui.TextInputRange) {}
func (screenText) UnmarkText()                                                 {}
func (screenText) BoundsForRange(ui.TextInputRange) (ui.Rect, ui.TextInputRange, bool) {
	return ui.Rect{}, ui.TextInputRange{}, false
}
func (screenText) IndexForPoint(ui.Point) (int, bool) { return 0, false }
func (screenText) NoInputMethod() bool                { return true }
func (screenText) ReadOnly() bool                     { return false }

// screenView is the remote screen: its image, the remote cursor over it,
// and the pointer and keys it takes.
func (a *app) screenView(t *tab) {
	c := ui.Current()
	type screenKey struct {
		scaling string
		sess    *viewer.Session
	}
	keyed(a, func() screenKey { return screenKey{a.scaling(), t.sess} }, func(key screenKey) {
		sess, scaling := key.sess, key.scaling
		if sess == nil {
			return
		}
		var box ui.Element
		if scaling == "Fit" {
			box = ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill))
		} else {
			ui.ScrollView().Style(s.Overflow(s.ScrollBoth), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				place := func() ui.Rect {
					a.rev.Get()
					w, h := sess.Size()
					return viewer.Place(scaling, a.cfg.Zoom, a.pxScale, 0, 0, w, h)
				}
				box = ui.Box().Style(s.NoShrink(true), s.Width(func() float32 { return place().W }), s.Height(func() float32 { return place().H }))
			})
		}
		t.screen = box.Role(ui.RoleGroup).Label(a.str(func() string { return locales.RemoteScreen(t.sessionName()) }))
		ui.OnCleanup(func() {
			if t.screen == box {
				t.screen = ui.Element{}
			}
			a.screenRect = ui.Rect{}
		})
		// The remote cursor is a sprite of its own, drawn over the screen at
		// the latest local pointer position in every frame, so that it needs
		// no framebuffer update to move. The system cursor is hidden only over
		// the remote image.
		showCursor := func() bool { return sess.CursorImage != nil && !a.cfg.ViewOnly }
		noCursor := ui.NewSignal(false)
		followCursor := func() {
			w, h := sess.Size()
			r := box.Bounds()
			noCursor.Set(showCursor() && t.overImage(viewer.Place(scaling, a.cfg.Zoom, a.pxScale, r.W, r.H, w, h)))
		}
		box.Style(s.Cursor(func() s.CursorShape {
			if noCursor.Get() {
				return s.CursorNone
			}
			return 0
		}))
		// The session screen is a text input client with NoInputMethod so the
		// remote desktop's own IME composes while local IME stays off on both
		// macOS (where InputText drives keyInput) and Windows (where mygo
		// cleanly detaches IMM32 on focus without drifting from its IME cache).
		box.TextInputClient(screenText{})
		// Typing reaches the remote computer as soon as the screen shows and
		// as a menu or dialog over it closes, without a click on it first.
		ui.Watch(func() bool {
			a.rev.Get()
			return !a.modal()
		}, func(free, _ bool) {
			if free {
				box.AutoFocus(ui.FocusOptions{PreventScroll: true, NoRing: true})
			}
		})
		box.OnPointer(func(pe ui.PointerEvent) {
			ev := ptrEvent{X: pe.X, Y: pe.Y, Button: pe.Button}
			if pe.ControlClick {
				// A right click for Mac apps. The remote computer hears of
				// Control by itself, and decides what the click means: on
				// Windows it adds to a selection, a Mac opens the menu.
				ev.Button = 0
			}
			switch pe.Kind {
			case ui.PointerPress:
				ev.Kind = ptrDown
			case ui.PointerRelease:
				ev.Kind = ptrUp
			case ui.PointerCancel:
				ev.Kind, ev.Canceled = ptrUp, true
			case ui.PointerMove:
				ev.Kind = ptrMove
			default:
				return
			}
			a.pointer(t, ev)
			followCursor()
			box.Repaint()
		})
		box.OnPointerMove(func(x, y float32) {
			a.pointer(t, ptrEvent{Kind: ptrMove, X: x, Y: y})
			followCursor()
			box.Repaint()
		})
		box.OnHover(func(bool) { box.Repaint() })
		box.OnScroll(func(se ui.ScrollEvent) bool {
			took := a.pointer(t, ptrEvent{Kind: ptrScroll, X: se.X, Y: se.Y, DX: se.DX, DY: se.DY, Precise: se.Precise})
			box.Repaint()
			return took
		})
		key2 := func(kind ui.InputKind) func(ui.KeyEvent) bool {
			return func(ke ui.KeyEvent) bool {
				return a.keyInput(t, ui.InputEvent{Kind: kind, Key: ke.Key, Physical: ke.Physical, Code: ke.Code, Mods: ke.Mods, Repeat: ke.Repeat})
			}
		}
		box.OnKey(key2(ui.InputKeyDown))
		box.OnKeyUp(key2(ui.InputKeyUp))
		box.ObserveInput(func(ev ui.InputEvent) {
			if ev.Kind == ui.InputText {
				a.keyInput(t, ev)
			}
		})
		// What the session posts changes the picture.
		ui.Watch(a.rev.Get, func(int, int) { box.Repaint() })
		ui.Watch(a.frameRev.Get, func(int, int) { box.Repaint() })
		box.Draw(func(p *ui.Painter, r ui.Rect) {
			a.screenRect = box.Bounds()
			if p.Scale() != a.pxScale {
				// Another monitor, or its scale changed: the desktop follows at once.
				a.pxScale, t.dynUrgent = p.Scale(), true
				c.Post(a.bump) // 1:1 and zoom sizes depend on it
			}
			a.followWindow(t, p, r)
			w, h := sess.Size()
			f := viewer.Place(scaling, a.cfg.Zoom, a.pxScale, r.W, r.H, w, h)
			p.Image(sess.Screen, ui.Rect{X: r.X + f.X, Y: r.Y + f.Y, W: f.W, H: f.H}, ui.FillBox)
			// The frame is the pointer's clock: the moves since the last one
			// go out as one, and one wheel pair goes with them.
			a.flushPointer(t, f, w, h)
			if len(t.wheelPend) > 0 {
				p.RepaintNext()
			}
			if a.perf != nil {
				a.painted(t, sess.Presented)
			}
		})
		box.DrawOver(func(p *ui.Painter, r ui.Rect) {
			w, h := sess.Size()
			f := viewer.Place(scaling, a.cfg.Zoom, a.pxScale, r.W, r.H, w, h)
			if !showCursor() || !p.Hovered() || !t.overImage(f) {
				return
			}
			k := f.W / float32(w)
			cw, ch := sess.CursorImage.Size()
			p.Image(sess.CursorImage, ui.Rect{
				X: r.X + t.ptrX - float32(sess.Hotspot.X)*k, Y: r.Y + t.ptrY - float32(sess.Hotspot.Y)*k,
				W: float32(cw) * k, H: float32(ch) * k,
			}, ui.FillBox)
		})
	})
}

// overImage reports whether the pointer is over the remote image shown at
// f in the screen box, not the bars around it.
func (t *tab) overImage(f ui.Rect) bool {
	return t.ptrX >= f.X && t.ptrY >= f.Y && t.ptrX < f.X+f.W && t.ptrY < f.Y+f.H
}
