//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package win32

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestRDPExcepError(t *testing.T) {
	err := error(&rdpExcepError{
		name:  "UpdateSessionDisplaySettings",
		msg:   "Catastrophic failure",
		scode: rdpEUnexpected,
	})
	if want := "win32: RDP UpdateSessionDisplaySettings: Catastrophic failure (scode 0x8000ffff)"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}

	var excep *rdpExcepError
	if !errors.As(err, &excep) {
		t.Fatal("errors.As did not match *rdpExcepError")
	}
	if excep.scode != 0x8000ffff {
		t.Errorf("scode = %#x, want 0x8000ffff", excep.scode)
	}

	wrapped := fmt.Errorf("outer: %w", err)
	var excep2 *rdpExcepError
	if !errors.As(wrapped, &excep2) || excep2.scode != 0x8000ffff {
		t.Errorf("errors.As on wrapped error failed: %v", excep2)
	}

	other := &rdpExcepError{name: "Connect", msg: "failed", scode: 0x80004005}
	var excep3 *rdpExcepError
	if !errors.As(other, &excep3) || excep3.scode == rdpEUnexpected {
		t.Errorf("unexpected match for scode %#x", other.scode)
	}
}

func TestRDPVariantSize(t *testing.T) {
	want := 8 + 2*unsafe.Sizeof(uintptr(0))
	if got := unsafe.Sizeof(rdpVariant{}); got != want {
		t.Fatalf("sizeof(rdpVariant) = %d, want %d", got, want)
	}
}

func TestRDPNonScriptable3AndEvents(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procOleInitialize.Call(0)
	if int32(hr) < 0 && hr != 1 {
		t.Skipf("OleInitialize: %#x", hr)
	}
	defer ole32.NewProc("OleUninitialize").Call()

	cls, _ := syscall.UTF16PtrFromString("STATIC")
	title, _ := syscall.UTF16PtrFromString("rdp-test")
	parent, _, err := procCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)),
		0, 0, 0, 800, 600, 0, 0, 0, 0)
	if parent == 0 {
		t.Skipf("CreateWindowExW: %v", err)
	}
	defer procDestroyWindow.Call(parent)

	r, rerr := NewRDP(parent)
	if rerr != nil {
		t.Skipf("NewRDP: %v", rerr)
	}
	defer r.Close()

	if r.AdviseErr != nil {
		t.Fatalf("AdviseErr = %v", r.AdviseErr)
	}
	ids := r.EventIDs()
	for _, name := range []string{"OnConnected", "OnLoginComplete", "OnLogonError", "OnDisconnected"} {
		if _, ok := ids[name]; !ok {
			t.Errorf("EventIDs missing %q: %v", name, ids)
		}
	}

	hrParent, hrPrompt, ok := r.configureNonScriptable()
	if !ok {
		t.Fatal("QI IMsRdpClientNonScriptable3 failed")
	}
	if int32(hrParent) < 0 {
		t.Errorf("put_UIParentWindowHandle hr = %#x", uint32(hrParent))
	}
	if int32(hrPrompt) < 0 {
		t.Errorf("put_PromptForCredentials hr = %#x", uint32(hrPrompt))
	}

	// Read back via IMsRdpClientNonScriptable3 get_UIParentWindowHandle (16) and get_PromptForCredentials (20).
	var ns3 uintptr
	vt := (*[3]uintptr)(native(*(*uintptr)(native(r.disp))))
	qhr, _, _ := syscall.SyscallN(vt[0], r.disp, uintptr(unsafe.Pointer(&iidRDPNonScriptable3)), uintptr(unsafe.Pointer(&ns3)))
	if int32(qhr) < 0 || ns3 == 0 {
		t.Fatalf("QI IMsRdpClientNonScriptable3: %#x", qhr)
	}
	defer rdpRelease(ns3)
	nsvt := (*[32]uintptr)(native(*(*uintptr)(native(ns3))))

	var gotParent uintptr
	if ghr, _, _ := syscall.SyscallN(nsvt[16], ns3, uintptr(unsafe.Pointer(&gotParent))); int32(ghr) < 0 || gotParent != parent {
		t.Errorf("get_UIParentWindowHandle hr=%#x got=%#x want=%#x", uint32(ghr), gotParent, parent)
	}
	var gotPrompt int16 = -1
	if ghr, _, _ := syscall.SyscallN(nsvt[20], ns3, uintptr(unsafe.Pointer(&gotPrompt))); int32(ghr) < 0 || gotPrompt != 0 {
		t.Errorf("get_PromptForCredentials hr=%#x got=%d want=0", uint32(ghr), gotPrompt)
	}

	// Verify ErrorDescription returns non-empty localized text for real mstscax disconnect reasons.
	for _, reason := range []int32{260, 516} {
		desc := r.ErrorDescription(reason)
		t.Logf("ErrorDescription(%d) = %q", reason, desc)
		if desc == "" {
			t.Errorf("ErrorDescription(%d) returned empty string", reason)
		}
	}

	// Verify Fit sizes r.host below the title bar, and initialDesktopSize uses r.host rather than r.parent.
	r.Fit(0, 76, 801, 524)
	if w, h := r.initialDesktopSize(); w != 800 || h != 524 {
		t.Errorf("initialDesktopSize() = %dx%d, want 800x524 (even width from r.host)", w, h)
	}
	r.Fit(0, 76, 150, 120)
	if w, h := r.initialDesktopSize(); w != 200 || h != 200 {
		t.Errorf("initialDesktopSize() min clamp = %dx%d, want 200x200", w, h)
	}
	r.SetDesktop(9001, 9001)
	if w, h := r.initialDesktopSize(); w != 8192 || h != 8192 {
		t.Errorf("initialDesktopSize() max clamp = %dx%d, want 8192x8192", w, h)
	}
}
