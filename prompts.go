// Modal dialogs and connection prompts shown over the active view.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"path/filepath"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

type creds struct {
	user, pass string
	ok         bool
}

// answer shows an alert for the connection goroutine and sends it the
// button chosen; closing it chooses the first.
func answer(c *ui.Context, open *bool, reply *chan int, title, msg string, buttons ...string) {
	i := ui.AlertDialog(c, open, title, msg, buttons...)
	if i == -1 || *reply == nil {
		return
	}
	*reply <- max(i, 0)
	*reply = nil
}

// askClose says whether the window stays open to ask first: closing it
// ends more than one session.
func (a *app) askClose() bool {
	if a.closeOK || a.liveTabs() < 2 {
		return false
	}
	a.closeAsk = true
	a.updateGrab()
	return true
}

// prompts shows the questions of t's connection goroutine, t nil for
// none, and the window's dialogs. A background tab's questions wait for
// it to be shown.
func (a *app) prompts(c *ui.Context, t *tab) {
	if t != nil {
		authPrompt(c, t)
	}
	if a.closeAsk {
		if ui.AlertDialog(c, &a.closeAsk, locales.CloseSessionsTitle(a.liveTabs()), locales.CloseSessionsMessage(),
			locales.Cancel(), locales.CloseSessions()) == 1 {
			a.closeOK = true
			if a.win != nil {
				a.win.Close()
			}
		}
	}
	if ui.Modal(c, &a.credOpen, func() {
		ui.Text(c, locales.CredentialTitle(a.credFor)).Bold()
		ui.Field(c, locales.Username(), func() {
			ui.TextInput(c, &a.credUser).AutoFocus()
		})
		ui.Field(c, locales.Password(), func() {
			in := ui.TextInput(c, &a.credPass).Password()
			if a.credHas {
				in.Placeholder(locales.KeepPassword())
			}
		})
		ui.Text(c, locales.CredentialsHelp()).FontSize(12).Wrap()
		ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, locales.Cancel()).Clicked() {
				a.credOpen = false
			}
			if ui.PrimaryButton(c, locales.Save()).Clicked() {
				a.saveCredEdit()
			}
		})
	}).Dismissed() {
		a.credOpen = false
	}
	if t != nil {
		a.tabPrompts(c, t)
	}
}

// authPrompt asks for the account and password of t's connection.
func authPrompt(c *ui.Context, t *tab) {
	answerAuth := func(r creds) {
		if t.authReply != nil {
			t.authReply <- r
			t.authReply = nil
		}
		t.authOpen, t.authMsg = false, ""
	}
	if ui.Modal(c, &t.authOpen, func() {
		ui.Text(c, locales.AuthTitle()).Bold()
		if t.target != "" {
			ui.Text(c, locales.SignInToServer(t.target)).FontSize(12.5).TextColor(colorsOf(c).textMuted).Wrap()
		}
		if t.authMsg != "" {
			ui.Text(c, t.authMsg).FontSize(12).Wrap()
		}
		submit := false
		// Only the types that authenticate an account ask for one; a VNC
		// password prompt with a username field reads as if both were
		// needed, and a name typed there would be saved for nothing.
		if t.authUserNeeded {
			ui.Field(c, locales.Username(), func() {
				in := ui.TextInput(c, &t.authUser)
				if t.authMsg != "" {
					in.AutoFocus() // the account is what is missing
				}
			})
		}
		ui.Field(c, locales.Password(), func() {
			in := ui.TextInput(c, &t.authPass).Password()
			if t.authMsg == "" {
				in.AutoFocus()
			}
			submit = in.Submitted()
		})
		ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, locales.Cancel()).Clicked() {
				answerAuth(creds{})
			}
			if ui.PrimaryButton(c, locales.Ok()).Clicked() || submit {
				answerAuth(creds{t.authUser, t.authPass, true})
			}
		})
	}).Dismissed() {
		answerAuth(creds{})
	}
}

// tabPrompts shows t's other questions: the download form, a name
// clash, and the alerts of its connection goroutine.
func (a *app) tabPrompts(c *ui.Context, t *tab) {
	if ui.Modal(c, &t.dlOpen, func() {
		ui.Text(c, locales.DownloadTitle()).Bold()
		submit := false
		ui.Field(c, locales.RemotePath(), func() {
			submit = ui.TextInput(c, &t.dlPath).AutoFocus().Submitted()
		})
		ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, locales.Cancel()).Clicked() {
				t.dlOpen = false
			}
			if ui.PrimaryButton(c, locales.Download()).Clicked() || submit {
				a.startDownload(t)
			}
		})
	}).Dismissed() {
		t.dlOpen = false
	}
	if j := t.xfers.Asking(); j != nil && j.Conflict != nil {
		t.conflictOn = true
		if ui.Modal(c, &t.conflictOn, func() {
			ui.Text(c, locales.ConflictTitle()).Bold()
			p := j.Conflict.Path
			ui.Text(c, locales.ConflictMessage(filepath.Base(p), filepath.Dir(p))).Wrap()
			ui.Checkbox(c, &t.conflictAll, locales.ConflictApplyAll())
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, locales.ConflictSkip()).Clicked() {
					t.answerConflict(j, viewer.Skip, t.conflictAll)
				}
				if ui.Button(c, locales.ConflictKeepBoth()).Clicked() {
					t.answerConflict(j, viewer.KeepBoth, t.conflictAll)
				}
				if ui.PrimaryButton(c, locales.ConflictOverwrite()).Clicked() {
					t.answerConflict(j, viewer.Overwrite, t.conflictAll)
				}
			})
		}).Dismissed() {
			// Escape or a click outside: skip this and the rest.
			t.answerConflict(j, viewer.Skip, true)
		}
	}
	answer(c, &t.keyOpen, &t.keyReply, locales.HostKeyTitle(), t.keyMsg, locales.Reject(), locales.Accept())
	answer(c, &t.warnOpen, &t.warnReply, locales.UnencryptedTitle(), t.warnMsg,
		locales.DontConnect(), locales.AlwaysForServer(), locales.Continue())
	answer(c, &t.certOpen, &t.certReply, locales.CertTitle(), t.certMsg,
		locales.Reject(), locales.AlwaysAccept(), locales.AcceptOnce())
	answer(c, &t.sessOpen, &t.sessReply, locales.SessionSelectTitle(), t.sessMsg,
		locales.Cancel(), locales.SessionShareDisplay(), locales.SessionOwn())
}
