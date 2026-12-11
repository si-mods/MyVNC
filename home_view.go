// Home screen, computer cards, add-computer dialog, and thumbnails.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"image"
	"net/netip"
	"os"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

func (a *app) homeView(c *ui.Context) {
	if a.settingsOpen {
		a.settingsView(c)
		return
	}
	k := colorsOf(c)
	a.page(c, k, func() {
		if len(a.tabs) > 0 {
			a.tabsBar(c, k)
		} else {
			a.appTitle(c, k)
			ui.Spacer(c)
		}
		if iconButton(c, k, "settings", locales.Settings(), 30, 17).Tooltip(locales.Settings()).Clicked() {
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
				if a.errText != "" {
					banner(c, k, k.danger, a.errText, locales.Dismiss(), func() { a.errText = "" })
				}
				ui.Grid(c).ColumnTracks(tracks...).Gap(16).Children(func() {
					for _, s := range a.cfg.Servers {
						a.computerCard(c.Key(s), k, s)
					}
					a.addCard(c, k)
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
	el := cardButton(c, k, server)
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
			ui.Column(c).Gap(2).Padding(0, 4, 2, 4).MinWidth(0).Children(func() {
				ui.Text(c, title).FontSize(13.5).FontWeight(600).TextColor(k.text).SingleLine().Ellipsis("…")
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
				if last != "" {
					ui.Text(c, last).FontSize(11.5).TextColor(k.textFaint).SingleLine().Ellipsis("…")
				}
			})
		})
	})
	if el.Clicked() {
		a.server = server
		a.connect()
	}
	el.ContextMenu(func(m *ui.Menu) {
		if m.Item(locales.EditComputer()).Chosen() {
			a.editComputer(server)
		}
		if t, err := viewer.ParseURL(server); err == nil && t.Scheme == viewer.SchemeRDP {
			if a.exportRDP != nil && m.Item(locales.ExportRDP()).Chosen() {
				a.exportRDP(server)
			}
		}
		if m.Item(locales.RemoveComputer()).Chosen() {
			a.removeServer(server)
		}
	})
}

// addCard is the last card of the grid, which opens the form of a new
// computer.
func (a *app) addCard(c *ui.Context, k *colors) {
	el := cardButton(c, k, locales.AddComputer())
	el.Children(func() {
		ui.Column(c).Grow(1).MinHeight(thumbH + 52).Gap(10).Center().Children(func() {
			ui.Box(c).Size(44, 44).Radius(22).Center().Background(k.hover).Children(func() {
				ui.Icon(c, icon("plus")).Size(22, 22).TextColor(k.textMuted)
			})
			ui.Text(c, locales.AddComputer()).FontSize(13.5).FontWeight(600).TextColor(k.textMuted)
		})
	})
	if el.Clicked() {
		a.server, a.pass, a.addOpen = "", "", true
	}
}

// removeServer forgets a saved connection: its card, metadata and thumbnail.
func (a *app) removeServer(server string) {
	a.cfg.RemoveServer(server)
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
	dialog(c, k, &a.addOpen, locales.AddComputer(), 420, func() {
		ui.Text(c, locales.AddComputer()).FontSize(18).FontWeight(700).TextColor(k.text)
		submit := false
		ui.Field(c, locales.Protocol(), func() {
			selectValue(c, &a.proto, addProtocols, protocolName)
		})
		ui.Field(c, locales.Server(), func() {
			submit = ui.TextInput(c, &a.server).Placeholder(locales.ServerPlaceholder()).AutoFocus().Submitted() || submit
		})
		// The Username field only makes sense for an authentication that
		// takes an account: VNC's password has none, and showing the field
		// there reads as if the server wanted a name.
		target, terr := viewer.ParseURL(addAddress(a.proto, a.server))
		hideUser := terr == nil && target.Scheme != viewer.SchemeRDP && authKind(a.auth) == credVNC
		if !hideUser {
			ui.Field(c, locales.Username(), func() {
				ui.TextInput(c, &a.user).Placeholder(locales.UsernamePlaceholder())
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
		if switchRow(c, k, locales.RememberPassword(), &a.cfg.Remember) {
			a.applyRemember()
		}
		ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
			if a.importRDP != nil {
				if ui.Button(c, locales.ImportRDP()).Clicked() {
					a.importRDP()
				}
				ui.Spacer(c)
			}
			if ui.Button(c, locales.Cancel()).Clicked() {
				a.addOpen = false
			}
			if ui.PrimaryButton(c, locales.Connect()).Clicked() || submit {
				// Keep the form open on a bad address, with the reason in
				// the banner behind it.
				server := addAddress(a.proto, a.server)
				if strings.TrimSpace(a.server) == "" {
					a.errText = "no host"
					return
				}
				if _, err := viewer.ParseURL(server); err != nil {
					a.errText = err.Error()
					return
				}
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
