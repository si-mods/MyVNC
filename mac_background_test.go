// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"strings"
	"testing"
)

func TestClosingKeepsTheMacShared(t *testing.T) {
	a := newTestApp(t)
	a.mh.supported = true
	var shown []bool
	var tray []string
	a.bg = &macBackground{
		setWindow: func(s bool) { shown = append(shown, s) },
		setTray:   func(s string) { tray = append(tray, s) },
	}
	last := func() string {
		if len(tray) == 0 {
			return ""
		}
		return tray[len(tray)-1]
	}

	a.bump()
	if a.toBackground() || last() != "" {
		t.Fatalf("not shared: the window must close, without an icon (%q)", tray)
	}

	a.mh.running, a.mh.port = true, 5910
	a.bump()
	if !strings.Contains(last(), ":5910") {
		t.Fatalf("no icon with the address while shared: %q", tray)
	}
	a.closeOK = true // "Close N sessions?" was answered
	if !a.toBackground() || !a.mh.running || a.closeOK {
		t.Fatalf("closing: running=%v closeOK=%v", a.mh.running, a.closeOK)
	}
	if len(shown) != 1 || shown[0] {
		t.Fatalf("window: %v, want hidden once", shown)
	}

	// The host stops while the window is away: the icon must stay.
	a.mh.running = false
	a.bump()
	if last() == "" {
		t.Fatal("no way back to the window")
	}
	a.toFront()
	if len(shown) != 2 || !shown[1] || last() != "" {
		t.Fatalf("back: window %v, icon %q", shown, last())
	}

	a.mh.running = true
	a.bg.quitting = true
	if a.toBackground() {
		t.Fatal("a real quit must close the window")
	}
}
