// Credentials are kept one record per server in the system's credential
// store: the account name and, when the user lets MyVNC remember it, the
// password. The config keeps the account name too, so it is shown and
// prefilled even where no credential store exists.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

// credential is what is kept for a server. Older releases stored the bare
// password; decodeCredential still reads those.
type credential struct {
	User string `json:"user,omitempty"`
	Pass string `json:"pass"`
}

// secretStore is the part of mygo.Secrets the app uses; the tests replace
// it with a map.
type secretStore interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte, opts ...mygo.SecretOptions) error
	Delete(key string) error
}

// decodeCredential reads a stored record, JSON or a bare legacy password.
func decodeCredential(b []byte) (credential, bool) {
	if len(b) == 0 {
		return credential{}, false
	}
	if b[0] == '{' {
		var c credential
		if err := json.Unmarshal(b, &c); err == nil {
			return c, true
		}
	}
	return credential{Pass: string(b)}, true
}

// credKind separates the two secrets one address can keep. Apple's
// account authentication (ARD, Plain, MS Logon II) and the password-only
// types (VNC auth, X509 + VNC auth) are different secrets for the same
// server, and neither may stand in for the other: a Mac's account
// password sent as a VNC password fails, and a stored VNC password
// pre-fills an ARD login.
type credKind int

const (
	credAccount   credKind = iota // an account name and its password
	credVNC                       // the VNC password, no account
	credCompanion                 // Mac Companion pairing token
)

// kindOf is the kind a negotiated security type authenticates with.
func kindOf(secType uint32) credKind {
	if viewer.NeedsUsername(secType) {
		return credAccount
	}
	return credVNC
}

// authKind is the kind of the computer's pinned authentication choice;
// auto and ARD are account kinds, so the records of earlier releases (all
// kept as account records) stay in use.
func authKind(auth string) credKind {
	if auth == viewer.AuthVNC {
		return credVNC
	}
	return credAccount
}

// secretKey is the record of addr for kind. Account records keep the key
// of earlier releases, so a password saved before this separation still
// loads for the account types it was meant for.
func secretKey(addr string, kind credKind) string {
	switch kind {
	case credVNC:
		return "vnc password " + addr
	case credCompanion:
		return "companion token " + addr
	default:
		return "password " + addr
	}
}

// loadCredential returns what is kept for addr and kind, if anything.
func (a *app) loadCredential(addr string, kind credKind) (credential, bool) {
	if a.secrets == nil {
		return credential{}, false
	}
	b, err := a.secrets.Get(secretKey(addr, kind))
	if err != nil {
		return credential{}, false
	}
	return decodeCredential(b)
}

// saveCredential keeps c for addr and kind, replacing what was there. A
// VNC record keeps no account name: the type does not use one, and
// keeping one would pre-fill an ARD login with it later.
func (a *app) saveCredential(addr string, kind credKind, c credential) error {
	if a.secrets == nil || c.Pass == "" {
		return nil
	}
	if kind == credVNC {
		c.User = ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err = a.secrets.Set(secretKey(addr, kind), b); err != nil {
		a.log.Error("saving a credential", "addr", addr, "err", err)
	}
	return err
}

// forgetCredential removes the record of addr and kind, if any.
func (a *app) forgetCredential(addr string, kind credKind) {
	if a.secrets == nil {
		return
	}
	if err := a.secrets.Delete(secretKey(addr, kind)); err != nil {
		a.log.Error("forgetting a credential", "addr", addr, "err", err)
	}
}

// forgetAllCredentials removes all stored records of addr.
func (a *app) forgetAllCredentials(addr string) {
	a.forgetCredential(addr, credAccount)
	a.forgetCredential(addr, credVNC)
	a.forgetCredential(addr, credCompanion)
}

// credRecord names one record of the store.
type credRecord struct {
	addr string
	kind credKind
}

// credRecords are the records server can have: every kind at its address,
// and the pairing code of the Mac Companion beside a VNC or ARD server.
func (a *app) credRecords(server string) []credRecord {
	t, err := viewer.ParseURL(server)
	if err != nil {
		return nil
	}
	recs := []credRecord{{t.Addr(), credAccount}, {t.Addr(), credVNC}, {t.Addr(), credCompanion}}
	if t.Scheme != viewer.SchemeCompanion && t.Scheme != viewer.SchemeRDP {
		recs = append(recs, credRecord{net.JoinHostPort(t.Host, strconv.Itoa(a.cfg.EffectiveCompanionPort())), credCompanion})
	}
	return recs
}

// hasCredentials says whether any password of server is stored.
func (a *app) hasCredentials(server string) bool {
	return slices.ContainsFunc(a.credRecords(server), func(r credRecord) bool {
		c, ok := a.loadCredential(r.addr, r.kind)
		return ok && c.Pass != ""
	})
}

// credRow is a server on the credentials page.
type credRow struct {
	server  string
	user    string
	hasPass bool // the password its authentication uses is stored
	stored  bool // any password is
}

// refreshCreds reads the credential store for the servers the app knows,
// once, as the page opens or after an edit.
func (a *app) refreshCreds() {
	rows := make([]credRow, 0, len(a.cfg.Servers))
	for _, server := range a.cfg.Servers {
		t, err := viewer.ParseURL(server)
		if err != nil {
			continue
		}
		r := credRow{server: server, user: a.cfg.Computers[server].Username}
		if a.cfg.Remember {
			if c, ok := a.loadCredential(t.Addr(), a.credKindOfServer(server)); ok {
				r.hasPass = c.Pass != ""
				if c.User != "" {
					r.user = c.User
				}
			}
			r.stored = r.hasPass || a.hasCredentials(server)
		}
		rows = append(rows, r)
	}
	a.credRows = rows
}

// credKindOfServer is the record the credentials page and the Edit dialog
// show for server: the one its pinned authentication uses. Auto keeps the
// account record, so a password saved for ARD still shows.
func (a *app) credKindOfServer(server string) credKind {
	if t, err := viewer.ParseURL(server); err == nil && t.Scheme == viewer.SchemeCompanion {
		return credCompanion
	}
	return authKind(a.cfg.Computers[server].Auth)
}

// editCredential opens the editor on r.
func (a *app) editCredential(r credRow) {
	a.credFor, a.credUser, a.credPass, a.credHas, a.credErr, a.credOpen = r.server, r.user, "", r.hasPass, "", true
}

// saveCredEdit keeps the account name of the server being edited, and the
// password too when one was typed and passwords are remembered. The dialog
// stays open when the store refuses the password.
func (a *app) saveCredEdit() {
	t, err := viewer.ParseURL(a.credFor)
	if err != nil {
		a.credOpen = false
		return
	}
	addr := t.Addr()
	c := a.cfg.Computers[a.credFor]
	c.Username = strings.TrimSpace(a.credUser)
	kind := a.credKindOfServer(a.credFor)
	if a.cfg.Remember {
		rec, _ := a.loadCredential(addr, kind)
		rec.User = c.Username
		if a.credPass != "" {
			rec.Pass = a.credPass
		}
		// Nothing to keep without a password.
		if err := a.saveCredential(addr, kind, rec); err != nil {
			a.credErr = locales.CredentialNotSaved(err.Error())
			return
		}
	} else {
		a.forgetAllCredentials(addr) // only the account name is kept
	}
	a.cfg.Computers[a.credFor] = c
	a.credOpen, a.credPass, a.credErr, a.credRows = false, "", "", nil
	a.saveConfig()
}

// forgetAllPasswords drops every stored password, keeping the account
// names.
func (a *app) forgetAllPasswords() {
	for _, server := range a.cfg.Servers {
		for _, r := range a.credRecords(server) {
			a.forgetCredential(r.addr, r.kind)
		}
	}
	a.credRows = nil
}

// forgetServerWithUndo drops the account name and the passwords kept for
// server, and offers to put them back for as long as its toast shows.
func (a *app) forgetServerWithUndo(server string) {
	kept := map[credRecord]credential{}
	for _, r := range a.credRecords(server) {
		if c, ok := a.loadCredential(r.addr, r.kind); ok {
			kept[r] = c
		}
		a.forgetCredential(r.addr, r.kind)
	}
	setUser := func(name string) {
		if comp, ok := a.cfg.Computers[server]; ok {
			comp.Username = name
			a.cfg.Computers[server] = comp
		}
		a.credRows = nil
		a.saveConfig()
	}
	user := a.cfg.Computers[server].Username
	setUser("")
	a.svc.AddToast(ui.Toast{
		ID:      "forget:" + server,
		Title:   locales.ForgotCredentials(server),
		Action:  locales.Undo(),
		Timeout: 6 * time.Second,
		OnAction: a.on(func() {
			if a.cfg.Remember { // else it was turned off since, which deletes them all
				for r, c := range kept {
					if err := a.saveCredential(r.addr, r.kind, c); err != nil {
						a.notifyError(locales.CredentialNotSaved(err.Error()))
						return
					}
				}
			}
			setUser(user)
			a.notify(locales.RestoredCredentials(server))
		}),
	})
}

// rememberSwitched is applyRemember for a switch the user flipped: where
// turning it off deletes passwords, it stays on until they agree.
func (a *app) rememberSwitched() {
	if !a.cfg.Remember {
		if n := a.savedPasswords(); n > 0 {
			a.cfg.Remember = true
			a.forgetCount, a.forgetAsk = n, true
			return
		}
	}
	a.applyRemember()
}

// savedPasswords counts the computers whose passwords are stored.
func (a *app) savedPasswords() (n int) {
	for _, server := range a.cfg.Servers {
		if a.hasCredentials(server) {
			n++
		}
	}
	return n
}

// applyRemember applies a change to a.cfg.Remember: turning it off forgets
// every stored password, reloads the credentials list, and saves the config.
func (a *app) applyRemember() {
	if !a.cfg.Remember {
		a.forgetAllPasswords()
	}
	a.credRows = nil
	a.saveConfig()
}
