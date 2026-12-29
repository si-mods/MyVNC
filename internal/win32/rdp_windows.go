// SPDX-License-Identifier: GPL-2.0-or-later

//go:build windows

package win32

// Embedded Microsoft Remote Desktop (mstscax) host: an ActiveX control in a
// child window, driven through IDispatch. Windows only; the control brings
// its own NLA, graphics codecs, audio and clipboard.

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	ole32    = syscall.NewLazyDLL("ole32.dll")
	oleaut32 = syscall.NewLazyDLL("oleaut32.dll")

	procOleInitialize = ole32.NewProc("OleInitialize")
	procCoCreate      = ole32.NewProc("CoCreateInstance")
	procSysAllocStr   = oleaut32.NewProc("SysAllocString")
	procSysFreeStr    = oleaut32.NewProc("SysFreeString")
	procSysStringLen  = oleaut32.NewProc("SysStringLen")

	procMoveWindow   = user32.NewProc("MoveWindow")
	rdpSetParent     = user32.NewProc("SetParent")
	rdpSetFocus      = user32.NewProc("SetFocus")
	rdpSetWindowPos  = user32.NewProc("SetWindowPos")
	rdpGetWindowLong = user32.NewProc("GetWindowLongPtrW")
	rdpGetFocus      = user32.NewProc("GetFocus")
	rdpSendMessage   = user32.NewProc("SendMessageW")
)

type rdpGUID struct {
	Data1        uint32
	Data2, Data3 uint16
	Data4        [8]byte
}

var (
	iidRDPUnknown     = rdpGUID{0, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidRDPNull        rdpGUID
	iidRDPIDispatch   = rdpGUID{0x00020400, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidRDPClientSite  = rdpGUID{0x00000118, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidRDPInPlaceSite = rdpGUID{0x00000119, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidRDPOleObject   = rdpGUID{0x00000112, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidRDPOleWindow   = rdpGUID{0x00000113, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidRDPInPlaceObj  = rdpGUID{0x00000117, 0, 0, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	// IMsRdpExtendedSettings, which holds ZoomLevel.
	iidRDPExtSettings = rdpGUID{0x302D8188, 0x0052, 0x4807, [8]byte{0x80, 0x6A, 0x36, 0x2B, 0x62, 0x8F, 0x9A, 0xC5}}
	// IMsRdpClientNonScriptable3, which holds UIParentWindowHandle and PromptForCredentials.
	iidRDPNonScriptable3 = rdpGUID{0xB3378D90, 0x0728, 0x45C7, [8]byte{0x8E, 0xD7, 0xB6, 0x15, 0x9F, 0xB9, 0x22, 0x19}}
)

// CLSIDs of the Microsoft RDP Client Control, newest first. The v12 one
// works on Windows 11 24H2+; the others cover older mstscax builds.
var rdpCLSIDs = []rdpGUID{
	{0x3F859AA3, 0xC2D4, 0x4FAA, [8]byte{0xB0, 0xE4, 0xFD, 0x0C, 0x9C, 0x4E, 0x5E, 0x3A}},
	{0x1DF7C823, 0xB2D4, 0x4B54, [8]byte{0x97, 0x5A, 0xF2, 0xAC, 0x5D, 0x7C, 0xF8, 0xB8}},
	{0x22A7E88C, 0x5BF5, 0x4DE6, [8]byte{0xB6, 0x87, 0x60, 0xF7, 0x33, 0x1D, 0xF1, 0x90}},
	{0xC0EFA91A, 0xEEB7, 0x41C7, [8]byte{0x97, 0xFA, 0xF0, 0xED, 0x64, 0x5E, 0xFB, 0x24}},
	{0x5F681803, 0x2900, 0x4C43, [8]byte{0xA1, 0xCC, 0xCF, 0x40, 0x54, 0x04, 0xA6, 0x76}},
}

const (
	rdpSOK          = 0
	rdpENoInterface = 0x80004002
	rdpENotImpl     = 0x80004001
	rdpEUnexpected  = 0x8000ffff

	rdpDispMethod  = 1
	rdpDispGet     = 2
	rdpDispPut     = 4
	rdpVTBSTR      = 8
	rdpVTI4        = 3
	rdpVTBOOL      = 11
	rdpVTUI4       = 19
	rdpDispPropPut = -3

	rdpOleInPlaceActivate = ^uintptr(4) // OLEIVERB_INPLACEACTIVATE (-5)
)

var (
	rdpOleOnce sync.Once
	rdpOleErr  error
)

// rdpOleInit initializes OLE on the calling thread once; the UI thread must
// keep creating and driving the control.
func rdpOleInit() error {
	rdpOleOnce.Do(func() {
		runtime.LockOSThread()
		hr, _, _ := procOleInitialize.Call(0)
		if int32(hr) < 0 && hr != 1 { // S_FALSE is already initialized
			rdpOleErr = fmt.Errorf("win32: OleInitialize: %#x", hr)
		}
	})
	return rdpOleErr
}

type rdpVariant struct {
	vt         uint16
	r1, r2, r3 uint16
	val        uintptr
	_          uintptr
}

type rdpExcepInfo struct {
	wCode             uint16
	wReserved         uint16
	bstrSource        uintptr
	bstrDescription   uintptr
	bstrHelpFile      uintptr
	dwHelpContext     uint32
	pvReserved        uintptr
	pfnDeferredFillIn uintptr
	scode             int32
}

type rdpDispParams struct {
	rgvarg            *rdpVariant
	rgdispidNamedArgs *int32
	cArgs             uint32
	cNamedArgs        uint32
}

// rdpExcepError represents a COM DISP_E_EXCEPTION returned by IDispatch::Invoke.
type rdpExcepError struct {
	name  string
	msg   string
	scode uint32
}

func (e *rdpExcepError) Error() string {
	return fmt.Sprintf("win32: RDP %s: %s (scode %#x)", e.name, e.msg, e.scode)
}

// rdpRelease calls IUnknown::Release on a non-nil COM interface pointer.
func rdpRelease(unk uintptr) {
	if unk == 0 {
		return
	}
	vt := (*[3]uintptr)(native(*(*uintptr)(native(unk))))
	syscall.SyscallN(vt[2], unk)
}

func rdpHR(hr uintptr) error {
	if int32(hr) < 0 {
		return syscall.Errno(hr)
	}
	return nil
}

func rdpBSTR(s string) uintptr {
	p, _ := syscall.UTF16PtrFromString(s)
	r, _, _ := procSysAllocStr.Call(uintptr(unsafe.Pointer(p)))
	return r
}

func rdpBSTRString(p uintptr) string {
	if p == 0 {
		return ""
	}
	n, _, _ := procSysStringLen.Call(p)
	if n == 0 {
		return ""
	}
	b := unsafe.Slice((*uint16)(native(p)), n)
	return syscall.UTF16ToString(b)
}

func rdpInvoke(disp uintptr, name string, flags uint32, args ...rdpVariant) (uintptr, error) {
	obj := *(*uintptr)(native(disp))
	vtbl := (*[16]uintptr)(native(obj))
	np, _ := syscall.UTF16PtrFromString(name)
	names := []*uint16{np}
	var id int32
	hr, _, _ := syscall.SyscallN(vtbl[5], disp, uintptr(unsafe.Pointer(&iidRDPNull)),
		uintptr(unsafe.Pointer(&names[0])), 1, 0, uintptr(unsafe.Pointer(&id)))
	if err := rdpHR(hr); err != nil {
		return 0, fmt.Errorf("win32: RDP %s: %w", name, err)
	}
	var dp rdpDispParams
	vs := make([]rdpVariant, len(args))
	for i := range args {
		vs[i] = args[len(args)-1-i] // COM passes arguments right to left
	}
	if len(args) > 0 {
		dp.rgvarg = &vs[0]
		dp.cArgs = uint32(len(args))
	}
	if flags == rdpDispPut {
		dp.cNamedArgs = 1
		nm := int32(rdpDispPropPut)
		dp.rgdispidNamedArgs = &nm
	}
	var res rdpVariant
	var ei rdpExcepInfo
	hr, _, _ = syscall.SyscallN(vtbl[6], disp, uintptr(id), 0, 0, uintptr(flags),
		uintptr(unsafe.Pointer(&dp)), uintptr(unsafe.Pointer(&res)), uintptr(unsafe.Pointer(&ei)))
	if err := rdpHR(hr); err != nil {
		if uint32(hr) == 0x80020009 { // DISP_E_EXCEPTION
			msg := rdpBSTRString(ei.bstrDescription)
			if msg == "" {
				msg = "exception"
			}
			procSysFreeStr.Call(ei.bstrDescription)
			procSysFreeStr.Call(ei.bstrSource)
			procSysFreeStr.Call(ei.bstrHelpFile)
			return 0, &rdpExcepError{name: name, msg: msg, scode: uint32(ei.scode)}
		}
		return 0, fmt.Errorf("win32: RDP %s: %w", name, err)
	}
	return res.val, nil
}

func rdpPutStr(d uintptr, name, v string) error {
	bstr := rdpBSTR(v)
	if bstr != 0 {
		defer procSysFreeStr.Call(bstr)
	}
	_, err := rdpInvoke(d, name, rdpDispPut, rdpVariant{vt: rdpVTBSTR, val: bstr})
	return err
}

func rdpPutInt(d uintptr, name string, v int32) error {
	_, err := rdpInvoke(d, name, rdpDispPut, rdpVariant{vt: rdpVTI4, val: uintptr(v)})
	return err
}

func rdpPutBool(d uintptr, name string, v bool) error {
	x := uintptr(0)
	if v {
		x = 0xffff
	}
	_, err := rdpInvoke(d, name, rdpDispPut, rdpVariant{vt: rdpVTBOOL, val: x})
	return err
}

func rdpGet(d uintptr, name string) (uintptr, error) {
	return rdpInvoke(d, name, rdpDispGet)
}

func rdpMethod(d uintptr, name string) error {
	_, err := rdpInvoke(d, name, rdpDispMethod)
	return err
}

// COM client/in-place site objects.

type rdpComObj struct {
	vtbl  *[32]uintptr
	refs  int32
	hwnd  uintptr
	other *rdpComObj
}

func rdpObj(this uintptr) *rdpComObj { return (*rdpComObj)(native(this)) }

func rdpGUIDEquals(a, b *rdpGUID) bool {
	pa := (*[16]byte)(unsafe.Pointer(a))
	pb := (*[16]byte)(unsafe.Pointer(b))
	for i := range 16 {
		if pa[i] != pb[i] {
			return false
		}
	}
	return true
}

func rdpQI(this, riid, out uintptr) uintptr {
	o := rdpObj(this)
	if out == 0 {
		return rdpENoInterface
	}
	if rdpGUIDEquals((*rdpGUID)(native(riid)), &iidRDPUnknown) {
		*(*uintptr)(native(out)) = this
		return rdpSOK
	}
	if o.other != nil {
		if rdpGUIDEquals((*rdpGUID)(native(riid)), &iidRDPClientSite) ||
			rdpGUIDEquals((*rdpGUID)(native(riid)), &iidRDPInPlaceSite) {
			*(*uintptr)(native(out)) = uintptr(unsafe.Pointer(o.other))
			return rdpSOK
		}
	}
	*(*uintptr)(native(out)) = 0
	return rdpENoInterface
}

func rdpSiteAddRef(uintptr) uintptr  { return 2 }
func rdpSiteRelease(uintptr) uintptr { return 1 }

func rdpSaveObject(uintptr) uintptr                            { return rdpSOK }
func rdpGetMoniker(uintptr, uintptr, uintptr, uintptr) uintptr { return rdpENotImpl }
func rdpGetContainer(uintptr, uintptr) uintptr                 { return rdpENoInterface }
func rdpShowObject(uintptr) uintptr                            { return rdpSOK }
func rdpOnShowWindow(uintptr, uintptr) uintptr                 { return rdpSOK }
func rdpReqLayout(uintptr) uintptr                             { return rdpENotImpl }

func rdpSiteGetWindow(this, out uintptr) uintptr {
	*(*uintptr)(native(out)) = rdpObj(this).hwnd
	return rdpSOK
}
func rdpContextHelp(uintptr, uintptr) uintptr { return rdpSOK }
func rdpCanActivate(uintptr) uintptr          { return rdpSOK }
func rdpOnActivate(uintptr) uintptr           { return rdpSOK }
func rdpOnUIActivate(uintptr) uintptr         { return rdpSOK }

func rdpGetWindowContext(this, ppFrame, ppDoc, pos, clip, frameInfo uintptr) uintptr {
	o := rdpObj(this)
	if ppFrame != 0 {
		*(*uintptr)(native(ppFrame)) = 0
	}
	if ppDoc != 0 {
		*(*uintptr)(native(ppDoc)) = 0
	}
	if pos != 0 {
		r := (*[4]int32)(native(pos))
		r[0], r[1], r[2], r[3] = 0, 0, 1920, 1080
	}
	if clip != 0 && pos != 0 {
		*(*[4]int32)(native(clip)) = *(*[4]int32)(native(pos))
	}
	if frameInfo != 0 {
		b := (*[4]uintptr)(native(frameInfo))
		b[0], b[1], b[2], b[3] = 32, 0, o.hwnd, 0
	}
	return rdpSOK
}

func rdpInPlaceScroll(uintptr, uintptr) uintptr   { return rdpSOK }
func rdpOnUIDeactivate(uintptr, uintptr) uintptr  { return rdpSOK }
func rdpOnInPlaceDeactivate(uintptr) uintptr      { return rdpSOK }
func rdpDiscardUndo(uintptr) uintptr              { return rdpSOK }
func rdpDeactivateUndo(uintptr) uintptr           { return rdpSOK }
func rdpOnPosRectChange(uintptr, uintptr) uintptr { return rdpSOK }

var (
	rdpSiteVTOnce sync.Once
	rdpSiteVT     [32]uintptr
	rdpInPlaceVT  [32]uintptr
)

func initRDPSiteVtables() {
	rdpSiteVTOnce.Do(func() {
		qi := syscall.NewCallback(rdpQI)
		addRef := syscall.NewCallback(rdpSiteAddRef)
		release := syscall.NewCallback(rdpSiteRelease)

		rdpSiteVT[0] = qi
		rdpSiteVT[1] = addRef
		rdpSiteVT[2] = release
		rdpSiteVT[3] = syscall.NewCallback(rdpSaveObject)
		rdpSiteVT[4] = syscall.NewCallback(rdpGetMoniker)
		rdpSiteVT[5] = syscall.NewCallback(rdpGetContainer)
		rdpSiteVT[6] = syscall.NewCallback(rdpShowObject)
		rdpSiteVT[7] = syscall.NewCallback(rdpOnShowWindow)
		rdpSiteVT[8] = syscall.NewCallback(rdpReqLayout)

		rdpInPlaceVT[0] = qi
		rdpInPlaceVT[1] = addRef
		rdpInPlaceVT[2] = release
		rdpInPlaceVT[3] = syscall.NewCallback(rdpSiteGetWindow)
		rdpInPlaceVT[4] = syscall.NewCallback(rdpContextHelp)
		rdpInPlaceVT[5] = syscall.NewCallback(rdpCanActivate)
		rdpInPlaceVT[6] = syscall.NewCallback(rdpOnActivate)
		rdpInPlaceVT[7] = syscall.NewCallback(rdpOnUIActivate)
		rdpInPlaceVT[8] = syscall.NewCallback(rdpGetWindowContext)
		rdpInPlaceVT[9] = syscall.NewCallback(rdpInPlaceScroll)
		rdpInPlaceVT[10] = syscall.NewCallback(rdpOnUIDeactivate)
		rdpInPlaceVT[11] = syscall.NewCallback(rdpOnInPlaceDeactivate)
		rdpInPlaceVT[12] = syscall.NewCallback(rdpDiscardUndo)
		rdpInPlaceVT[13] = syscall.NewCallback(rdpDeactivateUndo)
		rdpInPlaceVT[14] = syscall.NewCallback(rdpOnPosRectChange)
	})
}

// RDP is an embedded Microsoft Remote Desktop client. All methods must run
// on the UI thread that created it.
type RDP struct {
	host, parent, ctrl uintptr
	disp               uintptr // IDispatch of the client
	ole                uintptr // IOleObject
	inPlace            uintptr // IOleInPlaceObject
	site, ip           *rdpComObj
	visible            bool
	appliedW, appliedH int32
	appliedScale       int32 // the scale asked for last; 0 follows the window's DPI
	scale              int32 // desktop scale factor last sent, percent
	fixedW, fixedH     int32 // desktop size for Connect; 0 takes the window's

	// Events of the control, on the UI thread. OnEvent gets each one, with
	// its name (or "dispid N") and its first argument, for the log.
	OnEvent         func(name string, arg int32)
	OnLoginComplete func()
	OnLogonError    func(code int32)
	OnDisconnected  func(reason int32)
	// AdviseErr says why the events are not connected, nil when they are.
	AdviseErr error

	events map[int32]string // dispid to event name, from the type information
	sink   *rdpSink
	cp     uintptr // IConnectionPoint of the events
	cookie uint32
}

// NewRDP creates the control in a child window of parent, at the given
// client rectangle, and leaves it hidden until Connect.
func NewRDP(parent uintptr) (*RDP, error) {
	if err := rdpOleInit(); err != nil {
		return nil, err
	}
	initRDPSiteVtables()
	cls, _ := syscall.UTF16PtrFromString("STATIC")
	title, _ := syscall.UTF16PtrFromString("")
	host, _, errno := procCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)),
		0x40000000|0x10000000|0x02000000, // WS_CHILD|WS_VISIBLE|WS_CLIPCHILDREN
		0, 0, 640, 480, parent, 0, 0, 0)
	if host == 0 {
		return nil, fmt.Errorf("win32: RDP host window: %w", errno)
	}
	// Keep mygo from painting over the native child.
	const wsClipChildren = 0x02000000
	if style, _, _ := rdpGetWindowLong.Call(parent, ^uintptr(15)); style != 0 {
		procSetWindowLongPtrW.Call(parent, ^uintptr(15), style|wsClipChildren)
	}
	r := &RDP{parent: parent, host: host}
	procShowWindow.Call(host, 0) // SW_HIDE

	var created uintptr
	hr := ^uintptr(0)
	for _, clsid := range rdpCLSIDs {
		hr, _, _ = procCoCreate.Call(uintptr(unsafe.Pointer(&clsid)), 0, 1,
			uintptr(unsafe.Pointer(&iidRDPUnknown)), uintptr(unsafe.Pointer(&created)))
		if int32(hr) >= 0 && created != 0 {
			break
		}
	}
	if created == 0 {
		procDestroyWindow.Call(host)
		return nil, fmt.Errorf("win32: RDP control not available: %#x", hr)
	}
	defer rdpRelease(created)

	obj := *(*uintptr)(native(created))
	vt := (*[16]uintptr)(native(obj))
	var disp uintptr
	hr, _, _ = syscall.SyscallN(vt[0], created, uintptr(unsafe.Pointer(&iidRDPIDispatch)), uintptr(unsafe.Pointer(&disp)))
	if err := rdpHR(hr); err != nil || disp == 0 {
		rdpRelease(disp)
		procDestroyWindow.Call(host)
		if err != nil {
			return nil, fmt.Errorf("win32: RDP IDispatch: %w", err)
		}
		return nil, errors.New("win32: RDP IDispatch: nil interface")
	}
	var ole uintptr
	hr, _, _ = syscall.SyscallN(vt[0], created, uintptr(unsafe.Pointer(&iidRDPOleObject)), uintptr(unsafe.Pointer(&ole)))
	if err := rdpHR(hr); err != nil || ole == 0 {
		rdpRelease(ole)
		rdpRelease(disp)
		procDestroyWindow.Call(host)
		if err != nil {
			return nil, fmt.Errorf("win32: RDP IOleObject: %w", err)
		}
		return nil, errors.New("win32: RDP IOleObject: nil interface")
	}
	r.disp, r.ole = disp, ole

	r.site = &rdpComObj{vtbl: &rdpSiteVT, hwnd: host}
	r.ip = &rdpComObj{vtbl: &rdpInPlaceVT, hwnd: host, other: r.site}
	r.site.other = r.ip

	ovt := (*[32]uintptr)(native(*(*uintptr)(native(ole))))
	hr, _, _ = syscall.SyscallN(ovt[3], ole, uintptr(unsafe.Pointer(r.site))) // SetClientSite
	if err := rdpHR(hr); err != nil {
		r.Close()
		return nil, fmt.Errorf("win32: RDP SetClientSite: %w", err)
	}
	rect := [4]int32{0, 0, 640, 480}
	hr, _, _ = syscall.SyscallN(ovt[11], ole, rdpOleInPlaceActivate, 0,
		uintptr(unsafe.Pointer(r.site)), 0, host, uintptr(unsafe.Pointer(&rect)))
	if err := rdpHR(hr); err != nil {
		r.Close()
		return nil, fmt.Errorf("win32: RDP DoVerb: %w", err)
	}

	// The control's window exists after in-place activation.
	var ow uintptr
	hr, _, _ = syscall.SyscallN(vt[0], created, uintptr(unsafe.Pointer(&iidRDPOleWindow)), uintptr(unsafe.Pointer(&ow)))
	if err := rdpHR(hr); err != nil || ow == 0 {
		rdpRelease(ow)
		r.Close()
		if err != nil {
			return nil, fmt.Errorf("win32: RDP IOleWindow: %w", err)
		}
		return nil, errors.New("win32: RDP IOleWindow: nil interface")
	}
	defer rdpRelease(ow)

	owvt := (*[16]uintptr)(native(*(*uintptr)(native(ow))))
	var hwnd uintptr
	hr, _, _ = syscall.SyscallN(owvt[3], ow, uintptr(unsafe.Pointer(&hwnd)))
	if err := rdpHR(hr); err != nil || hwnd == 0 {
		r.Close()
		if err != nil {
			return nil, fmt.Errorf("win32: RDP window: %w", err)
		}
		return nil, errors.New("win32: RDP window: nil handle")
	}
	r.ctrl = hwnd
	// Keep it inside the host and let it fill it.
	rdpSetParent.Call(r.ctrl, host)
	var ip uintptr
	hr, _, _ = syscall.SyscallN(vt[0], created, uintptr(unsafe.Pointer(&iidRDPInPlaceObj)), uintptr(unsafe.Pointer(&ip)))
	if int32(hr) >= 0 && ip != 0 {
		r.inPlace = ip
	}
	r.Fit(0, 0, 640, 480)
	r.AdviseErr = r.advise(created)
	return r, nil
}

// configureNonScriptable sets IMsRdpClientNonScriptable2/3 properties that are
// not exposed through IDispatch: parent window for CredUI dialogs and keeping
// PromptForCredentials off so CredSSP only prompts when NLA needs credentials.
func (r *RDP) configureNonScriptable() (hrParent, hrPrompt uintptr, ok bool) {
	if r.disp == 0 {
		return 0, 0, false
	}
	var ns3 uintptr
	vt := (*[3]uintptr)(native(*(*uintptr)(native(r.disp))))
	hr, _, _ := syscall.SyscallN(vt[0], r.disp, uintptr(unsafe.Pointer(&iidRDPNonScriptable3)), uintptr(unsafe.Pointer(&ns3)))
	if int32(hr) < 0 || ns3 == 0 {
		return 0, 0, false
	}
	defer rdpRelease(ns3)
	nsvt := (*[32]uintptr)(native(*(*uintptr)(native(ns3))))
	if r.parent != 0 {
		hrParent, _, _ = syscall.SyscallN(nsvt[15], ns3, r.parent) // put_UIParentWindowHandle
	}
	hrPrompt, _, _ = syscall.SyscallN(nsvt[19], ns3, 0) // put_PromptForCredentials
	return hrParent, hrPrompt, true
}

// SetDesktop fixes the desktop size Connect asks for. Without it, or with
// a size of 0, Connect takes the size of the window.
func (r *RDP) SetDesktop(w, h int32) { r.fixedW, r.fixedH = w, h }

// Connect configures the endpoint and starts the session. password may be
// empty, in which case the control prompts.
func (r *RDP) Connect(host string, port int, user, password, domain string) error {
	if r.disp == 0 {
		return errors.New("win32: RDP client is closed")
	}
	if err := rdpPutStr(r.disp, "Server", host); err != nil {
		return err
	}
	if user != "" {
		_ = rdpPutStr(r.disp, "UserName", user)
	}
	if domain != "" {
		_ = rdpPutStr(r.disp, "Domain", domain)
	}
	adv, err := rdpGet(r.disp, "AdvancedSettings2")
	if err == nil && adv != 0 {
		defer rdpRelease(adv)
		_ = rdpPutInt(adv, "RDPPort", int32(port))
		_ = rdpPutInt(adv, "AuthenticationLevel", 0) // no certificate prompt
		_ = rdpPutBool(adv, "EnableCredSspSupport", true)
		_ = rdpPutBool(adv, "SmartSizing", true)
		if password != "" {
			_ = rdpPutStr(adv, "ClearTextPassword", password)
		}
	}
	_, _, _ = r.configureNonScriptable()
	// DesktopWidth and DesktopHeight are the control's own properties, not
	// AdvancedSettings': set there, they were ignored and the control took
	// its window's size.
	if w, h := r.initialDesktopSize(); w > 0 && h > 0 {
		_ = rdpPutInt(r.disp, "DesktopWidth", w)
		_ = rdpPutInt(r.disp, "DesktopHeight", h)
		// The session starts at this size and 100%: a resize to the same
		// sends nothing.
		r.appliedW, r.appliedH, r.appliedScale = w, h, 100
	}
	procShowWindow.Call(r.host, 5) // SW_SHOW
	r.visible = true
	return rdpMethod(r.disp, "Connect")
}

func (r *RDP) initialDesktopSize() (int32, int32) {
	var cr [4]int32
	if r.fixedW > 0 && r.fixedH > 0 {
		cr[2], cr[3] = r.fixedW, r.fixedH
	} else {
		if r.host != 0 {
			procGetClientRect.Call(r.host, uintptr(unsafe.Pointer(&cr)))
		}
		if (cr[2] <= 0 || cr[3] <= 0) && r.parent != 0 {
			procGetClientRect.Call(r.parent, uintptr(unsafe.Pointer(&cr)))
		}
	}
	if cr[2] <= 0 || cr[3] <= 0 {
		return 0, 0
	}
	return min(max(cr[2]&^1, 200), 8192), min(max(cr[3], 200), 8192)
}

// Connected reports the control's Connected property (false on error).
func (r *RDP) Connected() bool {
	if r.disp == 0 {
		return false
	}
	v, err := rdpGet(r.disp, "Connected")
	return err == nil && v != 0
}

// RemoteSize is the size the server negotiated, 0 before a session.
func (r *RDP) RemoteSize() (w, h int32) {
	if r.disp == 0 {
		return 0, 0
	}
	a, err := rdpGet(r.disp, "DesktopWidth")
	if err == nil {
		w = int32(a)
	}
	b, err := rdpGet(r.disp, "DesktopHeight")
	if err == nil {
		h = int32(b)
	}
	return w, h
}

// Fit moves the host window to the client rectangle (x, y, w, h) and sizes
// the control to fill it.
func (r *RDP) Fit(x, y, w, h int32) {
	if r.host == 0 || w <= 0 || h <= 0 {
		return
	}
	procMoveWindow.Call(r.host, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 1)
	if r.ctrl == 0 {
		return
	}
	procMoveWindow.Call(r.ctrl, 0, 0, uintptr(w), uintptr(h), 1)
	if r.inPlace != 0 {
		pos := [4]int32{0, 0, w, h}
		vt := (*[16]uintptr)(native(*(*uintptr)(native(r.inPlace))))
		syscall.SyscallN(vt[7], r.inPlace, uintptr(unsafe.Pointer(&pos)), uintptr(unsafe.Pointer(&pos)))
	}
}

// ResizeRemoteNow asks the session to change its desktop size to the
// size given. SmartSizing stays on as a fallback for servers that do not
// support dynamic resize. scale is the desktop scale in percent; 0 follows
// the DPI of the window. It returns true when a call was made.
func (r *RDP) ResizeRemoteNow(w, h, scale int32) (bool, error) {
	if r.disp == 0 || w <= 0 || h <= 0 || (w == r.appliedW && h == r.appliedH && scale == r.appliedScale) {
		return false, nil
	}
	if !r.Connected() {
		return false, nil
	}
	dpi := int32(96)
	if v, _, _ := procGetDpiForWindow.Call(r.ctrl); v != 0 {
		dpi = int32(v)
	}
	want := scale
	if scale > 0 {
		dpi = scaleDPI(scale)
	}
	scale, device, mmW, mmH := rdpDisplayScale(dpi, w, h)
	_, err := rdpInvoke(r.disp, "UpdateSessionDisplaySettings", rdpDispMethod,
		rdpVariant{vt: rdpVTUI4, val: uintptr(w)},
		rdpVariant{vt: rdpVTUI4, val: uintptr(h)},
		rdpVariant{vt: rdpVTUI4, val: uintptr(mmW)},
		rdpVariant{vt: rdpVTUI4, val: uintptr(mmH)},
		rdpVariant{vt: rdpVTUI4, val: 0}, // orientation
		rdpVariant{vt: rdpVTUI4, val: uintptr(scale)},
		rdpVariant{vt: rdpVTUI4, val: uintptr(device)})
	r.scale = scale
	// The control applies the size but reports E_UNEXPECTED (0x8000ffff)
	// on this mstscax build; the remote desktop does change, verified live.
	var excep *rdpExcepError
	if err != nil && (!errors.As(err, &excep) || excep.scode != rdpEUnexpected) {
		return true, err
	}
	r.appliedW, r.appliedH, r.appliedScale = w, h, want
	return true, nil
}

// DPIPercent is the DPI of the control's window as a percent of 96.
func (r *RDP) DPIPercent() int32 {
	dpi := int32(96)
	if v, _, _ := procGetDpiForWindow.Call(r.ctrl); v != 0 {
		dpi = int32(v)
	}
	return dpi * 100 / 96
}

// Scale is the desktop scale factor last sent, in percent; 0 before.
func (r *RDP) Scale() int32 { return r.scale }

// SetZoom zooms the remote desktop by percent on this side, as the Zoom
// entries of mstsc's window menu do: for servers that ignore the desktop
// scale factor. 100 turns it off.
func (r *RDP) SetZoom(percent int32) error {
	if r.disp == 0 {
		return errors.New("win32: RDP control not created")
	}
	vt := (*[3]uintptr)(native(*(*uintptr)(native(r.disp))))
	var ext uintptr
	hr, _, _ := syscall.SyscallN(vt[0], r.disp, uintptr(unsafe.Pointer(&iidRDPExtSettings)), uintptr(unsafe.Pointer(&ext)))
	if err := rdpHR(hr); err != nil || ext == 0 {
		rdpRelease(ext)
		if err != nil {
			return fmt.Errorf("win32: RDP IMsRdpExtendedSettings: %w", err)
		}
		return errors.New("win32: RDP IMsRdpExtendedSettings: nil interface")
	}
	defer rdpRelease(ext)
	evt := (*[5]uintptr)(native(*(*uintptr)(native(ext))))
	name := rdpBSTR("ZoomLevel")
	if name != 0 {
		defer procSysFreeStr.Call(name)
	}
	v := rdpVariant{vt: rdpVTUI4, val: uintptr(percent)}
	hr, _, _ = syscall.SyscallN(evt[3], ext, name, uintptr(unsafe.Pointer(&v))) // put_Property
	if err := rdpHR(hr); err != nil {
		return fmt.Errorf("win32: RDP ZoomLevel: %w", err)
	}
	return nil
}

// SetSmartSizing turns scaling of the remote desktop to the control's size
// on or off. The control applies it at its next resize, so the control is
// resized by a pixel and back.
func (r *RDP) SetSmartSizing(on bool) error {
	if r.disp == 0 {
		return errors.New("win32: RDP control not created")
	}
	adv, err := rdpGet(r.disp, "AdvancedSettings2")
	if err != nil {
		return err
	}
	if adv == 0 {
		return errors.New("win32: RDP AdvancedSettings2 missing")
	}
	defer rdpRelease(adv)
	if err := rdpPutBool(adv, "SmartSizing", on); err != nil {
		return err
	}
	if r.ctrl != 0 {
		var cr [4]int32
		procGetClientRect.Call(r.ctrl, uintptr(unsafe.Pointer(&cr)))
		if cr[2] > 1 && cr[3] > 0 {
			procMoveWindow.Call(r.ctrl, 0, 0, uintptr(cr[2]-1), uintptr(cr[3]), 1)
			procMoveWindow.Call(r.ctrl, 0, 0, uintptr(cr[2]), uintptr(cr[3]), 1)
		}
	}
	return nil
}

// Raise puts the host above the app's drawing surface. mygo re-raises its
// own child window, so call this from the frame that shows the session.
func (r *RDP) Raise() {
	if r.host != 0 {
		const swpNoSize, swpNoMove, swpNoActivate = 0x0001, 0x0002, 0x0010
		rdpSetWindowPos.Call(r.host, 0, 0, 0, 0, 0, swpNoSize|swpNoMove|swpNoActivate)
	}
}

// Show shows or hides the embedded client. Hiding it gives the keyboard
// back to the parent window when the client had it: a hidden window keeps
// the focus otherwise.
func (r *RDP) Show(show bool) {
	if r.host == 0 {
		return
	}
	n := uintptr(0)
	if show {
		n = 5
	}
	if !show {
		if f, _, _ := rdpGetFocus.Call(); f != 0 {
			if f == r.host || isChild(r.host, f) {
				rdpSetFocus.Call(r.parent)
			}
		}
	}
	procShowWindow.Call(r.host, n)
	r.visible = show
}

// ReleaseKeys sends the client a release of each modifier key held down,
// while it has the keyboard. Call it before Show(false) when the user
// switches away with a shortcut: the client took the modifiers' presses,
// and their releases would go to another window and leave the keys down
// on the server. A message sent to the client's own window is the one way
// in that needs no injected input.
func (r *RDP) ReleaseKeys() {
	if r.host == 0 {
		return
	}
	f, _, _ := rdpGetFocus.Call()
	if f == 0 {
		return
	}
	if f != r.host && !isChild(r.host, f) {
		return // the client has not got the keyboard: it took no presses
	}
	var st [256]byte
	procGetKeyboardState.Call(uintptr(unsafe.Pointer(&st)))
	for _, u := range modifierUps(&st) {
		rdpSendMessage.Call(f, uintptr(u.msg), uintptr(u.vk), u.lParam)
	}
}

// Focus gives the keyboard to the client.
func (r *RDP) Focus() {
	if r.ctrl != 0 {
		rdpSetFocus.Call(r.ctrl)
	}
}

// Close disconnects, releases the control and destroys the host window.
func (r *RDP) Close() {
	r.unadvise() // no events while it closes
	r.Show(false)
	if r.disp != 0 {
		_ = rdpMethod(r.disp, "Disconnect")
	}
	if r.ole != 0 {
		vt := (*[32]uintptr)(native(*(*uintptr)(native(r.ole))))
		syscall.SyscallN(vt[6], r.ole) // Close
	}
	if r.inPlace != 0 {
		rdpRelease(r.inPlace)
		r.inPlace = 0
	}
	if r.disp != 0 {
		rdpRelease(r.disp)
		r.disp = 0
	}
	if r.ole != 0 {
		rdpRelease(r.ole)
		r.ole = 0
	}
	if r.host != 0 {
		procDestroyWindow.Call(r.host)
	}
	*r = RDP{}
}
