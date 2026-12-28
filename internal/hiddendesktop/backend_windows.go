// SPDX-License-Identifier: GPL-2.0-or-later

//go:build windows

package hiddendesktop

import (
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procCreateDesktopW            = user32.NewProc("CreateDesktopW")
	procCloseDesktop              = user32.NewProc("CloseDesktop")
	procSetThreadDesktop          = user32.NewProc("SetThreadDesktop")
	procSetProcessDpiAwarenessCtx = user32.NewProc("SetProcessDpiAwarenessContext")
	procEnumDesktopWindows        = user32.NewProc("EnumDesktopWindows")
	procEnumChildWindows          = user32.NewProc("EnumChildWindows")
	procIsWindowVisible           = user32.NewProc("IsWindowVisible")
	procIsIconic                  = user32.NewProc("IsIconic")
	procGetWindowRect             = user32.NewProc("GetWindowRect")
	procGetClassNameW             = user32.NewProc("GetClassNameW")
	procPrintWindow               = user32.NewProc("PrintWindow")
	procPostMessageW              = user32.NewProc("PostMessageW")
	procSendMessageTimeoutW       = user32.NewProc("SendMessageTimeoutW")
	procSetWindowPos              = user32.NewProc("SetWindowPos")
	procScreenToClient            = user32.NewProc("ScreenToClient")
	procMapVirtualKeyW            = user32.NewProc("MapVirtualKeyW")

	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procBitBlt             = gdi32.NewProc("BitBlt")
)

const (
	genericAll          = 0x10000000
	pwRenderFullContent = 0x00000002
	dibRGBColors        = 0
	biRGB               = 0
	srcCopy             = 0x00CC0020
	smtoAbortIfHung     = 0x0002
	swpNoSize           = 0x0001
	swpNoZOrder         = 0x0004
	swpNoActivate       = 0x0010
	htCaption           = 2
	waActive            = 1
	mkLButton           = 0x0001
	mkRButton           = 0x0002
	mkShift             = 0x0004
	mkControl           = 0x0008
	mkMButton           = 0x0010
	wmActivate          = 0x0006
	wmSetFocus          = 0x0007
	wmNCHitTest         = 0x0084
	wmKeyDown           = 0x0100
	wmKeyUp             = 0x0101
	wmChar              = 0x0102
	wmSysKeyDown        = 0x0104
	wmSysKeyUp          = 0x0105
	wmMouseMove         = 0x0200
	wmLButtonDown       = 0x0201
	wmLButtonUp         = 0x0202
	wmRButtonDown       = 0x0204
	wmRButtonUp         = 0x0205
	wmMButtonDown       = 0x0207
	wmMButtonUp         = 0x0208
	wmMouseWheel        = 0x020A
	wmMouseHWheel       = 0x020E
	wheelDelta          = 120
)

type winRect struct {
	Left, Top, Right, Bottom int32
}

type winPoint struct {
	X, Y int32
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type winBackend struct {
	w, h    int
	name    string
	log     *slog.Logger
	workCh  chan func()
	done    chan struct{}
	closeMu sync.Mutex
	closed  bool

	// Owned exclusively by the locked OS thread running loop().
	hDesk       uintptr
	hJob        windows.Handle
	tempProfile string

	canvasDC   uintptr
	canvasBmp  uintptr
	canvasOld  uintptr
	canvasBits []byte

	scratchDC  uintptr
	scratchBmp uintptr
	scratchOld uintptr
	scratchW   int
	scratchH   int

	prevMask   uint8
	focusTop   uintptr
	focusChild uintptr
	dragTop    uintptr
	dragStartX int
	dragStartY int
	dragWinX   int32
	dragWinY   int32
	shiftDown  bool
	ctrlDown   bool
	altDown    bool
	fitted     map[uintptr]struct{}
}

// NewPlatformBackend creates a Windows hidden desktop (WinSta0\<DesktopName>)
// inside the current session, binds a dedicated OS thread to it, and launches
// any requested program(s) inside a KILL_ON_JOB_CLOSE Job Object.
func NewPlatformBackend(opts Options) (Backend, error) {
	if opts.DesktopName == "" {
		opts.DesktopName = "MyVNC-Hidden"
	}
	if opts.Width <= 0 {
		opts.Width = 1920
	}
	if opts.Height <= 0 {
		opts.Height = 1080
	}
	lg := opts.Log
	if lg == nil {
		lg = slog.Default()
	}

	b := &winBackend{
		w:      opts.Width,
		h:      opts.Height,
		name:   opts.DesktopName,
		log:    lg,
		workCh: make(chan func(), 64),
		done:   make(chan struct{}),
		fitted: make(map[uintptr]struct{}),
	}

	ready := make(chan error, 1)
	go b.loop(opts, ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return b, nil
}

func (b *winBackend) loop(opts Options, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(b.done)

	// Per-Monitor DPI Aware V2 (-4) so window rects and PrintWindow match physical pixels.
	if procSetProcessDpiAwarenessCtx.Find() == nil {
		_, _, _ = procSetProcessDpiAwarenessCtx.Call(^uintptr(3))
	}

	if err := b.initDesktop(opts); err != nil {
		b.teardown()
		ready <- err
		return
	}
	ready <- nil

	for fn := range b.workCh {
		fn()
	}
	b.teardown()
}

func (b *winBackend) initDesktop(opts Options) error {
	namePtr, err := windows.UTF16PtrFromString(b.name)
	if err != nil {
		return err
	}
	hDesk, _, callErr := procCreateDesktopW.Call(
		uintptr(unsafe.Pointer(namePtr)),
		0, 0, 0,
		genericAll,
		0,
	)
	if hDesk == 0 {
		return fmt.Errorf("CreateDesktopW(%q): %w", b.name, callErr)
	}
	b.hDesk = hDesk

	if ok, _, callErr := procSetThreadDesktop.Call(hDesk); ok == 0 {
		return fmt.Errorf("SetThreadDesktop(%q): %w", b.name, callErr)
	}

	if err := b.initCanvas(); err != nil {
		return err
	}

	hJob, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("CreateJobObject: %w", err)
	}
	b.hJob = hJob
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		hJob,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		return fmt.Errorf("SetInformationJobObject: %w", err)
	}

	if opts.LaunchEgo {
		if err := b.launchEgo(opts); err != nil {
			return err
		}
	} else if len(opts.Command) > 0 {
		if err := b.spawnProcess(opts.Command[0], opts.Command[1:]); err != nil {
			return err
		}
	}
	return nil
}

func (b *winBackend) initCanvas() error {
	dc, _, err := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		return fmt.Errorf("CreateCompatibleDC: %w", err)
	}
	var bmi bitmapInfo
	bmi.Header = bitmapInfoHeader{
		Size:        uint32(unsafe.Sizeof(bmi.Header)),
		Width:       int32(b.w),
		Height:      -int32(b.h), // top-down DIB
		Planes:      1,
		BitCount:    32,
		Compression: biRGB,
	}
	var bits unsafe.Pointer
	bmp, _, err := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		_, _, _ = procDeleteDC.Call(dc)
		return fmt.Errorf("CreateDIBSection(%dx%d): %w", b.w, b.h, err)
	}
	old, _, _ := procSelectObject.Call(dc, bmp)
	b.canvasDC = dc
	b.canvasBmp = bmp
	b.canvasOld = old
	b.canvasBits = unsafe.Slice((*byte)(bits), b.w*b.h*4)
	return nil
}

func (b *winBackend) ensureScratch(w, h int) (uintptr, error) {
	if b.scratchDC != 0 && b.scratchW >= w && b.scratchH >= h {
		return b.scratchDC, nil
	}
	b.freeScratch()
	dc, _, err := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		return 0, fmt.Errorf("CreateCompatibleDC(scratch): %w", err)
	}
	var bmi bitmapInfo
	bmi.Header = bitmapInfoHeader{
		Size:        uint32(unsafe.Sizeof(bmi.Header)),
		Width:       int32(w),
		Height:      -int32(h),
		Planes:      1,
		BitCount:    32,
		Compression: biRGB,
	}
	var bits unsafe.Pointer
	bmp, _, err := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 {
		_, _, _ = procDeleteDC.Call(dc)
		return 0, fmt.Errorf("CreateDIBSection(scratch %dx%d): %w", w, h, err)
	}
	old, _, _ := procSelectObject.Call(dc, bmp)
	b.scratchDC = dc
	b.scratchBmp = bmp
	b.scratchOld = old
	b.scratchW = w
	b.scratchH = h
	return dc, nil
}

func (b *winBackend) freeScratch() {
	if b.scratchDC != 0 {
		_, _, _ = procSelectObject.Call(b.scratchDC, b.scratchOld)
		_, _, _ = procDeleteObject.Call(b.scratchBmp)
		_, _, _ = procDeleteDC.Call(b.scratchDC)
		b.scratchDC, b.scratchBmp, b.scratchOld = 0, 0, 0
		b.scratchW, b.scratchH = 0, 0
	}
}

func (b *winBackend) launchEgo(opts Options) error {
	exe, err := findEgoExecutable()
	if err != nil {
		return err
	}
	profDir := opts.ProfileDir
	if profDir == "" {
		tmp, err := os.MkdirTemp("", "myvnc-hidden-ego-*")
		if err != nil {
			return fmt.Errorf("create temp ego profile dir: %w", err)
		}
		profDir = tmp
		b.tempProfile = tmp
	} else {
		if err := os.MkdirAll(profDir, 0o700); err != nil {
			return fmt.Errorf("create ego profile dir: %w", err)
		}
	}
	args := []string{
		"--user-data-dir=" + profDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--force-device-scale-factor=1",
		fmt.Sprintf("--window-size=%d,%d", b.w, b.h),
		"--window-position=0,0",
	}
	args = append(args, opts.Command...)
	return b.spawnProcess(exe, args)
}

func findEgoExecutable() (string, error) {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles"), "Citro Labs", "ego lite", "Application", "ego.exe"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Citro Labs", "ego lite", "Application", "ego.exe"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "ego lite", "ego.exe"),
	}
	for _, p := range candidates {
		if p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	if p, err := exec.LookPath("ego.exe"); err == nil {
		return p, nil
	}
	return "", errors.New("ego(lite) not found (checked Program Files\\Citro Labs\\ego lite\\Application\\ego.exe and PATH)")
}

// SplitCommand splits a command line into the program and its arguments,
// as Windows does where it has quotes. Without quotes it splits at every
// space: spawnProcess joins the parts again, and CreateProcess then finds a
// path with spaces in it.
func SplitCommand(line string) []string {
	if strings.Contains(line, `"`) {
		if args, err := windows.DecomposeCommandLine(strings.TrimSpace(line)); err == nil {
			return args
		}
	}
	return strings.Fields(line)
}

func (b *winBackend) spawnProcess(exe string, args []string) error {
	resolved, err := exec.LookPath(exe)
	if err == nil {
		exe = resolved
	}
	var cmdParts []string
	cmdParts = append(cmdParts, windows.EscapeArg(exe))
	for _, a := range args {
		cmdParts = append(cmdParts, windows.EscapeArg(a))
	}
	cmdLine, err := windows.UTF16PtrFromString(strings.Join(cmdParts, " "))
	if err != nil {
		return err
	}
	deskPtr, err := windows.UTF16PtrFromString(`WinSta0\` + b.name)
	if err != nil {
		return err
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = deskPtr
	si.Flags = windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_SHOWNORMAL

	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, cmdLine, nil, nil, false, windows.CREATE_SUSPENDED, nil, nil, &si, &pi); err != nil {
		return fmt.Errorf("CreateProcess(%q): %w", exe, err)
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)

	if err := windows.AssignProcessToJobObject(b.hJob, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		return fmt.Errorf("ResumeThread: %w", err)
	}
	b.log.Info("launched process on hidden desktop", "pid", pi.ProcessId, "exe", exe, "desktop", `WinSta0\`+b.name)
	return nil
}

func (b *winBackend) teardown() {
	if b.hJob != 0 {
		_ = windows.TerminateJobObject(b.hJob, 0)
		_ = windows.CloseHandle(b.hJob)
		b.hJob = 0
	}
	b.freeScratch()
	if b.canvasDC != 0 {
		_, _, _ = procSelectObject.Call(b.canvasDC, b.canvasOld)
		_, _, _ = procDeleteObject.Call(b.canvasBmp)
		_, _, _ = procDeleteDC.Call(b.canvasDC)
		b.canvasDC, b.canvasBmp, b.canvasOld = 0, 0, 0
		b.canvasBits = nil
	}
	if b.hDesk != 0 {
		_, _, _ = procCloseDesktop.Call(b.hDesk)
		b.hDesk = 0
	}
	if b.tempProfile != "" {
		_ = os.RemoveAll(b.tempProfile)
		b.tempProfile = ""
	}
}

func (b *winBackend) Size() (int, int) { return b.w, b.h }

func (b *winBackend) do(fn func()) bool {
	b.closeMu.Lock()
	if b.closed {
		b.closeMu.Unlock()
		return false
	}
	done := make(chan struct{})
	b.workCh <- func() {
		defer close(done)
		fn()
	}
	b.closeMu.Unlock()
	<-done
	return true
}

func (b *winBackend) Capture() (*image.RGBA, error) {
	var (
		img *image.RGBA
		err error
	)
	if !b.do(func() { img, err = b.captureOnThread() }) {
		return nil, errors.New("hiddendesktop: backend closed")
	}
	return img, err
}

func (b *winBackend) PointerEvent(x, y int, mask uint8) {
	b.do(func() { b.pointerOnThread(x, y, mask) })
}

func (b *winBackend) KeyEvent(keysym uint32, down bool) {
	b.do(func() { b.keyOnThread(keysym, down) })
}

func (b *winBackend) Close() error {
	b.closeMu.Lock()
	if b.closed {
		b.closeMu.Unlock()
		return nil
	}
	b.closed = true
	close(b.workCh)
	b.closeMu.Unlock()
	<-b.done
	return nil
}

type winEntry struct {
	hwnd uintptr
	rect winRect
	cls  string
}

func isSkippedOverlayClass(cls string) bool {
	switch cls {
	case "UAC_InputIndicatorOverlayWnd", "UAC Input Indicator", "Intermediate D3D Window", "EdgeUiInputTopWndClass":
		return true
	default:
		return false
	}
}

func windowClassName(hwnd uintptr) string {
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

var (
	enumDeskMu  sync.Mutex
	enumDeskOut []winEntry

	enumDeskCB = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
			return 1
		}
		if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
			return 1
		}
		var r winRect
		if ok, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
			return 1
		}
		if r.Right-r.Left <= 1 || r.Bottom-r.Top <= 1 {
			return 1
		}
		cls := windowClassName(hwnd)
		if isSkippedOverlayClass(cls) {
			return 1
		}
		enumDeskOut = append(enumDeskOut, winEntry{hwnd: hwnd, rect: r, cls: cls})
		return 1
	})
)

func (b *winBackend) enumVisibleWindows() []winEntry {
	enumDeskMu.Lock()
	defer enumDeskMu.Unlock()
	enumDeskOut = enumDeskOut[:0]
	_, _, _ = procEnumDesktopWindows.Call(b.hDesk, enumDeskCB, 0)
	out := make([]winEntry, len(enumDeskOut))
	copy(out, enumDeskOut)
	return out
}

func (b *winBackend) captureOnThread() (*image.RGBA, error) {
	// Fill canvas with dark slate background (#141820 in BGRA: 0x20, 0x18, 0x14, 0xFF).
	bits := b.canvasBits
	for i := 0; i+3 < len(bits); i += 4 {
		bits[i] = 0x20
		bits[i+1] = 0x18
		bits[i+2] = 0x14
		bits[i+3] = 0xFF
	}

	wins := b.enumVisibleWindows()
	// Fit newly appearing top-level windows inside the virtual canvas once
	// (important on HiDPI / 4K hosts where Windows centers new windows outside
	// a 1920x1080 VNC canvas), without fighting subsequent user drags.
	for i := range wins {
		w := &wins[i]
		if _, seen := b.fitted[w.hwnd]; seen {
			continue
		}
		b.fitted[w.hwnd] = struct{}{}
		ww := int(w.rect.Right - w.rect.Left)
		wh := int(w.rect.Bottom - w.rect.Top)
		if w.rect.Left < 0 || w.rect.Top < 0 || w.rect.Right > int32(b.w) || w.rect.Bottom > int32(b.h) {
			nw := min(ww, b.w)
			nh := min(wh, b.h)
			nx := max(0, min(int(w.rect.Left), b.w-nw))
			ny := max(0, min(int(w.rect.Top), b.h-nh))
			_, _, _ = procSetWindowPos.Call(w.hwnd, 0, uintptr(nx), uintptr(ny), uintptr(nw), uintptr(nh), swpNoZOrder|swpNoActivate)
			var nr winRect
			if ok, _, _ := procGetWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&nr))); ok != 0 {
				w.rect = nr
			}
		}
	}
	// Paint bottom-to-top (reverse of EnumDesktopWindows Z-order).
	for i := len(wins) - 1; i >= 0; i-- {
		w := wins[i]
		ww := int(w.rect.Right - w.rect.Left)
		wh := int(w.rect.Bottom - w.rect.Top)
		if ww <= 0 || wh <= 0 || ww > 8192 || wh > 8192 {
			continue
		}
		sdc, err := b.ensureScratch(ww, wh)
		if err != nil {
			continue
		}
		ok, _, _ := procPrintWindow.Call(w.hwnd, sdc, pwRenderFullContent)
		if ok == 0 {
			// Fallback without PW_RENDERFULLCONTENT for legacy GDI windows.
			ok, _, _ = procPrintWindow.Call(w.hwnd, sdc, 0)
		}
		if ok != 0 {
			_, _, _ = procBitBlt.Call(
				b.canvasDC,
				uintptr(int(w.rect.Left)),
				uintptr(int(w.rect.Top)),
				uintptr(ww),
				uintptr(wh),
				sdc,
				0, 0,
				srcCopy,
			)
		}
	}

	// Convert BGRA DIB to image.RGBA snapshot.
	img := image.NewRGBA(image.Rect(0, 0, b.w, b.h))
	pix := img.Pix
	for i := 0; i+3 < len(bits); i += 4 {
		pix[i] = bits[i+2]   // R
		pix[i+1] = bits[i+1] // G
		pix[i+2] = bits[i]   // B
		pix[i+3] = 0xFF      // A
	}
	return img, nil
}

func (b *winBackend) hitTest(x, y int) (topHwnd, targetHwnd uintptr) {
	wins := b.enumVisibleWindows()
	ix, iy := int32(x), int32(y)
	for _, w := range wins {
		if ix >= w.rect.Left && ix < w.rect.Right && iy >= w.rect.Top && iy < w.rect.Bottom {
			topHwnd = w.hwnd
			break
		}
	}
	if topHwnd == 0 {
		return 0, 0
	}
	targetHwnd = findDeepestChild(topHwnd, ix, iy)
	if targetHwnd == 0 {
		targetHwnd = topHwnd
	}
	return topHwnd, targetHwnd
}

var (
	enumChildMu       sync.Mutex
	enumChildX        int32
	enumChildY        int32
	enumChildBest     uintptr
	enumChildBestArea int64

	enumChildCB = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
			return 1
		}
		cls := windowClassName(hwnd)
		if isSkippedOverlayClass(cls) {
			return 1
		}
		var r winRect
		if ok, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
			return 1
		}
		if enumChildX < r.Left || enumChildX >= r.Right || enumChildY < r.Top || enumChildY >= r.Bottom {
			return 1
		}
		area := int64(r.Right-r.Left) * int64(r.Bottom-r.Top)
		if area <= enumChildBestArea {
			enumChildBestArea = area
			enumChildBest = hwnd
		}
		return 1
	})
)

// findDeepestChild locates the smallest visible child window covering (sx, sy),
// explicitly skipping Chromium's Intermediate D3D Window so input reaches
// Chrome_RenderWidgetHostHWND.
func findDeepestChild(parent uintptr, sx, sy int32) uintptr {
	enumChildMu.Lock()
	defer enumChildMu.Unlock()
	enumChildX, enumChildY = sx, sy
	enumChildBest = 0
	enumChildBestArea = 1<<62 - 1
	_, _, _ = procEnumChildWindows.Call(parent, enumChildCB, 0)
	return enumChildBest
}

func makeLParam(x, y int) uintptr {
	return uintptr(uint32(int16(y))<<16 | uint32(uint16(int16(x))))
}

func screenToClient(hwnd uintptr, sx, sy int) (int, int) {
	pt := winPoint{X: int32(sx), Y: int32(sy)}
	_, _, _ = procScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
	return int(pt.X), int(pt.Y)
}

func (b *winBackend) mkFlags(mask uint8) uintptr {
	var f uintptr
	if mask&1 != 0 {
		f |= mkLButton
	}
	if mask&2 != 0 {
		f |= mkMButton
	}
	if mask&4 != 0 {
		f |= mkRButton
	}
	if b.shiftDown {
		f |= mkShift
	}
	if b.ctrlDown {
		f |= mkControl
	}
	return f
}

func (b *winBackend) pointerOnThread(x, y int, mask uint8) {
	prev := b.prevMask
	b.prevMask = mask

	// Handle ongoing titlebar drag.
	if b.dragTop != 0 {
		if mask&1 != 0 {
			nx := b.dragWinX + int32(x-b.dragStartX)
			ny := b.dragWinY + int32(y-b.dragStartY)
			_, _, _ = procSetWindowPos.Call(b.dragTop, 0, uintptr(nx), uintptr(ny), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
			return
		}
		b.dragTop = 0
	}

	top, target := b.hitTest(x, y)
	if top == 0 {
		return
	}

	// Wheel events (RFB bits 3=up, 4=down, 5=left, 6=right) use screen coords in lParam.
	negWheel := int16(-wheelDelta)
	if (mask&8) != 0 && (prev&8) == 0 {
		_, _, _ = procPostMessageW.Call(target, wmMouseWheel, uintptr(uint32(wheelDelta)<<16), makeLParam(x, y))
	}
	if (mask&16) != 0 && (prev&16) == 0 {
		_, _, _ = procPostMessageW.Call(target, wmMouseWheel, uintptr(uint32(uint16(negWheel))<<16), makeLParam(x, y))
	}
	if (mask&32) != 0 && (prev&32) == 0 {
		_, _, _ = procPostMessageW.Call(target, wmMouseHWheel, uintptr(uint32(uint16(negWheel))<<16), makeLParam(x, y))
	}
	if (mask&64) != 0 && (prev&64) == 0 {
		_, _, _ = procPostMessageW.Call(target, wmMouseHWheel, uintptr(uint32(wheelDelta)<<16), makeLParam(x, y))
	}

	cx, cy := screenToClient(target, x, y)
	lp := makeLParam(cx, cy)
	mk := b.mkFlags(mask)

	// Left button transition.
	if (mask&1) != 0 && (prev&1) == 0 {
		b.focusTop = top
		b.focusChild = target
		// Check for titlebar hit so dragging moves windows on the hidden desktop.
		var hit uintptr
		_, _, _ = procSendMessageTimeoutW.Call(top, wmNCHitTest, 0, makeLParam(x, y), smtoAbortIfHung, 50, uintptr(unsafe.Pointer(&hit)))
		if hit == htCaption {
			var r winRect
			if ok, _, _ := procGetWindowRect.Call(top, uintptr(unsafe.Pointer(&r))); ok != 0 {
				b.dragTop = top
				b.dragStartX, b.dragStartY = x, y
				b.dragWinX, b.dragWinY = r.Left, r.Top
				return
			}
		}
		var res uintptr
		_, _, _ = procSendMessageTimeoutW.Call(top, wmActivate, waActive, 0, smtoAbortIfHung, 50, uintptr(unsafe.Pointer(&res)))
		_, _, _ = procSendMessageTimeoutW.Call(target, wmSetFocus, 0, 0, smtoAbortIfHung, 50, uintptr(unsafe.Pointer(&res)))
		_, _, _ = procPostMessageW.Call(target, wmMouseMove, mk, lp)
		_, _, _ = procPostMessageW.Call(target, wmLButtonDown, mk, lp)
		return
	}
	if (mask&1) == 0 && (prev&1) != 0 {
		_, _, _ = procPostMessageW.Call(target, wmLButtonUp, mk, lp)
		return
	}

	// Middle button transition.
	if (mask&2) != 0 && (prev&2) == 0 {
		b.focusTop, b.focusChild = top, target
		_, _, _ = procPostMessageW.Call(target, wmMButtonDown, mk, lp)
		return
	}
	if (mask&2) == 0 && (prev&2) != 0 {
		_, _, _ = procPostMessageW.Call(target, wmMButtonUp, mk, lp)
		return
	}

	// Right button transition.
	if (mask&4) != 0 && (prev&4) == 0 {
		b.focusTop, b.focusChild = top, target
		var res uintptr
		_, _, _ = procSendMessageTimeoutW.Call(top, wmActivate, waActive, 0, smtoAbortIfHung, 50, uintptr(unsafe.Pointer(&res)))
		_, _, _ = procPostMessageW.Call(target, wmRButtonDown, mk, lp)
		return
	}
	if (mask&4) == 0 && (prev&4) != 0 {
		_, _, _ = procPostMessageW.Call(target, wmRButtonUp, mk, lp)
		return
	}

	// Plain mouse motion.
	_, _, _ = procPostMessageW.Call(target, wmMouseMove, mk, lp)
}

func (b *winBackend) resolveKeyTarget() uintptr {
	if b.focusChild != 0 {
		if vis, _, _ := procIsWindowVisible.Call(b.focusChild); vis != 0 {
			return b.focusChild
		}
	}
	if b.focusTop != 0 {
		if vis, _, _ := procIsWindowVisible.Call(b.focusTop); vis != 0 {
			return b.focusTop
		}
	}
	wins := b.enumVisibleWindows()
	if len(wins) == 0 {
		return 0
	}
	top := wins[0]
	midX := (top.rect.Left + top.rect.Right) / 2
	midY := (top.rect.Top + top.rect.Bottom) / 2
	if ch := findDeepestChild(top.hwnd, midX, midY); ch != 0 {
		return ch
	}
	return top.hwnd
}

func keyLParam(vk uint16, down bool) uintptr {
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
	lp := uintptr(1) | ((scan & 0xFF) << 16)
	if !down {
		lp |= (1 << 30) | (1 << 31)
	}
	return lp
}

func (b *winBackend) keyOnThread(keysym uint32, down bool) {
	act, ok := MapKeysym(keysym)
	if !ok {
		return
	}
	switch act.VK {
	case vkLShift, vkRShift, vkShift:
		b.shiftDown = down
	case vkLControl, vkRControl, vkControl:
		b.ctrlDown = down
	case vkLMenu, vkRMenu, vkMenu:
		b.altDown = down
	}

	target := b.resolveKeyTarget()
	if target == 0 {
		return
	}

	// Printable character without Ctrl/Alt modifier: deliver WM_CHAR on key-down.
	if act.Char != 0 && !b.ctrlDown && !b.altDown {
		if down {
			_, _, _ = procPostMessageW.Call(target, wmChar, uintptr(act.Char), 1)
		}
		return
	}

	if act.VK == 0 {
		return
	}
	lp := keyLParam(act.VK, down)
	if b.altDown && !act.IsModifier {
		if down {
			_, _, _ = procPostMessageW.Call(target, wmSysKeyDown, uintptr(act.VK), lp|(1<<29))
		} else {
			_, _, _ = procPostMessageW.Call(target, wmSysKeyUp, uintptr(act.VK), lp|(1<<29))
		}
		return
	}
	if down {
		_, _, _ = procPostMessageW.Call(target, wmKeyDown, uintptr(act.VK), lp)
	} else {
		_, _, _ = procPostMessageW.Call(target, wmKeyUp, uintptr(act.VK), lp)
	}
}
