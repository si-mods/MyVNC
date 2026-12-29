// Derived from TigerVNC vncviewer/win32.c and vncviewer/KeyboardWin32.cxx
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright 2011 Pierre Ossman for Cendio AB
// Copyright 2011-2021 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

// Package win32 owns a window's keyboard capture (WH_GETMESSAGE thread hook
// plus optional WH_KEYBOARD_LL system-key grab) and reads and sets lock key
// LEDs. On other systems it is a stub that does nothing.
package win32

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/si-mods/MyVNC/viewer/keymap"
)

var (
	imm32 = syscall.NewLazyDLL("imm32.dll")
	ntdll = syscall.NewLazyDLL("ntdll.dll")

	procImmGetVirtualKey = imm32.NewProc("ImmGetVirtualKey")

	procGetAsyncKeyState    = user32.NewProc("GetAsyncKeyState")
	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	procGetKeyState         = user32.NewProc("GetKeyState")
	procGetKeyboardLayout   = user32.NewProc("GetKeyboardLayout")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procMapVirtualKeyW      = user32.NewProc("MapVirtualKeyW")
	procPeekMessageW        = user32.NewProc("PeekMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procPostThreadMessageW  = user32.NewProc("PostThreadMessageW")
	procSendInput           = user32.NewProc("SendInput")
	procSetKeyboardState    = user32.NewProc("SetKeyboardState")
	procToUnicodeEx         = user32.NewProc("ToUnicodeEx")
	procRtlGetVersion       = ntdll.NewProc("RtlGetVersion")
)

const (
	whKeyboardLL = 13
	whGetMessage = 3
	pmNoRemove   = 0
	pmRemove     = 1

	wmNull       = 0x0000
	wmQuit       = 0x0012
	wmKeyDown    = 0x0100
	wmChar       = 0x0102
	wmSysKeyDown = 0x0104
)

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      [2]int32
	Private uint32
}

type kbdLLHookStruct struct {
	VKCode, ScanCode, Flags, Time uint32
	ExtraInfo                     uintptr
}

// KeyboardCallbacks receives keyboard and direct character messages intercepted
// by KeyboardHook before TranslateMessage. Returning true drops the message
// (WM_NULL) so mygo, local IMEs, and system menus never see it.
type KeyboardCallbacks struct {
	// OnKey handles WM_KEYDOWN, WM_KEYUP, WM_SYSKEYDOWN, and WM_SYSKEYUP.
	OnKey func(keymap.WinKey) bool
	// WantsText reports whether posted printable WM_CHAR messages should be
	// intercepted for OnText. When nil or false, WM_CHAR passes through
	// untouched so local UI and IME composition are never disturbed.
	WantsText func() bool
	// OnText receives decoded printable Unicode runes (with UTF-16 surrogate
	// pairs assembled) from posted WM_CHAR messages when WantsText is true.
	OnText func(rune) bool
}

// KeyboardHook owns the thread WH_GETMESSAGE hook and optional WH_KEYBOARD_LL
// system-key grab for one top-level window. Install and control it on the
// window's UI thread.
type KeyboardHook struct {
	hwnd     uintptr
	msgHook  uintptr
	cb       KeyboardCallbacks
	highSurr uint16

	grabbing bool
	grabStop func()
	closed   bool
}

// Hook callback dispatch state: activeHook is touched only on the window
// thread; activeGrabTarget and activeGrabState coordinate with the grab thread.
var (
	hookInitOnce     sync.Once
	msgHookCB        uintptr
	llHookCB         uintptr
	activeHook       *KeyboardHook
	activeGrabTarget atomic.Uintptr
	activeGrabState  [256]byte // keys down when grab started; grab thread only
)

func initHookCallbacks() {
	hookInitOnce.Do(func() {
		msgHookCB = syscall.NewCallback(getMessageProc)
		llHookCB = syscall.NewCallback(lowLevelProc)
		_ = procImmGetVirtualKey.Find() // warm up imm32.dll off the hook hot path
	})
}

// InstallKeyboard installs a thread keyboard hook on hwnd and its child
// windows, before TranslateMessage runs. Call on the thread of hwnd; callbacks
// run there too and must not block. One window at a time.
func InstallKeyboard(hwnd uintptr, cb KeyboardCallbacks) (*KeyboardHook, error) {
	if activeHook != nil {
		return nil, errors.New("win32: keyboard hook already installed")
	}
	if cb.OnKey == nil {
		return nil, errors.New("win32: OnKey callback is required")
	}
	tid, _, _ := procGetWindowThreadProcessId.Call(hwnd, 0)
	if tid == 0 {
		return nil, errors.New("win32: not a window")
	}
	if tid != currentThread() {
		return nil, errors.New("win32: InstallKeyboard must run on the thread of the window")
	}
	initHookCallbacks()
	// A thread hook sees messages as GetMessage/PeekMessage remove them,
	// before TranslateMessage, so dead keys and WM_SYSCHAR menus are not
	// triggered for keys the callback takes. A WndProc subclass would come
	// after TranslateMessage.
	h, _, e := procSetWindowsHookExW.Call(whGetMessage, msgHookCB, 0, tid)
	if h == 0 {
		return nil, e
	}
	kh := &KeyboardHook{hwnd: hwnd, msgHook: h, cb: cb}
	activeHook = kh
	return kh, nil
}

// Close releases any active system-key grab and uninstalls the message hook.
// Safe to call more than once.
func (h *KeyboardHook) Close() {
	if h == nil || h.closed {
		return
	}
	_ = h.SetGrab(false)
	h.closed = true
	if h.msgHook != 0 {
		procUnhookWindowsHookEx.Call(h.msgHook)
		h.msgHook = 0
	}
	if activeHook == h {
		activeHook = nil
	}
}

// SetGrab enables or disables the low-level hook (WH_KEYBOARD_LL) that
// intercepts system keys (Win, Alt+Tab, Ctrl+Esc) while h's window is in the
// foreground and reposts them to the window so OnKey receives them. Lock keys
// and VK_PACKET pass through Windows intact. Idempotent.
func (h *KeyboardHook) SetGrab(on bool) error {
	if h == nil || h.closed {
		return nil
	}
	if on {
		if h.grabStop != nil {
			return nil
		}
		stop, err := startGrab(h.hwnd)
		if err != nil {
			return err
		}
		h.grabStop = stop
		h.grabbing = true
		return nil
	}
	if h.grabStop == nil {
		return nil
	}
	stop := h.grabStop
	h.grabStop = nil
	h.grabbing = false
	stop()
	return nil
}

// Grabbing reports whether the low-level system-key grab is currently active.
func (h *KeyboardHook) Grabbing() bool {
	return h != nil && h.grabbing
}

func getMessageProc(code, wp, lp uintptr) uintptr {
	if int32(code) >= 0 && wp == pmRemove {
		if h := activeHook; h != nil {
			m := (*msg)(native(lp))
			if m.Hwnd == h.hwnd || isChild(h.hwnd, m.Hwnd) {
				if h.handleMessage(m) {
					m.Message = wmNull
				}
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, code, wp, lp)
	return r
}

func (h *KeyboardHook) handleMessage(m *msg) bool {
	switch m.Message {
	case wmKeyDown, wmSysKeyDown:
		h.highSurr = 0
		return h.cb.OnKey(decodeKeyMessage(m, h.grabbing))
	case wmKeyUp, wmSysKeyUp:
		// Preserve any pending high surrogate across interleaved key releases.
		return h.cb.OnKey(decodeKeyMessage(m, h.grabbing))
	case wmChar:
		return h.handleCharMessage(uint16(m.WParam))
	}
	return false
}

func (h *KeyboardHook) handleCharMessage(unit uint16) bool {
	if h.cb.OnText == nil || h.cb.WantsText == nil || !h.cb.WantsText() {
		h.highSurr = 0
		return false
	}
	if unit < 0x20 || unit == 0x7f {
		h.highSurr = 0
		return false
	}
	if unit >= 0xd800 && unit <= 0xdbff {
		h.highSurr = unit
		return true
	}
	if unit >= 0xdc00 && unit <= 0xdfff {
		hi := h.highSurr
		h.highSurr = 0
		if hi == 0 {
			return true
		}
		// Always consume the low surrogate once we swallowed its high half so
		// an unpaired low surrogate never leaks to the window.
		h.cb.OnText(utf16.DecodeRune(rune(hi), rune(unit)))
		return true
	}
	h.highSurr = 0
	return h.cb.OnText(rune(unit))
}

// decodeKeyMessage builds a keymap.WinKey from m without mutating m.WParam or
// m.LParam, so rejected messages reach mygo, local IMEs, and RDP untouched.
func decodeKeyMessage(m *msg, grab bool) keymap.WinKey {
	ev := keymap.WinKey{
		Up:       m.Message == wmKeyUp || m.Message == wmSysKeyUp,
		VK:       uint16(m.WParam),
		Scan:     uint16(m.LParam>>16) & 0xff,
		Extended: m.LParam&(1<<24) != 0,
		Time:     m.Time,
	}
	// When an IME turns a key into VK_PROCESSKEY (0xE5), unmask the original
	// virtual key for ev while keeping m.WParam intact.
	if ev.VK == keymap.VK_PROCESSKEY {
		if orig := immGetVirtualKey(m.Hwnd); orig != 0 && orig != keymap.VK_PROCESSKEY {
			ev.VK = orig
		}
	}
	procGetKeyboardState.Call(uintptr(unsafe.Pointer(&ev.State)))
	// The thread's key state may not include this message yet, and keys
	// the grab intercepts never reach it. Avoid polluting thread state with
	// unresolved VK_PROCESSKEY (0xE5).
	if ev.VK != keymap.VK_PROCESSKEY {
		setKey(&ev.State, ev.VK, !ev.Up)
		if grab {
			procSetKeyboardState.Call(uintptr(unsafe.Pointer(&ev.State)))
		}
	}
	ev.VK, ev.Extended = keymap.NormalizeWinVK(ev.VK, ev.Extended)
	return ev
}

func immGetVirtualKey(hwnd uintptr) uint16 {
	if hwnd == 0 || procImmGetVirtualKey.Find() != nil {
		return 0
	}
	r, _, _ := procImmGetVirtualKey.Call(hwnd)
	return uint16(r)
}

// setKey marks vk as down or up and updates the generic modifier keys.
func setKey(s *[256]byte, vk uint16, down bool) {
	if down {
		s[vk&0xff] |= 0x80
	} else {
		s[vk&0xff] &^= 0x80
	}
	either := func(generic, l, r int) {
		if s[l]&0x80 != 0 || s[r]&0x80 != 0 {
			s[generic] |= 0x80
		} else {
			s[generic] &^= 0x80
		}
	}
	switch vk {
	case keymap.VK_LSHIFT, keymap.VK_RSHIFT:
		either(keymap.VK_SHIFT, keymap.VK_LSHIFT, keymap.VK_RSHIFT)
	case keymap.VK_LCONTROL, keymap.VK_RCONTROL:
		either(keymap.VK_CONTROL, keymap.VK_LCONTROL, keymap.VK_RCONTROL)
	case keymap.VK_LMENU, keymap.VK_RMENU:
		either(keymap.VK_MENU, keymap.VK_LMENU, keymap.VK_RMENU)
	}
}

func startGrab(hwnd uintptr) (stop func(), err error) {
	if !activeGrabTarget.CompareAndSwap(0, hwnd) {
		return nil, errors.New("win32: keyboard already grabbed")
	}
	initHookCallbacks()
	type started struct {
		tid uintptr
		err error
	}
	ready := make(chan started)
	done := make(chan struct{})
	// Low-level hooks must answer fast, so they get their own thread.
	go func() {
		runtime.LockOSThread() // the thread ends with the goroutine
		defer close(done)
		var m msg
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmNoRemove) // create the queue
		// Keys already down must be let through when released.
		for vk := range activeGrabState {
			r, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
			activeGrabState[vk] = 0
			if r&0x8000 != 0 {
				activeGrabState[vk] = 0x80
			}
		}
		mod, _, _ := procGetModuleHandleW.Call(0)
		h, _, e := procSetWindowsHookExW.Call(whKeyboardLL, llHookCB, mod, 0)
		if h == 0 {
			activeGrabTarget.Store(0)
			ready <- started{err: e}
			return
		}
		ready <- started{tid: currentThread()}
		for {
			if r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
				break
			}
		}
		procUnhookWindowsHookEx.Call(h)
		activeGrabTarget.Store(0)
	}()
	s := <-ready
	if s.err != nil {
		return nil, s.err
	}
	return sync.OnceFunc(func() {
		procPostThreadMessageW.Call(s.tid, wmQuit, 0, 0)
		<-done // GetMessage returns at once; this does not block for long
	}), nil
}

func shouldInterceptLLKey(fg, target, wp uintptr, vk uint32, preHeld *byte) bool {
	intercept := fg == target
	// Keys pressed before the grab must return to their neutral state.
	if (wp == wmKeyUp || wp == wmSysKeyUp) && preHeld != nil && *preHeld&0x80 != 0 {
		intercept = false
		*preHeld &^= 0x80
	}
	// Lock keys maintain global state in Windows, and VK_PACKET carries a
	// 16-bit UTF-16 code unit that PostMessageW would strip; let Windows
	// deliver them intact to getMessageProc.
	switch vk {
	case keymap.VK_CAPITAL, keymap.VK_NUMLOCK, keymap.VK_SCROLL, keymap.VK_PACKET:
		intercept = false
	}
	return intercept
}

func lowLevelProc(code, wp, lp uintptr) uintptr {
	target := activeGrabTarget.Load()
	if int32(code) >= 0 && target != 0 {
		k := (*kbdLLHookStruct)(native(lp))
		fg, _, _ := procGetForegroundWindow.Call()
		vk := k.VKCode & 0xff
		if shouldInterceptLLKey(fg, target, wp, vk, &activeGrabState[vk]) {
			procPostMessageW.Call(target, wp, uintptr(vk), uintptr(k.ScanCode&0xff)<<16|uintptr(k.Flags&0xff)<<24)
			return 1
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, code, wp, lp)
	return r
}

// Layout implements keymap.Layout with the keyboard layout of the calling
// thread. Use it on the thread of the window.
type Layout struct {
	hkl   uintptr // the layout altGr is for
	altGr bool

	fixed  uintptr // tests: this layout instead of the thread's
	legacy bool    // tests: the path for Windows before 10 1607
}

const toUnicodeKeepState = 4 // ToUnicodeEx: don't change the dead-key state (Windows 10 1607+)

// keepStateWorks reports whether ToUnicodeEx knows toUnicodeKeepState: it
// came with Windows 10 1607, build 14393. Older versions ignore the flag.
var keepStateWorks = sync.OnceValue(func() bool { return windowsBuild() >= 14393 })

// windowsBuild is the real build number; GetVersionEx lies to programs
// without a compatibility manifest.
func windowsBuild() uint32 {
	var vi struct {
		Size, Major, Minor, Build, Platform uint32
		CSDVersion                          [128]uint16
	}
	vi.Size = uint32(unsafe.Sizeof(vi))
	if r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&vi))); r != 0 {
		return 0
	}
	return vi.Build
}

func keyboardLayout() uintptr {
	r, _, _ := procGetKeyboardLayout.Call(0)
	return r
}

func (l *Layout) layout() uintptr {
	if l.fixed != 0 {
		return l.fixed
	}
	return keyboardLayout()
}

// toUnicode calls ToUnicodeEx without leaving a dead key behind. Without
// toUnicodeKeepState it does what TigerVNC did before: a dead key is
// pressed again until the state is clear, the method recommended by
// Microsoft (michkap, 2007/10/27).
func toUnicode(vk uint16, state *[256]byte, hkl uintptr, keep bool) (rune, int) {
	var buf [10]uint16
	call := func(flags uintptr) int {
		r, _, _ := procToUnicodeEx.Call(uintptr(vk), 0, uintptr(unsafe.Pointer(state)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), flags, hkl)
		return int(int32(r))
	}
	if keep {
		if n := call(toUnicodeKeepState); n != 0 {
			return rune(buf[0]), n
		}
		return 0, 0
	}
	n := call(0)
	r := rune(buf[0])
	// ponytail: bounded where upstream loops forever; no layout needs more than two.
	for i := 0; n < 0 && i < 4; i++ {
		if call(0) >= 0 {
			break
		}
	}
	if n == 0 {
		return 0, 0
	}
	return r, n
}

func (l *Layout) ToUnicode(vk uint16, state *[256]byte) (rune, int) {
	return toUnicode(vk, state, l.layout(), !l.legacy && keepStateWorks())
}

func (l *Layout) VKToChar(vk uint16) uint32 {
	r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 2) // MAPVK_VK_TO_CHAR
	return uint32(r)
}

func (l *Layout) VKToScan(vk uint16) uint16 {
	r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0) // MAPVK_VK_TO_VSC
	return uint16(r)
}

func (l *Layout) ScanToVK(scan uint16) uint16 {
	r, _, _ := procMapVirtualKeyW.Call(uintptr(scan), 3) // MAPVK_VSC_TO_VK_EX
	return uint16(r)
}

func (l *Layout) PrimaryLang() uint16 { return uint16(l.layout()) & 0x3ff }

// HasAltGr tests whether Ctrl+Alt makes any key produce a character; the
// answer is cached per layout.
func (l *Layout) HasAltGr() bool {
	hkl := l.layout()
	if hkl == l.hkl {
		return l.altGr
	}
	var state [256]byte
	state[keymap.VK_CONTROL], state[keymap.VK_MENU] = 0x80, 0x80
	l.hkl, l.altGr = hkl, false
	for vk := range 256 {
		// VK_PACKET is magical and gives a false positive.
		if vk == keymap.VK_PACKET {
			continue
		}
		if _, n := toUnicode(uint16(vk), &state, hkl, !l.legacy && keepStateWorks()); n == 1 {
			l.altGr = true
			break
		}
	}
	return l.altGr
}

// LEDState gives the local lock keys as RFB LED bits, as the thread's
// message queue sees them. Call it on the thread of the window.
func LEDState() uint32 {
	return keymap.LEDState(func(vk uint16) bool {
		r, _, _ := procGetKeyState.Call(uintptr(vk))
		return r&1 != 0
	})
}

type keybdInput struct {
	VK, Scan    uint16
	Flags, Time uint32
	ExtraInfo   uintptr
}

type input struct {
	Type uint32
	Ki   keybdInput
	_    [8]byte // the union is as big as MOUSEINPUT
}

const (
	inputKeyboard       = 1
	keyEventExtendedKey = 0x1
	keyEventKeyUp       = 0x2
	scanFake            = 0xaa // keymap ignores this scan code
)

// keyInputs is a press and release of each key, as SendInput wants them.
func keyInputs(vks []uint16) []input {
	var in []input
	for _, vk := range vks {
		var flags uint32
		if vk == keymap.VK_NUMLOCK {
			flags = keyEventExtendedKey
		}
		in = append(in,
			input{Type: inputKeyboard, Ki: keybdInput{VK: vk, Scan: scanFake, Flags: flags}},
			input{Type: inputKeyboard, Ki: keybdInput{VK: vk, Scan: scanFake, Flags: flags | keyEventKeyUp}})
	}
	return in
}

func sendInput(in []input) error {
	if len(in) == 0 {
		return nil
	}
	r, _, e := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(r) < len(in) {
		return fmt.Errorf("win32: SendInput sent %d of %d events: %w", r, len(in), e)
	}
	return nil
}

// SetLEDState turns the local lock keys on or off to match the RFB LED
// bits state, with injected key presses as TigerVNC does. The presses carry
// a fake scan code, so the keyboard callback doesn't send them back to the
// server. Call it on the thread of the window while it has focus.
func SetLEDState(state uint32) error {
	if state == keymap.LEDUnknown {
		return nil
	}
	return sendInput(keyInputs(keymap.LEDToggles(LEDState(), state)))
}
