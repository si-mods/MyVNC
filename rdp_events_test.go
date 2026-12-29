// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/internal/win32"
	"github.com/si-mods/MyVNC/rdp"
	"github.com/si-mods/MyVNC/viewer"
)

type recordedRDPConnect struct {
	r                  *win32.RDP
	host               string
	port               int
	user, pass, domain string
}

func fakeRDPApp(t *testing.T) (*testApp, *[]recordedRDPConnect) {
	t.Helper()
	a := newTestApp(t)
	var calls []recordedRDPConnect
	a.newRDP = func() (*win32.RDP, error) { return &win32.RDP{}, nil }
	a.rdpConnect = func(r *win32.RDP, host string, port int, user, pass, domain string) error {
		calls = append(calls, recordedRDPConnect{r, host, port, user, pass, domain})
		return nil
	}
	return a, &calls
}

func TestRDPDisconnectedTransitionsToFailedView(t *testing.T) {
	a, calls := fakeRDPApp(t)
	const server = "rdp://192.0.2.8"
	a.open(server)
	tb := a.active
	if tb == nil || tb.rdp == nil || tb.failed() || len(*calls) != 1 {
		t.Fatalf("after open: tab=%v rdp=%v failed=%v calls=%d", tb, tb != nil && tb.rdp != nil, tb != nil && tb.failed(), len(*calls))
	}
	r := tb.rdp
	if r.OnDisconnected == nil || r.OnLoginComplete == nil || r.OnLogonError == nil || r.OnEvent == nil {
		t.Fatal("RDP callbacks not wired")
	}

	// Simulate COM OnDisconnected callback: must defer close to a.post and show failedView.
	r.OnDisconnected(260)
	if tb.rdp == nil {
		t.Fatal("OnDisconnected closed control synchronously inside COM callback")
	}
	a.until("tab failed after OnDisconnected", func() bool { return tb.failed() })
	if tb.rdp != nil {
		t.Fatal("t.rdp not cleared on disconnect")
	}
	if tb.errText != "Disconnected: code 260" {
		t.Errorf("errText = %q, want %q", tb.errText, "Disconnected: code 260")
	}
	a.tt.Frame()
	if !a.tt.HasText("Disconnected: code 260") || !a.tt.HasText("Close") || !a.tt.HasText("Retry") {
		t.Errorf("failedView missing error or Close/Retry buttons: %q", a.tt.Texts())
	}

	// Stale disconnect for an already-closed control is a no-op, including after Retry creates a new control.
	if err := a.tt.Click("Retry"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if tb.rdp == nil || tb.rdp == r || len(*calls) != 2 {
		t.Fatalf("Retry did not recreate control: rdp=%v same=%v calls=%d", tb.rdp, tb.rdp == r, len(*calls))
	}
	if r.OnDisconnected != nil {
		t.Error("Close did not clear OnDisconnected on old control")
	}
	a.rdpDisconnected(tb, r, 999)
	if tb.rdp == nil || tb.errText != "" {
		t.Errorf("stale disconnect mutated active retry control: rdp=%v errText=%q", tb.rdp, tb.errText)
	}

	// Disconnect after closeTab is also a safe no-op (and Close clears callbacks).
	cur := tb.rdp
	a.closeTab(tb)
	a.rdpDisconnected(tb, cur, 516)
}

func TestRDPLoginCompleteEmptyAndRememberedPasswords(t *testing.T) {
	a, _ := fakeRDPApp(t)
	a.cfg.Remember = true

	// 1. Empty password login still updates Last and Username, without writing an empty secret.
	const emptyPassServer, emptyPassAddr = "rdp://192.0.2.10", "192.0.2.10:3389"
	a.openWithUser(emptyPassServer, "alice", "")
	tb := a.active
	if !a.cfg.Computers[emptyPassServer].Last.IsZero() {
		t.Fatal("Last set before OnLoginComplete")
	}
	tb.rdp.OnLoginComplete()
	a.until("empty-password login recorded", func() bool { return !a.cfg.Computers[emptyPassServer].Last.IsZero() })
	comp := a.cfg.Computers[emptyPassServer]
	if comp.Username != "alice" {
		t.Errorf("Username = %q, want alice", comp.Username)
	}
	if _, ok := a.loadCredential(emptyPassAddr, credAccount); ok {
		t.Error("empty password unexpectedly stored in credential store")
	}
	saved, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json"))
	if err != nil || saved.Computers[emptyPassServer].Last.IsZero() || saved.Computers[emptyPassServer].Username != "alice" {
		t.Errorf("persisted config = %+v, err=%v", saved.Computers[emptyPassServer], err)
	}

	// 2. Non-empty password with Remember=true stores credential on OnLoginComplete.
	const passServer, passAddr = "rdp://192.0.2.11", "192.0.2.11:3389"
	a.openWithUser(passServer, `CORP\bob`, "s3cret")
	tb2 := a.active
	if _, ok := a.loadCredential(passAddr, credAccount); ok {
		t.Fatal("credential stored before OnLoginComplete")
	}
	tb2.rdp.OnLoginComplete()
	a.until("remembered login recorded", func() bool {
		_, ok := a.loadCredential(passAddr, credAccount)
		return ok
	})
	rec, ok := a.loadCredential(passAddr, credAccount)
	if !ok || rec.User != `CORP\bob` || rec.Pass != "s3cret" {
		t.Errorf("stored credential = %+v, ok=%v", rec, ok)
	}
	if got := a.cfg.Computers[passServer]; got.Username != `CORP\bob` || got.Last.IsZero() {
		t.Errorf("computer after login = %+v", got)
	}

	// 3. Non-empty password with Remember=false updates Last/Username but stores no credential.
	a.cfg.Remember = false
	const noRemServer, noRemAddr = "rdp://192.0.2.12", "192.0.2.12:3389"
	a.openWithUser(noRemServer, "carol", "temp-pass")
	tb3 := a.active
	tb3.rdp.OnLoginComplete()
	a.until("no-remember login recorded", func() bool { return !a.cfg.Computers[noRemServer].Last.IsZero() })
	if _, ok := a.loadCredential(noRemAddr, credAccount); ok {
		t.Error("credential stored when Remember is false")
	}

	// 4. Server removed before OnLoginComplete does not resurrect Computers entry or credential.
	a.cfg.Remember = true
	const removedServer, removedAddr = "rdp://192.0.2.13", "192.0.2.13:3389"
	a.openWithUser(removedServer, "dave", "pw")
	tb4 := a.active
	a.removeServerWithUndo(removedServer)
	tb4.rdp.OnLoginComplete()
	a.rdpLoginComplete(tb4, tb4.rdp, removedServer, removedAddr, "dave", "pw")
	if _, ok := a.cfg.Computers[removedServer]; ok {
		t.Error("removed server resurrected in Computers")
	}
	if _, ok := a.loadCredential(removedAddr, credAccount); ok {
		t.Error("credential saved for removed server")
	}
}

func TestRDPUsernamePrecedenceAndAddDialog(t *testing.T) {
	a, calls := fakeRDPApp(t)
	a.user = "staleuser"

	// 1. Imported .rdp card with empty Username must NOT inherit stale a.user.
	const importedEmpty = "rdp://192.0.2.20"
	a.cfg.Servers = append(a.cfg.Servers, importedEmpty)
	a.cfg.Computers[importedEmpty] = viewer.Computer{Name: "imported-empty", Username: ""}
	a.open(importedEmpty)
	if len(*calls) != 1 || (*calls)[0].user != "" || (*calls)[0].domain != "" {
		t.Errorf("imported empty card used (%q, %q), want (\"\", \"\")", (*calls)[0].user, (*calls)[0].domain)
	}

	// 2. Saved computer with Username uses its own Username, not stale a.user.
	const savedUser = "rdp://192.0.2.21"
	a.cfg.Servers = append(a.cfg.Servers, savedUser)
	a.cfg.Computers[savedUser] = viewer.Computer{Name: "saved-user", Username: `LAB\alice`}
	a.open(savedUser)
	if len(*calls) != 2 || (*calls)[1].user != "alice" || (*calls)[1].domain != "LAB" {
		t.Errorf("saved card used (%q, %q), want (\"alice\", \"LAB\")", (*calls)[1].user, (*calls)[1].domain)
	}

	// 3. Brand new CLI server not in Computers falls back to a.user.
	const brandNew = "rdp://192.0.2.22"
	a.open(brandNew)
	if len(*calls) != 3 || (*calls)[2].user != "staleuser" {
		t.Errorf("brand new server used %q, want staleuser", (*calls)[2].user)
	}

	// 4. Add computer dialog passes typed Username onto the newly added RDP tab.
	a.activate(nil)
	a.tt.Frame()
	if err := a.tt.Click("Add computer"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	a.typeInto("Server", "rdp://192.0.2.23")
	a.tt.Frame()
	a.user = ""
	a.tt.Frame() // the dialog shows the cleared name
	a.typeInto("Username", "dialoguser")
	a.typeInto("Password", "dialogpass")
	if err := a.tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if len(*calls) != 4 || (*calls)[3].user != "dialoguser" || (*calls)[3].pass != "dialogpass" {
		t.Errorf("add dialog call = %+v, want user=dialoguser pass=dialogpass", (*calls)[3])
	}
}

// nlaDial is a.rdpDial to a computer that wants a sign-in first (NLA).
func nlaDial(ctx context.Context, network, addr string) (net.Conn, error) {
	cPipe, sPipe := net.Pipe()
	go func() {
		defer sPipe.Close()
		hdr := make([]byte, 4)
		if _, err := sPipe.Read(hdr); err != nil {
			return
		}
		// Consume rest of TPKT body
		n := int(hdr[2])<<8 | int(hdr[3]) - 4
		if n > 0 {
			buf := make([]byte, n)
			_, _ = sPipe.Read(buf)
		}
		// Demand NLA so pure-Go RDP invokes PasswordFunc (promptCreds).
		fail := []byte{14, 0xD0, 0, 0, 0, 0, 0, 0x03, 0x00, 8, 0, byte(rdp.NegHybridRequired), 0, 0, 0}
		tpkt := make([]byte, 4+len(fail))
		tpkt[0], tpkt[1], tpkt[2], tpkt[3] = 0x03, 0x00, byte(len(tpkt)>>8), byte(len(tpkt))
		copy(tpkt[4:], fail)
		_, _ = sPipe.Write(tpkt)
	}()
	return cPipe, nil
}

func TestPureRDPAuthPromptShowsUsername(t *testing.T) {
	a := newTestApp(t)
	a.forcePureRDP = true
	a.rdpDial = nlaDial

	a.open("rdp://192.0.2.40")
	tb := a.active
	a.until("pure RDP auth prompt", func() bool { return tb.authOpen })
	a.tt.Frame()
	if !tb.authUserNeeded {
		t.Error("tb.authUserNeeded = false for pure-Go RDP")
	}
	if !a.tt.HasText("Username") || !a.tt.HasText("Password") {
		t.Errorf("pure-Go RDP auth modal missing Username/Password fields: %q", a.tt.Texts())
	}
	if err := a.tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	a.until("pure RDP attempt finishes", func() bool { return !tb.connecting })
}

// A Remote Desktop session ended on the remote side closes its tab; one
// that never logged in did not drop.
func TestRDPEndings(t *testing.T) {
	a, _ := fakeRDPApp(t)
	a.open("rdp://192.0.2.8")
	tb := a.active
	tb.rdp.OnDisconnected(3)
	a.until("the error", tb.failed)
	if tb.errKind == errKindDropped {
		t.Error("a connection that never logged in is called dropped")
	}
	a.retry(tb)
	tb.rdp.OnLoginComplete()
	a.flush()
	r := tb.rdp
	r.OnDisconnected(2) // by the user there
	a.until("the tab to close", func() bool { return !a.has(tb) })
	for _, tc := range []struct {
		reason, ext int32
		want        bool
	}{{2, 0, true}, {3, 12, true}, {3, 11, true}, {3, 5, false}, {3, 3, false}, {264, 0, false}} {
		if got := rdpEndedCleanly(tc.reason, tc.ext); got != tc.want {
			t.Errorf("rdpEndedCleanly(%d, %d) = %v", tc.reason, tc.ext, got)
		}
	}
}

// After a refused sign-in Remote Desktop asks again with the account name
// typed, not with the stored one.
func TestPureRDPRetryKeepsTypedAccount(t *testing.T) {
	a := newTestApp(t)
	a.forcePureRDP = true
	a.rdpDial = nlaDial
	const server = "rdp://192.0.2.40"
	a.cfg.Remember = true
	a.secrets.Set(secretKey(addrOf(server), credAccount), []byte(`{"user":"bob"}`))
	tb := a.newTab()
	tb.target, tb.server, tb.user, tb.authRejected = server, server, "alice", true
	a.retry(tb)
	a.until("the prompt", func() bool { return tb.authOpen })
	if tb.authUser != "alice" {
		t.Errorf("the prompt has %q", tb.authUser)
	}
	a.tt.Frame()
	a.click("Cancel")
	a.until("the end", func() bool { return !tb.connecting })
}

// The time the user takes to sign in is not the computer's: it does not
// count as a slow connection.
func TestSlowConnectWaitsForThePrompt(t *testing.T) {
	const note = "This is taking longer than usual. Check that the computer is awake."
	a := newTestApp(t)
	a.forcePureRDP = true
	a.rdpDial = nlaDial
	a.open("rdp://192.0.2.40")
	tb := a.active
	a.until("the prompt", func() bool { return tb.authOpen })
	if tb.stage != stageConnect {
		t.Fatalf("stage %d", tb.stage)
	}
	a.tt.Advance(slowConnect + time.Second)
	a.tt.Frame()
	if a.tt.HasText(note) {
		t.Error("the note shows behind the prompt")
	}
	// Answered: the wait for the computer starts anew.
	tb.authOpen, tb.since = false, time.Now().Add(-slowConnect)
	a.tt.Frame()
	a.tt.Advance(slowConnect / 2)
	a.tt.Frame()
	if a.tt.HasText(note) {
		t.Error("the prompt's time counts")
	}
	a.tt.Advance(slowConnect)
	a.tt.Frame()
	if !a.tt.HasText(note) {
		t.Errorf("no note in %q", a.tt.Texts())
	}
	a.closeTab(tb)
}
