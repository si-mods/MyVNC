//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package win32

import (
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procCallNextHookEx           = user32.NewProc("CallNextHookEx")
	procCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procGetClientRect            = user32.NewProc("GetClientRect")
	procGetDpiForWindow          = user32.NewProc("GetDpiForWindow")
	procGetKeyboardState         = user32.NewProc("GetKeyboardState")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procIsChild                  = user32.NewProc("IsChild")
	procRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procSetWindowLongPtrW        = user32.NewProc("SetWindowLongPtrW")
	procSetWindowsHookExW        = user32.NewProc("SetWindowsHookExW")
	procShowWindow               = user32.NewProc("ShowWindow")
	procUnhookWindowsHookEx      = user32.NewProc("UnhookWindowsHookEx")

	procGetCurrentThreadId = kernel32.NewProc("GetCurrentThreadId")
	procGetModuleHandleW   = kernel32.NewProc("GetModuleHandleW")
)

// native turns a native address into a pointer without upsetting vet.
func native(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

func currentThread() uintptr {
	r, _, _ := procGetCurrentThreadId.Call()
	return r
}

func isChild(parent, hwnd uintptr) bool {
	r, _, _ := procIsChild.Call(parent, hwnd)
	return r != 0
}

// ClientRect returns the width and height of hwnd's client area in pixels.
func ClientRect(hwnd uintptr) (w, h int32) {
	var r [4]int32
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r[2], r[3]
}

// ProcessCPU is the CPU time the process used so far, user and kernel.
func ProcessCPU() time.Duration {
	var c, e, k, u syscall.Filetime
	if err := syscall.GetProcessTimes(syscall.Handle(^uintptr(0)), &c, &e, &k, &u); err != nil {
		return 0
	}
	d := func(f syscall.Filetime) time.Duration {
		return time.Duration(int64(f.HighDateTime)<<32|int64(f.LowDateTime)) * 100
	}
	return d(k) + d(u)
}
