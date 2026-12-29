// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/viewer"
)

// memSecrets is the credential store of a test: a map, not the system's.
type memSecrets map[string][]byte

func (m memSecrets) Get(key string) ([]byte, error) {
	b, ok := m[key]
	if !ok {
		return nil, errors.New("no secret")
	}
	return b, nil
}

func (m memSecrets) Set(key string, value []byte, _ ...mygo.SecretOptions) error {
	m[key] = append([]byte(nil), value...)
	return nil
}

func (m memSecrets) Delete(key string) error {
	delete(m, key)
	return nil
}

func TestDecodeCredential(t *testing.T) {
	b, _ := json.Marshal(credential{User: "yibo", Pass: "secret"})
	for _, c := range []struct {
		in   []byte
		want credential
		ok   bool
	}{
		{b, credential{User: "yibo", Pass: "secret"}, true},
		{[]byte("legacy"), credential{Pass: "legacy"}, true}, // older releases
		{nil, credential{}, false},
		{[]byte("{not json"), credential{Pass: "{not json"}, true},
	} {
		got, ok := decodeCredential(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("decode %q = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// The credentials page shows one row per saved server, adds the account
// name to a legacy password-only record, and forgets both.
func TestCredentialsPage(t *testing.T) {
	a := newTestApp(t)
	server := "192.0.2.10"
	a.cfg.Servers = []string{server}
	a.cfg.Remember = true
	a.cfg.Computers[server] = viewer.Computer{Name: "mac"}
	addr, _ := viewer.Addr(server)
	a.secrets.Set(secretKey(addr, credAccount), []byte("secret")) // a pre-0.1.4 record

	for _, step := range []string{"Settings", "Credentials"} {
		if err := a.tt.Click(step); err != nil {
			t.Fatal(err)
		}
		a.tt.Frame()
	}
	if !a.tt.HasText(server) || !a.tt.HasText("No account name · Password saved") {
		t.Fatalf("texts %q", a.tt.Texts())
	}

	if err := a.tt.Click("Edit"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.credOpen || !a.tt.HasText("Credentials for "+server) {
		t.Fatalf("dialog %v, texts %q", a.credOpen, a.tt.Texts())
	}
	a.tt.Type("yibo") // the account name has the focus
	if err := a.tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.cfg.Computers[server].Username != "yibo" {
		t.Errorf("username %q", a.cfg.Computers[server].Username)
	}
	c, ok := a.loadCredential(addr, credAccount)
	if !ok || c.User != "yibo" || c.Pass != "secret" {
		t.Errorf("stored %+v, %v", c, ok)
	}
	saved, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json"))
	if err != nil || saved.Computers[server].Username != "yibo" {
		t.Errorf("saved %+v, %v", saved.Computers[server], err)
	}
	if !a.tt.HasText("yibo · Password saved") {
		t.Errorf("texts %q", a.tt.Texts())
	}

	if err := a.tt.Click("Forget"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if _, ok := a.loadCredential(addr, credAccount); ok {
		t.Error("the password survived Forget")
	}
	if a.cfg.Computers[server].Username != "" || !a.tt.HasText("No account name · No saved password") {
		t.Errorf("after Forget: %+v, texts %q", a.cfg.Computers[server], a.tt.Texts())
	}
}

// Turning Remember password off drops every stored password.
func TestRememberOffForgetsPasswords(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Servers = []string{"192.0.2.10", "192.0.2.11:5901"}
	a.cfg.Remember = true
	for _, s := range a.cfg.Servers {
		addr, _ := viewer.Addr(s)
		a.secrets.Set(secretKey(addr, credAccount), []byte(`{"pass":"secret"}`))
	}
	a.forgetAllPasswords()
	for _, s := range a.cfg.Servers {
		addr, _ := viewer.Addr(s)
		if _, ok := a.loadCredential(addr, credAccount); ok {
			t.Errorf("%s kept its password", s)
		}
	}
}

// The passwords go only once the user agrees, and the switch says what
// holds until then.
func TestRememberSwitchAsksBeforeForgetting(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Servers = []string{"192.0.2.10", "192.0.2.11"}
	a.cfg.Remember = true
	for _, s := range a.cfg.Servers {
		addr, _ := viewer.Addr(s)
		a.saveCredential(addr, credVNC, credential{Pass: "secret"})
	}
	a.click("Settings", "Credentials", "Remember password")
	on := func() bool {
		sw, _ := a.tt.AccessByRole(ui.RoleSwitch, "Remember password")
		return sw.Checked
	}
	if a.savedPasswords() != 2 || !a.cfg.Remember || !a.tt.HasText("The saved passwords of 2 computers are deleted. This cannot be undone.") {
		t.Fatalf("no question: %d passwords, texts %q", a.savedPasswords(), a.tt.Texts())
	}
	a.click("Cancel")
	if a.savedPasswords() != 2 || !a.cfg.Remember || !on() {
		t.Fatalf("after Cancel: %d passwords, remember %v, switch %v", a.savedPasswords(), a.cfg.Remember, on())
	}
	a.click("Remember password", "Forget Passwords")
	if a.savedPasswords() != 0 || a.cfg.Remember || on() {
		t.Fatalf("after agreeing: %d passwords, remember %v, switch %v", a.savedPasswords(), a.cfg.Remember, on())
	}
	// With nothing to lose it just turns.
	a.click("Remember password", "Remember password")
	if a.cfg.Remember || a.settingsForget.open {
		t.Errorf("remember %v, asking %v", a.cfg.Remember, a.settingsForget.open)
	}
}

func TestForgetCredentialsUndo(t *testing.T) {
	a := newTestApp(t)
	const server = "192.0.2.10"
	a.cfg.Servers = []string{server, "192.0.2.11"}
	a.cfg.Computers[server] = viewer.Computer{Username: "yibo"}
	a.cfg.Remember = true
	addr, _ := viewer.Addr(server)
	a.saveCredential(addr, credAccount, credential{User: "yibo", Pass: "one"})
	a.saveCredential(addr, credVNC, credential{Pass: "two"})
	a.click("Settings", "Credentials", "Forget credentials for "+server)
	if a.hasCredentials(server) || a.cfg.Computers[server].Username != "" {
		t.Fatal("Forget kept something")
	}
	for _, s := range a.cfg.Servers {
		if b, ok := a.tt.AccessNamed("Forget credentials for " + s); !ok || !b.Disabled {
			t.Errorf("nothing to forget for %s, but %+v", s, b)
		}
	}
	a.click("Undo")
	acc, _ := a.loadCredential(addr, credAccount)
	vnc, _ := a.loadCredential(addr, credVNC)
	if acc != (credential{"yibo", "one"}) || vnc.Pass != "two" || a.cfg.Computers[server].Username != "yibo" {
		t.Errorf("restored %+v, %+v, %+v", acc, vnc, a.cfg.Computers[server])
	}
}

func TestCredentialEditorSaysWhatItCannotSave(t *testing.T) {
	a := newTestApp(t)
	const server = "192.0.2.10"
	a.cfg.Servers = []string{server}
	a.cfg.Remember = false
	a.click("Settings", "Credentials", "Edit credentials for "+server)
	if in, ok := a.tt.AccessByRole(ui.RoleTextField, "Password"); !ok || !in.Disabled || in.Description != "Turn on Remember password to save one" {
		t.Errorf("the password field takes a password that is not kept: %+v", in)
	}
	a.tt.Type("yibo")
	a.tt.Key(0, ui.KeyEnter)
	a.tt.Frame()
	if a.credOpen || a.cfg.Computers[server].Username != "yibo" {
		t.Fatalf("Enter did not save: open %v, %+v", a.credOpen, a.cfg.Computers[server])
	}

	a.cfg.Remember = true
	a.credRows = nil
	a.secrets = failingSecrets{memSecrets{}}
	a.tt.Frame()
	a.click("Edit credentials for "+server, "Password")
	a.tt.Type("secret")
	a.click("Save")
	if !a.credOpen || a.credPass != "secret" || !a.tt.HasText("Could not save the password: store locked") {
		t.Errorf("open %v, texts %q", a.credOpen, a.tt.Texts())
	}
}

// Undo of Forget brings back what is gone, not over what was saved since.
func TestForgetUndoKeepsNewerCredentials(t *testing.T) {
	a := newTestApp(t)
	const server = "192.0.2.10"
	a.cfg.Servers = []string{server}
	a.cfg.Computers[server] = viewer.Computer{Username: "old"}
	a.cfg.Remember = true
	addr := addrOf(server)
	a.saveCredential(addr, credAccount, credential{User: "old", Pass: "one"})
	a.saveCredential(addr, credVNC, credential{Pass: "two"})
	forget := func(user, pass string) (account, vnc credential) {
		a.click("Forget credentials for " + server)
		a.editCredential(credRow{server: server})
		a.credUser, a.credPass = user, pass
		a.saveCredEdit()
		a.tt.Frame()
		a.click("Undo")
		account, _ = a.loadCredential(addr, credAccount)
		vnc, _ = a.loadCredential(addr, credVNC)
		return account, vnc
	}
	a.click("Settings", "Credentials")
	if acc, vnc := forget("new", "typed"); acc != (credential{"new", "typed"}) || vnc.Pass != "two" || a.cfg.Computers[server].Username != "new" {
		t.Errorf("after a new password: %+v, %+v, user %q", acc, vnc, a.cfg.Computers[server].Username)
	}
	a.tt.Advance(20 * time.Second)
	// A new name alone goes with the password that comes back.
	if acc, _ := forget("newer", ""); acc != (credential{"newer", "typed"}) || a.cfg.Computers[server].Username != "newer" {
		t.Errorf("after a new name: %+v, user %q", acc, a.cfg.Computers[server].Username)
	}
}
