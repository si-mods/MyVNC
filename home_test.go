// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"errors"
	"image"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
)

// must fails the test for the error of a click.
func (a *testApp) must(err error) {
	a.t.Helper()
	if err != nil {
		a.t.Fatalf("%v; texts %q", err, a.tt.Texts())
	}
}

// drain runs what was posted.
func (a *testApp) drain() {
	for {
		select {
		case f := <-a.posted:
			f()
		default:
			a.tt.Frame()
			return
		}
	}
}

// store saves servers, with a password for each.
func (a *testApp) store(servers ...string) {
	a.cfg.Remember = true
	for _, server := range servers {
		a.cfg.Servers = append(a.cfg.Servers, server)
		a.saveCredential(addrOf(server), credAccount, credential{User: "bob", Pass: "secret"})
	}
	a.tt.Frame()
}

func addrOf(server string) string {
	t, _ := viewer.ParseURL(server)
	return t.Addr()
}

// stored tells whether a password is stored for server.
func (a *testApp) stored(server string) bool {
	_, ok := a.loadCredential(addrOf(server), credAccount)
	return ok
}

// Remember password in the Add computer dialog holds for every computer: it
// changes nothing until the user connects, and asks before passwords go.
func TestAddDialogRememberPassword(t *testing.T) {
	a := newTestApp(t)
	const s1, s2 = "192.0.2.10", "192.0.2.11"
	a.store(s1, s2)
	open := func() {
		t.Helper()
		a.must(a.tt.Click("Add computer"))
		a.must(a.tt.Click("Remember password"))
	}
	open()
	a.must(a.tt.Click("Cancel"))
	a.tt.Frame()
	if !a.cfg.Remember || !a.stored(s1) || !a.stored(s2) {
		t.Fatalf("after Cancel: Remember %v, stored %v %v", a.cfg.Remember, a.stored(s1), a.stored(s2))
	}

	open()
	a.typeInto("Server", "127.0.0.1::1")
	a.must(a.tt.Click("Connect"))
	a.tt.Frame()
	if !a.tt.HasText("Forget saved passwords?") || len(a.tabs) != 0 {
		t.Fatalf("no question: %q", a.tt.Texts())
	}
	a.tt.Key(0, ui.KeyEnter) // the safe answer
	a.tt.Frame()
	if !a.addOpen || !a.cfg.Remember || !a.stored(s1) || len(a.tabs) != 0 {
		t.Fatalf("after no: dialog %v, Remember %v, stored %v", a.addOpen, a.cfg.Remember, a.stored(s1))
	}
	a.must(a.tt.Click("Connect"))
	a.must(a.tt.Click("Forget Passwords"))
	a.tt.Frame()
	if a.addOpen || a.cfg.Remember || a.stored(s1) || a.stored(s2) || len(a.tabs) != 1 {
		t.Errorf("after yes: dialog %v, Remember %v, stored %v %v, %d tabs", a.addOpen, a.cfg.Remember, a.stored(s1), a.stored(s2), len(a.tabs))
	}
	a.closeTab(a.active)
}

// The Edit dialog is about one computer: it has no switch for them all, and
// takes no password it would not keep.
func TestEditDialogPasswordNeedsRemember(t *testing.T) {
	a := newTestApp(t)
	a.store("192.0.2.10")
	a.editComputer("192.0.2.10")
	a.tt.Frame()
	if a.tt.HasText("Remember password") {
		t.Errorf("the switch of all computers shows: %q", a.tt.Texts())
	}
	if in, ok := a.tt.AccessByRole(ui.RoleTextField, "Password"); !ok || in.Disabled {
		t.Errorf("Password while remembered: %+v", in)
	}
	a.cfg.Remember = false
	a.tt.Frame()
	if in, _ := a.tt.AccessByRole(ui.RoleTextField, "Password"); !in.Disabled || in.Description != "Turn on Remember password to save one" {
		t.Errorf("Password while not remembered: %+v", in)
	}
	a.editOpen = false
	a.tt.Frame()
	a.openSettings()
	a.editCredential(credRow{server: "192.0.2.10"})
	a.tt.Frame()
	if in, _ := a.tt.AccessByRole(ui.RoleTextField, "Password"); !in.Disabled {
		t.Errorf("Password of the credentials editor: %+v", in)
	}
}

// removeCard removes the computer of a card through its menu.
func (a *testApp) removeCard(title string) {
	a.t.Helper()
	a.must(a.tt.RightClick(title))
	a.must(a.tt.ChooseMenuItem("Remove computer"))
	a.tt.Frame()
}

// A removed computer takes its picture and passwords with it, once Undo is
// over; Undo keeps both.
func TestRemoveComputerDeletesItsPassword(t *testing.T) {
	a := newTestApp(t)
	const server = "192.0.2.10"
	a.store(server)
	a.saveCredential("192.0.2.10:5910", credCompanion, credential{Pass: "code"})
	pic := viewer.ThumbnailPath(a.dir, server)
	if err := viewer.SaveThumbnail(pic, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	a.removeCard(server)
	a.must(a.tt.Click("Undo"))
	a.drain()
	if _, err := os.Stat(pic); err != nil || !a.stored(server) {
		t.Fatalf("after Undo: picture %v, password %v", err, a.stored(server))
	}
	a.removeCard(server)
	a.tt.Advance(10 * time.Second)
	a.drain()
	if _, err := os.Stat(pic); !os.IsNotExist(err) {
		t.Errorf("the picture stayed: %v", err)
	}
	if len(a.secrets.(memSecrets)) != 0 {
		t.Errorf("still stored: %v", a.secrets)
	}
}

// What another saved computer uses stays, and what an open tab uses goes as
// the tab closes.
func TestRemoveComputerKeepsPasswordInUse(t *testing.T) {
	a := newTestApp(t)
	a.store("192.0.2.10", "ard://192.0.2.10", "192.0.2.11")
	a.removeCard("192.0.2.10")
	a.tt.Advance(10 * time.Second)
	a.drain()
	if !a.stored("ard://192.0.2.10") {
		t.Error("the password of the other computer at the address went")
	}
	tb := a.newTab()
	tb.target, tb.server = "192.0.2.11", "192.0.2.11"
	a.activate(nil)
	a.tt.Frame()
	a.removeServerWithUndo("192.0.2.11")
	a.tt.Advance(10 * time.Second)
	a.drain()
	if !a.stored("192.0.2.11") {
		t.Error("the password went while a tab uses it")
	}
	a.closeTab(tb)
	if a.stored("192.0.2.11") {
		t.Error("the password stayed after the tab closed")
	}
}

// The Add computer dialog can be used in the smallest window.
func TestAddDialogSmallWindow(t *testing.T) {
	a := newTestApp(t)
	a.tt.Resize(420, 480)
	a.importRDP = func() {}
	a.must(a.tt.Click("Add computer"))
	a.tt.Frame()
	for _, b := range []string{"Import .rdp…", "Cancel", "Connect"} {
		if r, ok := a.tt.Find(b); !ok || r.Y+r.H > 480-16 {
			t.Errorf("%s at %+v", b, r)
		}
	}
	a.must(a.tt.Click("Connect"))
}

// A refused address is said in the Server field, to screen readers too, and
// moves nothing.
func TestAddDialogServerError(t *testing.T) {
	a := newTestApp(t)
	a.tt.UseScreenReader()
	a.must(a.tt.Click("Add computer"))
	a.tt.Advance(time.Second) // it is open
	before, _ := a.tt.Find("Connect")
	a.must(a.tt.Click("Connect"))
	a.tt.Frame()
	in, _ := a.tt.AccessByRole(ui.RoleTextField, "Server")
	if !in.Invalid || !strings.HasPrefix(in.Description, "Enter a server address") {
		t.Errorf("Server: invalid %v, description %q", in.Invalid, in.Description)
	}
	if !a.tt.Focused("Server") || !slices.Contains(a.tt.Announcements(), "Enter a server address to connect.") {
		t.Errorf("focused %v, announced %q", a.tt.Focused("Server"), a.tt.Announcements())
	}
	if after, _ := a.tt.Find("Connect"); after != before {
		t.Errorf("Connect moved from %v to %v", before, after)
	}
	a.tt.Type("pc")
	a.tt.Frame()
	if in, _ := a.tt.AccessByRole(ui.RoleTextField, "Server"); in.Invalid || strings.HasPrefix(in.Description, "Enter") {
		t.Errorf("after typing: invalid %v, description %q", in.Invalid, in.Description)
	}
}

// A refused size takes the user to the field, which was out of sight.
func TestEditDialogSizeError(t *testing.T) {
	a := newTestApp(t)
	const server = "rdp://192.0.2.10"
	a.cfg.Servers = []string{server}
	a.cfg.Computers[server] = viewer.Computer{Width: 1000, Height: 700}
	for _, c := range []struct{ field, w, h string }{{"Width", "100", "700"}, {"Height", "1000", "9000"}} {
		a.editComputer(server)
		a.editForm.w, a.editForm.h = c.w, c.h
		a.tt.Frame()
		a.must(a.tt.Click("Save"))
		a.tt.Advance(time.Second)
		save, _ := a.tt.Find("Save")
		r, ok := a.tt.Find("Use 200 to 8192 for both, and an even width.")
		if !a.editOpen || !a.tt.Focused(c.field) || !ok || r.Y+r.H > save.Y {
			t.Errorf("%s: focused %v, reason at %+v, Save at %+v", c.field, a.tt.Focused(c.field), r, save)
		}
		for _, f := range []string{"Width", "Height"} {
			if in, _ := a.tt.AccessByRole(ui.RoleTextField, f); in.Invalid != (f == c.field) {
				t.Errorf("bad %s: %s invalid %v", c.field, f, in.Invalid)
			}
		}
		a.editOpen = false
		a.tt.Frame()
	}
}

// A wrong address is explained in the user's language.
func TestAddressErrorsTranslated(t *testing.T) {
	defer func() { testLocale = "en" }()
	for _, c := range []struct{ server, en, zh string }{
		{"rdp://", "Enter a server address to connect.", "请输入服务器地址后再连接。"},
		{"pc:99999", "The port must be from 1 to 65535.", "端口须在 1 到 65535 之间。"},
		{"rdp://pc:x", "The port must be from 1 to 65535.", "端口须在 1 到 65535 之间。"},
		{"a b", "This is not a valid host name or IP address.", "这不是有效的主机名或 IP 地址。"},
		{"[::1", "An IPv6 address needs both brackets, as in [::1].", "IPv6 地址的方括号须成对，例如 [::1]。"},
		{"ftp://pc", "Start the address with vnc://, ard://, rdp:// or mdp://, or with the host name.", "地址须以 vnc://、ard://、rdp:// 或 mdp:// 开头，或直接填写主机名。"},
	} {
		_, err := viewer.ParseURL(c.server)
		if err == nil {
			t.Errorf("%s: no error", c.server)
			continue
		}
		testLocale = "en"
		if got := errorText(err); got != c.en {
			t.Errorf("%s: %q", c.server, got)
		}
		testLocale = "zh-Hans"
		if got := errorText(err); got != c.zh {
			t.Errorf("%s: %q", c.server, got)
		}
	}
}

// Enter in any field of a form submits it.
func TestEnterSubmitsForms(t *testing.T) {
	a := newTestApp(t)
	a.tt.Resize(800, 1000) // all the fields show
	const server = "rdp://192.0.2.10"
	a.cfg.Servers = []string{server}
	a.cfg.Remember = true
	a.cfg.Computers[server] = viewer.Computer{Width: 1000, Height: 700}
	for _, field := range []string{"Username", "Width", "Height"} {
		a.editComputer(server)
		a.tt.Frame()
		a.must(a.tt.Click(field))
		a.tt.Key(0, ui.KeyEnter)
		a.tt.Frame()
		if a.editOpen {
			t.Errorf("Edit: Enter in %s did nothing", field)
			a.editOpen = false
			a.tt.Frame()
		}
	}
	a.openSettings()
	for _, field := range []string{"Username", "Password"} {
		a.editCredential(credRow{server: server})
		a.tt.Frame()
		a.must(a.tt.Click(field))
		a.tt.Key(0, ui.KeyEnter)
		a.tt.Frame()
		if a.credOpen {
			t.Errorf("Credentials: Enter in %s did nothing", field)
			a.credOpen = false
			a.tt.Frame()
		}
	}
	a.closeSettings()
	// The sign-in prompt goes on to the password first.
	tb := a.newTab()
	reply := make(chan creds, 1)
	tb.authOpen, tb.authUserNeeded, tb.authReply = true, true, reply
	a.tt.Frame()
	a.must(a.tt.Click("Username"))
	a.tt.Type("bob")
	a.tt.Key(0, ui.KeyEnter)
	a.tt.Frame()
	if !tb.authOpen || !a.tt.Focused("Password") {
		t.Fatalf("prompt %v, Password focused %v", tb.authOpen, a.tt.Focused("Password"))
	}
	a.tt.Type("pw")
	a.must(a.tt.Click("Username"))
	a.tt.Key(0, ui.KeyEnter)
	a.tt.Frame()
	if tb.authOpen {
		t.Fatal("Enter in Username did not sign in")
	}
	if r := <-reply; r != (creds{"bob", "pw", true}) {
		t.Errorf("answer %+v", r)
	}
}

// A card tells when it last connected in full, and what is cut in a tooltip.
func TestCardLastConnected(t *testing.T) {
	a := newTestApp(t)
	const server = "192.0.2.10"
	const name = "The build machine in the server room on the second floor"
	a.cfg.Servers = []string{server}
	a.cfg.Computers[server] = viewer.Computer{Alias: name, Last: time.Date(2026, 12, 28, 15, 4, 0, 0, time.Local)}
	a.tt.Frame()
	var last string
	for _, text := range a.tt.Texts() {
		if strings.Contains(text, "Dec 28, 2026") {
			last = text
		}
	}
	if last == "" || strings.Contains(last, "Last connected") {
		t.Fatalf("texts %q", a.tt.Texts())
	}
	count := func() int { return strings.Count(strings.Join(a.tt.Texts(), "\n"), name) }
	shown := count()
	addr, _ := a.tt.Find(server)
	a.tt.MoveTo(ui.Point{X: addr.X + 20, Y: addr.Y - 10}) // the name is above the address
	a.tt.Advance(3 * time.Second)
	if count() != shown+1 {
		t.Errorf("no tooltip with the whole name: %q", a.tt.Texts())
	}
	a.must(a.tt.Hover(last))
	a.tt.Advance(3 * time.Second)
	if !a.tt.HasText("Last connected Dec 28, 2026") {
		t.Errorf("no tooltip with the time: %q", a.tt.Texts())
	}
}

// A click outside a form with something typed in it leaves it; Escape and
// Cancel close it still, as a click outside an untouched one does.
func TestClickOutsideKeepsForm(t *testing.T) {
	a := newTestApp(t)
	outside := func() {
		a.tt.ClickAt(ui.Point{X: 10, Y: 590})
		a.tt.Frame()
	}
	a.must(a.tt.Click("Add computer"))
	outside()
	if a.addOpen {
		t.Fatal("an untouched form stayed open")
	}
	a.must(a.tt.Click("Add computer"))
	a.typeInto("Server", "pc.local")
	a.typeInto("Password", "secret")
	outside()
	if !a.addOpen || a.server != "pc.local" || a.pass != "secret" || !a.tt.HasText("Import") && !a.tt.HasText("Cancel") {
		t.Fatalf("open %v, server %q, password %q", a.addOpen, a.server, a.pass)
	}
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if a.addOpen || a.pass != "" {
		t.Fatalf("after Escape: open %v, password %q", a.addOpen, a.pass)
	}

	a.cfg.Servers = []string{"192.0.2.10"}
	a.editComputer("192.0.2.10")
	a.tt.Frame()
	a.tt.Type("Studio")
	outside()
	if !a.editOpen || a.editForm.name != "Studio" {
		t.Fatalf("Edit: open %v, name %q", a.editOpen, a.editForm.name)
	}
	a.must(a.tt.Click("Cancel"))
	a.tt.Frame()
	if a.editOpen {
		t.Fatal("Cancel left Edit open")
	}
	a.editComputer("192.0.2.10")
	a.tt.Frame()
	outside()
	if a.editOpen {
		t.Error("an untouched Edit stayed open")
	}

	// The sign-in prompt stays: closing it ends the connection attempt.
	tb := a.newTab()
	reply := make(chan creds, 1)
	tb.authOpen, tb.authReply = true, reply
	a.tt.Frame()
	outside()
	if !tb.authOpen || len(reply) != 0 {
		t.Fatal("a click outside answered the sign-in prompt")
	}
	a.tt.Key(0, ui.KeyEscape)
	a.tt.Frame()
	if tb.authOpen || len(reply) != 1 {
		t.Error("Escape did not close the sign-in prompt")
	}
}

// Enter on a question about an unknown key or certificate trusts nothing.
func TestEnterRejectsUnknownIdentity(t *testing.T) {
	a := newTestApp(t)
	tb := a.newTab()
	for _, ask := range []func() error{
		func() error { return a.verifyHostKey(context.Background(), tb, "pc:5900", []byte("key"), "AB:CD") },
		func() error {
			return a.verifyCert(context.Background(), tb, "pc:5900", selfSigned(t, "pc"), errors.New("unknown authority"))
		},
	} {
		got := make(chan error, 1)
		go func() { got <- ask() }()
		a.until("the question", func() bool { return tb.keyOpen || tb.certOpen })
		a.tt.Key(0, ui.KeyEnter)
		a.tt.Frame()
		if err := <-got; err == nil {
			t.Error("Enter trusted it")
		}
	}
}

// After a rejected sign-in, Retry has the account name typed, says what
// happened and waits for the password.
func TestRetryKeepsUsername(t *testing.T) {
	a := newTestApp(t)
	const server = "ard://192.0.2.10"
	tb := a.newTab()
	tb.target = server
	a.connected(tb, nil, server, addrOf(server), "bob", "wrong", &rfb.AuthError{Reason: "no"})
	target, _ := viewer.ParseURL(server)
	if p := a.prepareRFB(tb, target, server, false); p.user != "bob" || p.pass != "" {
		t.Errorf("Retry starts with %q, %q", p.user, p.pass)
	}
	tb.authOpen, tb.authUserNeeded, tb.authUser, tb.authMsg = true, true, "bob", "Not accepted."
	a.tt.Frame()
	if !a.tt.Focused("Password") {
		t.Error("the password does not have the focus")
	}
}

// A file that cannot be imported takes the place of the refused address,
// which is not left on the home page as the dialog closes.
func TestImportErrorReplacesRefusedAddress(t *testing.T) {
	a := newTestApp(t)
	a.importRDP = func() { a.importError(errors.New("not an .rdp file")) }
	a.click("Add computer")
	a.typeInto("Server", "a b")
	a.click("Connect")
	refused := a.addErr
	if refused == "" || a.errText != refused {
		t.Fatalf("not refused: %q, %q", a.addErr, a.errText)
	}
	a.click("Import .rdp…")
	if !strings.Contains(a.addErr, "not an .rdp file") {
		t.Fatalf("import error %q", a.addErr)
	}
	a.click("Cancel")
	a.tt.Advance(time.Second)
	if a.addOpen || a.errText != "" || a.tt.HasText(refused) {
		t.Errorf("open %v, error %q, texts %q", a.addOpen, a.errText, a.tt.Texts())
	}
}
