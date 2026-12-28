// Modal dialogs and connection prompts shown over the active view.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"path/filepath"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

type creds struct {
	user, pass string
	ok         bool
}

// dialogOpen is a dialog's open signal, bound to *p; closed runs as the
// dialog closes, the user's Escape or click outside it included, so it
// must do nothing when what it ends is over.
func (a *app) dialogOpen(p *bool, closed func()) *ui.Signal[bool] {
	open := bind(a, p)
	if closed != nil {
		ui.Watch(open.Get, func(on, was bool) {
			if was && !on {
				closed()
				a.bump()
			}
		})
	}
	return open
}

// answer shows an alert for the connection goroutine and sends it the
// button chosen; closing it chooses the first.
func (a *app) answer(open *bool, reply *chan int, title string, msg *string, buttons ...string) {
	send := func(i int) {
		*open = false
		if *reply == nil {
			return
		}
		*reply <- i
		*reply = nil
	}
	sig := a.dialogOpen(open, func() { send(0) })
	bs := make([]ui.AlertButton, len(buttons))
	for i, label := range buttons {
		bs[i] = ui.AlertButton{Label: label, OnClick: a.on(func() { send(i) })}
	}
	ui.AlertDialog(sig, title, a.str(func() string { return *msg }), bs...)
}

// askClose says whether the window stays open to ask first: closing it
// ends more than one session.
func (a *app) askClose() bool {
	if a.closeOK || a.liveTabs() < 2 {
		return false
	}
	a.closeAsk = true
	a.syncKeyboardCapture()
	a.refresh()
	return true
}

// prompts shows the questions of the active tab's connection goroutine
// and the window's dialogs. A background tab's questions wait for it to
// be shown.
func (a *app) prompts() {
	keyed(a, func() *tab { return a.active }, func(t *tab) {
		if t != nil {
			a.authPrompt(t)
		}
	})
	ui.AlertDialog(a.dialogOpen(&a.closeAsk, nil), a.str(func() string { return locales.CloseSessionsTitle(a.liveTabs()) }),
		locales.CloseSessionsMessage(),
		ui.AlertButton{Label: locales.Cancel()},
		ui.AlertButton{Label: locales.CloseSessions(), OnClick: a.on(func() {
			a.closeAsk, a.closeOK = false, true
			if a.win != nil {
				a.win.Close()
			}
		})})
	ui.Dialog(a.dialogOpen(&a.credOpen, nil), func(ui.Element) {
		ui.Text(locales.CredentialTitle(a.credFor)).Style(s.FontWeight(s.Bold))
		save := a.on(a.saveCredEdit)
		ui.Field(locales.Username(), func() {
			ui.TextInput(bind(a, &a.credUser)).OnSubmit(save).AutoFocus()
		})
		pass := ui.Field(locales.Password(), func() {
			in := ui.TextInput(bind(a, &a.credPass)).Password(true).OnSubmit(save)
			if a.credHas {
				in.Placeholder(locales.KeepPassword())
			}
			in.Disabled(!a.cfg.Remember)
		}).Error(a.str(func() string { return a.credErr }))
		if !a.cfg.Remember {
			pass.Description(locales.RememberToSave())
		}
		ui.Text(locales.CredentialsHelp()).Style(s.FontSize(scaled(12)), s.Wrap(true))
		ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
			ui.Button(locales.Cancel()).OnClick(a.on(func() { a.credOpen = false }))
			ui.PrimaryButton(locales.Save()).OnClick(save)
		})
	})
	keyed(a, func() *tab { return a.active }, func(t *tab) {
		if t != nil {
			a.tabPrompts(t)
		}
	})
}

// authPrompt asks for the account and password of t's connection.
func (a *app) authPrompt(t *tab) {
	answerAuth := func(r creds) {
		if t.authReply != nil {
			t.authReply <- r
			t.authReply = nil
		}
		t.authOpen, t.authPairing, t.authMsg = false, false, ""
	}
	ui.Dialog(a.dialogOpen(&t.authOpen, func() { answerAuth(creds{}) }), func(ui.Element) {
		ok := a.on(func() { answerAuth(creds{t.authUser, t.authPass, true}) })
		title, label := locales.AuthTitle(), locales.Password()
		if t.authPairing {
			title, label = locales.PairingTitle(), locales.MacHostToken()
		}
		ui.Text(title).Style(s.FontWeight(s.Bold))
		if t.target != "" && !t.authPairing {
			ui.Text(locales.SignInToServer(t.target)).Style(s.FontSize(scaled(12.5)), s.TextColor(colorsOf().textMuted), s.Wrap(true))
		}
		if t.authMsg != "" {
			ui.Text(t.authMsg).Style(s.FontSize(scaled(12)), s.Wrap(true))
		}
		// Only the types that authenticate an account ask for one; a VNC
		// password prompt with a username field reads as if both were
		// needed, and a name typed there would be saved for nothing.
		if t.authUserNeeded {
			ui.Field(locales.Username(), func() {
				in := ui.TextInput(bind(a, &t.authUser))
				if t.authMsg != "" {
					in.AutoFocus() // the account is what is missing
				}
			})
		}
		ui.Field(label, func() {
			in := ui.TextInput(bind(a, &t.authPass)).Password(true).OnSubmit(ok)
			if t.authMsg == "" || !t.authUserNeeded {
				in.AutoFocus()
			}
		})
		ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
			ui.Button(locales.Cancel()).OnClick(a.on(func() { answerAuth(creds{}) }))
			ui.PrimaryButton(locales.Ok()).OnClick(ok)
		})
	})
}

// tabPrompts shows t's other questions: the download form, a name
// clash, and the alerts of its connection goroutine.
func (a *app) tabPrompts(t *tab) {
	ui.Dialog(a.dialogOpen(&t.dlOpen, nil), func(ui.Element) {
		start := a.on(func() { a.startDownload(t) })
		ui.Text(locales.DownloadTitle()).Style(s.FontWeight(s.Bold))
		ui.Field(locales.RemotePath(), func() {
			ui.TextInput(bind(a, &t.dlPath)).OnSubmit(start).AutoFocus()
		})
		ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
			ui.Button(locales.Cancel()).OnClick(a.on(func() { t.dlOpen = false }))
			ui.PrimaryButton(locales.Download()).OnClick(start)
		})
	})
	keyed(a, func() *viewer.Transfer {
		if j := t.xfers.Asking(); j != nil && j.Conflict != nil {
			return j
		}
		return nil
	}, func(j *viewer.Transfer) {
		if j == nil {
			return
		}
		t.conflictOn = true
		open := a.dialogOpen(&t.conflictOn, func() {
			if t.xfers.Asking() == j {
				// Escape or a click outside: skip this and the rest.
				t.answerConflict(j, viewer.Skip, true)
			}
		})
		ui.Dialog(open, func(ui.Element) {
			ui.Text(locales.ConflictTitle()).Style(s.FontWeight(s.Bold))
			p := j.Conflict.Path
			ui.Text(locales.ConflictMessage(filepath.Base(p), filepath.Dir(p))).Style(s.Wrap(true))
			ui.Checkbox(bind(a, &t.conflictAll), locales.ConflictApplyAll())
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button(locales.ConflictSkip()).OnClick(a.on(func() { t.answerConflict(j, viewer.Skip, t.conflictAll) }))
				ui.Button(locales.ConflictKeepBoth()).OnClick(a.on(func() { t.answerConflict(j, viewer.KeepBoth, t.conflictAll) }))
				ui.PrimaryButton(locales.ConflictOverwrite()).OnClick(a.on(func() { t.answerConflict(j, viewer.Overwrite, t.conflictAll) }))
			})
		})
	})
	a.answer(&t.keyOpen, &t.keyReply, locales.HostKeyTitle(), &t.keyMsg, locales.Reject(), locales.Accept())
	a.answer(&t.warnOpen, &t.warnReply, locales.UnencryptedTitle(), &t.warnMsg,
		locales.DontConnect(), locales.AlwaysForServer(), locales.Continue())
	a.answer(&t.certOpen, &t.certReply, locales.CertTitle(), &t.certMsg,
		locales.Reject(), locales.AlwaysAccept(), locales.AcceptOnce())
	a.answer(&t.sessOpen, &t.sessReply, locales.SessionSelectTitle(), &t.sessMsg,
		locales.Cancel(), locales.SessionShareDisplay(), locales.SessionOwn())
}
