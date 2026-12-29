// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"path/filepath"
	"testing"

	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
)

// The session panel lists transfers, and a name clash puts the conflict
// dialog up and takes the keyboard from the session (#43).
func TestTransferPanelAndConflictDialog(t *testing.T) {
	server, _ := fakeServer(t, 1, 64, 32)
	a := newTestApp(t)
	a.add(server)
	a.until("the first frame", func() bool { return a.tab().sess != nil && a.tab().sess.Screen != nil })
	dir := t.TempDir()
	j := a.tab().xfers.Download("/Users/me/report.pdf", dir) // no ARD session: it waits
	a.openMenu()
	a.tt.Frame()
	for _, s := range []string{"Transfers", "report.pdf", "Waiting to start", "Cancel"} {
		if !a.tt.HasText(s) {
			t.Errorf("panel: no %q in %q", s, a.tt.Texts())
		}
	}
	// What an upload left on the Mac: a taken name, a partial copy.
	j.Files = []viewer.TransferFile{{UploadFile: rfb.UploadFile{Remote: "/Users/me/same.bin"},
		State: viewer.FileSent, Made: "/Users/me/same 2.bin"}}
	j.Partials = []string{"/Users/me/same.bin"}
	a.tt.Frame()
	for _, s := range []string{"Saved as “same 2.bin” (the name was taken)", "Incomplete copy left on the Mac: same.bin"} {
		if !a.tt.HasText(s) {
			t.Errorf("panel: no %q in %q", s, a.tt.Texts())
		}
	}
	j.Files, j.Partials = nil, nil
	a.active.menuOpen = false
	j.State, j.Conflict = viewer.TransferAsking, &viewer.Conflict{Path: filepath.Join(dir, "report.pdf")}
	a.tt.Frame()
	for _, s := range []string{"An item with this name already exists", "Overwrite", "Skip", "Keep both",
		"Apply to all remaining conflicts"} {
		if !a.tt.HasText(s) {
			t.Errorf("dialog: no %q in %q", s, a.tt.Texts())
		}
	}
	if !a.modal() {
		t.Error("the conflict dialog leaves the keyboard to the session")
	}
	a.tab().xfers.Cancel(j)
	a.tt.Frame()
	if a.tt.HasText("Keep both") || a.modal() {
		t.Errorf("after cancel: texts %q, modal %v", a.tt.Texts(), a.modal())
	}
	a.disconnect()
}

// Each tab keeps its own authenticated username for ARD file transfers,
// isolated from other tabs and later changes to a.user.
func TestTabScopedUsernameIsolation(t *testing.T) {
	s1, s2 := watchServer(t), watchServer(t)
	a := tabsApp(t)
	a.user = "defaultuser"
	a.cfg.Computers[s1.server] = viewer.Computer{Username: "alice"}
	a.cfg.Computers[s2.server] = viewer.Computer{Username: "bob"}

	t1, t2 := a.openTwo(s1, s2)
	if t1.user != "alice" || t2.user != "bob" {
		t.Fatalf("tab users: t1=%q t2=%q, want alice/bob", t1.user, t2.user)
	}

	// Changing the global form username must not affect open tabs.
	a.user = "carol"
	if got := a.tabUser(t1); got != "alice" {
		t.Errorf("tabUser(t1) = %q, want alice", got)
	}
	if got := a.tabUser(t2); got != "bob" {
		t.Errorf("tabUser(t2) = %q, want bob", got)
	}

	// A tab without a tab-scoped user falls back to a.user.
	t3 := &tab{}
	if got := a.tabUser(t3); got != "carol" {
		t.Errorf("tabUser(t3) = %q, want carol", got)
	}
}
