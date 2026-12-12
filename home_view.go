// Home screen, computer cards, add-computer dialog, and thumbnails.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"image"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

func (a *app) openAddDialog() {
	a.server, a.pass, a.addErr, a.addOpen = "", "", "", true
}

func (a *app) filteredServers(query string) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return slices.Clone(a.cfg.Servers)
	}
	var out []string
	for _, s := range a.cfg.Servers {
		info := a.cfg.Computers[s]
		if strings.Contains(strings.ToLower(s), q) ||
			strings.Contains(strings.ToLower(info.Alias), q) ||
			strings.Contains(strings.ToLower(info.Name), q) ||
			strings.Contains(strings.ToLower(info.DisplayName()), q) {
			out = append(out, s)
		}
	}
	return out
}

func (a *app) homeView(c *ui.Context) {
	k := colorsOf(c)
	// Home keyboard shortcuts, respecting text input focus and open dialogs.
	if !a.addOpen && !a.editOpen && !a.modal() && !c.FocusTakesText() {
		if c.Shortcut(ui.Cmd, ui.KeyN) {
			a.openAddDialog()
		}
		if c.Shortcut(ui.Cmd, ui.KeyComma) {
			a.openSettings()
		}
		if len(a.cfg.Servers) > 0 && c.Shortcut(ui.Cmd, ui.KeyF) {
			a.searchHandle.Focus(c)
		}
	}
	a.page(c, k, func() {
		if len(a.tabs) > 0 {
			a.tabsBar(c, k)
		} else {
			a.appTitle(c, k)
			ui.Spacer(c)
		}
		if iconButton(c, k, "plus", locales.AddComputer(), 30, 17).Tooltip(locales.AddComputer()).Clicked() {
			a.openAddDialog()
		}
		if iconButton(c, k, "settings", locales.Settings(), 30, 17).Tooltip(locales.TipSettings()).Clicked() {
			a.openSettings()
		}
	}, func() {
		w, _ := c.Size()
		inner := min(w, 1120) - 48
		cols := min(max(int((inner+16)/(236+16)), 1), 4)
		tracks := make([]ui.Track, cols)
		for i := range tracks {
			tracks[i] = ui.Fr(1)
		}
		ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).MaxWidth(1120).WidthPercent(100).AlignSelf(ui.Center).Padding(8, 24, 24, 24).Gap(16).Children(func() {
				if a.errText != "" && !(a.addOpen && a.errText == a.addErr) {
					banner(c, k, k.danger, a.errText, locales.Dismiss(), func() { a.errText = "" })
				}
				if len(a.cfg.Servers) == 0 {
					ui.Box(c).Padding(28, 0, 12, 0).WidthPercent(100).Center().Children(func() {
						emptyStateCard(c, "monitor", locales.EmptyHomeTitle(), locales.EmptyHomeBody(),
							locales.EmptyHomeAction(), a.openAddDialog)
					})
					return
				}
				ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
					ui.SearchField(c, &a.searchQuery).
						Placeholder(locales.SearchComputers()).
						Label(locales.SearchComputers()).
						MaxWidth(340).WidthPercent(100).
						Bind(&a.searchHandle)
				})
				q := strings.TrimSpace(a.searchQuery)
				shown := a.filteredServers(q)
				if q != "" && len(shown) == 0 {
					ui.Box(c).Padding(20, 0, 12, 0).WidthPercent(100).Center().Children(func() {
						emptyStateCard(c, "search", locales.NoMatchingComputers(q), locales.NoMatchingComputersHint(),
							locales.ClearSearch(), func() { a.searchQuery = "" })
					})
					return
				}
				ui.Grid(c).ColumnTracks(tracks...).Gap(16).Children(func() {
					for _, s := range shown {
						a.computerCard(c.Key(s), k, s)
					}
					if q == "" {
						a.addCard(c, k)
					}
				})
			})
		})
	})
	a.addView(c, k)
	a.editView(c, k)
}

// cardButton is a clickable card of the home grid, which rises under the
// pointer.
func cardButton(c *ui.Context, k *colors, label string) ui.Element {
	return hoverCard(ui.ButtonBase(c).Label(label).Padding(10).Justify(ui.Start).AlignItems(ui.Stretch), k)
}

// thumbH is the height of a card's picture.
const thumbH = 132

func (a *app) computerCard(c *ui.Context, k *colors, server string) {
	info := a.cfg.Computers[server]
	name := info.DisplayName()
	title := server
	if name != "" {
		title = name
	}
	protoLabel, protoTone := locales.ProtocolBadgeVNC(), toneNeutral
	isRDP := false
	if t, err := viewer.ParseURL(server); err == nil {
		switch t.Scheme {
		case viewer.SchemeARD:
			protoLabel, protoTone = locales.ProtocolBadgeARD(), toneGood
		case viewer.SchemeRDP:
			protoLabel, protoTone = locales.ProtocolBadgeRDP(), toneAccent
			isRDP = true
		}
	}
	cardMenu := func(m *ui.Menu) {
		if m.Item(locales.Connect()).Chosen() {
			a.server = server
			a.connect()
		}
		if m.Item(locales.EditComputer()).Chosen() {
			a.editComputer(server)
		}
		if isRDP && a.exportRDP != nil && m.Item(locales.ExportRDP()).Chosen() {
			a.exportRDP(server)
		}
		m.Separator()
		if m.Item(locales.RemoveComputer()).Danger().Chosen() {
			a.removeServerWithUndo(c, server)
		}
	}
	el := cardButton(c, k, title)
	el.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(10).Children(func() {
			pic := ui.Box(c).Height(thumbH).Radius(8).Clip().Center().Background(k.hover)
			pic.Children(func() {
				if th := a.thumbnail(server); th != nil {
					ui.Image(c, th).Fill().Fit(ui.Cover)
				} else {
					a.avatar(c, k, server, name)
				}
			})
			ui.Column(c).Gap(3).Padding(0, 4, 2, 4).MinWidth(0).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).MinWidth(0).Children(func() {
					ui.Text(c, title).FontSize(13.5).FontWeight(600).TextColor(k.text).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
					more := ui.ButtonBase(c).Size(24, 24).Shrink(0).Center().Radius(7).
						Cursor(ui.CursorPointer).Label(locales.MoreActions()).Tooltip(locales.MoreActions())
					switch {
					case more.Pressed():
						more.Background(k.pressed)
					case more.Hovered() || more.FocusVisible():
						more.Background(k.hover)
					}
					more.Transition(ui.ElementTransition{Colors: true, Duration: 130 * time.Millisecond})
					more.Children(func() {
						ui.Icon(c, icon("ellipsis")).Size(14, 14).TextColor(k.iconMuted)
					})
					more.PopoverMenuButton(cardMenu, ui.PopoverMenuButtonOptions{
						At:   ui.AnchorBottomEnd,
						Self: ui.AnchorTopEnd,
					})
				})
				if title != server {
					ui.Text(c, server).FontSize(12).TextColor(k.textMuted).SingleLine().Ellipsis("…")
				}
				last := ""
				switch {
				case !info.Last.IsZero():
					last = locales.LastConnected(info.Last.Local())
				case info.Never:
					last = locales.NeverConnected()
				}
				ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(2, 0, 0, 0).MinWidth(0).Children(func() {
					pillBadge(c, "", protoLabel, protoTone)
					if last != "" {
						ui.Text(c, last).FontSize(11.5).TextColor(k.textFaint).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
					}
				})
			})
		})
	})
	if el.Clicked() {
		a.server = server
		a.connect()
	}
	el.PopoverMenu(cardMenu)
}

// addCard is the last card of the grid, which opens the form of a new
// computer.
func (a *app) addCard(c *ui.Context, k *colors) {
	el := cardButton(c, k, locales.AddComputer())
	el.Children(func() {
		ui.Column(c).Grow(1).MinHeight(thumbH + 58).Gap(10).Center().Children(func() {
			ui.Box(c).Size(44, 44).Radius(22).Center().Background(k.hover).Children(func() {
				ui.Icon(c, icon("plus")).Size(22, 22).TextColor(k.textMuted)
			})
			ui.Text(c, locales.AddComputer()).FontSize(13.5).FontWeight(600).TextColor(k.textMuted)
		})
	})
	if el.Clicked() {
		a.openAddDialog()
	}
}

// removeServerWithUndo removes a saved computer and offers a non-blocking Undo
// toast that restores its entry, position, metadata, open-tab link, and thumbnail.
func (a *app) removeServerWithUndo(c *ui.Context, server string) {
	entry, idx, ok := a.cfg.RemoveServerEntry(server)
	if !ok {
		return
	}
	a.credRows = nil
	title := entry.Computer.DisplayName()
	if title == "" {
		title = entry.Address
	}
	thumb, hasThumb := a.thumbs[server]
	delete(a.thumbs, server)
	a.saveConfig()
	var detached []*tab
	for _, t := range a.tabs {
		if t.server == server {
			t.server = ""
			detached = append(detached, t)
		}
	}
	restored := false
	c.AddToast(ui.Toast{
		ID:      "remove:" + server,
		Title:   locales.RemovedComputer(title),
		Action:  locales.Undo(),
		Timeout: 6 * time.Second,
		OnAction: func() {
			if restored || slices.Contains(a.cfg.Servers, server) {
				return
			}
			restored = true
			a.cfg.RestoreServerEntry(entry, idx)
			a.credRows = nil
			if hasThumb && thumb != nil {
				a.thumbs[server] = thumb
			}
			for _, t := range detached {
				if a.has(t) && t.server == "" {
					t.server = server
				}
			}
			a.saveConfig()
			a.notify(locales.RestoredComputer(title))
		},
		OnClose: func() {
			if !restored && !slices.Contains(a.cfg.Servers, server) {
				if err := os.Remove(viewer.ThumbnailPath(a.dir, server)); err != nil && !os.IsNotExist(err) {
					a.log.Warn("removing the thumbnail", "err", err)
				}
			}
		},
	})
}

// removeServer forgets a saved connection: its card, metadata and thumbnail.
func (a *app) removeServer(server string) {
	a.cfg.RemoveServer(server)
	a.credRows = nil
	delete(a.thumbs, server)
	if err := os.Remove(viewer.ThumbnailPath(a.dir, server)); err != nil && !os.IsNotExist(err) {
		a.log.Warn("removing the thumbnail", "err", err)
	}
	a.saveConfig()
	for _, t := range a.tabs {
		if t.server == server {
			t.server = ""
		}
	}
}

// avatar is the picture of a computer: the initials of the desktop name,
// or of a host name, else a computer, for an IP address would give its
// first digits.
func (a *app) avatar(c *ui.Context, k *colors, server, name string) {
	if name == "" {
		host, _, err := viewer.ParseHostPort(server)
		host, _, _ = strings.Cut(host, "%") // an IPv6 zone
		if _, ipErr := netip.ParseAddr(host); err != nil || ipErr == nil {
			ui.Box(c).Size(48, 48).Radius(24).Center().Background(k.card).Border(1, k.cardBorder).Label(server).Children(func() {
				ui.Icon(c, icon("monitor")).Size(22, 22).TextColor(k.iconMuted)
			})
			return
		}
		name = host
	}
	ui.Avatar(c, name, nil)
}

// thumbnail is the last frame saved for server, or nil.
func (a *app) thumbnail(server string) *ui.Bitmap {
	if b, ok := a.thumbs[server]; ok {
		return b
	}
	var b *ui.Bitmap
	if img := viewer.LoadThumbnail(viewer.ThumbnailPath(a.dir, server)); img != nil {
		b = ui.NewBitmap(img)
	}
	a.thumbs[server] = b
	return b
}

// saveThumbnail keeps a small copy of the session's last frame.
func (a *app) saveThumbnail(server string, img *image.RGBA) {
	if img == nil || server == "" { // "": the computer was removed
		return
	}
	th := viewer.Thumbnail(img)
	delete(a.thumbs, server)
	if th == nil {
		return
	}
	a.thumbs[server] = ui.NewBitmap(th)
	// Small enough to write here, on the main thread.
	if err := viewer.SaveThumbnail(viewer.ThumbnailPath(a.dir, server), th); err != nil {
		a.log.Warn("saving the thumbnail", "err", err)
	}
}

// addView is the form of "+ Add computer": a protocol and a host, the port
// following the protocol unless the field holds a full address.
func (a *app) addView(c *ui.Context, k *colors) {
	d := dialog(c, k, &a.addOpen, locales.AddComputer(), 420, func() {
		ui.Text(c, locales.AddComputer()).FontSize(18).FontWeight(700).TextColor(k.text)
		submit := false
		ui.Field(c, locales.Protocol(), func() {
			selectValue(c, &a.proto, addProtocols, protocolName)
		})
		ui.Field(c, locales.Server(), func() {
			in := ui.TextInput(c, &a.server).Placeholder(locales.ServerPlaceholder()).AutoFocus()
			if in.Changed() {
				if a.errText == a.addErr {
					a.errText = ""
				}
				a.addErr = ""
			}
			submit = in.Submitted() || submit
		})
		if a.addErr != "" {
			ui.Text(c, a.addErr).FontSize(12).TextColor(k.danger).Wrap()
		}
		// The Username field only makes sense for an authentication that
		// takes an account: VNC's password has none, and showing the field
		// there reads as if the server wanted a name.
		target, terr := viewer.ParseURL(addAddress(a.proto, a.server))
		hideUser := terr == nil && target.Scheme != viewer.SchemeRDP && authKind(a.auth) == credVNC
		if !hideUser {
			ui.Field(c, locales.Username(), func() {
				submit = ui.TextInput(c, &a.user).Placeholder(locales.UsernamePlaceholder()).Submitted() || submit
			})
		}
		ui.Field(c, locales.Password(), func() {
			submit = ui.TextInput(c, &a.pass).Password().Submitted() || submit
		})
		if hideUser || terr != nil || target.Scheme != viewer.SchemeRDP {
			ui.Field(c, locales.Authentication(), func() {
				selectValue(c, &a.auth, authChoices, authName)
			})
		}
		ui.Column(c).Gap(2).Children(func() {
			if switchRow(c, k, locales.RememberPassword(), &a.cfg.Remember) {
				a.applyRemember()
			}
			ui.Text(c, locales.RememberPasswordHint()).FontSize(12).TextColor(k.textFaint).Padding(0, 2).Wrap()
		})
		ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
			if a.importRDP != nil {
				if ui.Button(c, locales.ImportRDP()).Clicked() {
					a.importRDP()
				}
				ui.Spacer(c)
			}
			if ui.Button(c, locales.Cancel()).Clicked() {
				if a.errText == a.addErr {
					a.errText = ""
				}
				a.addOpen, a.pass, a.addErr = false, "", ""
			}
			if ui.PrimaryButton(c, locales.Connect()).Clicked() || submit {
				// Keep the form open on a bad address, showing the reason inline.
				server := addAddress(a.proto, a.server)
				if strings.TrimSpace(a.server) == "" {
					a.addErr = locales.ErrEmptyServer()
					a.errText = a.addErr
					return
				}
				if _, err := viewer.ParseURL(server); err != nil {
					a.addErr = err.Error()
					a.errText = a.addErr
					return
				}
				a.addErr, a.errText = "", ""
				// The password goes to this computer only: the form
				// forgets it, so no tab opened later sends it elsewhere.
				pass := a.pass
				user := strings.TrimSpace(a.user)
				if hideUser {
					user = ""
				}
				a.addOpen, a.pass = false, ""
				// Keep the authentication choice with the computer, so
				// opening its card again uses the same one.
				if t, err := viewer.ParseURL(server); err == nil && t.Scheme != viewer.SchemeRDP && a.auth != viewer.AuthAuto {
					if a.cfg.Computers == nil {
						a.cfg.Computers = map[string]viewer.Computer{}
					}
					c := a.cfg.Computers[server]
					c.Auth = a.auth
					a.cfg.Computers[server] = c
					a.saveConfig()
				}
				a.openWithUser(server, user, pass)
			}
		})
	})
	if d.Dismissed() {
		if a.errText == a.addErr {
			a.errText = ""
		}
		a.pass, a.addErr = "", ""
	}
}

// addProtocols are the protocols the Add computer dialog offers, in order.
var addProtocols = []viewer.Scheme{viewer.SchemeVNC, viewer.SchemeARD, viewer.SchemeRDP}

// protocolName names a protocol for people.
func protocolName(s viewer.Scheme) string {
	switch s {
	case viewer.SchemeARD:
		return locales.ProtocolARD()
	case viewer.SchemeRDP:
		return locales.ProtocolRDP()
	}
	return locales.ProtocolVNC()
}

// addAddress names the address the dialog's protocol and host field make. A
// field that already carries a scheme wins, so a pasted rdp://host:3399
// connects as RDP; VNC stays bare, TigerVNC's own form, and the port follows
// the protocol.
func addAddress(proto viewer.Scheme, field string) string {
	host := strings.TrimSpace(field)
	if host == "" || strings.Contains(host, "://") || proto == viewer.SchemeVNC {
		return host
	}
	return string(proto) + "://" + host
}
