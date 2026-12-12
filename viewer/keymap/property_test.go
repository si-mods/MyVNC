// Property-based tests covering historical keymap bug fixes and O(1) UCS table invariants.
// SPDX-License-Identifier: GPL-2.0-or-later

package keymap

import (
	"math/rand/v2"
	"testing"
)

// TestPropertyHeldModifierNoRepeats turns commit 0f8b02f (#86: send one press
// for a held modifier, not Windows' repeats) into a randomized property test.
func TestPropertyHeldModifierNoRepeats(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x86, 0x0f8b02f))
	type modSpec struct {
		vk   uint16
		scan uint16
		ext  bool
	}
	mods := []modSpec{
		{VK_SHIFT, 0x2a, false},
		{VK_SHIFT, 0x36, false},
		{VK_CONTROL, 0x1d, false},
		{VK_CONTROL, 0x1d, true},
		{VK_MENU, 0x38, false},
		{VK_LWIN, 0x5b, true},
		{VK_CAPITAL, 0x3a, false},
	}
	for trial := range 200 {
		kb := NewKeyboard(usLayout())
		m := mods[rng.IntN(len(mods))]
		repeats := 1 + rng.IntN(20)
		presses := 0
		for i := range repeats {
			evs := kb.Handle(at(down(m.vk, m.scan, m.ext), uint32(100+i*30)))
			for _, ev := range evs {
				if ev.Down {
					presses++
				}
			}
		}
		if presses != 1 {
			t.Fatalf("trial %d (vk=0x%x, repeats=%d): got %d presses, want exactly 1", trial, m.vk, repeats, presses)
		}
		evs := kb.Handle(at(up(m.vk, m.scan, m.ext), 2000))
		releases := 0
		for _, ev := range evs {
			if !ev.Down {
				releases++
			}
		}
		if releases != 1 {
			t.Fatalf("trial %d (vk=0x%x): got %d releases, want 1", trial, m.vk, releases)
		}
	}
}

// TestPropertyLetterRepeatsPassThrough verifies non-modifier keys continue
// emitting press events on every auto-repeat (complement of 0f8b02f).
func TestPropertyLetterRepeatsPassThrough(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x86, 0x1234))
	letters := []struct {
		vk   uint16
		scan uint16
	}{
		{'A', 0x1e}, {'B', 0x30}, {'C', 0x2e}, {'Z', 0x2c}, {'0', 0x0b},
	}
	for trial := range 100 {
		kb := NewKeyboard(usLayout())
		l := letters[rng.IntN(len(letters))]
		repeats := 2 + rng.IntN(10)
		presses := 0
		for i := range repeats {
			evs := kb.Handle(at(down(l.vk, l.scan, false), uint32(100+i*30)))
			for _, ev := range evs {
				if ev.Down {
					presses++
				}
			}
		}
		if presses != repeats {
			t.Fatalf("trial %d: got %d presses for %d repeats", trial, presses, repeats)
		}
	}
}

// TestPropertyUCSToKeysymExactEquivalence proves that the O(1) open-addressed
// hash table in UCSToKeysym and ucsCombining is bit-for-bit identical to the
// linear specification over all 16-bit codepoints plus sampled SMP/SIP/invalid ranges.
func TestPropertyUCSToKeysymExactEquivalence(t *testing.T) {
	refUCS := func(ucs uint32) uint32 {
		if (ucs >= 0x20 && ucs <= 0x7e) || (ucs >= 0xa0 && ucs <= 0xff) {
			return ucs
		}
		for _, p := range keysymTab {
			if uint32(p.ucs) == ucs {
				return uint32(p.keysym)
			}
		}
		for _, p := range deadTab {
			if uint32(p.ucs) == ucs {
				return uint32(p.keysym)
			}
		}
		switch {
		case ucs >= 0xd800 && ucs <= 0xdfff:
			return NoSymbol
		case (ucs >= 0xe000 && ucs <= 0xf8ff) || (ucs >= 0xf0000 && ucs <= 0xffffd) ||
			(ucs >= 0x100000 && ucs <= 0x10fffd):
			return NoSymbol
		case ucs <= 0x10ffff:
			return ucs | 0x01000000
		}
		return NoSymbol
	}
	refCombine := func(spacing uint32) uint32 {
		for _, p := range combineTab {
			if uint32(p.spacing) == spacing {
				return uint32(p.combining)
			}
		}
		return 0xffffffff
	}
	// Exhaustive verification over the entire BMP (0..0xffff) + boundary values!
	for u := uint32(0); u <= 0xffff; u++ {
		if got, want := UCSToKeysym(u), refUCS(u); got != want {
			t.Fatalf("UCSToKeysym(0x%04x) = 0x%x, want 0x%x", u, got, want)
		}
		if got, want := ucsCombining(u), refCombine(u); got != want {
			t.Fatalf("ucsCombining(0x%04x) = 0x%x, want 0x%x", u, got, want)
		}
	}
	for _, u := range []uint32{0x10000, 0x1f600, 0xeffff, 0xf0000, 0xffffd, 0xffffe, 0xfffff, 0x100000, 0x10fffd, 0x10fffe, 0x10ffff, 0x110000, 0xffffffff} {
		if got, want := UCSToKeysym(u), refUCS(u); got != want {
			t.Fatalf("UCSToKeysym(0x%x) = 0x%x, want 0x%x", u, got, want)
		}
	}
}
