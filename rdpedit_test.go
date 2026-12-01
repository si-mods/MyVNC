// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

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
	a.cfg.Computers[server] = viewer.Computer{Name: "pc", Username: "yibo"}
	a.editComputer(server)
	a.editForm = rdpForm{name: "work pc", res: resCustom, w: "1001", h: "700"}
	a.saveEdit()
	if a.editErr == "" || !a.editOpen || a.cfg.Computers[server].Width != 0 || a.cfg.Computers[server].Alias != "" {
		t.Fatalf("bad size: err %q, open %v, %+v", a.editErr, a.editOpen, a.cfg.Computers[server])
	}
	a.editForm = rdpForm{name: "  work pc  ", res: sizeText(1600, 900), zoom: 175, local: true}
	a.saveEdit()
	got := a.cfg.Computers[server]
	if a.editOpen || got.Width != 1600 || got.Height != 900 || got.Scale != 175 || !got.LocalScale || got.Name != "pc" || got.Alias != "work pc" || got.Username != "yibo" {
		t.Errorf("saved %+v, open %v", got, a.editOpen)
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
// and can be renamed with a friendly name. Non-RDP hosts show only the name
// field; RDP display fields stay RDP-only.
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
	if !a.tt.HasText("Name") {
		t.Errorf("VNC edit dialog missing Name: %q", a.tt.Texts())
	}
	for _, rdpOnly := range []string{"Resolution", "Scale", "Changes apply at the next connection."} {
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
