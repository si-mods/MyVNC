// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"testing"

	"github.com/si-mods/MyVNC/rfb"
)

// The two secrets of one address never stand in for each other: a VNC
// password saved for a Mac is not offered to ARD as its account password,
// and the account password is not sent as the VNC password.
func TestCredentialKindsDoNotMix(t *testing.T) {
	a := newTestApp(t)
	addr := "192.0.2.10:5900"
	a.saveCredential(addr, credVNC, credential{User: "yibo", Pass: "vncpw"})
	c, ok := a.loadCredential(addr, credVNC)
	if !ok || c.Pass != "vncpw" || c.User != "" {
		t.Errorf("VNC record = %+v, %v; want the password and no account", c, ok)
	}
	if _, ok := a.loadCredential(addr, credAccount); ok {
		t.Error("the VNC password was offered as an ARD account password")
	}

	a.saveCredential(addr, credAccount, credential{User: "yibo", Pass: "accountpw"})
	if c, ok := a.loadCredential(addr, credVNC); !ok || c.Pass != "vncpw" {
		t.Errorf("the account save replaced the VNC record: %+v, %v", c, ok)
	}
	if c, ok := a.loadCredential(addr, credAccount); !ok || c.Pass != "accountpw" {
		t.Errorf("account record = %+v, %v", c, ok)
	}
	a.forgetAllCredentials(addr)
	if _, ok := a.loadCredential(addr, credVNC); ok {
		t.Error("forgetAllCredentials kept the VNC record")
	}
	if _, ok := a.loadCredential(addr, credAccount); ok {
		t.Error("forgetAllCredentials kept the account record")
	}
}

// kindOf follows the negotiated type, which is what separates the records.
func TestKindOfSecurityType(t *testing.T) {
	for _, c := range []struct {
		st   uint32
		want credKind
	}{
		{rfb.SecTypeDH, credAccount},
		{rfb.SecTypeVncAuth, credVNC},
		{rfb.SecTypeX509Vnc, credVNC},
		{rfb.SecTypePlain, credAccount},
	} {
		if got := kindOf(c.st); got != c.want {
			t.Errorf("kindOf(%d) = %v, want %v", c.st, got, c.want)
		}
	}
}

// A VNC password prompt asks for the password only: a username field
// would read as required and never be used.
func TestVNCPromptHidesUsername(t *testing.T) {
	server, _ := fakeServer(t, byte(rfb.SecTypeVncAuth), 64, 32)
	a := newTestApp(t)
	a.cfg.Servers = []string{server}
	a.server = server
	a.connect()
	// The unencrypted warning comes first for VNC auth.
	a.until("the warning", func() bool { return a.tab().warnOpen })
	if err := a.tt.Click("Always for this server"); err != nil {
		t.Fatal(err)
	}
	a.until("the prompt", func() bool { return a.tab().authOpen })
	a.tt.Frame()
	if a.tab().authUserNeeded {
		t.Error("the VNC prompt thinks an account is needed")
	}
	if a.tt.HasText("Username") {
		t.Errorf("VNC prompt shows a Username field: %q", a.tt.Texts())
	}
	if !a.tt.HasText("Password") {
		t.Errorf("VNC prompt does not ask for the password: %q", a.tt.Texts())
	}
	a.tt.Click("Cancel")
	a.until("the end", func() bool { return !a.tab().connecting })
}
