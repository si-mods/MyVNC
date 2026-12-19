// SPDX-License-Identifier: GPL-2.0-or-later

package hiddendesktop

import "testing"

func TestMapKeysym(t *testing.T) {
	cases := []struct {
		name    string
		sym     uint32
		wantOK  bool
		wantVK  uint16
		wantChr rune
		wantMod bool
	}{
		{"lowercase a", 'a', true, 'A', 'a', false},
		{"uppercase Z", 'Z', true, 'Z', 'Z', false},
		{"digit 7", '7', true, '7', '7', false},
		{"space", ' ', true, vkSpace, ' ', false},
		{"punctuation", '!', true, 0, '!', false},
		{"unicode CJK", 0x01000000 | '中', true, 0, '中', false},
		{"return", 0xff0d, true, vkReturn, 0, false},
		{"backspace", 0xff08, true, vkBack, 0, false},
		{"tab", 0xff09, true, vkTab, 0, false},
		{"escape", 0xff1b, true, vkEscape, 0, false},
		{"left arrow", 0xff51, true, vkLeft, 0, false},
		{"F1", 0xffbe, true, vkF1, 0, false},
		{"F12", 0xffc9, true, vkF1 + 11, 0, false},
		{"left shift", 0xffe1, true, vkLShift, 0, true},
		{"left ctrl", 0xffe3, true, vkLControl, 0, true},
		{"left alt", 0xffe9, true, vkLMenu, 0, true},
		{"numpad 5", 0xffb5, true, '5', '5', false},
		{"unknown", 0xdeadbeef, false, 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := MapKeysym(tc.sym)
			if ok != tc.wantOK {
				t.Fatalf("MapKeysym(0x%x) ok=%v, want %v", tc.sym, ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got.VK != tc.wantVK || got.Char != tc.wantChr || got.IsModifier != tc.wantMod {
				t.Fatalf("MapKeysym(0x%x) = %+v, want VK=0x%x Char=%q Mod=%v", tc.sym, got, tc.wantVK, tc.wantChr, tc.wantMod)
			}
		})
	}
}
