// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"slices"
	"unicode"
	"unicode/utf16"
)

type scancode struct {
	code     byte
	extended bool
}

const (
	toggleNumLock  uint32 = 0x02
	toggleCapsLock uint32 = 0x04
)

var specialKeysyms = map[uint32]scancode{
	0xFF08: {0x0E, false}, // BackSpace
	0xFF09: {0x0F, false}, // Tab
	0xFE20: {0x0F, false}, // ISO_Left_Tab
	0xFF0D: {0x1C, false}, // Return
	0xFF1B: {0x01, false}, // Escape
	0xFF14: {0x46, false}, // Scroll_Lock
	0xFF61: {0x37, true},  // Print
	0xFF63: {0x52, true},  // Insert
	0xFFFF: {0x53, true},  // Delete
	0xFF50: {0x47, true},  // Home
	0xFF57: {0x4F, true},  // End
	0xFF55: {0x49, true},  // Page_Up
	0xFF56: {0x51, true},  // Page_Down
	0xFF51: {0x4B, true},  // Left
	0xFF52: {0x48, true},  // Up
	0xFF53: {0x4D, true},  // Right
	0xFF54: {0x50, true},  // Down
	0xFF67: {0x5D, true},  // Menu
	0xFF7F: {0x45, false}, // Num_Lock
	0xFFE5: {0x3A, false}, // Caps_Lock
	0xFFE1: {0x2A, false}, // Shift_L
	0xFFE2: {0x36, false}, // Shift_R
	0xFFE3: {0x1D, false}, // Control_L
	0xFFE4: {0x1D, true},  // Control_R
	0xFFE7: {0x38, false}, // Meta_L
	0xFFE8: {0x38, true},  // Meta_R
	0xFFE9: {0x38, false}, // Alt_L
	0xFFEA: {0x38, true},  // Alt_R
	0xFE03: {0x38, true},  // ISO_Level3_Shift (AltGr)
	0xFFEB: {0x5B, true},  // Super_L
	0xFFEC: {0x5C, true},  // Super_R
	0x0020: {0x39, false}, // space
	// Keypad
	0xFF8D: {0x1C, true},  // KP_Enter
	0xFFAF: {0x35, true},  // KP_Divide
	0xFFAA: {0x37, false}, // KP_Multiply
	0xFFAD: {0x4A, false}, // KP_Subtract
	0xFFAB: {0x4E, false}, // KP_Add
	0xFFAE: {0x53, false}, // KP_Decimal
	0xFFBD: {0x59, false}, // KP_Equal
	0xFFB0: {0x52, false}, 0xFFB1: {0x4F, false}, 0xFFB2: {0x50, false},
	0xFFB3: {0x51, false}, 0xFFB4: {0x4B, false}, 0xFFB5: {0x4C, false},
	0xFFB6: {0x4D, false}, 0xFFB7: {0x47, false}, 0xFFB8: {0x48, false},
	0xFFB9: {0x49, false},
	// Function keys F1-F24
	0xFFBE: {0x3B, false}, 0xFFBF: {0x3C, false}, 0xFFC0: {0x3D, false},
	0xFFC1: {0x3E, false}, 0xFFC2: {0x3F, false}, 0xFFC3: {0x40, false},
	0xFFC4: {0x41, false}, 0xFFC5: {0x42, false}, 0xFFC6: {0x43, false},
	0xFFC7: {0x44, false}, 0xFFC8: {0x57, false}, 0xFFC9: {0x58, false},
	0xFFCA: {0x64, false}, 0xFFCB: {0x65, false}, 0xFFCC: {0x66, false},
	0xFFCD: {0x67, false}, 0xFFCE: {0x68, false}, 0xFFCF: {0x69, false},
	0xFFD0: {0x6A, false}, 0xFFD1: {0x6B, false}, 0xFFD2: {0x6C, false},
	0xFFD3: {0x6D, false}, 0xFFD4: {0x6E, false}, 0xFFD5: {0x76, false},
	// Media keys
	0x1008FF11: {0x2E, true},
	0x1008FF12: {0x20, true},
	0x1008FF13: {0x30, true},
	0x1008FF14: {0x22, true},
	0x1008FF16: {0x10, true},
	0x1008FF17: {0x19, true},
}

var usCharScancodes = map[rune]scancode{
	' ': {0x39, false},
	'`': {0x29, false}, '~': {0x29, false},
	'1': {0x02, false}, '!': {0x02, false},
	'2': {0x03, false}, '@': {0x03, false},
	'3': {0x04, false}, '#': {0x04, false},
	'4': {0x05, false}, '$': {0x05, false},
	'5': {0x06, false}, '%': {0x06, false},
	'6': {0x07, false}, '^': {0x07, false},
	'7': {0x08, false}, '&': {0x08, false},
	'8': {0x09, false}, '*': {0x09, false},
	'9': {0x0A, false}, '(': {0x0A, false},
	'0': {0x0B, false}, ')': {0x0B, false},
	'-': {0x0C, false}, '_': {0x0C, false},
	'=': {0x0D, false}, '+': {0x0D, false},
	'q': {0x10, false}, 'w': {0x11, false}, 'e': {0x12, false}, 'r': {0x13, false},
	't': {0x14, false}, 'y': {0x15, false}, 'u': {0x16, false}, 'i': {0x17, false},
	'o': {0x18, false}, 'p': {0x19, false}, '[': {0x1A, false}, '{': {0x1A, false},
	']': {0x1B, false}, '}': {0x1B, false}, '\\': {0x2B, false}, '|': {0x2B, false},
	'a': {0x1E, false}, 's': {0x1F, false}, 'd': {0x20, false}, 'f': {0x21, false},
	'g': {0x22, false}, 'h': {0x23, false}, 'j': {0x24, false}, 'k': {0x25, false},
	'l': {0x26, false}, ';': {0x27, false}, ':': {0x27, false}, '\'': {0x28, false},
	'"': {0x28, false}, 'z': {0x2C, false}, 'x': {0x2D, false}, 'c': {0x2E, false},
	'v': {0x2F, false}, 'b': {0x30, false}, 'n': {0x31, false}, 'm': {0x32, false},
	',': {0x33, false}, '<': {0x33, false}, '.': {0x34, false}, '>': {0x34, false},
	'/': {0x35, false}, '?': {0x35, false},
}

func scancodeForKeysym(ks uint32) (scancode, bool) {
	if sc, ok := specialKeysyms[ks]; ok {
		return sc, true
	}
	if ks < 0x80 {
		r := unicode.ToLower(rune(ks))
		if sc, ok := usCharScancodes[r]; ok {
			return sc, true
		}
	}
	return scancode{}, false
}

// scancodeFromQEMU decodes an RFB/QEMU extended key code (bit 7 = E0 extended)
// into a PC/AT Set 1 scancode.
func scancodeFromQEMU(code uint32) (scancode, bool) {
	if code == 0 || code > 0xFF {
		return scancode{}, false
	}
	return scancode{code: byte(code & 0x7F), extended: code&0x80 != 0}, true
}

func isModifierKeysym(ks uint32) bool {
	switch ks {
	case 0xFFE1, 0xFFE2, 0xFFE3, 0xFFE4, 0xFFE7, 0xFFE8, 0xFFE9, 0xFFEA, 0xFFEB, 0xFFEC, 0xFE03:
		return true
	}
	return false
}

func isShortcutModifier(ks uint32) bool {
	switch ks {
	case 0xFFE3, 0xFFE4, 0xFFE7, 0xFFE8, 0xFFE9, 0xFFEA, 0xFFEB, 0xFFEC:
		return true
	}
	return false
}

func isCharacterModifier(ks uint32) bool {
	return ks == 0xFFE1 || ks == 0xFFE2 || ks == 0xFE03
}

func runeForKeysym(ks uint32) (rune, bool) {
	if ks >= 0x01000000 {
		r := rune(ks & 0x00FFFFFF)
		if utf16.IsSurrogate(r) || r > unicode.MaxRune {
			return 0, false
		}
		return r, true
	}
	if ks >= 0x20 && ks <= 0xFF {
		return rune(ks), true
	}
	if ks == 0x20AC {
		return '€', true
	}
	return 0, false
}

type rdpKeyboard struct {
	takesUnicode bool
	down         map[uint32][]inputEvent
	heldMods     map[uint32]bool
	heldBack     []uint32
}

func newRDPKeyboard() rdpKeyboard {
	return rdpKeyboard{
		takesUnicode: true,
		down:         map[uint32][]inputEvent{},
		heldMods:     map[uint32]bool{},
	}
}

func (k *rdpKeyboard) shortcutHeld() bool {
	for ks := range k.heldMods {
		if isShortcutModifier(ks) {
			return true
		}
	}
	return false
}

func (k *rdpKeyboard) key(code, keysym uint32, down bool) []inputEvent {
	// Key tracking key: prefer keysym, fall back to scancode with high bit marker.
	track := keysym
	if track == 0 {
		track = 0xF0000000 | code
	}

	if !down {
		if isModifierKeysym(keysym) {
			delete(k.heldMods, keysym)
		}
		k.heldBack = slices.DeleteFunc(k.heldBack, func(v uint32) bool { return v == keysym })
		pressed, ok := k.down[track]
		if !ok {
			return nil
		}
		delete(k.down, track)
		return releaseInputEvents(pressed)
	}

	if k.takesUnicode && isCharacterModifier(keysym) {
		k.heldMods[keysym] = true
		if _, already := k.down[track]; !already && !slices.Contains(k.heldBack, keysym) {
			k.heldBack = append(k.heldBack, keysym)
		}
		return nil
	}

	evs := k.pressEvents(code, keysym)
	if isModifierKeysym(keysym) {
		k.heldMods[keysym] = true
	}
	if len(evs) == 0 {
		return nil
	}
	goesByScancode := false
	for _, ev := range evs {
		if ev.kind != inputUnicode {
			goesByScancode = true
			break
		}
	}
	var out []inputEvent
	if goesByScancode {
		out = append(out, k.sendHeldBackModifiers()...)
	}
	if prev, ok := k.down[track]; ok && !slices.Equal(prev, evs) {
		out = append(out, releaseInputEvents(prev)...)
	}
	k.down[track] = evs
	out = append(out, evs...)
	return out
}

func (k *rdpKeyboard) sendHeldBackModifiers() []inputEvent {
	if len(k.heldBack) == 0 {
		return nil
	}
	out := make([]inputEvent, 0, len(k.heldBack))
	for _, ks := range k.heldBack {
		sc, ok := specialKeysyms[ks]
		if !ok {
			continue
		}
		ev := inputEvent{kind: inputScancode, code: sc.code, extended: sc.extended}
		k.down[ks] = []inputEvent{ev}
		out = append(out, ev)
	}
	k.heldBack = k.heldBack[:0]
	return out
}

func (k *rdpKeyboard) pressEvents(code, keysym uint32) []inputEvent {
	if keysym == 0xFF13 { // Pause: E1 1D, then 45
		return []inputEvent{
			{kind: inputScancodeE1, code: 0x1D},
			{kind: inputScancode, code: 0x45},
		}
	}
	byPlace, hasPlace := scancodeFromQEMU(code)
	isChar := (keysym >= 0x20 && keysym < 0xFF00 && keysym != 0x20) || keysym >= 0x01000000

	if !isChar || keysym == 0x20 {
		if sc, ok := specialKeysyms[keysym]; ok {
			return []inputEvent{{kind: inputScancode, code: sc.code, extended: sc.extended}}
		}
		if hasPlace {
			return []inputEvent{{kind: inputScancode, code: byPlace.code, extended: byPlace.extended}}
		}
	}
	if k.shortcutHeld() || !k.takesUnicode {
		if hasPlace {
			return []inputEvent{{kind: inputScancode, code: byPlace.code, extended: byPlace.extended}}
		}
		if sc, ok := scancodeForKeysym(keysym); ok {
			return []inputEvent{{kind: inputScancode, code: sc.code, extended: sc.extended}}
		}
	}
	if r, ok := runeForKeysym(keysym); ok {
		units := utf16.Encode([]rune{r})
		evs := make([]inputEvent, len(units))
		for i, u := range units {
			evs[i] = inputEvent{kind: inputUnicode, unit: u}
		}
		return evs
	}
	if hasPlace {
		return []inputEvent{{kind: inputScancode, code: byPlace.code, extended: byPlace.extended}}
	}
	return nil
}

func (k *rdpKeyboard) releaseAll() []inputEvent {
	keys := make([]uint32, 0, len(k.down))
	for ks := range k.down {
		keys = append(keys, ks)
	}
	slices.Sort(keys)
	var out []inputEvent
	for _, ks := range keys {
		out = append(out, releaseInputEvents(k.down[ks])...)
	}
	clear(k.down)
	clear(k.heldMods)
	k.heldBack = k.heldBack[:0]
	return out
}

func releaseInputEvents(evs []inputEvent) []inputEvent {
	out := make([]inputEvent, 0, len(evs))
	for _, ev := range evs {
		switch ev.kind {
		case inputScancode, inputScancodeE1, inputUnicode:
			ev.released = true
			out = append(out, ev)
		}
	}
	return out
}

type rdpMouse struct {
	buttons uint16
	lastX   int
	lastY   int
}

// pointer translates an RFB button mask (1=left, 2=middle, 4=right, 8/16=wheel up/down,
// 32/64=wheel left/right) into RDP mouse/wheel events.
func (m *rdpMouse) pointer(mask uint16, x, y int) []inputEvent {
	m.lastX, m.lastY = x, y
	btnMask := mask & 0x07
	wheelMask := mask & 0x78
	changed := btnMask ^ m.buttons
	m.buttons = btnMask

	var out []inputEvent
	if changed == 0 && wheelMask == 0 {
		return []inputEvent{{kind: inputMouse, flags: ptrFlagMove, x: x, y: y}}
	}
	btns := [3]struct {
		bit  uint16
		flag uint16
	}{
		{0x01, ptrFlagButton1},
		{0x04, ptrFlagButton2},
		{0x02, ptrFlagButton3},
	}
	for _, b := range btns {
		if changed&b.bit != 0 {
			f := b.flag
			if btnMask&b.bit != 0 {
				f |= ptrFlagDown
			}
			out = append(out, inputEvent{kind: inputMouse, flags: f, x: x, y: y})
		}
	}
	// RFB wheel bits: 8=up (+120), 16=down (-120), 32=left (-120), 64=right (+120).
	if wheelMask&0x08 != 0 {
		out = append(out, m.wheel(120, 0, x, y)...)
	}
	if wheelMask&0x10 != 0 {
		out = append(out, m.wheel(-120, 0, x, y)...)
	}
	if wheelMask&0x20 != 0 {
		out = append(out, m.wheel(0, -120, x, y)...)
	}
	if wheelMask&0x40 != 0 {
		out = append(out, m.wheel(0, 120, x, y)...)
	}
	return out
}

// wheel encodes vertical/horizontal wheel deltas in 1/120th-notch units.
func (m *rdpMouse) wheel(vertical, horizontal, x, y int) []inputEvent {
	m.lastX, m.lastY = x, y
	var out []inputEvent
	steps := func(total int) []int {
		var res []int
		for total != 0 {
			step := max(-255, min(255, total))
			res = append(res, step)
			total -= step
		}
		return res
	}
	for _, step := range steps(vertical) {
		f := ptrFlagWheel | uint16(step&0xFF)
		if step < 0 {
			f |= ptrFlagWheelNegative
		}
		out = append(out, inputEvent{kind: inputMouse, flags: f, x: x, y: y})
	}
	for _, step := range steps(horizontal) {
		f := ptrFlagHWheel | uint16(step&0xFF)
		if step < 0 {
			f |= ptrFlagWheelNegative
		}
		out = append(out, inputEvent{kind: inputMouse, flags: f, x: x, y: y})
	}
	return out
}

func (m *rdpMouse) releaseAll() []inputEvent {
	if m.buttons == 0 {
		return nil
	}
	return m.pointer(0, m.lastX, m.lastY)
}
