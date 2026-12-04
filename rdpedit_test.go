// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"image"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

func TestRDPFormParse(t *testing.T) {
	for _, c := range []struct {
		name        string
		f           rdpForm
		w, h, scale int
		bad         bool
	}{
		{"default", newRDPForm(0, 0, 0, false), 0, 0, 0, false},
		{"follow with scale", rdpForm{res: resFollow, zoom: 150}, 0, 0, 150, false},
		{"preset", rdpForm{res: sizeText(2560, 1440), zoom: 125}, 2560, 1440, 125, false},
		{"custom", rdpForm{res: resCustom, w: " 1000 ", h: "700"}, 1000, 700, 0, false},
		{"minimum", rdpForm{res: resCustom, w: "200", h: "200"}, 200, 200, 0, false},
		{"maximum", rdpForm{res: resCustom, w: "8192", h: "8192"}, 8192, 8192, 0, false},
		{"odd width", rdpForm{res: resCustom, w: "1001", h: "700"}, 0, 0, 0, true},
		{"odd height is fine", rdpForm{res: resCustom, w: "1000", h: "701"}, 1000, 701, 0, false},
		{"too small", rdpForm{res: resCustom, w: "198", h: "700"}, 0, 0, 0, true},
		{"too large", rdpForm{res: resCustom, w: "1000", h: "8194"}, 0, 0, 0, true},
		{"not a number", rdpForm{res: resCustom, w: "wide", h: "700"}, 0, 0, 0, true},
		{"empty", rdpForm{res: resCustom}, 0, 0, 0, true},
	} {
		w, h, scale, err := c.f.parse()
		if (err != nil) != c.bad || w != c.w || h != c.h || scale != c.scale {
			t.Errorf("%s: parse = %d, %d, %d, %v; want %d, %d, %d, bad %v", c.name, w, h, scale, err, c.w, c.h, c.scale, c.bad)
		}
	}
}

// A saved size shows as a preset when it is one, else as custom.
func TestNewRDPForm(t *testing.T) {
	if f := newRDPForm(1920, 1080, 0, false); f.res != sizeText(1920, 1080) {
		t.Errorf("preset: %+v", f)
	}
	if f := newRDPForm(1000, 700, 200, false); f.res != resCustom || f.w != "1000" || f.h != "700" || f.zoom != 200 {
		t.Errorf("custom: %+v", f)
	}
}

// A bad size is not saved; a good one is, with the other fields of the
// computer kept.
func TestSaveEdit(t *testing.T) {
	a := newTestApp(t)
	server := "rdp://192.0.2.30"
	a.cfg.Servers = []string{server}
	a.cfg.Computers[server] = viewer.Computer{Name: "pc", Username: "yibo"}
	a.editComputer(server)
	a.editForm.name, a.editForm.res, a.editForm.w, a.editForm.h = "work pc", resCustom, "1001", "700"
	a.saveEdit()
	if a.editErr == "" || !a.editOpen || a.cfg.Computers[server].Width != 0 || a.cfg.Computers[server].Alias != "" {
		t.Fatalf("bad size: err %q, open %v, %+v", a.editErr, a.editOpen, a.cfg.Computers[server])
	}
	a.editForm.name, a.editForm.res, a.editForm.zoom, a.editForm.local = "  work pc  ", sizeText(1600, 900), 175, true
	a.saveEdit()
	got := a.cfg.Computers[server]
	if a.editOpen || got.Width != 1600 || got.Height != 900 || got.Scale != 175 || !got.LocalScale || got.Name != "pc" || got.Alias != "work pc" || got.Username != "yibo" {
		t.Errorf("saved %+v, open %v", got, a.editOpen)
	}
}

// The Edit dialog keeps the authentication choice of a VNC or ARD
// computer, and a Remote Desktop computer keeps none.
func TestSaveEditAuth(t *testing.T) {
	a := newTestApp(t)
	server := "192.0.2.61::5900"
	a.cfg.Servers = []string{server}
	a.cfg.Computers[server] = viewer.Computer{Auth: viewer.AuthVNC}
	a.editComputer(server)
	if a.editForm.auth != viewer.AuthVNC {
		t.Fatalf("the form shows %q, want VNC", a.editForm.auth)
	}
	a.editForm.auth = viewer.AuthARD
	a.saveEdit()
	if got := a.cfg.Computers[server].Auth; got != viewer.AuthARD {
		t.Errorf("saved %q, want ARD", got)
	}
	// Switching to Remote Desktop drops the choice: RDP has no VNC
	// security types of its own.
	a.editComputer(server)
	a.editForm.proto, a.editForm.server = viewer.SchemeRDP, "192.0.2.62"
	a.saveEdit()
	if got := a.cfg.Computers["rdp://192.0.2.62"].Auth; got != "" {
		t.Errorf("RDP kept the authentication choice: %q", got)
	}
}

// A successful connection keeps the display choices of the computer.
func TestConnectedKeepsDisplayChoices(t *testing.T) {
	w := watchServer(t)
	a := tabsApp(t)
	a.cfg.Computers[w.server] = viewer.Computer{Name: "pc", Width: 1920, Height: 1080, Scale: 150}
	a.open(w.server)
	tb := a.active
	a.until("the first frame", func() bool { return tb.sess != nil && tb.sess.Screen != nil })
	got := a.cfg.Computers[w.server]
	if got.Width != 1920 || got.Height != 1080 || got.Scale != 150 || got.Last.IsZero() {
		t.Errorf("computer %+v", got)
	}
}

// The dialog is titled with the computer's name and says when changes apply.
func TestEditDialogShows(t *testing.T) {
	a := newTestApp(t)
	server := "rdp://192.0.2.30"
	a.cfg.Servers = []string{server}
	a.cfg.Computers[server] = viewer.Computer{Name: "office pc"}
	a.editComputer(server)
	a.tt.Frame()
	for _, s := range []string{"office pc", "Name", "Resolution", "Follow window", "Scale", "Follow this PC", "Changes apply at the next connection."} {
		if !a.tt.HasText(s) {
			t.Errorf("no %q in %q", s, a.tt.Texts())
		}
	}
}

func TestLocalDesktop(t *testing.T) {
	for _, c := range []struct {
		name         string
		w, h, scale  int32
		wantW, wantH int32
	}{
		{"200%", 2920, 1826, 200, 1460, 913},
		{"150%", 1800, 1200, 150, 1200, 800},
		{"100% is identity", 1920, 1080, 100, 1920, 1080},
		{"odd width rounds down to even", 1001, 700, 100, 1000, 700},
		{"odd result", 2000, 1000, 150, 1332, 666},
		{"below 100 counts as 100", 1000, 600, 50, 1000, 600},
		{"clamped small", 300, 300, 200, 200, 200},
		{"clamped large", 20000, 9000, 100, 8192, 8192},
	} {
		if w, h := localDesktop(c.w, c.h, c.scale); w != c.wantW || h != c.wantH {
			t.Errorf("%s: got %dx%d, want %dx%d", c.name, w, h, c.wantW, c.wantH)
		}
	}
}

func TestParseArgsRDPFile(t *testing.T) {
	a := newTestApp(t)
	file := filepath.Join(t.TempDir(), "office.rdp")
	raw := "full address:s:192.0.2.40:3399\r\nusername:s:alice\r\ndomain:s:CORP\r\ndesktopwidth:i:1600\r\ndesktopheight:i:900\r\ndesktopscalefactor:i:125\r\ndynamic resolution:i:0\r\n"
	if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	server, err := a.parseArgs([]string{file})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if server != "rdp://192.0.2.40:3399" {
		t.Fatalf("server = %q, want rdp://192.0.2.40:3399", server)
	}
	got := a.cfg.Computers[server]
	if got.Name != "office" || got.Username != `CORP\alice` || got.Width != 1600 || got.Height != 900 || got.Scale != 125 {
		t.Errorf("computer = %+v", got)
	}
}

func TestAddDialogImportRDP(t *testing.T) {
	a := newTestApp(t)
	called := 0
	a.importRDP = func() { called++ }
	a.addOpen = true
	a.tt.Frame()
	if err := a.tt.Click("Import .rdp…"); err != nil {
		t.Fatalf("click Import .rdp…: %v; texts %q", err, a.tt.Texts())
	}
	a.tt.Frame()
	if called != 1 {
		t.Errorf("importRDP called %d times, want 1", called)
	}
}

func TestRDPCardExportMenu(t *testing.T) {
	a := newTestApp(t)
	rdpServer := "rdp://192.0.2.50"
	vncServer := "192.0.2.51"
	a.cfg.AddServer(vncServer)
	a.cfg.AddServer(rdpServer)
	a.cfg.Computers[rdpServer] = viewer.Computer{Name: "win-box"}
	a.cfg.Computers[vncServer] = viewer.Computer{Name: "mac-box"}
	var exported []string
	a.exportRDP = func(s string) { exported = append(exported, s) }
	a.tt.Frame()

	if err := a.tt.RightClick("mac-box"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(a.tt.Menu(), "Export .rdp…") {
		t.Errorf("VNC card should not offer Export .rdp…: %q", a.tt.Menu())
	}

	if err := a.tt.RightClick("win-box"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(a.tt.Menu(), "Export .rdp…") {
		t.Fatalf("RDP card missing Export .rdp…: %q", a.tt.Menu())
	}
	if err := a.tt.ChooseMenuItem("Export .rdp…"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !slices.Equal(exported, []string{rdpServer}) {
		t.Errorf("exported = %q, want [%s]", exported, rdpServer)
	}
}

// Every saved host (VNC, ARD, RDP) exposes Edit… in its card context menu
// and can edit its basic fields and friendly name; RDP display fields stay
// RDP-only.
func TestEditFriendlyNameAllHosts(t *testing.T) {
	a := newTestApp(t)
	vncServer := "192.0.2.60"
	ardServer := "ard://192.0.2.61"
	rdpServer := "rdp://192.0.2.62"
	a.cfg.Servers = []string{vncServer, ardServer, rdpServer}
	a.cfg.Computers[vncServer] = viewer.Computer{Name: "macmini"}
	a.cfg.Computers[ardServer] = viewer.Computer{}
	a.cfg.Computers[rdpServer] = viewer.Computer{}
	a.tt.Frame()

	// VNC card: right-click -> Edit… -> type friendly name -> Save.
	if err := a.tt.RightClick("macmini"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(a.tt.Menu(), "Edit…") {
		t.Fatalf("VNC card missing Edit…: %q", a.tt.Menu())
	}
	if err := a.tt.ChooseMenuItem("Edit…"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.editOpen || a.editIsRDP {
		t.Fatalf("VNC editOpen=%v editIsRDP=%v", a.editOpen, a.editIsRDP)
	}
	for _, want := range []string{"Name", "Protocol", "Server", "Username", "Password", "Remember password", "Changes apply at the next connection."} {
		if !a.tt.HasText(want) {
			t.Errorf("VNC edit dialog missing %q: %q", want, a.tt.Texts())
		}
	}
	for _, rdpOnly := range []string{"Resolution", "Scale"} {
		if a.tt.HasText(rdpOnly) {
			t.Errorf("VNC edit dialog unexpectedly shows %q", rdpOnly)
		}
	}
	a.tt.Type("Studio Mac")
	if err := a.tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.editOpen {
		t.Fatal("edit dialog stayed open after Save")
	}
	if got := a.cfg.Computers[vncServer]; got.Alias != "Studio Mac" || got.Name != "macmini" {
		t.Fatalf("VNC computer = %+v", got)
	}
	if !a.tt.HasText("Studio Mac") || !a.tt.HasText(vncServer) {
		t.Errorf("home card did not update to friendly name: %q", a.tt.Texts())
	}
	saved, err := viewer.LoadConfig(filepath.Join(a.dir, "config.json"))
	if err != nil || saved.Computers[vncServer].Alias != "Studio Mac" {
		t.Errorf("persisted config = %+v, err %v", saved.Computers[vncServer], err)
	}

	// ARD card: right-click -> Edit… -> rename.
	if err := a.tt.RightClick(ardServer); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(a.tt.Menu(), "Edit…") {
		t.Fatalf("ARD card missing Edit…: %q", a.tt.Menu())
	}
	if err := a.tt.ChooseMenuItem("Edit…"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.editOpen || a.editIsRDP {
		t.Fatalf("ARD editOpen=%v editIsRDP=%v", a.editOpen, a.editIsRDP)
	}
	a.tt.Type("Living Room Mac")
	if err := a.tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if got := a.cfg.Computers[ardServer].Alias; got != "Living Room Mac" {
		t.Errorf("ARD alias = %q, want Living Room Mac", got)
	}

	// RDP card: right-click -> Edit… -> rename + export filename uses alias.
	if err := a.tt.RightClick(rdpServer); err != nil {
		t.Fatal(err)
	}
	if err := a.tt.ChooseMenuItem("Edit…"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if !a.editOpen || !a.editIsRDP {
		t.Fatalf("RDP editOpen=%v editIsRDP=%v", a.editOpen, a.editIsRDP)
	}
	a.tt.Type("Windows Dev")
	if err := a.tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if got := a.cfg.Computers[rdpServer]; got.Alias != "Windows Dev" {
		t.Errorf("RDP alias = %q, want Windows Dev", got.Alias)
	}
	if fn := viewer.RDPDefaultFilename(rdpServer, a.cfg.Computers[rdpServer]); fn != "Windows Dev.rdp" {
		t.Errorf("RDPDefaultFilename = %q, want Windows Dev.rdp", fn)
	}
}

// Connecting to a VNC server that reports a desktop name keeps the user's
// friendly name; renaming or clearing it updates open tabs immediately.
func TestFriendlyNameSurvivesConnectAndUpdatesOpenTab(t *testing.T) {
	w := watchServer(t)
	a := tabsApp(t)
	a.cfg.AddServer(w.server)
	a.cfg.Computers[w.server] = viewer.Computer{Alias: "Build Box"}

	a.open(w.server)
	tb := a.active
	a.until("the first frame", func() bool { return tb.sess != nil && tb.sess.Screen != nil })

	// Server sent desktop name "fakerfb!", stored in Name, while Alias wins for display.
	got := a.cfg.Computers[w.server]
	if got.Alias != "Build Box" || got.Name != "fakerfb!" {
		t.Fatalf("computer after connect = %+v", got)
	}
	if tb.sessionName() != "Build Box" {
		t.Errorf("tab sessionName = %q, want Build Box", tb.sessionName())
	}

	// Rename while the tab is open -> tab updates immediately.
	a.editComputer(w.server)
	a.editForm.name = "CI Runner"
	a.saveEdit()
	if tb.sessionName() != "CI Runner" {
		t.Errorf("tab sessionName after rename = %q, want CI Runner", tb.sessionName())
	}

	// Clear the friendly name -> reverts to the server's reported desktop name.
	a.editComputer(w.server)
	a.editForm.name = ""
	a.saveEdit()
	if a.cfg.Computers[w.server].Alias != "" || tb.sessionName() != "fakerfb!" {
		t.Errorf("after clearing alias: comp=%+v sessionName=%q", a.cfg.Computers[w.server], tb.sessionName())
	}

	// Disconnected/failed RDP tab also uses rdpTabName when renamed or cleared.
	rdpServer := "rdp://192.0.2.70"
	a.cfg.AddServer(rdpServer)
	rdpTab := a.newTab()
	rdpTab.server, rdpTab.target = rdpServer, rdpServer
	a.editComputer(rdpServer)
	a.editForm.name = "Office RDP"
	a.saveEdit()
	if rdpTab.sessionName() != "Office RDP" {
		t.Errorf("disconnected RDP tab after rename = %q, want Office RDP", rdpTab.sessionName())
	}
	a.editComputer(rdpServer)
	a.editForm.name = ""
	a.saveEdit()
	if rdpTab.sessionName() != "RDP 192.0.2.70" {
		t.Errorf("disconnected RDP tab after clear = %q, want RDP 192.0.2.70", rdpTab.sessionName())
	}
}

func TestSplitServerFieldAndTargetScheme(t *testing.T) {
	for _, tc := range []struct {
		in        string
		wantProto viewer.Scheme
		wantHost  string
	}{
		{"192.0.2.60", viewer.SchemeVNC, "192.0.2.60"},
		{"vnc://192.0.2.60", viewer.SchemeVNC, "192.0.2.60"},
		{"ard://192.0.2.61", viewer.SchemeARD, "192.0.2.61"},
		{"rdp://192.0.2.30:3399", viewer.SchemeRDP, "192.0.2.30:3399"},
		{"192.0.2.60::5901", viewer.SchemeVNC, "192.0.2.60::5901"},
	} {
		proto, host := splitServerField(tc.in)
		if proto != tc.wantProto || host != tc.wantHost {
			t.Errorf("splitServerField(%q) = (%q, %q), want (%q, %q)", tc.in, proto, host, tc.wantProto, tc.wantHost)
		}
	}

	if got := (rdpForm{proto: viewer.SchemeVNC, server: "rdp://192.0.2.30"}).targetScheme(); got != viewer.SchemeRDP {
		t.Errorf("explicit scheme override: got %q, want rdp", got)
	}
	if got := (rdpForm{proto: viewer.SchemeRDP, server: ""}).targetScheme(); got != viewer.SchemeRDP {
		t.Errorf("empty server fallback: got %q, want rdp", got)
	}
	if got := (rdpForm{proto: viewer.SchemeARD, server: "192.0.2.61"}).targetScheme(); got != viewer.SchemeARD {
		t.Errorf("normal ard: got %q, want ard", got)
	}
}

func TestEditBasicInfoValidationAndMigration(t *testing.T) {
	a := newTestApp(t)
	first := "192.0.2.10"
	oldServer := "192.0.2.60"
	third := "rdp://192.0.2.90"
	lastSeen := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	a.cfg.Servers = []string{first, oldServer, third}
	a.cfg.Computers[first] = viewer.Computer{Name: "first"}
	a.cfg.Computers[oldServer] = viewer.Computer{
		Name:     "macmini",
		Alias:    "Studio",
		Username: "alice",
		Last:     lastSeen,
	}
	a.cfg.Computers[third] = viewer.Computer{Name: "win"}
	a.server = oldServer

	// Seed both in-memory and on-disk thumbnails for oldServer.
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 4, 4)))
	a.thumbs[oldServer] = bm
	oldThumbPath := viewer.ThumbnailPath(a.dir, oldServer)
	if err := os.MkdirAll(filepath.Dir(oldThumbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldThumbPath, []byte("thumb-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Open a tab pointing to oldServer.
	tb := a.newTab()
	tb.server, tb.target = oldServer, oldServer

	// 1. Empty host rejected.
	a.editComputer(oldServer)
	a.editForm.server = "   "
	a.saveEdit()
	if a.editErr != "no host" || !a.editOpen {
		t.Fatalf("empty host: err=%q open=%v", a.editErr, a.editOpen)
	}

	// 2. Invalid address rejected.
	a.editForm.server = "bad host name"
	a.saveEdit()
	if a.editErr == "" || !a.editOpen {
		t.Fatalf("invalid host: err=%q open=%v", a.editErr, a.editOpen)
	}

	// 3. Duplicate address rejected, leaving original untouched.
	a.editForm.proto = viewer.SchemeRDP
	a.editForm.server = "192.0.2.90"
	a.saveEdit()
	if a.editErr != locales.ComputerAlreadyExists() || !a.editOpen {
		t.Fatalf("duplicate host: err=%q open=%v", a.editErr, a.editOpen)
	}
	if _, ok := a.cfg.Computers[oldServer]; !ok || !slices.Equal(a.cfg.Servers, []string{first, oldServer, third}) {
		t.Fatalf("rejected edits mutated config: servers=%v comps=%+v", a.cfg.Servers, a.cfg.Computers)
	}

	// 4. Valid edit: VNC -> ARD with new host, username, and alias.
	ardServer := "ard://192.0.2.61"
	a.editForm.proto = viewer.SchemeARD
	a.editForm.server = "192.0.2.61"
	a.editForm.name = "Studio ARD"
	a.editForm.user = "bob"
	a.saveEdit()
	if a.editOpen || a.editErr != "" {
		t.Fatalf("valid ARD edit failed: open=%v err=%q", a.editOpen, a.editErr)
	}
	if !slices.Equal(a.cfg.Servers, []string{first, ardServer, third}) {
		t.Errorf("Servers order = %v, want [%s %s %s]", a.cfg.Servers, first, ardServer, third)
	}
	if _, ok := a.cfg.Computers[oldServer]; ok {
		t.Errorf("oldServer still in Computers")
	}
	got := a.cfg.Computers[ardServer]
	if got.Alias != "Studio ARD" || got.Name != "macmini" || got.Username != "bob" || !got.Last.Equal(lastSeen) {
		t.Errorf("migrated computer = %+v", got)
	}
	if a.server != ardServer {
		t.Errorf("a.server = %q, want %q", a.server, ardServer)
	}
	if a.thumbs[ardServer] != bm {
		t.Errorf("in-memory thumbnail not migrated")
	}
	if _, ok := a.thumbs[oldServer]; ok {
		t.Errorf("old in-memory thumbnail not deleted")
	}
	ardThumbPath := viewer.ThumbnailPath(a.dir, ardServer)
	if _, err := os.Stat(oldThumbPath); !os.IsNotExist(err) {
		t.Errorf("old thumbnail file still exists: %v", err)
	}
	if b, err := os.ReadFile(ardThumbPath); err != nil || string(b) != "thumb-data" {
		t.Errorf("new thumbnail file = %q, err=%v", string(b), err)
	}
	if tb.server != ardServer || tb.name != "Studio ARD" {
		t.Errorf("tab after ARD migration: server=%q name=%q", tb.server, tb.name)
	}

	// 5. Valid edit: ARD -> RDP with display settings.
	rdpServer := "rdp://192.0.2.62:3399"
	a.editComputer(ardServer)
	a.editForm.proto = viewer.SchemeRDP
	a.editForm.server = "192.0.2.62:3399"
	a.editForm.name = ""
	a.editForm.res = sizeText(1920, 1080)
	a.editForm.zoom = 150
	a.editForm.local = true
	a.saveEdit()
	if a.editOpen || a.editErr != "" {
		t.Fatalf("valid RDP edit failed: open=%v err=%q", a.editOpen, a.editErr)
	}
	gotRDP := a.cfg.Computers[rdpServer]
	if gotRDP.Width != 1920 || gotRDP.Height != 1080 || gotRDP.Scale != 150 || !gotRDP.LocalScale || gotRDP.Name != "macmini" {
		t.Errorf("migrated RDP computer = %+v", gotRDP)
	}
	if tb.server != rdpServer || tb.name != "macmini" {
		t.Errorf("tab after RDP migration: server=%q name=%q", tb.server, tb.name)
	}
}

func TestEditBasicInfoCredentials(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Remember = true
	vncServer := "192.0.2.80"
	ardShared := "ard://192.0.2.80" // shares dial addr 192.0.2.80:5900
	a.cfg.Servers = []string{vncServer, ardShared}
	a.cfg.Computers[vncServer] = viewer.Computer{}
	a.cfg.Computers[ardShared] = viewer.Computer{}
	a.saveCredential("192.0.2.80:5900", credAccount, credential{User: "saveduser", Pass: "keepme"})

	// editComputer loads hasPass and falls back to stored username.
	a.editComputer(vncServer)
	if !a.editForm.hasPass || a.editForm.user != "saveduser" || a.editForm.pass != "" {
		t.Fatalf("editComputer cred state: hasPass=%v user=%q pass=%q", a.editForm.hasPass, a.editForm.user, a.editForm.pass)
	}

	// Move vncServer to a new host with blank password: keeps saved password,
	// writes to newAddr, and keeps oldAddr because ardShared still uses it.
	a.editForm.server = "192.0.2.81"
	a.editForm.user = "newuser"
	a.saveEdit()
	if a.editOpen || a.editErr != "" {
		t.Fatalf("saveEdit failed: open=%v err=%q", a.editOpen, a.editErr)
	}
	if rec, ok := a.loadCredential("192.0.2.81:5900", credAccount); !ok || rec.User != "newuser" || rec.Pass != "keepme" {
		t.Errorf("newAddr credential = %+v (ok=%v)", rec, ok)
	}
	if rec, ok := a.loadCredential("192.0.2.80:5900", credAccount); !ok || rec.Pass != "keepme" {
		t.Errorf("shared oldAddr credential should be kept: %+v (ok=%v)", rec, ok)
	}

	// Now move ardShared away too, typing a new password: oldAddr is no longer
	// used by any server and must be forgotten.
	a.editComputer(ardShared)
	a.editForm.proto = viewer.SchemeRDP
	a.editForm.server = "192.0.2.82"
	a.editForm.user = "rdpuser"
	a.editForm.pass = "brandnew"
	a.saveEdit()
	if rec, ok := a.loadCredential("192.0.2.82:3389", credAccount); !ok || rec.User != "rdpuser" || rec.Pass != "brandnew" {
		t.Errorf("rdp credential = %+v (ok=%v)", rec, ok)
	}
	if _, ok := a.loadCredential("192.0.2.80:5900", credAccount); ok {
		t.Errorf("unused oldAddr credential was not forgotten")
	}

	// When Remember is off, saving forgets stored password but keeps Username.
	a.cfg.Remember = false
	a.editComputer("rdp://192.0.2.82")
	a.editForm.user = "onlyuser"
	a.editForm.pass = "ignored"
	a.saveEdit()
	if _, ok := a.loadCredential("192.0.2.82:3389", credAccount); ok {
		t.Errorf("credential should be forgotten when Remember is false")
	}
	if got := a.cfg.Computers["rdp://192.0.2.82"].Username; got != "onlyuser" {
		t.Errorf("Username = %q, want onlyuser", got)
	}
}

func TestEditDialogProtocolSwitchShowsRDPFields(t *testing.T) {
	a := newTestApp(t)
	a.cfg.Remember = true
	ardServer := "ard://192.0.2.61"
	a.cfg.Servers = []string{ardServer}
	a.cfg.Computers[ardServer] = viewer.Computer{Name: "macbook", Username: "yibo"}
	a.saveCredential("192.0.2.61:5900", credAccount, credential{User: "yibo", Pass: "secret"})

	a.editComputer(ardServer)
	a.tt.Frame()
	for _, want := range []string{"Name", "Protocol", "Server", "Username", "Password", "Remember password", "Changes apply at the next connection."} {
		if !a.tt.HasText(want) {
			t.Errorf("ARD edit dialog missing %q: %q", want, a.tt.Texts())
		}
	}
	if a.tt.HasText("Resolution") || a.tt.HasText("Scale") {
		t.Errorf("ARD edit dialog unexpectedly shows RDP fields: %q", a.tt.Texts())
	}

	// Switching protocol to RDP dynamically reveals RDP display settings.
	a.editForm.proto = viewer.SchemeRDP
	a.tt.Frame()
	if !a.editIsRDP {
		t.Errorf("editIsRDP = false after switching protocol to RDP")
	}
	for _, want := range []string{"Resolution", "Follow window", "Scale", "Follow this PC"} {
		if !a.tt.HasText(want) {
			t.Errorf("switched RDP edit dialog missing %q: %q", want, a.tt.Texts())
		}
	}

	// Cancel clears any typed password from form state.
	a.editForm.pass = "temp-secret"
	if err := a.tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	a.tt.Frame()
	if a.editOpen || a.editForm.pass != "" {
		t.Errorf("after Cancel: editOpen=%v pass=%q", a.editOpen, a.editForm.pass)
	}
}

func TestEditReviewEdgeCases(t *testing.T) {
	a := newTestApp(t)
	evicted := "192.0.2.99"
	oldServer := "192.0.2.77"
	a.cfg.Servers = []string{oldServer}
	a.cfg.Computers[evicted] = viewer.Computer{Name: "old-evicted"}
	a.cfg.Computers[oldServer] = viewer.Computer{Name: "active-host"}

	// Failed tab should update both server and target so Retry uses the edited address.
	failedTab := a.newTab()
	failedTab.server, failedTab.target = oldServer, oldServer
	failedTab.errText = "connection refused"

	a.editComputer(oldServer)
	a.editForm.server = evicted
	a.saveEdit()
	if a.editOpen || a.editErr != "" {
		t.Fatalf("renaming to evicted server failed: open=%v err=%q", a.editOpen, a.editErr)
	}
	if failedTab.server != evicted || failedTab.target != evicted {
		t.Errorf("failed tab = (%q, %q), want (%q, %q)", failedTab.server, failedTab.target, evicted, evicted)
	}
}
