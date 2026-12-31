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

// keepOnPress is open for a dialog that a click outside it leaves as it is
// while keep holds, as a form with something typed in it: Escape and the
// dialog's buttons close it still.
func keepOnPress(open *ui.Signal[bool], keep func() bool) *ui.Signal[bool] {
	c := ui.Current()
	c.KeysDown() // MyGo follows the keys from the first time they are asked for
	shown := ui.NewSignal(open.Peek())
	ui.Watch(open.Get, func(on, _ bool) { shown.Set(on) })
	ui.Watch(shown.Get, func(on, _ bool) {
		if on || !open.Peek() {
			return
		}
		if keep() && !c.KeyDown(ui.KeyEscape) {
			shown.Set(true) // MyGo keeps the dialog as it was
			return
		}
		open.Set(false)
	})
	return shown
}

// answer shows an alert for the connection goroutine and sends it the
// button chosen; closing it chooses the first. The last that is not
// Destructive has the focus: one that trusts what the user should check
// first is marked so, for Enter not to choose it.
func (a *app) answer(open *bool, reply *chan int, title string, msg *string, buttons ...ui.AlertButton) {
	send := func(i int) {
		*open = false
		if *reply == nil {
			return
		}
		*reply <- i
		*reply = nil
	}
	sig := a.dialogOpen(open, func() { send(0) })
	for i := range buttons {
		buttons[i].OnClick = a.on(func() { send(i) })
	}
	ui.AlertDialog(sig, title, a.str(func() string { return *msg }), buttons...)
}

// askClose says whether the window stays open to ask first: closing it
// ends more than one session, or stops file transfers.
func (a *app) askClose() bool {
	n := a.transfersUnderway()
	switch {
	case a.closeOK:
		return false
	case a.liveTabs() > 1:
		a.closeAsk = true
	case n > 0:
		a.stopAsk, a.stopTab, a.stopCount = true, nil, n
	default:
		return false
	}
	a.toMain() // it may be behind Settings
	a.syncKeyboardCapture()
	a.refresh()
	return true
}

// prompts shows the questions of the active tab's connection goroutine
// and the main window's dialogs. A background tab's questions wait for it to
// be shown.
func (a *app) prompts() {
	keyed(a, func() *tab { return a.active }, func(t *tab) {
		if t != nil {
			a.authPrompt(t)
		}
	})
	closeWindow := func() {
		a.closeAsk, a.stopAsk, a.closeOK = false, false, true
		if a.win != nil {
			a.win.Close()
		}
	}
	ui.AlertDialog(a.dialogOpen(&a.closeAsk, nil), a.str(func() string { return locales.CloseSessionsTitle(a.liveTabs()) }),
		a.str(func() string {
			if n := a.transfersUnderway(); n > 0 {
				return locales.CloseSessionsMessage() + " " + locales.CloseSessionsTransfers(n)
			}
			return locales.CloseSessionsMessage()
		}),
		ui.AlertButton{Label: locales.Cancel()},
		ui.AlertButton{Label: locales.CloseSessions(), OnClick: a.on(closeWindow)})
	ui.AlertDialog(a.dialogOpen(&a.stopAsk, nil), a.str(func() string { return locales.StopTransfersTitle(a.stopCount) }), "",
		ui.AlertButton{Label: locales.KeepConnected()},
		ui.AlertButton{Label: locales.StopAndDisconnect(), Destructive: true, OnClick: a.on(func() {
			if t := a.stopTab; t != nil {
				a.closeTab(t)
			} else {
				closeWindow()
			}
		})})
	a.forgetPrompt(&a.addForget)
	keyed(a, func() *tab { return a.active }, func(t *tab) {
		if t != nil {
			a.tabPrompts(t)
		}
	})
}

// forgetQuestion asks before Remember password goes off: how many computers
// lose their passwords, and what goes on once the user says yes.
type forgetQuestion struct {
	open  bool
	count int
	yes   func()
}

func (a *app) forgetPrompt(q *forgetQuestion) {
	ui.AlertDialog(a.dialogOpen(&q.open, nil), locales.ForgetPasswordsTitle(), a.str(func() string { return locales.ForgetPasswordsMessage(q.count) }),
		ui.AlertButton{Label: locales.Cancel()},
		ui.AlertButton{Label: locales.ForgetPasswords(), Destructive: true, OnClick: a.on(func() {
			q.open = false
			q.yes()
		})})
}

// settingsPrompts are the dialogs of the Settings window.
func (a *app) settingsPrompts() {
	a.forgetPrompt(&a.settingsForget)
	k := colorsOf()
	save := a.on(a.saveCredEdit)
	dialog(k, a.dialogOpen(&a.credOpen, nil), a.str(func() string { return locales.CredentialTitle(a.credFor) }), 420, func() {
		ui.Field(locales.Username(), func() {
			ui.TextInput(bind(a, &a.credUser)).OnSubmit(save).AutoFocus()
		})
		a.savedPassword(&a.credPass, func() bool { return a.credHas }, save).Error(a.str(func() string { return a.credErr }))
		ui.Text(locales.CredentialsHelp()).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint))
	}, func() {
		dialogButtons(func() {
			ui.Button(locales.Cancel()).OnClick(a.on(func() { a.credOpen = false }))
			ui.PrimaryButton(locales.Save()).OnClick(save)
		})
	})
}

// savedPassword is the field of a password to store. While passwords are not
// remembered nothing typed would be kept: it is off, and says why under it.
func (a *app) savedPassword(value *string, has func() bool, submit func()) *ui.FieldElement {
	off := a.is(func() bool { return !a.cfg.Remember })
	return ui.Field(locales.Password(), func() {
		ui.TextInput(bind(a, value)).Password(true).OnSubmit(submit).
			Placeholder(func() string {
				if !off() && has() {
					return locales.KeepPassword()
				}
				return ""
			}).Disabled(off)
	}).Description(func() string {
		if off() {
			return locales.PasswordNotKept()
		}
		return ""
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
	// A click outside would end the connection attempt.
	open := keepOnPress(a.dialogOpen(&t.authOpen, func() { answerAuth(creds{}) }), func() bool { return true })
	k := colorsOf()
	ok := a.on(func() { answerAuth(creds{t.authUser, t.authPass, true}) })
	title := a.str(func() string {
		if t.authPairing {
			return locales.PairingTitle()
		}
		return locales.AuthTitle()
	})
	dialog(k, open, title, 420, func() {
		label := locales.Password()
		if t.authPairing {
			label = locales.MacHostToken()
		}
		if t.target != "" && !t.authPairing {
			ui.Text(locales.SignInToServer(t.target)).Style(s.FontSize(scaled(12.5)), s.TextColor(k.textMuted))
		}
		if t.authMsg != "" {
			ui.Text(t.authMsg).Style(s.FontSize(scaled(12)), s.TextColor(k.text))
		}
		// Only the types that authenticate an account ask for one; a VNC
		// password prompt with a username field reads as if both were
		// needed, and a name typed there would be saved for nothing.
		noUser := t.authUserNeeded && t.authUser == ""
		var pass ui.Element
		if t.authUserNeeded {
			ui.Field(locales.Username(), func() {
				in := ui.TextInput(bind(a, &t.authUser)).OnSubmit(func() {
					if t.authPass == "" {
						pass.Focus() // the password comes next
						return
					}
					ok()
				})
				if noUser {
					in.AutoFocus() // the account is what is missing
				}
			})
		}
		ui.Field(label, func() {
			in := ui.TextInput(bind(a, &t.authPass)).Password(true).OnSubmit(ok)
			in.Ref(&pass)
			if !noUser {
				in.AutoFocus()
			}
		})
	}, func() {
		dialogButtons(func() {
			ui.Button(locales.Cancel()).OnClick(a.on(func() { answerAuth(creds{}) }))
			// The button says what it does.
			ui.PrimaryButton(a.str(func() string {
				if t.authPairing {
					return locales.Pair()
				}
				return locales.SignIn()
			})).OnClick(ok)
		})
	})
}

// tabPrompts shows t's other questions: the download form, a name
// clash, and the alerts of its connection goroutine.
func (a *app) tabPrompts(t *tab) {
	k := colorsOf()
	named := a.is(func() bool { return a.downloadNamed(t) })
	start := a.on(func() {
		if a.downloadNamed(t) {
			a.startDownload(t)
		}
	})
	dialog(k, a.dialogOpen(&t.dlOpen, nil), locales.DownloadTitle, 420, func() {
		ui.Field(locales.RemotePath(), func() {
			ui.TextInput(bind(a, &t.dlPath)).OnSubmit(start).AutoFocus()
		})
		// Its room stays as it goes, so that the buttons do not move.
		ui.Text(locales.DownloadPathHint()).Style(s.FontSize(scaled(12)), s.TextColor(k.textMuted), s.When(named, s.Invisible(true)))
	}, func() {
		dialogButtons(func() {
			ui.Button(locales.Cancel()).OnClick(a.on(func() { t.dlOpen = false }))
			ui.PrimaryButton(locales.Download()).OnClick(start).Disabled(func() bool { return !named() })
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
		open, answered := bind(a, &t.conflictOn), false
		ui.Watch(open.Get, func(on, was bool) {
			if was && !on && !answered && t.xfers.Asking() == j {
				t.conflictOn = true // a click outside answers nothing
				open.Set(true)
			}
		})
		answer := func(act viewer.ConflictAction) func() {
			return a.on(func() {
				answered = true
				t.answerConflict(j, act, t.conflictAll)
			})
		}
		p := j.Conflict.Path
		dialog(k, open, locales.ConflictTitle, 420, func() {
			ui.Text(locales.ConflictMessage(filepath.Base(p), filepath.Dir(p))).Style(s.FontSize(scaled(13.5)), s.TextColor(k.text))
			ui.Checkbox(bind(a, &t.conflictAll), locales.ConflictApplyAll())
		}, func() {
			dialogButtons(func() {
				ui.Button(locales.ConflictSkip()).OnClick(answer(viewer.Skip))
				ui.Button(locales.ConflictOverwrite()).OnClick(answer(viewer.Overwrite))
				ui.PrimaryButton(locales.ConflictKeepBoth()).OnClick(answer(viewer.KeepBoth))
			})
		}, func(panel ui.Element) { panel.OverlayShortcut(0, ui.KeyEscape, answer(viewer.Skip)) })
	})
	a.answer(&t.keyOpen, &t.keyReply, locales.HostKeyTitle(), &t.keyMsg,
		ui.AlertButton{Label: locales.Reject()}, ui.AlertButton{Label: locales.Accept(), Destructive: true})
	a.answer(&t.warnOpen, &t.warnReply, locales.UnencryptedTitle(), &t.warnMsg,
		ui.AlertButton{Label: locales.DontConnect()}, ui.AlertButton{Label: locales.AlwaysForServer()}, ui.AlertButton{Label: locales.Continue()})
	a.answer(&t.certOpen, &t.certReply, locales.CertTitle(), &t.certMsg,
		ui.AlertButton{Label: locales.Reject()}, ui.AlertButton{Label: locales.AlwaysAccept(), Destructive: true},
		ui.AlertButton{Label: locales.AcceptOnce(), Destructive: true})
	a.answer(&t.sessOpen, &t.sessReply, locales.SessionSelectTitle(), &t.sessMsg,
		ui.AlertButton{Label: locales.Cancel()}, ui.AlertButton{Label: locales.SessionShareDisplay()}, ui.AlertButton{Label: locales.SessionOwn()})
}
