// Credentials are kept one record per server in the system's credential
// store: the account name and, when the user lets MyVNC remember it, the
// password. The config keeps the account name too, so it is shown and
// prefilled even where no credential store exists.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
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
func (a *app) saveCredential(addr string, kind credKind, c credential) {
	if a.secrets == nil || c.Pass == "" {
		return
	}
	if kind == credVNC {
		c.User = ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	if err := a.secrets.Set(secretKey(addr, kind), b); err != nil {
		a.log.Error("saving a credential", "addr", addr, "err", err)
	}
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

// credentialAddrs are the addresses the records of server are kept under:
// its own and, for a VNC or ARD computer, that of MDP on the same host, whose
// pairing code a switch to MDP keeps.
func (a *app) credentialAddrs(server string) []string {
	t, err := viewer.ParseURL(server)
	if err != nil || server == "" {
		return nil
	}
	addrs := []string{t.Addr()}
	if t.Scheme != viewer.SchemeCompanion && t.Scheme != viewer.SchemeRDP {
		addrs = append(addrs, net.JoinHostPort(t.Host, strconv.Itoa(a.cfg.EffectiveCompanionPort())))
	}
	return addrs
}

// addrInUse tells whether a saved computer has its records under addr.
func (a *app) addrInUse(addr string) bool {
	return slices.ContainsFunc(a.cfg.Servers, func(server string) bool {
		return slices.Contains(a.credentialAddrs(server), addr)
	})
}

// sweepRemoved deletes the picture and the passwords of the computers removed
// for good: those whose Undo is over, or all of them as the app quits. What
// another saved computer uses stays, and what an open tab uses stays until
// the tab closes.
func (a *app) sweepRemoved(quitting bool) {
	for server, over := range a.removed {
		if slices.Contains(a.cfg.Servers, server) {
			delete(a.removed, server) // added again
			continue
		}
		if !over && !quitting {
			continue
		}
		if err := os.Remove(viewer.ThumbnailPath(a.dir, server)); err != nil && !os.IsNotExist(err) {
			a.log.Warn("removing the thumbnail", "err", err)
		}
		waits := false
		for _, addr := range a.credentialAddrs(server) {
			if !quitting && slices.ContainsFunc(a.tabs, func(t *tab) bool { return slices.Contains(a.credentialAddrs(t.target), addr) }) {
				waits = true
			} else if !a.addrInUse(addr) {
				a.forgetAllCredentials(addr)
			}
		}
		if !waits {
			delete(a.removed, server)
		}
	}
}

// credRow is a server on the credentials page.
type credRow struct {
	server, addr string // as the user typed it, and as dialled
	user         string
	hasPass      bool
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
		r := credRow{server: server, addr: t.Addr(), user: a.cfg.Computers[server].Username}
		if a.cfg.Remember {
			if c, ok := a.loadCredential(r.addr, a.credKindOfServer(server)); ok {
				r.hasPass = c.Pass != ""
				if c.User != "" {
					r.user = c.User
				}
			}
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
	a.credFor, a.credUser, a.credPass, a.credHas, a.credOpen = r.server, r.user, "", r.hasPass, true
}

// saveCredEdit keeps the account name of the server being edited, and the
// password too when one was typed and passwords are remembered.
func (a *app) saveCredEdit() {
	a.credOpen = false
	t, err := viewer.ParseURL(a.credFor)
	if err != nil {
		return
	}
	addr := t.Addr()
	c := a.cfg.Computers[a.credFor]
	c.Username = strings.TrimSpace(a.credUser)
	a.cfg.Computers[a.credFor] = c
	kind := a.credKindOfServer(a.credFor)
	if a.cfg.Remember {
		rec, _ := a.loadCredential(addr, kind)
		rec.User = c.Username
		if a.credPass != "" {
			rec.Pass = a.credPass
		}
		a.saveCredential(addr, kind, rec) // nothing to keep without a password
	} else {
		a.forgetAllCredentials(addr) // only the account name is kept
	}
	a.credPass, a.credRows = "", nil
	a.saveConfig()
}

// storedAddrs are the addresses that may have records: those of the saved
// computers and of the removed ones not swept yet.
func (a *app) storedAddrs() []string {
	var addrs []string
	for _, server := range slices.Concat(a.cfg.Servers, slices.Collect(maps.Keys(a.removed))) {
		addrs = append(addrs, a.credentialAddrs(server)...)
	}
	return addrs
}

// passwordsStored tells whether any password is stored.
func (a *app) passwordsStored() bool {
	return slices.ContainsFunc(a.storedAddrs(), func(addr string) bool {
		for _, kind := range []credKind{credAccount, credVNC, credCompanion} {
			if c, ok := a.loadCredential(addr, kind); ok && c.Pass != "" {
				return true
			}
		}
		return false
	})
}

// forgetAllPasswords drops every stored password, keeping the account
// names.
func (a *app) forgetAllPasswords() {
	for _, addr := range a.storedAddrs() {
		a.forgetAllCredentials(addr)
	}
	a.credRows = nil
}

// setRemember turns remembering passwords on or off, then runs then. Turning
// it off deletes the stored passwords, so it asks first where there are any;
// then does not run if the user says no.
func (a *app) setRemember(on bool, then func()) {
	apply := func() {
		if on != a.cfg.Remember {
			a.cfg.Remember = on
			a.applyRemember()
		}
		then()
	}
	if on || !a.cfg.Remember || !a.passwordsStored() {
		apply()
		return
	}
	a.forgetAsk, a.forgetYes = true, apply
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
