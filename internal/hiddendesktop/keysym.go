// SPDX-License-Identifier: GPL-2.0-or-later

package hiddendesktop

// KeyAction describes how an RFB X11 keysym maps to a Windows key event.
// Printable characters set Char (delivered via WM_CHAR on key-down when no
// Ctrl/Alt chord is held) and optionally VK (delivered via WM_KEYDOWN/WM_KEYUP
// for chords or non-printable keys).
type KeyAction struct {
	VK         uint16
	Char       rune
	IsModifier bool
}

// Common Windows virtual-key codes used by the hidden-desktop input router.
const (
	vkBack     = 0x08
	vkTab      = 0x09
	vkReturn   = 0x0D
	vkShift    = 0x10
	vkControl  = 0x11
	vkMenu     = 0x12 // Alt
	vkPause    = 0x13
	vkCapital  = 0x14
	vkEscape   = 0x1B
	vkSpace    = 0x20
	vkPrior    = 0x21 // Page Up
	vkNext     = 0x22 // Page Down
	vkEnd      = 0x23
	vkHome     = 0x24
	vkLeft     = 0x25
	vkUp       = 0x26
	vkRight    = 0x27
	vkDown     = 0x28
	vkInsert   = 0x2D
	vkDelete   = 0x2E
	vkLWin     = 0x5B
	vkRWin     = 0x5C
	vkF1       = 0x70
	vkLShift   = 0xA0
	vkRShift   = 0xA1
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
)

// MapKeysym translates an RFB X11 keysym into a Windows virtual-key / rune pair.
func MapKeysym(sym uint32) (KeyAction, bool) {
	// Printable ASCII (space..tilde).
	if sym >= 0x20 && sym <= 0x7e {
		r := rune(sym)
		vk := asciiVK(r)
		return KeyAction{VK: vk, Char: r}, true
	}
	// Latin-1 printable characters.
	if sym >= 0xa0 && sym <= 0xff {
		return KeyAction{Char: rune(sym)}, true
	}
	// X11 Unicode keysyms: 0x01000000 | codepoint.
	if sym&0xff000000 == 0x01000000 {
		r := rune(sym & 0x00ffffff)
		if r > 0 && r <= 0x10ffff {
			return KeyAction{Char: r}, true
		}
		return KeyAction{}, false
	}

	// Function keys F1..F24.
	if sym >= 0xffbe && sym <= 0xffd5 {
		return KeyAction{VK: uint16(vkF1 + (sym - 0xffbe))}, true
	}

	switch sym {
	case 0xff08:
		return KeyAction{VK: vkBack}, true
	case 0xff09, 0xfe20: // Tab, ISO_Left_Tab
		return KeyAction{VK: vkTab}, true
	case 0xff0d, 0xff8d: // Return, KP_Enter
		return KeyAction{VK: vkReturn}, true
	case 0xff13:
		return KeyAction{VK: vkPause}, true
	case 0xff1b:
		return KeyAction{VK: vkEscape}, true
	case 0xff50, 0xff95: // Home, KP_Home
		return KeyAction{VK: vkHome}, true
	case 0xff51, 0xff96: // Left, KP_Left
		return KeyAction{VK: vkLeft}, true
	case 0xff52, 0xff97: // Up, KP_Up
		return KeyAction{VK: vkUp}, true
	case 0xff53, 0xff98: // Right, KP_Right
		return KeyAction{VK: vkRight}, true
	case 0xff54, 0xff99: // Down, KP_Down
		return KeyAction{VK: vkDown}, true
	case 0xff55, 0xff9a: // Page_Up, KP_Page_Up
		return KeyAction{VK: vkPrior}, true
	case 0xff56, 0xff9b: // Page_Down, KP_Page_Down
		return KeyAction{VK: vkNext}, true
	case 0xff57, 0xff9c: // End, KP_End
		return KeyAction{VK: vkEnd}, true
	case 0xff63, 0xff9e: // Insert, KP_Insert
		return KeyAction{VK: vkInsert}, true
	case 0xffff, 0xff9f: // Delete, KP_Delete
		return KeyAction{VK: vkDelete}, true
	case 0xffe1:
		return KeyAction{VK: vkLShift, IsModifier: true}, true
	case 0xffe2:
		return KeyAction{VK: vkRShift, IsModifier: true}, true
	case 0xffe3:
		return KeyAction{VK: vkLControl, IsModifier: true}, true
	case 0xffe4:
		return KeyAction{VK: vkRControl, IsModifier: true}, true
	case 0xffe5:
		return KeyAction{VK: vkCapital, IsModifier: true}, true
	case 0xffe9, 0xff7e: // Alt_L, Mode_switch
		return KeyAction{VK: vkLMenu, IsModifier: true}, true
	case 0xffea, 0xfe03: // Alt_R, ISO_Level3_Shift
		return KeyAction{VK: vkRMenu, IsModifier: true}, true
	case 0xffeb:
		return KeyAction{VK: vkLWin, IsModifier: true}, true
	case 0xffec:
		return KeyAction{VK: vkRWin, IsModifier: true}, true
	}

	// Numpad digits KP_0..KP_9.
	if sym >= 0xffb0 && sym <= 0xffb9 {
		d := rune('0' + (sym - 0xffb0))
		return KeyAction{VK: uint16(d), Char: d}, true
	}

	return KeyAction{}, false
}

func asciiVK(r rune) uint16 {
	switch {
	case r >= 'a' && r <= 'z':
		return uint16(r - 'a' + 'A')
	case r >= 'A' && r <= 'Z':
		return uint16(r)
	case r >= '0' && r <= '9':
		return uint16(r)
	case r == ' ':
		return vkSpace
	default:
		return 0
	}
}
