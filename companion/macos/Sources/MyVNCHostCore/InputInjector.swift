// SPDX-License-Identifier: GPL-2.0-or-later

import CoreGraphics
import Foundation

// MARK: - Pure Key Mapper (XT Scancodes & X11 KeySyms -> macOS CGKeyCode)

public enum KeyMapper {
    // Hardware-independent US ANSI macOS virtual key codes (HIToolbox kVK_* constants).
    private static let xtScancodeToKeyCode: [UInt32: CGKeyCode] = [
        0x01: 0x35, // Escape
        0x02: 0x12, // 1
        0x03: 0x13, // 2
        0x04: 0x14, // 3
        0x05: 0x15, // 4
        0x06: 0x17, // 5
        0x07: 0x16, // 6
        0x08: 0x1A, // 7
        0x09: 0x1C, // 8
        0x0A: 0x19, // 9
        0x0B: 0x1D, // 0
        0x0C: 0x1B, // Minus
        0x0D: 0x18, // Equal
        0x0E: 0x33, // Backspace (Delete)
        0x0F: 0x30, // Tab
        0x10: 0x0C, // Q
        0x11: 0x0D, // W
        0x12: 0x0E, // E
        0x13: 0x0F, // R
        0x14: 0x11, // T
        0x15: 0x10, // Y
        0x16: 0x20, // U
        0x17: 0x22, // I
        0x18: 0x1F, // O
        0x19: 0x23, // P
        0x1A: 0x21, // [
        0x1B: 0x1E, // ]
        0x1C: 0x24, // Return
        0x1D: 0x3B, // Left Control
        0x1E: 0x00, // A
        0x1F: 0x01, // S
        0x20: 0x02, // D
        0x21: 0x03, // F
        0x22: 0x05, // G
        0x23: 0x04, // H
        0x24: 0x26, // J
        0x25: 0x28, // K
        0x26: 0x25, // L
        0x27: 0x29, // ;
        0x28: 0x27, // '
        0x29: 0x32, // `
        0x2A: 0x38, // Left Shift
        0x2B: 0x2A, // \
        0x2C: 0x06, // Z
        0x2D: 0x07, // X
        0x2E: 0x08, // C
        0x2F: 0x09, // V
        0x30: 0x0B, // B
        0x31: 0x2D, // N
        0x32: 0x2E, // M
        0x33: 0x2B, // ,
        0x34: 0x2F, // .
        0x35: 0x2C, // /
        0x36: 0x3C, // Right Shift
        0x38: 0x3A, // Left Option/Alt
        0x39: 0x31, // Space
        0x3A: 0x39, // Caps Lock
        0x3B: 0x7A, // F1
        0x3C: 0x78, // F2
        0x3D: 0x63, // F3
        0x3E: 0x76, // F4
        0x3F: 0x60, // F5
        0x40: 0x61, // F6
        0x41: 0x62, // F7
        0x42: 0x64, // F8
        0x43: 0x65, // F9
        0x44: 0x6D, // F10
        0x57: 0x67, // F11
        0x58: 0x6F, // F12
        // Extended 0xE0xx XT scancodes (QEMU/RFB style)
        0xE01C: 0x4C, // Keypad Enter
        0xE01D: 0x3E, // Right Control
        0xE038: 0x3D, // Right Option/Alt
        0xE047: 0x73, // Home
        0xE048: 0x7E, // Up Arrow
        0xE049: 0x74, // Page Up
        0xE04B: 0x7B, // Left Arrow
        0xE04D: 0x7C, // Right Arrow
        0xE04F: 0x77, // End
        0xE050: 0x7D, // Down Arrow
        0xE051: 0x79, // Page Down
        0xE053: 0x75, // Forward Delete
        0xE05B: 0x37, // Left Command (Super_L)
        0xE05C: 0x36, // Right Command (Super_R)
    ]

    private static let keySymToKeyCode: [UInt32: CGKeyCode] = [
        // ASCII letters (lowercased before lookup)
        0x61: 0x00, 0x62: 0x0B, 0x63: 0x08, 0x64: 0x02, 0x65: 0x0E,
        0x66: 0x03, 0x67: 0x05, 0x68: 0x04, 0x69: 0x22, 0x6A: 0x26,
        0x6B: 0x28, 0x6C: 0x25, 0x6D: 0x2E, 0x6E: 0x2D, 0x6F: 0x1F,
        0x70: 0x23, 0x71: 0x0C, 0x72: 0x0F, 0x73: 0x01, 0x74: 0x11,
        0x75: 0x20, 0x76: 0x09, 0x77: 0x0D, 0x78: 0x07, 0x79: 0x10,
        0x7A: 0x06,
        // Digits
        0x30: 0x1D, 0x31: 0x12, 0x32: 0x13, 0x33: 0x14, 0x34: 0x15,
        0x35: 0x17, 0x36: 0x16, 0x37: 0x1A, 0x38: 0x1C, 0x39: 0x19,
        // Punctuation & symbols (base keys + shifted equivalents)
        0x20: 0x31, // Space
        0x2D: 0x1B, 0x5F: 0x1B, // - _
        0x3D: 0x18, 0x2B: 0x18, // = +
        0x5B: 0x21, 0x7B: 0x21, // [ {
        0x5D: 0x1E, 0x7D: 0x1E, // ] }
        0x5C: 0x2A, 0x7C: 0x2A, // \ |
        0x3B: 0x29, 0x3A: 0x29, // ; :
        0x27: 0x27, 0x22: 0x27, // ' "
        0x60: 0x32, 0x7E: 0x32, // ` ~
        0x2C: 0x2B, 0x3C: 0x2B, // , <
        0x2E: 0x2F, 0x3E: 0x2F, // . >
        0x2F: 0x2C, 0x3F: 0x2C, // / ?
        0x21: 0x12, 0x40: 0x13, 0x23: 0x14, 0x24: 0x15, 0x25: 0x17, // ! @ # $ %
        0x5E: 0x16, 0x26: 0x1A, 0x2A: 0x1C, 0x28: 0x19, 0x29: 0x1D, // ^ & * ( )
        // Control & navigation keysyms
        0xFF08: 0x33, // BackSpace
        0xFF09: 0x30, // Tab
        0xFF0D: 0x24, // Return
        0xFF1B: 0x35, // Escape
        0xFF50: 0x73, // Home
        0xFF51: 0x7B, // Left
        0xFF52: 0x7E, // Up
        0xFF53: 0x7C, // Right
        0xFF54: 0x7D, // Down
        0xFF55: 0x74, // Page_Up
        0xFF56: 0x79, // Page_Down
        0xFF57: 0x77, // End
        0xFF8D: 0x4C, // KP_Enter
        0xFFFF: 0x75, // Delete (Forward Delete)
        // Function keys
        0xFFBE: 0x7A, // F1
        0xFFBF: 0x78, // F2
        0xFFC0: 0x63, // F3
        0xFFC1: 0x76, // F4
        0xFFC2: 0x60, // F5
        0xFFC3: 0x61, // F6
        0xFFC4: 0x62, // F7
        0xFFC5: 0x64, // F8
        0xFFC6: 0x65, // F9
        0xFFC7: 0x6D, // F10
        0xFFC8: 0x67, // F11
        0xFFC9: 0x6F, // F12
        // Modifiers
        0xFFE1: 0x38, // Shift_L
        0xFFE2: 0x3C, // Shift_R
        0xFFE3: 0x3B, // Control_L
        0xFFE4: 0x3E, // Control_R
        0xFFE5: 0x39, // Caps_Lock
        0xFFE7: 0x37, // Meta_L -> Command_L
        0xFFE8: 0x36, // Meta_R -> Command_R
        0xFFE9: 0x3A, // Alt_L -> Option_L
        0xFFEA: 0x3D, // Alt_R -> Option_R
        0xFFEB: 0x37, // Super_L -> Command_L
        0xFFEC: 0x36, // Super_R -> Command_R
    ]

    /// Resolves a macOS virtual key code, preferring QEMU XT scancodes and falling back to X11 keysyms.
    public static func keyCode(keySym: UInt32, scanCode: UInt32) -> CGKeyCode? {
        if scanCode != 0 {
            let normalizedScan = (scanCode >= 0x80 && scanCode <= 0xFF)
                ? (0xE000 | (scanCode & 0x7F))
                : scanCode
            if let mapped = xtScancodeToKeyCode[normalizedScan] {
                return mapped
            }
        }
        guard keySym != 0 else { return nil }
        let normalizedSym = (keySym >= 0x41 && keySym <= 0x5A) ? (keySym + 0x20) : keySym
        return keySymToKeyCode[normalizedSym]
    }

    /// The character a key event names by its keysym alone, or nil for a real
    /// key (one with a scancode) and for keys that type nothing. X11 keysyms
    /// are Latin-1 as they are, and other Unicode from 0x01000000 on.
    public static func character(keySym: UInt32, scanCode: UInt32) -> Unicode.Scalar? {
        guard scanCode == 0 else { return nil }
        switch keySym {
        case 0x20...0x7E, 0xA0...0xFF: return Unicode.Scalar(keySym)
        case 0x0100_0100...0x0110_FFFF: return Unicode.Scalar(keySym - 0x0100_0000)
        default: return nil
        }
    }

    /// Whether the character needs Shift on the US layout keyCode maps to.
    public static func needsShift(_ c: Unicode.Scalar) -> Bool {
        ("A"..."Z").contains(c) || "~!@#$%^&*()_+{}|:\"<>?".unicodeScalars.contains(c)
    }

    /// The flags macOS gives a key by itself: fn for the function and
    /// navigation keys, keypad too for the arrows.
    public static func intrinsicFlags(forKeyCode keyCode: CGKeyCode) -> CGEventFlags {
        switch keyCode {
        case 0x7B...0x7E: return [.maskSecondaryFn, .maskNumericPad]
        case 0x73, 0x74, 0x75, 0x77, 0x79, // Home, Page Up, Forward Delete, End, Page Down
             0x7A, 0x78, 0x63, 0x76, 0x60, 0x61, 0x62, 0x64, 0x65, 0x6D, 0x67, 0x6F: // F1-F12
            return .maskSecondaryFn
        case 0x4C: return .maskNumericPad // Keypad Enter
        default: return []
        }
    }

    public static func modifierFlags(from mods: UInt8) -> CGEventFlags {
        var flags: CGEventFlags = []
        if (mods & (1 << 0)) != 0 { flags.insert(.maskShift) }
        if (mods & (1 << 1)) != 0 { flags.insert(.maskControl) }
        if (mods & (1 << 2)) != 0 { flags.insert(.maskAlternate) }
        if (mods & (1 << 3)) != 0 { flags.insert(.maskCommand) }
        return flags
    }

    /// Returns the CGEventFlags bit for a macOS modifier virtual key code, or nil for non-modifier keys.
    public static func modifierFlag(forKeyCode keyCode: CGKeyCode) -> CGEventFlags? {
        switch keyCode {
        case 0x37, 0x36: return .maskCommand
        case 0x38, 0x3C: return .maskShift
        case 0x3A, 0x3D: return .maskAlternate
        case 0x3B, 0x3E: return .maskControl
        case 0x39: return .maskAlphaShift
        default: return nil
        }
    }
}

// MARK: - CGEvent Input Injector

public final class InputInjector {
    private let source = CGEventSource(stateID: .hidSystemState)
    private var activeButtons: UInt8 = 0
    private var lastPoint: CGPoint = .zero
    private var heldModifiers: CGEventFlags = []
    private var lastClickTime: Date = .distantPast
    private var lastClickPoint: CGPoint = .zero
    private var lastClickButton: CGMouseButton = .left
    private var clickCount: Int64 = 1
    private let lock = NSLock()

    /// Seams for tests: where events go, and which keys macOS thinks are down.
    public var post: (CGEvent) -> Void = { $0.post(tap: .cghidEventTap) }
    public var isKeyDown: (CGKeyCode) -> Bool = { CGEventSource.keyState(.hidSystemState, key: $0) }

    public init() {}

    /// Command, Shift, Option and Control, left and right. Caps Lock is a
    /// toggle, not a held key, and stays as it is.
    private static let modifierKeyCodes: [CGKeyCode] = [0x37, 0x36, 0x38, 0x3C, 0x3A, 0x3D, 0x3B, 0x3E]

    /// The flags an event gets from this client alone: the held modifiers with
    /// their left/right device bits (NX_DEVICE*KEYMASK), fn and keypad.
    private static let modifierMask: UInt64 = CGEventFlags([
        .maskShift, .maskControl, .maskAlternate, .maskCommand, .maskSecondaryFn, .maskNumericPad,
    ]).rawValue | 0x207F

    /// Releases every modifier macOS still holds, at the start and end of a
    /// session: a client can vanish mid-chord, and so can a Screen Sharing
    /// session before this one. A Control left down turns each click into a
    /// right click. Each key needs its own release; one for Command does not
    /// clear Control.
    public func resetModifiers() {
        lock.lock()
        heldModifiers = []
        activeButtons = 0
        lock.unlock()
        for key in Self.modifierKeyCodes where isKeyDown(key) {
            guard let ev = CGEvent(keyboardEventSource: source, virtualKey: key, keyDown: false) else { continue }
            ev.type = .flagsChanged
            setModifiers([], on: ev)
            post(ev)
        }
    }

    /// Gives an event exactly the client's modifiers, plus the flags its key
    /// always has. A new event starts with the system's, which may be stale:
    /// after an arrow key macOS keeps fn, and Command-S would be fn-Command-S,
    /// which does nothing. Caps Lock is kept.
    private func setModifiers(_ mods: CGEventFlags, on event: CGEvent) {
        event.flags = CGEventFlags(rawValue: event.flags.rawValue & ~Self.modifierMask).union(mods)
    }

    /// Maps normalized coordinates in [0, 1] into a display's CoreGraphics point bounds.
    public static func mapPoint(normX: Float, normY: Float, bounds: CGRect) -> CGPoint {
        let clampedX = min(max(Double(normX.isFinite ? normX : 0), 0.0), 1.0)
        let clampedY = min(max(Double(normY.isFinite ? normY : 0), 0.0), 1.0)
        let x = bounds.origin.x + clampedX * max(0, bounds.width - 1)
        let y = bounds.origin.y + clampedY * max(0, bounds.height - 1)
        return CGPoint(x: x, y: y)
    }

    public func handlePointer(_ event: PointerEvent, displayID: CGDirectDisplayID) {
        let bounds = CGDisplayBounds(displayID)
        let point = Self.mapPoint(normX: event.x, normY: event.y, bounds: bounds)

        lock.lock()
        let prevButtons = activeButtons
        activeButtons = event.buttons
        lastPoint = point
        let currentMods = heldModifiers
        lock.unlock()

        let changed = prevButtons ^ event.buttons
        let mouseType: CGEventType
        let button: CGMouseButton

        switch event.kind {
        case .down:
            if (changed & 0x01) != 0 || (event.buttons & 0x01) != 0 && prevButtons == 0 {
                mouseType = .leftMouseDown
                button = .left
            } else if (changed & 0x02) != 0 {
                mouseType = .rightMouseDown
                button = .right
            } else if (changed & 0x04) != 0 {
                mouseType = .otherMouseDown
                button = .center
            } else {
                mouseType = .leftMouseDown
                button = .left
            }
        case .up:
            if (changed & 0x01) != 0 {
                mouseType = .leftMouseUp
                button = .left
            } else if (changed & 0x02) != 0 {
                mouseType = .rightMouseUp
                button = .right
            } else if (changed & 0x04) != 0 {
                mouseType = .otherMouseUp
                button = .center
            } else {
                mouseType = .leftMouseUp
                button = .left
            }
        case .move:
            if (event.buttons & 0x01) != 0 {
                mouseType = .leftMouseDragged
                button = .left
            } else if (event.buttons & 0x02) != 0 {
                mouseType = .rightMouseDragged
                button = .right
            } else if (event.buttons & 0x04) != 0 {
                mouseType = .otherMouseDragged
                button = .center
            } else {
                mouseType = .mouseMoved
                button = .left
            }
        }

        var currentClickState: Int64 = 0
        if event.kind == .down {
            let now = Date()
            lock.lock()
            let dx = point.x - lastClickPoint.x
            let dy = point.y - lastClickPoint.y
            if button == lastClickButton && now.timeIntervalSince(lastClickTime) <= 0.5 && (dx * dx + dy * dy) <= 36.0 {
                clickCount = min(clickCount + 1, 3)
            } else {
                clickCount = 1
            }
            lastClickTime = now
            lastClickPoint = point
            lastClickButton = button
            currentClickState = clickCount
            lock.unlock()
        } else if event.kind == .up || (event.kind == .move && event.buttons != 0) {
            lock.lock()
            currentClickState = clickCount
            lock.unlock()
        }

        if let cgEvent = CGEvent(
            mouseEventSource: source,
            mouseType: mouseType,
            mouseCursorPosition: point,
            mouseButton: button
        ) {
            setModifiers(currentMods, on: cgEvent)
            if currentClickState > 0 {
                cgEvent.setIntegerValueField(.mouseEventClickState, value: currentClickState)
            }
            post(cgEvent)
        }
    }

    /// Clamps a floating-point scroll delta to `Int32` range without trapping on non-finite or extreme values.
    public static func clampScrollDelta(_ v: Float) -> Int32 {
        guard v.isFinite else { return 0 }
        let clamped = min(max(Double(v), Double(Int32.min)), Double(Int32.max))
        return Int32(clamped.rounded())
    }

    public func handleScroll(_ event: ScrollEvent) {
        let dy = Self.clampScrollDelta(event.dy)
        let dx = Self.clampScrollDelta(event.dx)
        guard let cgEvent = CGEvent(
            scrollWheelEvent2Source: source,
            units: .pixel,
            wheelCount: 2,
            wheel1: dy,
            wheel2: dx,
            wheel3: 0
        ) else {
            return
        }
        lock.lock()
        let currentMods = heldModifiers
        lock.unlock()
        setModifiers(currentMods, on: cgEvent)
        if event.phase != 0 {
            cgEvent.setIntegerValueField(.scrollWheelEventScrollPhase, value: Int64(event.phase))
        }
        post(cgEvent)
    }

    public func handleKey(_ event: KeyEvent) {
        let character = KeyMapper.character(keySym: event.keySym, scanCode: event.scanCode)
        // A character no key has goes out as text on key 0.
        guard let keyCode = KeyMapper.keyCode(keySym: event.keySym, scanCode: event.scanCode)
            ?? (character == nil ? nil : 0)
        else {
            return
        }
        if character == nil, let modFlag = KeyMapper.modifierFlag(forKeyCode: keyCode) {
            lock.lock()
            if event.down {
                heldModifiers.insert(modFlag)
            } else {
                heldModifiers.remove(modFlag)
            }
            let flags = heldModifiers.union(KeyMapper.modifierFlags(from: event.mods))
            lock.unlock()
            if let cgEvent = CGEvent(keyboardEventSource: source, virtualKey: keyCode, keyDown: event.down) {
                cgEvent.type = .flagsChanged
                setModifiers(flags, on: cgEvent)
                post(cgEvent)
            }
            return
        }

        guard let cgEvent = CGEvent(
            keyboardEventSource: source,
            virtualKey: keyCode,
            keyDown: event.down
        ) else {
            return
        }
        lock.lock()
        var flags = heldModifiers.union(KeyMapper.modifierFlags(from: event.mods))
        lock.unlock()
        // The client names a character, not a key: type just that, whatever
        // the Mac's keyboard layout. With Command, Control or Option it is a
        // shortcut and stays a key.
        if let character, flags.isDisjoint(with: [.maskCommand, .maskControl, .maskAlternate]) {
            if KeyMapper.needsShift(character) { flags.insert(.maskShift) }
            let text = Array(String(character).utf16)
            cgEvent.keyboardSetUnicodeString(stringLength: text.count, unicodeString: text)
        } else if character != nil, KeyMapper.keyCode(keySym: event.keySym, scanCode: 0) == nil {
            return // no key for this shortcut
        }
        setModifiers(flags.union(KeyMapper.intrinsicFlags(forKeyCode: keyCode)), on: cgEvent)
        post(cgEvent)
    }
}
