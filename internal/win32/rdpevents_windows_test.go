//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package win32

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

// The dispids of the events come from the control's type information.
// Skipped where the control is not registered.
func TestRDPEventIDs(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procOleInitialize.Call(0)
	if int32(hr) < 0 && hr != 1 {
		t.Skipf("OleInitialize: %#x", hr)
	}
	defer ole32.NewProc("OleUninitialize").Call()

	var unk uintptr
	for _, clsid := range rdpCLSIDs {
		hr, _, _ := procCoCreate.Call(uintptr(unsafe.Pointer(&clsid)), 0, 1,
			uintptr(unsafe.Pointer(&iidRDPUnknown)), uintptr(unsafe.Pointer(&unk)))
		if int32(hr) >= 0 && unk != 0 {
			break
		}
	}
	if unk == 0 {
		t.Skip("no RDP control")
	}
	defer rdpRelease(unk)
	ids, err := rdpEventIDs(unk)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int32{}
	for id, name := range ids {
		got[name] = id
	}
	t.Logf("event dispids: %v", got)
	for _, name := range []string{"OnConnected", "OnLoginComplete", "OnLogonError", "OnDisconnected"} {
		if _, ok := got[name]; !ok {
			t.Errorf("no dispid for %s", name)
		}
	}
}

// The sink's Invoke passes the event's name and first argument on across
// COM integer variant types, and stops once the control is closed.
func TestRDPSinkInvoke(t *testing.T) {
	initRDPSinkVtable()
	type ev struct {
		name string
		arg  int32
	}
	var log []ev
	var reason int32
	var logonErr int32
	var loginDone int
	r := &RDP{
		disp: 1,
		events: map[int32]string{
			1: "OnLoginComplete",
			2: "OnLogonError",
			4: "OnDisconnected",
		},
	}
	r.OnEvent = func(name string, arg int32) { log = append(log, ev{name, arg}) }
	r.OnLoginComplete = func() { loginDone++ }
	r.OnLogonError = func(code int32) { logonErr = code }
	r.OnDisconnected = func(n int32) { reason = n }
	s := &rdpSink{vtbl: &rdpSinkVT, r: r}

	arg := rdpVariant{vt: rdpVTI4, val: 2308}
	dp := rdpDispParams{rgvarg: &arg, cArgs: 1}
	syscall.SyscallN(rdpSinkVT[6], uintptr(unsafe.Pointer(s)), 4, 0, 0, 1, uintptr(unsafe.Pointer(&dp)), 0, 0, 0)
	syscall.SyscallN(rdpSinkVT[6], uintptr(unsafe.Pointer(s)), 99, 0, 0, 1, 0, 0, 0, 0)
	if reason != 2308 || len(log) != 2 || log[0] != (ev{"OnDisconnected", 2308}) || log[1] != (ev{"dispid 99", 0}) {
		t.Fatalf("reason %d, events %+v", reason, log)
	}

	// Test VT_I2 sign extension (including upper garbage bits), VT_UI4, VT_INT, VT_UINT, and right-to-left rgvarg order.
	negI2 := int16(-2)
	i2Arg := rdpVariant{vt: rdpVTI2, val: uintptr(uint16(negI2)) | 0xdead00000000}
	dpI2 := rdpDispParams{rgvarg: &i2Arg, cArgs: 1}
	syscall.SyscallN(rdpSinkVT[6], uintptr(unsafe.Pointer(s)), 2, 0, 0, 1, uintptr(unsafe.Pointer(&dpI2)), 0, 0, 0)
	if logonErr != -2 {
		t.Errorf("VT_I2 logonErr = %d, want -2", logonErr)
	}

	for _, tc := range []struct {
		vt   uint16
		val  uintptr
		want int32
	}{
		{rdpVTUI4, 516, 516},
		{rdpVTINT, 42, 42},
		{rdpVTUINT, 77, 77},
	} {
		// Pass 2 args in reverse COM order: rgvarg[0] is arg1 (ignored), rgvarg[1] is arg0.
		args := [2]rdpVariant{
			{vt: rdpVTI4, val: 9999},
			{vt: tc.vt, val: tc.val},
		}
		dpMulti := rdpDispParams{rgvarg: &args[0], cArgs: 2}
		syscall.SyscallN(rdpSinkVT[6], uintptr(unsafe.Pointer(s)), 4, 0, 0, 1, uintptr(unsafe.Pointer(&dpMulti)), 0, 0, 0)
		if reason != tc.want {
			t.Errorf("vt %d: reason = %d, want %d", tc.vt, reason, tc.want)
		}
	}

	syscall.SyscallN(rdpSinkVT[6], uintptr(unsafe.Pointer(s)), 1, 0, 0, 1, 0, 0, 0, 0)
	if loginDone != 1 {
		t.Errorf("loginDone = %d, want 1", loginDone)
	}

	countBeforeClose := len(log)
	r.disp = 0 // closed: nothing more
	syscall.SyscallN(rdpSinkVT[6], uintptr(unsafe.Pointer(s)), 4, 0, 0, 1, uintptr(unsafe.Pointer(&dp)), 0, 0, 0)
	if len(log) != countBeforeClose {
		t.Errorf("event after close: %+v", log)
	}
}
