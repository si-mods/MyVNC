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

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

func (a *app) openAddDialog() {
	a.server, a.pass, a.addErr, a.addOpen = "", "", "", true
	a.addRemember = a.cfg.Remember
	a.addForm0 = a.addForm()
}

// addForm is what the Add computer dialog holds, to tell whether the user
// changed it.
type addForm struct {
	proto                    viewer.Scheme
	server, user, pass, auth string
	remember                 bool
}

func (a *app) addForm() addForm {
	return addForm{a.proto, a.server, a.user, a.pass, a.auth, a.addRemember}
}

// refuseAdd shows why the Add computer dialog did not connect, and goes to
// the address.
func (a *app) refuseAdd(reason string) {
	a.addErr, a.errText, a.addErrFile = reason, reason, false
	a.addServerEl.Focus()
	a.svc.Announce(reason)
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

func (a *app) homeView() {
	c := ui.Current()
	k := colorsOf()
	// Home keyboard shortcuts, while no dialog is open. They work from the
	// search field too, which keeps the focus after Escape.
	free := func() bool { return !a.addOpen && !a.editOpen && !a.modal() }
	ui.Shortcut(ui.Cmd, ui.KeyN, a.on(func() {
		if free() {
			a.openAddDialog()
		}
	}))
	ui.Shortcut(ui.Cmd, ui.KeyComma, a.on(func() {
		if free() {
			a.openSettings()
		}
	}))
	ui.Shortcut(ui.Cmd, ui.KeyF, func() {
		if free() && len(a.cfg.Servers) > 0 {
			a.searchEl.Focus()
		}
	})
	ui.Shortcut(ui.Cmd, ui.KeyZ, a.on(func() {
		if free() {
			a.undoRemoval()
		}
	}))
	a.page(k, func() {
		a.show(func() bool { return len(a.tabs) > 0 }, func() {
			a.tabsBar(k, false)
		}, func() {
			a.appTitle(k)
			ui.Spacer()
		})
		iconButton(k, "plus", locales.AddComputer(), 30, 17).Tooltip(locales.AddComputer()).OnClick(a.on(a.openAddDialog))
		iconButton(k, "settings", locales.Settings(), 30, 17).Tooltip(locales.TipSettings()).OnClick(a.on(a.openSettings))
	}, func() {
		size := c.Size()
		// Above what scrolls, so that it is seen wherever the page is.
		a.show(func() bool { return a.errText != "" && !(a.addOpen && a.errText == a.addErr) }, func() {
			ui.Column().Style(s.MaxWidth(1120), s.Width(s.Percent(100)), s.AlignSelf(s.Center), s.NoShrink(true), s.Padding(8, 24)).Children(func() {
				banner(k, k.danger, a.str(func() string { return a.errText }), locales.Dismiss(), a.on(func() { a.errText = "" }))
			})
		})
		ui.ScrollView().TrackScroll(a.homeScroll).Style(s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.MaxWidth(1120), s.Width(s.Percent(100)), s.AlignSelf(s.Center), s.Padding(8, 24, 24, 24), s.Gap(16)).Children(func() {
				a.hiddenDesktopHomeCard(k)
				keyed(a, func() bool { return len(a.cfg.Servers) == 0 }, func(none bool) {
					if none {
						ui.Box().Style(s.Padding(28, 0, 12, 0), s.Width(s.Percent(100)), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
							emptyStateCard("monitor", locales.EmptyHomeTitle(), locales.EmptyHomeBody(),
								locales.EmptyHomeAction(), a.on(a.openAddDialog))
						})
						return
					}
					ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
						ui.SearchField(bind(a, &a.searchQuery)).
							Placeholder(locales.SearchComputers()).
							Label(locales.SearchComputers()).
							Style(s.MaxWidth(340), s.Width(s.Percent(100))).
							Ref(&a.searchEl)
					})
					query := func() string { return strings.TrimSpace(a.searchQuery) }
					keyed(a, func() bool { return query() != "" && len(a.filteredServers(query())) == 0 }, func(nothing bool) {
						if nothing {
							ui.Box().Style(s.Padding(20, 0, 12, 0), s.Width(s.Percent(100)), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
								emptyStateCard("search", a.str(func() string { return locales.NoMatchingComputers(query()) }), locales.NoMatchingComputersHint(),
									locales.ClearSearch(), a.on(func() {
										a.searchQuery = ""
										a.searchEl.Focus()
									}))
							})
							return
						}
						ui.Column().Style(s.Gap(16), s.Columns(func() s.TrackList {
							inner := min(size.Get().Width, 1120) - 48
							cols := min(max(int((inner+16)/(236+16)), 1), 4)
							return s.Repeat(cols, s.Fr(1))
						})).Children(func() {
							ui.For(func() []string {
								a.rev.Get()
								return a.filteredServers(query())
							}, func(server string) string { return server }, func(server string) {
								a.computerCard(k, server)
							})
							a.show(func() bool { return query() == "" }, func() {
								a.addCard(k)
							})
						})
					})
				})
			})
		})
	})
	a.addView(k)
	a.editView(k)
}

// cardButton is a clickable card of the home grid, which rises under the
// pointer.
func cardButton[V ui.StringValue](k *colors, label V) ui.Element {
	return hoverCard(ui.ButtonBase().Label(label).Style(s.Padding(10), s.Justify(s.Start), s.Align(s.Stretch)), k).Style(gridCard)
}

// gridCard has the cards of the home grid glide to their places as one
// comes or goes, which fades.
var gridCard = s.Of(
	ui.Animate(&ui.Transition{Colors: true, Shadow: true, Opacity: true, Pose: true, Position: true,
		Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}, ExitDuration: 140 * time.Millisecond}),
	s.Enter(s.Opacity(0), s.Scale(0.96)),
	s.Exit(s.Opacity(0), s.Scale(0.96)),
)

// thumbH is the height of a card's picture.
const thumbH = 132

// cardInfo is what a computer's card shows.
type cardInfo struct {
	server, name, title string
	last, lastTip       string // when it last connected, and that in words
	thumb               *ui.Bitmap
}

func (a *app) cardInfo(server string) cardInfo {
	info := a.cfg.Computers[server]
	ci := cardInfo{server: server, name: info.DisplayName(), title: server, thumb: a.thumbnail(server)}
	if ci.name != "" {
		ci.title = ci.name
	}
	switch {
	case !info.Last.IsZero():
		ci.last, ci.lastTip = locales.LastConnectedAt(info.Last.Local()), locales.LastConnected(info.Last.Local())
	case info.Never:
		ci.last = locales.NeverConnected()
	}
	return ci
}

// computerCard is the card of server. It stays the same element while what
// it shows changes, so that it keeps the focus.
func (a *app) computerCard(k *colors, server string) {
	ci, at := a.cardInfo(server), a.rev.Peek()
	info := func() cardInfo {
		// A card on its way out keeps what it showed.
		if rev := a.rev.Get(); rev != at && slices.Contains(a.cfg.Servers, server) {
			ci, at = a.cardInfo(server), rev
		}
		return ci
	}
	title := func() string { return info().title }
	protoLabel, protoTone := locales.ProtocolBadgeVNC(), toneNeutral
	isRDP := false
	if t, err := viewer.ParseURL(server); err == nil {
		switch t.Scheme {
		case viewer.SchemeARD:
			protoLabel, protoTone = locales.ProtocolBadgeARD(), toneGood
		case viewer.SchemeRDP:
			protoLabel, protoTone = locales.ProtocolBadgeRDP(), toneAccent
			isRDP = true
		case viewer.SchemeCompanion:
			protoLabel, protoTone = locales.ProtocolBadgeCompanion(), toneAccent
		}
	}
	connect := a.on(func() {
		a.server = server
		a.connect()
	})
	cardMenu := func(m *ui.Menu) {
		m.Item(locales.Connect()).OnClick(connect)
		m.Item(locales.EditComputer()).OnClick(a.on(func() { a.editComputer(server) }))
		if isRDP && a.exportRDP != nil {
			m.Item(locales.ExportRDP()).OnClick(a.on(func() { a.exportRDP(server) }))
		}
		m.Separator()
		m.Item(locales.RemoveComputer()).Danger().OnClick(a.on(func() { a.removeServerWithUndo(server) }))
	}
	el := cardButton(k, title)
	a.cardEls[server] = el
	ui.OnCleanup(func() {
		if a.cardEls[server] == el {
			delete(a.cardEls, server)
		}
	})
	el.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(10)).Children(func() {
			pic := ui.Box().Style(s.Height(thumbH), s.Radius(8), s.Overflow(s.Clip), s.Align(s.Center), s.Justify(s.Center), s.Background(k.hover))
			pic.Children(func() {
				type picture struct {
					thumb *ui.Bitmap
					name  string
				}
				ui.DynamicOn(func() picture { ci := info(); return picture{ci.thumb, ci.name} }, func(p picture) {
					if p.thumb != nil {
						ui.Image(p.thumb).Fit(ui.Cover).Style(s.Width(s.Fill), s.Height(s.Fill))
					} else {
						a.avatar(k, server, p.name)
					}
				})
			})
			ui.Column().Style(s.Gap(3), s.Padding(0, 4, 2, 4), s.MinWidth(0)).Children(func() {
				ui.Row().Style(s.Gap(6), s.Align(s.Center), s.MinWidth(0)).Children(func() {
					ui.Text(title).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)).TooltipTruncated()
					more := iconButton(k, "more-horizontal", locales.MoreActions(), 24, 14).
						Label(func() string { return locales.MoreActionsFor(title()) }).Tooltip(locales.MoreActions())
					more.PopoverMenuButton(cardMenu, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
				})
				ui.Show(func() bool { return title() != server }, func() {
					ui.Text(server).Style(s.FontSize(scaled(12)), s.TextColor(k.textMuted), s.SingleLine(true), s.Ellipsis("…")).TooltipTruncated()
				})
				ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Padding(2, 0, 0, 0), s.MinWidth(0)).Children(func() {
					pillBadge("", protoLabel, protoTone)
					ui.Text(func() string { return info().last }).Style(s.FontSize(scaled(11.5)), s.TextColor(k.textFaint), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)).
						Tooltip(func() string { return info().lastTip })
				})
			})
		})
	})
	el.OnClick(connect)
	el.PopoverMenu(cardMenu)
}

// addCard is the last card of the grid, which opens the form of a new
// computer.
func (a *app) addCard(k *colors) {
	el := cardButton(k, locales.AddComputer())
	hover := hoverOf(el)
	el.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinHeight(thumbH+58), s.Gap(10), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			ui.Box().Style(s.Width(44), s.Height(44), s.Radius(22), s.Align(s.Center), s.Justify(s.Center), s.Background(k.hover)).Children(func() {
				movingIcon("plus", 22, k.textMuted, hover)
			})
			ui.Text(locales.AddComputer()).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.textMuted))
		})
	})
	el.OnClick(a.on(a.openAddDialog))
}

// removal is a computer removed from the home page that can come back.
type removal struct {
	server string
	undo   func()
}

// undoRemoval brings back the computer removed last, while its toast shows.
func (a *app) undoRemoval() {
	if n := len(a.undos); n > 0 {
		last := a.undos[n-1]
		last.undo()
		a.svc.CloseToast("remove:" + last.server)
	}
}

// dropUndo forgets how to bring server back.
func (a *app) dropUndo(server string) {
	a.undos = slices.DeleteFunc(a.undos, func(r removal) bool { return r.server == server })
}

// focusCard moves the focus to server's card on the home page once it is
// there, or to the search field with none.
func (a *app) focusCard(server string) {
	a.post(func() {
		if a.active != nil || a.inSettings || a.modal() || a.addOpen || a.editOpen {
			return
		}
		if el, ok := a.cardEls[server]; ok {
			el.Focus()
		} else if len(a.cfg.Servers) > 0 {
			a.searchEl.Focus()
		}
	})
}

// removeServerWithUndo removes a saved computer and offers a non-blocking Undo
// toast that restores its entry, position, metadata, open-tab link, and thumbnail.
func (a *app) removeServerWithUndo(server string) {
	shown := a.filteredServers(a.searchQuery)
	entry, idx, ok := a.cfg.RemoveServerEntry(server)
	if !ok {
		return
	}
	// The focus goes to the card that takes this one's place.
	if i := slices.Index(shown, server); i >= 0 {
		shown = slices.Delete(shown, i, i+1)
		next := ""
		if len(shown) > 0 {
			next = shown[min(i, len(shown)-1)]
		}
		a.focusCard(next)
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
	a.removed[server] = false
	undo := func() {
		a.dropUndo(server)
		if slices.Contains(a.cfg.Servers, server) {
			return
		}
		delete(a.removed, server)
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
		a.focusCard(server)
	}
	a.dropUndo(server)
	a.undos = append(a.undos, removal{server, undo})
	a.svc.AddToast(ui.Toast{
		ID:       "remove:" + server,
		Title:    locales.RemovedComputer(title),
		Action:   locales.Undo(),
		Timeout:  6 * time.Second,
		OnAction: a.on(undo),
		OnClose: func() {
			// Undo closes the toast before it runs: this waits for it.
			a.post(func() {
				a.dropUndo(server)
				if _, ok := a.removed[server]; ok {
					a.removed[server] = true
					a.sweepRemoved(false)
				}
			})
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
func (a *app) avatar(k *colors, server, name string) {
	if name == "" {
		host, _, err := viewer.ParseHostPort(server)
		host, _, _ = strings.Cut(host, "%") // an IPv6 zone
		if _, ipErr := netip.ParseAddr(host); err != nil || ipErr == nil {
			ui.Box().Style(s.Width(48), s.Height(48), s.Radius(24), s.Align(s.Center), s.Justify(s.Center), s.Background(k.card),
				s.BorderWidth(1), s.BorderColor(k.cardBorder)).Label(server).Children(func() {
				contentIcon("monitor", 22, nil)
			})
			return
		}
		name = host
	}
	ui.Avatar(name, nil)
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

// fieldNote is the line under a form's field: hint, or in its place reason
// while there is one, so that what is below does not move.
func (a *app) fieldNote(k *colors, hint string, reason func() string) ui.Element {
	return ui.Text(a.str(func() string {
		if r := reason(); r != "" {
			return r
		}
		return hint
	})).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), a.when(func() bool { return reason() != "" }, s.TextColor(k.danger)))
}

// noteOf has note, a fieldNote with hint, describe f to screen readers, as
// its error while bad holds.
func (a *app) noteOf(f *ui.FieldElement, note ui.Element, hint string, bad func() bool) {
	f.Invalid(a.is(bad)).ErrorMessage(note).Control().Description(a.str(func() string {
		if bad() {
			return ""
		}
		return hint
	}))
}

// serverField is the Server field of the Add and Edit dialogs, with reason
// under it while the address was refused; typed runs as the user changes it.
func (a *app) serverField(k *colors, value *string, reason func() string, typed, submit func()) (in ui.Element) {
	var note ui.Element
	f := ui.Field(locales.Server(), func() {
		v := bind(a, value)
		in = ui.TextInput(v).Placeholder(locales.ServerPlaceholder()).OnSubmit(submit).OnChange(changed(a, v, value, typed)).Element
		note = a.fieldNote(k, locales.ServerHint(), reason)
	})
	a.noteOf(f, note, locales.ServerHint(), func() bool { return reason() != "" })
	return in
}

// addView is the form of "+ Add computer": a protocol and a host, the port
// following the protocol unless the field holds a full address.
func (a *app) addView(k *colors) {
	open := keepOnPress(a.dialogOpen(&a.addOpen, func() {
		if a.errText == a.addErr {
			a.errText = ""
		}
		a.pass, a.addErr = "", ""
	}), func() bool { return a.addForm() != a.addForm0 })
	// The Username field only makes sense for an authentication that
	// takes an account: VNC's password has none, and showing the field
	// there reads as if the server wanted a name.
	hideUser := func() bool {
		target, terr := viewer.ParseURL(addAddress(a.proto, a.server))
		return terr == nil && (target.Scheme == viewer.SchemeCompanion || target.Scheme != viewer.SchemeRDP && authKind(a.auth) == credVNC)
	}
	showAuth := func() bool {
		target, terr := viewer.ParseURL(addAddress(a.proto, a.server))
		if terr == nil && target.Scheme == viewer.SchemeCompanion {
			return false
		}
		return hideUser() || terr != nil || target.Scheme != viewer.SchemeRDP
	}
	connect := func(server string) {
		// The password goes to this computer only: the form
		// forgets it, so no tab opened later sends it elsewhere.
		pass := a.pass
		user := strings.TrimSpace(a.user)
		if hideUser() {
			user = ""
		}
		a.addOpen, a.pass = false, ""
		// Keep the authentication choice with the computer, so
		// opening its card again uses the same one.
		if t, err := viewer.ParseURL(server); err == nil && t.Scheme != viewer.SchemeRDP && t.Scheme != viewer.SchemeCompanion && a.auth != viewer.AuthAuto {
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
	submit := a.on(func() {
		// Keep the form open on a bad address, showing the reason inline.
		server := addAddress(a.proto, a.server)
		if strings.TrimSpace(a.server) == "" {
			a.refuseAdd(locales.ErrEmptyServer())
			return
		}
		if _, err := viewer.ParseURL(server); err != nil {
			a.refuseAdd(errorText(err))
			return
		}
		a.addErr, a.errText = "", ""
		a.setRemember(&a.addForget, a.addRemember, func() { connect(server) })
	})
	dialog(k, open, locales.AddComputer, 420, func() {
		ui.Field(locales.Protocol(), func() {
			selectOf(a, &a.proto, addProtocols, protocolName, func() { a.server = withoutScheme(a.server) }).Style(s.Width(s.Fill))
		})
		a.serverField(k, &a.server, func() string {
			if a.addErrFile {
				return ""
			}
			return a.addErr
		}, func() {
			if a.errText == a.addErr {
				a.errText = ""
			}
			a.addErr = ""
			a.proto = schemeOf(a.server, a.proto)
		}, submit).Ref(&a.addServerEl).AutoFocus()
		a.show(func() bool { return !hideUser() }, func() {
			ui.Field(locales.Username(), func() {
				ui.TextInput(bind(a, &a.user)).Placeholder(locales.UsernamePlaceholder()).OnSubmit(submit)
			})
		})
		ui.Field(locales.Password(), func() {
			ui.TextInput(bind(a, &a.pass)).Password(true).OnSubmit(submit)
		})
		a.show(showAuth, func() {
			ui.Field(locales.Authentication(), func() {
				selectOf(a, &a.auth, authChoices, authName, nil).Style(s.Width(s.Fill))
			})
		})
		ui.Column().Style(s.Gap(2)).Children(func() {
			a.switchRow(k, locales.RememberPassword(), &a.addRemember, nil)
			ui.Text(locales.RememberPasswordHint()).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.Padding(0, 2))
		})
	}, func() {
		a.show(func() bool { return a.addErr != "" && a.addErrFile }, func() {
			ui.Text(a.str(func() string { return a.addErr })).Style(s.FontSize(scaled(12)), s.TextColor(k.danger))
		})
		ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
			if a.importRDP != nil {
				ui.Button(locales.ImportRDP()).OnClick(a.on(a.importRDP))
				ui.Spacer()
			}
			ui.Button(locales.Cancel()).OnClick(a.on(func() {
				if a.errText == a.addErr {
					a.errText = ""
				}
				a.addOpen, a.pass, a.addErr = false, "", ""
			}))
			ui.PrimaryButton(locales.Connect()).OnClick(submit)
		})
	})
}

// addProtocols are the protocols the Add computer dialog offers, in order.
var addProtocols = []viewer.Scheme{viewer.SchemeVNC, viewer.SchemeARD, viewer.SchemeRDP, viewer.SchemeCompanion}

// protocolName names a protocol for people.
func protocolName(s viewer.Scheme) string {
	switch s {
	case viewer.SchemeARD:
		return locales.ProtocolARD()
	case viewer.SchemeRDP:
		return locales.ProtocolRDP()
	case viewer.SchemeCompanion:
		return locales.ProtocolCompanion()
	}
	return locales.ProtocolVNC()
}

// schemeOf is the protocol an address names itself, as rdp://host, else was.
func schemeOf(field string, was viewer.Scheme) viewer.Scheme {
	if !strings.Contains(field, "://") {
		return was
	}
	if t, err := viewer.ParseURL(strings.TrimSpace(field)); err == nil && slices.Contains(addProtocols, t.Scheme) {
		return t.Scheme
	}
	return was
}

// withoutScheme is an address without the protocol it names, for the one
// chosen beside it to hold.
func withoutScheme(field string) string {
	if _, rest, ok := strings.Cut(field, "://"); ok {
		return rest
	}
	return field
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
