// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

// The choices of the Edit dialog of a Remote Desktop computer.
const (
	resFollow = "follow" // the size of the window
	resCustom = "custom" // the width and height typed in
)

// rdpSizes are the sizes the dialog offers, besides Follow window and Custom.
var rdpSizes = [][2]int{{1280, 720}, {1366, 768}, {1600, 900}, {1920, 1080}, {2560, 1440}, {3840, 2160}}

// rdpScales are the desktop scales it offers, in percent; 0 follows this PC.
var rdpScales = []int{0, 100, 125, 150, 175, 200, 250, 300}

// rdpResolutions are the values of the resolution select.
var rdpResolutions = func() []string {
	v := []string{resFollow}
	for _, s := range rdpSizes {
		v = append(v, sizeText(s[0], s[1]))
	}
	return append(v, resCustom)
}()

func sizeText(w, h int) string { return fmt.Sprintf("%d×%d", w, h) }

// What a size outside 200-8192, or of an odd width, gets.
var (
	errBadWidth  = errors.New("bad width")
	errBadHeight = errors.New("bad height")
)

// editField is a field of the Edit dialog that can hold what it refuses.
type editField int

const (
	editServer editField = iota
	editWidth
	editHeight
	editFields
)

// rdpForm is the Edit dialog's state: the friendly name, protocol, server,
// credentials, and (for Remote Desktop) the resolution choice (resFollow,
// resCustom or a size of rdpSizes), typed width and height, and scale.
type rdpForm struct {
	name    string
	proto   viewer.Scheme
	server  string
	user    string
	pass    string
	hasPass bool
	res     string
	w, h    string
	zoom    int
	// local is the "scale the picture on this PC" switch.
	local bool
	// auth is the connection's authentication choice (viewer.AuthAuto,
	// AuthARD or AuthVNC); Remote Desktop computers keep none.
	auth string
}

// splitServerField separates a saved server address into its protocol and
// host/port field for the Edit dialog.
func splitServerField(server string) (viewer.Scheme, string) {
	s := strings.TrimSpace(server)
	proto := viewer.SchemeVNC
	if t, err := viewer.ParseURL(s); err == nil {
		proto = t.Scheme
	}
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = strings.TrimSpace(rest)
	}
	return proto, s
}

// targetScheme returns the effective protocol for the Edit form: if the
// server field carries an explicit scheme, that wins; otherwise f.proto.
func (f rdpForm) targetScheme() viewer.Scheme {
	if strings.TrimSpace(f.server) != "" {
		if t, err := viewer.ParseURL(addAddress(f.proto, f.server)); err == nil {
			return t.Scheme
		}
	}
	if f.proto != "" {
		return f.proto
	}
	return viewer.SchemeVNC
}

// newRDPForm shows what is saved: width, height and scale of a computer.
func newRDPForm(w, h, scale int, local bool) rdpForm {
	f := rdpForm{res: resFollow, zoom: scale, local: local}
	if w > 0 && h > 0 {
		f.res, f.w, f.h = resCustom, strconv.Itoa(w), strconv.Itoa(h)
		if s := sizeText(w, h); slices.Contains(rdpResolutions, s) {
			f.res = s
		}
	}
	return f
}

// parse turns the form into what Computer keeps; a width and height of 0
// follow the window.
func (f rdpForm) parse() (w, h, scale int, err error) {
	scale = f.zoom
	switch f.res {
	case resFollow:
		return 0, 0, scale, nil
	case resCustom:
		// What is not a number is 0, out of range too.
		w, _ = strconv.Atoi(strings.TrimSpace(f.w))
		h, _ = strconv.Atoi(strings.TrimSpace(f.h))
	default:
		fmt.Sscanf(f.res, "%d×%d", &w, &h)
	}
	if w < 200 || w > 8192 || w%2 != 0 {
		return 0, 0, 0, errBadWidth
	}
	if h < 200 || h > 8192 {
		return 0, 0, 0, errBadHeight
	}
	return w, h, scale, nil
}

// localDesktop is the remote desktop to ask for when this PC scales the
// picture by scale percent: the window's pixels divided by the scale, the
// width even, both within 200-8192.
func localDesktop(w, h, scale int32) (int32, int32) {
	if scale < 100 {
		scale = 100
	}
	w, h = w*100/scale, h*100/scale
	w &^= 1
	return min(max(w, 200), 8192), min(max(h, 200), 8192)
}

// editComputer opens the Edit dialog on server. Every host can edit its
// friendly name, protocol, address, and credentials; Remote Desktop hosts
// also expose display settings.
func (a *app) editComputer(server string) {
	c := a.cfg.Computers[server]
	f := newRDPForm(c.Width, c.Height, c.Scale, c.LocalScale)
	f.name = c.Alias
	f.proto, f.server = splitServerField(server)
	f.user = c.Username
	f.auth = c.Auth
	switch f.auth {
	case viewer.AuthARD, viewer.AuthVNC:
	default:
		f.auth = viewer.AuthAuto
	}
	if a.cfg.Remember {
		if t, err := viewer.ParseURL(server); err == nil {
			if rec, ok := a.loadCredential(t.Addr(), a.credKindOfServer(server)); ok {
				f.hasPass = rec.Pass != ""
				if f.user == "" && rec.User != "" {
					f.user = rec.User
				}
			}
		}
	}
	a.editFor = server
	a.editIsRDP = f.targetScheme() == viewer.SchemeRDP
	a.editForm, a.editForm0 = f, f
	a.editErr = ""
	a.editOpen = true
}

// authChoices are the authentication choices the Add computer and Edit
// dialogs offer, in order.
var authChoices = []string{viewer.AuthAuto, viewer.AuthARD, viewer.AuthVNC}

// authName names one of authChoices for people.
func authName(a string) string {
	switch a {
	case viewer.AuthARD:
		return locales.AuthARD()
	case viewer.AuthVNC:
		return locales.AuthVNC()
	}
	return locales.AuthAuto()
}

// rdpTabName is the label of a Remote Desktop tab: the computer's display
// name if it has one, else "RDP " followed by the host.
func rdpTabName(server string, c viewer.Computer) string {
	if n := c.DisplayName(); n != "" {
		return n
	}
	if t, err := viewer.ParseURL(server); err == nil && t.Host != "" {
		return "RDP " + t.Host
	}
	return server
}

// editView is the Edit dialog of a saved computer: its friendly name,
// connection settings, and for a Remote Desktop computer, its desktop size
// and scale.
func (a *app) editView(k *colors) {
	title := func() string {
		if title := a.cfg.Computers[a.editFor].DisplayName(); title != "" {
			return title
		}
		return a.editFor
	}
	// The password typed goes as the dialog closes.
	open := keepOnPress(a.dialogOpen(&a.editOpen, func() { a.editForm.pass = "" }), func() bool { return a.editForm != a.editForm0 })
	isRDP := func() bool { return a.editForm.targetScheme() == viewer.SchemeRDP }
	isComp := func() bool { return a.editForm.targetScheme() == viewer.SchemeCompanion }
	submit := a.on(a.saveEdit)
	dialog(k, open, a.str(title), 420, func() {
		placeholder := a.cfg.Computers[a.editFor].Name
		if placeholder == "" {
			placeholder = a.editFor
		}
		ui.Watch(a.is(isRDP), func(rdp, _ bool) { a.editIsRDP = rdp })
		ui.Field(locales.ComputerName(), func() {
			ui.TextInput(bind(a, &a.editForm.name)).Placeholder(placeholder).OnSubmit(submit).AutoFocus()
		})
		ui.Field(locales.Protocol(), func() {
			selectOf(a, &a.editForm.proto, addProtocols, protocolName, func() { a.editForm.server = withoutScheme(a.editForm.server) }).Style(s.Width(s.Fill))
		})
		a.serverField(k, &a.editForm.server, func() string { return a.editErrOf(editServer) },
			func() {
				a.editErr = ""
				a.editForm.proto = schemeOf(a.editForm.server, a.editForm.proto)
			}, submit).Ref(&a.editEls[editServer])
		a.show(func() bool { return !isComp() && (isRDP() || authKind(a.editForm.auth) != credVNC) }, func() {
			ui.Field(locales.Username(), func() {
				ui.TextInput(bind(a, &a.editForm.user)).Placeholder(locales.UsernamePlaceholder()).OnSubmit(submit)
			})
		})
		a.savedPassword(&a.editForm.pass, func() bool { return a.editForm.hasPass }, submit)
		a.show(func() bool { return !isRDP() && !isComp() }, func() {
			ui.Field(locales.Authentication(), func() {
				selectOf(a, &a.editForm.auth, authChoices, authName, nil).Style(s.Width(s.Fill))
			})
		})
		a.show(isRDP, func() {
			ui.Field(locales.Resolution(), func() {
				selectOf(a, &a.editForm.res, rdpResolutions, func(v string) string {
					switch v {
					case resFollow:
						return locales.FollowWindow()
					case resCustom:
						return locales.CustomSize()
					}
					return v
				}, nil).Style(s.Width(s.Fill))
			})
			a.show(func() bool { return a.editForm.res == resCustom }, func() {
				ui.Column().Style(s.Gap(6)).Children(func() {
					var w, h *ui.FieldElement
					input := func(value *string, at editField) {
						v := bind(a, value)
						ui.TextInput(v).OnSubmit(submit).OnChange(changed(a, v, value, func() { a.editErr = "" })).Ref(&a.editEls[at])
					}
					ui.Row().Style(s.Gap(8)).Children(func() {
						w = ui.Field(locales.SizeWidth(), func() { input(&a.editForm.w, editWidth) })
						h = ui.Field(locales.SizeHeight(), func() { input(&a.editForm.h, editHeight) })
					})
					reason := func() string { return a.editErrOf(editWidth) + a.editErrOf(editHeight) }
					a.editSizeNote = a.fieldNote(k, locales.SizeHint(), reason)
					a.noteOf(w, a.editSizeNote, locales.SizeHint(), func() bool { return a.editErrOf(editWidth) != "" })
					a.noteOf(h, a.editSizeNote, locales.SizeHint(), func() bool { return a.editErrOf(editHeight) != "" })
				})
			})
			ui.Field(locales.DesktopScale(), func() {
				selectOf(a, &a.editForm.zoom, rdpScales, func(v int) string {
					if v == 0 {
						return locales.FollowThisPC()
					}
					return fmt.Sprintf("%d%%", v)
				}, nil).Style(s.Width(s.Fill))
			})
			ui.Column().Style(s.Gap(2)).Children(func() {
				a.switchRow(k, locales.LocalScale(), &a.editForm.local, nil)
				ui.Text(locales.LocalScaleHint()).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.Padding(0, 2))
			})
		})
	}, func() {
		ui.Text(locales.AppliesNextConnection()).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint))
		ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
			ui.Button(locales.Cancel()).OnClick(a.on(func() {
				a.editForm.pass = ""
				a.editOpen = false
			}))
			ui.PrimaryButton(locales.Save()).OnClick(submit)
		})
	})
}

// editErrOf is why the Edit dialog did not take field at, or "".
func (a *app) editErrOf(at editField) string {
	if a.editErrAt != at {
		return ""
	}
	return a.editErr
}

// refuseEdit shows why the Edit dialog did not take field at, and goes there.
func (a *app) refuseEdit(at editField, reason string) {
	a.editErr, a.editErrAt = reason, at
	a.editEls[at].Focus()
	if at != editServer {
		a.editSizeNote.ScrollIntoView(ui.ScrollIntoViewOptions{}) // the reason is below the field
	}
	a.svc.Announce(reason)
}

// saveEdit keeps the dialog's choices for the computer, or shows why not.
func (a *app) saveEdit() {
	oldServer := a.editFor
	if strings.TrimSpace(a.editForm.server) == "" {
		a.refuseEdit(editServer, locales.ErrEmptyServer())
		return
	}
	newServer := addAddress(a.editForm.proto, a.editForm.server)
	newTarget, err := viewer.ParseURL(newServer)
	if err != nil {
		a.refuseEdit(editServer, errorText(err))
		return
	}
	if newServer != oldServer && slices.Contains(a.cfg.Servers, newServer) {
		a.refuseEdit(editServer, locales.ComputerAlreadyExists())
		return
	}
	var w, h, scale int
	if newTarget.Scheme == viewer.SchemeRDP {
		w, h, scale, err = a.editForm.parse()
		if err != nil {
			at := editWidth
			if err == errBadHeight {
				at = editHeight
			}
			a.refuseEdit(at, locales.BadSize())
			return
		}
	}

	c := a.cfg.Computers[oldServer]
	c.Alias = strings.TrimSpace(a.editForm.name)
	c.Username = strings.TrimSpace(a.editForm.user)
	if newTarget.Scheme == viewer.SchemeRDP {
		c.Width, c.Height, c.Scale, c.LocalScale = w, h, scale, a.editForm.local
		c.Auth = ""
	} else if newTarget.Scheme == viewer.SchemeCompanion {
		c.Auth = ""
	} else {
		c.Auth = a.editForm.auth
	}
	if a.cfg.Computers == nil {
		a.cfg.Computers = map[string]viewer.Computer{}
	}
	if newServer != oldServer {
		a.cfg.RenameServer(oldServer, newServer)
		a.cfg.Computers[newServer] = c
		if b, ok := a.thumbs[oldServer]; ok {
			a.thumbs[newServer] = b
			delete(a.thumbs, oldServer)
		}
		oldPath := viewer.ThumbnailPath(a.dir, oldServer)
		newPath := viewer.ThumbnailPath(a.dir, newServer)
		if oldPath != newPath {
			if _, err := os.Stat(oldPath); err == nil {
				if err := os.Remove(newPath); err != nil && !os.IsNotExist(err) {
					a.log.Warn("removing destination thumbnail", "err", err)
				}
				if err := os.Rename(oldPath, newPath); err != nil {
					a.log.Warn("renaming the thumbnail", "err", err)
				}
			}
		}
		if a.server == oldServer {
			a.server = newServer
		}
	} else {
		a.cfg.Computers[oldServer] = c
	}

	var oldAddr string
	if oldTarget, err := viewer.ParseURL(oldServer); err == nil {
		oldAddr = oldTarget.Addr()
	}
	newAddr := newTarget.Addr()
	kind := authKind(a.editForm.auth)
	if newTarget.Scheme == viewer.SchemeCompanion {
		kind = credCompanion
	}
	other := credAccount
	if kind == credAccount {
		other = credVNC
	}
	if a.cfg.Remember {
		var rec credential
		if oldAddr != "" {
			rec, _ = a.loadCredential(oldAddr, kind)
		}
		rec.User = c.Username
		if a.editForm.pass != "" {
			rec.Pass = a.editForm.pass
		}
		// A renamed computer takes both records with it; the other
		// authentication's password would otherwise be left behind.
		moved, haveMoved := credential{}, false
		if oldAddr != "" && oldAddr != newAddr && !a.addrUsed(oldAddr, a.cfg.Servers) {
			moved, haveMoved = a.loadCredential(oldAddr, other)
			a.forgetAllCredentials(oldAddr)
		}
		if rec.Pass != "" {
			a.saveCredential(newAddr, kind, rec)
		}
		if haveMoved {
			a.saveCredential(newAddr, other, moved)
		}
	} else {
		a.forgetAllCredentials(newAddr)
		if oldAddr != "" && oldAddr != newAddr && !a.addrUsed(oldAddr, a.cfg.Servers) {
			a.forgetAllCredentials(oldAddr)
		}
	}
	a.editForm.pass = ""
	a.credRows = nil

	for _, t := range a.tabs {
		if t.server != oldServer {
			continue
		}
		t.server = newServer
		if t.failed() {
			t.target = newServer
			t.signInAs(c.Username)
		}
		if t.rdp != nil || (t.sess == nil && newTarget.Scheme == viewer.SchemeRDP) {
			t.name = rdpTabName(newServer, c)
			if t.rdp != nil {
				t.title = t.name + " - " + appName
				if a.win != nil && t == a.active {
					a.win.SetTitle(t.title)
				}
			}
		} else {
			t.name = c.DisplayName()
			a.setTitle(t, t.sess != nil && t.sess.Encrypted())
		}
	}
	a.saveConfig()
	a.editFor = newServer
	a.editIsRDP = newTarget.Scheme == viewer.SchemeRDP
	a.editErr = ""
	a.editOpen = false
	if newServer != oldServer {
		a.focusCard(newServer) // a new card took the old one's place
	}
}

// localScale is the scale percent this PC applies to the picture of t: the
// computer's own, or the DPI of the window.
func (t *tab) localScale(r *win32.RDP) int32 {
	if t.rdpScale > 0 {
		return t.rdpScale
	}
	return r.DPIPercent()
}
