// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"runtime"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

func TestUseNativeRDP(t *testing.T) {
	a := newApp(t.TempDir())
	want := runtime.GOOS == "windows"
	if got := a.useNativeRDP(); got != want {
		t.Fatalf("useNativeRDP() = %v, want %v on %s", got, want, runtime.GOOS)
	}
	a.forcePureRDP = true
	if a.useNativeRDP() {
		t.Fatalf("useNativeRDP() = true with forcePureRDP=true, want false")
	}
}

func TestUIKeyToEvents(t *testing.T) {
	// Text input produces press+release unicode keysym pair.
	evs := uiKeyToEvents(ui.InputEvent{Kind: ui.InputText, Text: "A€"})
	if len(evs) != 4 {
		t.Fatalf("InputText len = %d, want 4", len(evs))
	}
	if !evs[0].Down || evs[0].KeySym != 'A' || evs[1].Down || evs[1].KeySym != 'A' {
		t.Fatalf("InputText 'A' = %+v", evs[:2])
	}
	if !evs[2].Down || evs[2].KeySym != (0x01000000|'€') {
		t.Fatalf("InputText '€' = %+v", evs[2])
	}

	// Printable key down without shortcut modifiers defers to InputText.
	if evs := uiKeyToEvents(ui.InputEvent{Kind: ui.InputKeyDown, Key: ui.KeyA, Code: ui.CodeKeyA}); len(evs) != 0 {
		t.Fatalf("plain printable KeyDown should return nil, got %+v", evs)
	}

	// Ctrl+C goes as scancode + keysym immediately.
	evs = uiKeyToEvents(ui.InputEvent{Kind: ui.InputKeyDown, Key: ui.KeyC, Code: ui.CodeKeyC, Mods: ui.Ctrl})
	if len(evs) != 1 || !evs[0].Down || evs[0].Code != 0x2E || evs[0].KeySym != 'c' {
		t.Fatalf("Ctrl+C = %+v, want down code=0x2e keysym='c'", evs)
	}

	// Special keys (Delete) map to extended QEMU scancode 0xD3 + XK_Delete.
	evs = uiKeyToEvents(ui.InputEvent{Kind: ui.InputKeyDown, Key: ui.KeyDelete, Code: 0x4C})
	if len(evs) != 1 || evs[0].Code != 0xD3 || evs[0].KeySym != keymap.XK_Delete {
		t.Fatalf("Delete = %+v, want code=0xd3 XK_Delete", evs)
	}
}
