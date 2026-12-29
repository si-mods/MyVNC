// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/rdp"
	"github.com/si-mods/MyVNC/viewer"
)

// A file that cannot be imported is said in the dialog it was chosen from,
// and in a toast once that is closed. The home page's own message stays above
// what scrolls.
func TestImportFailureShows(t *testing.T) {
	a := newTestApp(t)
	for i := range 30 {
		a.cfg.Servers = append(a.cfg.Servers, fmt.Sprintf("192.0.2.%d", i+1))
	}
	a.importRDP = func() { a.importError(errors.New("no address in it")) }
	a.must(a.tt.Click("Add computer"))
	a.must(a.tt.Click("Import .rdp…"))
	a.tt.Frame()
	const text = "Could not import the file: no address in it"
	if !a.addOpen || !a.tt.HasText(text) {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	a.must(a.tt.Click("Cancel"))
	a.tt.Frame()
	if a.tt.HasText(text) {
		t.Error("the message outlives the dialog")
	}
	a.importRDP()
	a.tt.Frame()
	if !a.tt.HasText(text) {
		t.Errorf("no toast: %q", a.tt.Texts())
	}
	const bad = "This is not a valid host name or IP address."
	a.errText = bad
	a.tt.Scroll(ui.Point{X: 400, Y: 400}, 0, 900)
	a.tt.Frame()
	if r, ok := a.tt.Find(bad); !ok || r.Y < 0 {
		t.Errorf("the message is out of view: %+v", r)
	}
}

// Forgetting all passwords counts and deletes those of a computer whose Undo
// is not over: Undo brings back the computer, not a password the user agreed
// to lose.
func TestForgetAllTakesRemovedComputers(t *testing.T) {
	a := newTestApp(t)
	a.store("192.0.2.10", "192.0.2.11")
	a.removeServerWithUndo("192.0.2.10")
	a.setRemember(&a.addForget, false, func() {})
	a.tt.Frame()
	if !a.tt.HasText("The saved passwords of 2 computers are deleted. This cannot be undone.") {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	a.click("Forget Passwords")
	if a.cfg.Remember || a.stored("192.0.2.10") || a.stored("192.0.2.11") {
		t.Errorf("Remember %v, stored %v %v", a.cfg.Remember, a.stored("192.0.2.10"), a.stored("192.0.2.11"))
	}
}

// Quitting before Undo is over deletes the password too.
func TestQuitDeletesRemovedPassword(t *testing.T) {
	a := newTestApp(t)
	a.store("192.0.2.10")
	a.removeServerWithUndo("192.0.2.10")
	a.sweepRemoved(true)
	if a.stored("192.0.2.10") {
		t.Error("the password stayed")
	}
}

// The failed page says what happened: a no of the user is no failure, and
// a changed identity leads to Close, not to another try.
func TestFailedPageReasons(t *testing.T) {
	a := newTestApp(t)
	tb := a.newTab()
	tb.target = "192.0.2.10"
	show := func(err error) string {
		a.connected(tb, nil, tb.target, "192.0.2.10:5900", "", "", err)
		a.tt.Frame()
		return strings.Join(a.tt.Texts(), "\n")
	}
	for _, err := range []error{errAuthCanceled, errHostKeyRejected, errCertRejected, errUnencryptedCanceled,
		fmt.Errorf("%w: %w", rdp.ErrCertificateRejected, errCertRejected)} {
		tb.rc = reconnect{active: true, server: tb.target}
		page := show(err)
		if !strings.Contains(page, "Connection canceled") || strings.Contains(page, "adjust Connection in Settings") ||
			strings.Contains(page, "not accepted") {
			t.Errorf("%v: %s", err, page)
		}
		if tb.rc.active {
			t.Errorf("%v: tried again", err)
		}
	}
	for _, err := range []error{&viewer.HostKeyMismatchError{Addr: "pc:5900", Fingerprint: "AB:CD"},
		fmt.Errorf("rfb: TLS handshake: %w", &viewer.CertMismatchError{Addr: "pc:5900", Fingerprint: "AB:CD"})} {
		page := show(err)
		if !strings.Contains(page, "This computer's identity has changed") || !strings.Contains(page, "pc:5900 now shows AB:CD") ||
			strings.Contains(page, "adjust Connection in Settings") {
			t.Errorf("%v: %s", err, page)
		}
		if strings.LastIndex(page, "\nClose") > strings.LastIndex(page, "\nRetry") {
			t.Errorf("Retry leads: %s", page)
		}
	}
}
