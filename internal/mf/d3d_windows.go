// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"fmt"
	"image"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// The hardware path: a D3D11 device with video support on a GPU, shared
// with the MFT through a DXGI device manager, so the MFT decodes with
// DXVA. Its pictures are D3D11 textures, read back to system memory.

var (
	d3d11                         = syscall.NewLazyDLL("d3d11.dll")
	dxgi                          = syscall.NewLazyDLL("dxgi.dll")
	procD3D11CreateDevice         = d3d11.NewProc("D3D11CreateDevice")
	procCreateDXGIFactory1        = dxgi.NewProc("CreateDXGIFactory1")
	procMFCreateDXGIDeviceManager = mfplat.NewProc("MFCreateDXGIDeviceManager")

	iidIDXGIFactory1   = guid{0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidID3D11VideoDev  = guid{0x10ec4d5b, 0x975a, 0x4689, [8]byte{0xb9, 0xe4, 0xd0, 0xaa, 0xc3, 0x0f, 0xe3, 0x33}}
	iidID3D10Multithrd = guid{0x9b7e4e00, 0x342c, 0x4106, [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}}
	iidIMFDXGIBuffer   = guid{0xe7174cfa, 0x1c9e, 0x48b1, [8]byte{0x88, 0x66, 0x62, 0x62, 0x26, 0xbf, 0xc2, 0x58}}
	iidID3D11Texture2D = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	iidIDXGIKeyedMutex = guid{0x9d8e1289, 0xd7b3, 0x465f, [8]byte{0x81, 0x26, 0x25, 0x0e, 0x34, 0x9a, 0xf8, 0x5d}}
	iidIDXGIResource1  = guid{0x30961379, 0x4609, 0x4a41, [8]byte{0x99, 0x8e, 0x54, 0xfe, 0x56, 0x7e, 0xe0, 0xc1}}
	mfSAD3D11Aware     = guid{0x206b4fc8, 0xfcf9, 0x4c51, [8]byte{0xaf, 0xe3, 0x97, 0x64, 0x36, 0x9e, 0x33, 0xa0}}
	nextSharedID       atomic.Uint64
)

// dxvaProfiles name the DXVA decoder profiles this package knows. The
// names are the ones need() asks for.
var dxvaProfiles = map[guid]string{
	{0x1b81be68, 0xa0c7, 0x11d3, [8]byte{0xb9, 0x84, 0x00, 0xc0, 0x4f, 0x2e, 0x73, 0xc5}}: ProfileH264,
	{0x1b81be69, 0xa0c7, 0x11d3, [8]byte{0xb9, 0x84, 0x00, 0xc0, 0x4f, 0x2e, 0x73, 0xc5}}: "H.264 VLD FGT",
	{0x5b11d51b, 0x2f4c, 0x4452, [8]byte{0xbc, 0xc3, 0x09, 0xf2, 0xa1, 0x16, 0x0c, 0xc0}}: ProfileHEVCMain,
	{0x107af0e0, 0xef1a, 0x4d19, [8]byte{0xab, 0xa8, 0x67, 0xa1, 0x63, 0x07, 0x3d, 0x13}}: ProfileHEVCMain10,
	{0x0685b993, 0x3d8c, 0x43a0, [8]byte{0x8b, 0x28, 0xd7, 0x4c, 0x2d, 0x68, 0x99, 0xa4}}: "HEVC Monochrome",
	{0x142a1d0f, 0x69dd, 0x4ec9, [8]byte{0x85, 0x91, 0xb1, 0x2f, 0xfc, 0xb9, 0x1a, 0x29}}: "HEVC Monochrome10",
	{0x1a72925f, 0x0c2c, 0x4f15, [8]byte{0x96, 0xfb, 0xb1, 0x7d, 0x14, 0x73, 0x60, 0x3f}}: "HEVC Main12",
	{0x0bac4fe5, 0x1532, 0x4429, [8]byte{0xa8, 0x54, 0xf8, 0x4d, 0xe0, 0x49, 0x53, 0xdb}}: "HEVC Main10 4:2:2",
	{0x55bcac81, 0xf311, 0x4093, [8]byte{0xa7, 0xd0, 0x1c, 0xbc, 0x0b, 0x84, 0x9b, 0xee}}: "HEVC Main12 4:2:2",
	{0x4008018f, 0xf537, 0x4b36, [8]byte{0x98, 0xcf, 0x61, 0xaf, 0x8a, 0x2c, 0x1a, 0x33}}: ProfileHEVCMain444,
	{0x0dabeffa, 0x4458, 0x4602, [8]byte{0xbc, 0x03, 0x07, 0x95, 0x65, 0x9d, 0x61, 0x7c}}: ProfileHEVCMain10444,
	{0x9798634d, 0xfe9d, 0x48e5, [8]byte{0xb4, 0xda, 0xdb, 0xec, 0x45, 0xb3, 0xdf, 0x01}}: "HEVC Main12 4:4:4",
	{0x9cc55490, 0xe37c, 0x4932, [8]byte{0x86, 0x84, 0x49, 0x20, 0xf9, 0xf6, 0x40, 0x9c}}: "HEVC Main10 Ext",
	{0xa4fbdbb0, 0xa113, 0x482b, [8]byte{0xa2, 0x32, 0x63, 0x5c, 0xc0, 0x69, 0x7f, 0x6d}}: "HEVC Main16",
	{0x463707f8, 0xa1d0, 0x4585, [8]byte{0x87, 0x6d, 0x83, 0xaa, 0x6d, 0x60, 0xb8, 0x9e}}: "VP9 Profile0",
	{0xb8be4ccb, 0xcf53, 0x46ba, [8]byte{0x8d, 0x59, 0xd6, 0xb8, 0xa6, 0xda, 0x5d, 0x2a}}: ProfileAV1,
}

func (g guid) String() string {
	return fmt.Sprintf("{%08x-%04x-%04x-%x-%x}", g.d1, g.d2, g.d3, g.d4[:2], g.d4[2:])
}

// device is a D3D11 device on one GPU and the DXGI device manager that
// hands it to MFTs; made once per GPU and kept for the process.
// ponytail: never released and not reset after a device removal (TDR);
// a removed device fails the decoder, which then falls back to software.
type device struct {
	GPU
	luid              adapterLUID
	mem               uint64
	dev, ctx, manager uintptr // ID3D11Device, its immediate context, IMFDXGIDeviceManager
	err               error
}

func (d *device) matchesSharedAdapter(target adapterLUID) bool {
	return d != nil && target.ok && d.luid.ok && d.luid.low == target.low && d.luid.high == target.high
}

// gpus lists the adapters with a hardware video decoder, the preferred
// first: MYVNC_GPU, a part of an adapter's name, puts that one first;
// otherwise the one with the most dedicated memory, a discrete GPU before
// an integrated one.
var gpus = sync.OnceValue(func() []*device {
	var out []*device
	done := make(chan struct{})
	go func() { // on a thread of its own in the MTA, as a Decoder's
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		inited, err := initThreadCOM()
		if err != nil {
			return
		}
		if inited {
			defer procCoUninitialize.Call()
		}
		out = enumGPUs(os.Getenv("MYVNC_GPU"), getSharedAdapterLUID())
	}()
	<-done
	return out
})

func sortDevices(list []*device, prefer string, target adapterLUID) {
	prefer = strings.ToLower(prefer)
	slices.SortStableFunc(list, func(a, b *device) int {
		var pa, pb bool
		if prefer != "" {
			pa = strings.Contains(strings.ToLower(a.Name), prefer)
			pb = strings.Contains(strings.ToLower(b.Name), prefer)
		} else if target.ok {
			pa = a.matchesSharedAdapter(target)
			pb = b.matchesSharedAdapter(target)
		}
		switch {
		case pa != pb && pa:
			return -1
		case pa != pb:
			return 1
		case a.mem > b.mem:
			return -1
		case a.mem < b.mem:
			return 1
		}
		return 0
	})
}

func enumGPUs(prefer string, target adapterLUID) []*device {
	var factory uintptr
	if hr, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory))); failed(hr) {
		return nil
	}
	defer release(factory)
	var list []*device
	for i := 0; ; i++ {
		var adapter uintptr
		if failed(comCall(factory, 12, uintptr(i), uintptr(unsafe.Pointer(&adapter)))) { // EnumAdapters1
			break
		}
		var desc [312]byte                                   // DXGI_ADAPTER_DESC1
		comCall(adapter, 10, uintptr(unsafe.Pointer(&desc))) // GetDesc1
		name := syscall.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&desc[0])), 128))
		mem := *(*uint64)(unsafe.Pointer(&desc[272]))
		luid := adapterLUID{
			low:  *(*uint32)(unsafe.Pointer(&desc[296])),
			high: *(*int32)(unsafe.Pointer(&desc[300])),
			ok:   true,
		}
		flags := *(*uint32)(unsafe.Pointer(&desc[304]))
		// One GPU may come more than once, as for each display it drives.
		if flags&2 != 0 || slices.ContainsFunc(list, func(d *device) bool { return d.Name == name }) { // DXGI_ADAPTER_FLAG_SOFTWARE
			release(adapter)
			continue
		}
		d := &device{GPU: GPU{Name: name}, luid: luid, mem: mem}
		d.err = d.open(adapter)
		release(adapter)
		if d.err == nil && len(d.Profiles) > 0 {
			list = append(list, d)
		} else {
			release(d.manager)
			release(d.ctx)
			release(d.dev)
		}
	}
	sortDevices(list, prefer, target)
	return list
}

// open makes the device on adapter, lists its decoder profiles and makes
// the device manager.
func (d *device) open(adapter uintptr) error {
	levels := [...]uint32{0xb100, 0xb000, 0xa100, 0xa000} // 11.1 to 10.0
	const flags = 0x800                                   // D3D11_CREATE_DEVICE_VIDEO_SUPPORT
	var level uint32
	hr, _, _ := procD3D11CreateDevice.Call(adapter, 0, 0, flags, uintptr(unsafe.Pointer(&levels)), uintptr(len(levels)), 7,
		uintptr(unsafe.Pointer(&d.dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&d.ctx))) // D3D_DRIVER_TYPE_UNKNOWN, D3D11_SDK_VERSION
	if failed(hr) {
		return hrError("D3D11CreateDevice", hr)
	}
	var video uintptr
	if hr := comCall(d.dev, 0, uintptr(unsafe.Pointer(&iidID3D11VideoDev)), uintptr(unsafe.Pointer(&video))); failed(hr) {
		return hrError("QueryInterface(ID3D11VideoDevice)", hr)
	}
	n := uint32(comCall(video, 11)) // GetVideoDecoderProfileCount
	for i := range n {
		var p guid
		if failed(comCall(video, 12, uintptr(i), uintptr(unsafe.Pointer(&p)))) { // GetVideoDecoderProfile
			continue
		}
		// ponytail: profiles this package does not name (MPEG-2, VC-1,
		// vendor ones) are left out.
		if name, ok := dxvaProfiles[p]; ok && !slices.Contains(d.Profiles, name) {
			d.Profiles = append(d.Profiles, name)
		}
	}
	release(video)
	// MFTs use the device from their own threads.
	var mt uintptr
	if !failed(comCall(d.dev, 0, uintptr(unsafe.Pointer(&iidID3D10Multithrd)), uintptr(unsafe.Pointer(&mt)))) {
		comCall(mt, 5, 1) // SetMultithreadProtected(TRUE)
		release(mt)
	}
	var token uint32
	if hr, _, _ := procMFCreateDXGIDeviceManager.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&d.manager))); failed(hr) {
		return hrError("MFCreateDXGIDeviceManager", hr)
	}
	if hr := comCall(d.manager, 7, d.dev, uintptr(token)); failed(hr) { // ResetDevice
		return hrError("IMFDXGIDeviceManager.ResetDevice", hr)
	}
	return nil
}

// vtable indices of ID3D11Device, ID3D11DeviceContext, ID3D11Texture2D,
// IDXGIKeyedMutex, IDXGIResource1 and IMFDXGIBuffer.
const (
	devCreateTexture2D         = 5
	ctxMap                     = 14
	ctxUnmap                   = 15
	ctxCopySubresource         = 46
	ctxUpdateSubresource       = 48
	ctxFlush                   = 111
	texGetDesc                 = 10
	dxgiBufGetResource         = 3
	dxgiBufGetSubresIdx        = 4
	keyedAcquireSync           = 8
	keyedReleaseSync           = 9
	resourceCreateSharedHandle = 13

	dxgiFormatR8G8B8A8Unorm = 28
	dxgiFormatAYUV          = 100
	dxgiFormatNV12          = 103
	bindShaderResource      = 0x8
	miscSharedKeyedMutex    = 0x100
	miscSharedNTHandle      = 0x800
	sharedRead              = 0x80000000
	sharedWrite             = 1
	waitTimeout             = 0x102
	sharedAcquireTimeout    = 100
)

type d3d11Box struct {
	left, top, front, right, bottom, back uint32
}

type sharedSlot struct {
	tex    uintptr // ID3D11Texture2D
	mutex  uintptr // IDXGIKeyedMutex
	handle uintptr // NT shared handle
	id     uint64  // unique non-zero ID (high bit avoids colliding with mygo scene.NextNativeID)
	w, h   int
	format uint32
}

func freeSharedSlot(s *sharedSlot) {
	if s.mutex != 0 {
		release(s.mutex)
		s.mutex = 0
	}
	if s.tex != 0 {
		release(s.tex)
		s.tex = 0
	}
	if s.handle != 0 {
		syscall.CloseHandle(syscall.Handle(s.handle))
		s.handle = 0
	}
	s.id, s.w, s.h, s.format = 0, 0, 0, 0
}

func (d *mft) createSharedSlot(slot *sharedSlot, tw, th int, dxgiFmt uint32) error {
	sd := [11]uint32{uint32(tw), uint32(th), 1, 1, dxgiFmt, 1, 0, 0, bindShaderResource, 0, miscSharedKeyedMutex | miscSharedNTHandle}
	if hr := comCall(d.dev.dev, devCreateTexture2D, uintptr(unsafe.Pointer(&sd)), 0, uintptr(unsafe.Pointer(&slot.tex))); failed(hr) {
		slot.tex = 0
		return hrError("CreateTexture2D(shared)", hr)
	}
	var res, handle uintptr
	if hr := comCall(slot.tex, 0, uintptr(unsafe.Pointer(&iidIDXGIKeyedMutex)), uintptr(unsafe.Pointer(&slot.mutex))); failed(hr) {
		freeSharedSlot(slot)
		return hrError("QueryInterface(IDXGIKeyedMutex)", hr)
	}
	if hr := comCall(slot.tex, 0, uintptr(unsafe.Pointer(&iidIDXGIResource1)), uintptr(unsafe.Pointer(&res))); failed(hr) {
		freeSharedSlot(slot)
		return hrError("QueryInterface(IDXGIResource1)", hr)
	}
	hr := comCall(res, resourceCreateSharedHandle, 0, sharedRead|sharedWrite, 0, uintptr(unsafe.Pointer(&handle)))
	release(res)
	if failed(hr) || handle == 0 {
		freeSharedSlot(slot)
		return hrError("CreateSharedHandle", hr)
	}
	slot.handle = handle
	slot.id = (1 << 63) | nextSharedID.Add(1)
	slot.w, slot.h, slot.format = tw, th, dxgiFmt
	return nil
}

func (d *mft) ensureSharedSlot(slot *sharedSlot, tw, th int, srcFmt uint32) (needsMap bool, err error) {
	if slot.tex != 0 && slot.w == tw && slot.h == th &&
		(slot.format == srcFmt || (srcFmt == dxgiFormatAYUV && slot.format == dxgiFormatR8G8B8A8Unorm)) {
		return slot.format != srcFmt, nil
	}
	freeSharedSlot(slot)
	if err = d.createSharedSlot(slot, tw, th, srcFmt); err == nil {
		return false, nil
	}
	if srcFmt == dxgiFormatAYUV {
		// CopySubresourceRegion cannot copy between AYUV and RGBA8 directly;
		// when AYUV sharing fails, use RGBA8 and upload via UpdateSubresource.
		if err2 := d.createSharedSlot(slot, tw, th, dxgiFormatR8G8B8A8Unorm); err2 == nil {
			return true, nil
		}
	}
	return false, err
}

// exportShared copies the visible box of the DXGI buffer db into the current
// slot of sharedRing under its keyed mutex and flushes before releasing the
// mutex. Callers must call commitShared only after accepting the frame so a
// rejected or busy frame never overwrites an in-flight slot. permanent reports
// whether the failure means shared textures should be latched off for the
// current format on this decoder.
func (d *mft) exportShared(db uintptr) (sf SharedFrame, permanent bool, err error) {
	if !d.dev.matchesSharedAdapter(getSharedAdapterLUID()) {
		return SharedFrame{}, true, ErrNoSharedTexture
	}
	var tex uintptr
	if hr := comCall(db, dxgiBufGetResource, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) {
		return SharedFrame{}, true, ErrNoSharedTexture
	}
	defer release(tex)
	var sub uint32
	comCall(db, dxgiBufGetSubresIdx, uintptr(unsafe.Pointer(&sub)))
	var desc [11]uint32 // D3D11_TEXTURE2D_DESC
	comCall(tex, texGetDesc, uintptr(unsafe.Pointer(&desc)))
	srcFmt := desc[4]
	if (d.sub == subtypeNV12 && srcFmt != dxgiFormatNV12) || (d.sub == subtypeAYUV && srcFmt != dxgiFormatAYUV) {
		return SharedFrame{}, true, ErrNoSharedTexture
	}
	if srcFmt != dxgiFormatNV12 && srcFmt != dxgiFormatAYUV {
		return SharedFrame{}, true, ErrNoSharedTexture
	}
	vis := d.visible.Intersect(image.Rect(0, 0, d.frameW, d.frameH))
	if vis.Empty() {
		return SharedFrame{}, false, ErrNoSharedTexture
	}
	left, top, right, bottom := vis.Min.X, vis.Min.Y, vis.Max.X, vis.Max.Y
	if srcFmt == dxgiFormatNV12 {
		left &^= 1
		top &^= 1
		right = min(int(desc[0]), (right+1)&^1)
		bottom = min(int(desc[1]), (bottom+1)&^1)
	} else {
		right = min(int(desc[0]), right)
		bottom = min(int(desc[1]), bottom)
	}
	tw, th := right-left, bottom-top
	if tw <= 0 || th <= 0 {
		return SharedFrame{}, true, ErrNoSharedTexture
	}
	slot := &d.sharedRing[d.sharedIdx]
	needsMap, err := d.ensureSharedSlot(slot, tw, th, srcFmt)
	if err != nil {
		return SharedFrame{}, true, ErrNoSharedTexture
	}
	if needsMap {
		base, pitch, length, err := d.mapTexture(db)
		if err != nil {
			return SharedFrame{}, false, ErrNoSharedTexture
		}
		defer comCall(d.dev.ctx, ctxUnmap, d.staging, 0)
		row := d.frameW * 4
		if pitch < row {
			pitch = row
		}
		if base == 0 || length <= 0 || pitch*bottom > length {
			return SharedFrame{}, true, ErrNoSharedTexture
		}
		if hr := comCall(slot.mutex, keyedAcquireSync, 0, sharedAcquireTimeout); uint32(hr) == waitTimeout {
			return SharedFrame{}, false, ErrSharedBusy
		} else if failed(hr) {
			return SharedFrame{}, false, ErrNoSharedTexture
		}
		src := unsafe.Add(native(base), top*pitch+4*left)
		comCall(d.dev.ctx, ctxUpdateSubresource, slot.tex, 0, 0, uintptr(src), uintptr(pitch), 0)
		comCall(d.dev.ctx, ctxFlush)
		comCall(slot.mutex, keyedReleaseSync, 0)
	} else {
		if hr := comCall(slot.mutex, keyedAcquireSync, 0, sharedAcquireTimeout); uint32(hr) == waitTimeout {
			return SharedFrame{}, false, ErrSharedBusy
		} else if failed(hr) {
			return SharedFrame{}, false, ErrNoSharedTexture
		}
		if left != 0 || top != 0 || tw != int(desc[0]) || th != int(desc[1]) {
			box := d3d11Box{left: uint32(left), top: uint32(top), front: 0, right: uint32(right), bottom: uint32(bottom), back: 1}
			comCall(d.dev.ctx, ctxCopySubresource, slot.tex, 0, 0, 0, 0, tex, uintptr(sub), uintptr(unsafe.Pointer(&box)))
		} else {
			comCall(d.dev.ctx, ctxCopySubresource, slot.tex, 0, 0, 0, 0, tex, uintptr(sub), 0)
		}
		comCall(d.dev.ctx, ctxFlush)
		comCall(slot.mutex, keyedReleaseSync, 0)
	}
	return SharedFrame{
		Handle:    slot.handle,
		ID:        slot.id,
		Width:     min(vis.Dx(), tw),
		Height:    min(vis.Dy(), th),
		TexWidth:  tw,
		TexHeight: th,
		Format:    d.sub.fourCC(),
		BT709:     d.bt709,
		FullRange: d.fullRange,
	}, false, nil
}

func (d *mft) commitShared() {
	d.sharedIdx = (d.sharedIdx + 1) % len(d.sharedRing)
}

// mapTexture copies the picture in the DXGI buffer db to the staging
// texture and maps it: base, the bytes between rows and the length. The
// caller unmaps it.
// ponytail: the copy is waited for at once; a second staging texture
// would overlap it with the next picture's decoding if the 1-2 ms count.
func (d *mft) mapTexture(db uintptr) (base uintptr, pitch, length int, err error) {
	var tex uintptr
	if hr := comCall(db, dxgiBufGetResource, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) {
		return 0, 0, 0, hrError("IMFDXGIBuffer.GetResource", hr)
	}
	defer release(tex)
	var sub uint32
	comCall(db, dxgiBufGetSubresIdx, uintptr(unsafe.Pointer(&sub)))
	var desc [11]uint32 // D3D11_TEXTURE2D_DESC
	comCall(tex, texGetDesc, uintptr(unsafe.Pointer(&desc)))
	if key := [3]uint32{desc[0], desc[1], desc[4]}; d.staging == 0 || d.stagingFor != key {
		release(d.staging)
		d.staging = 0
		// Width, Height, MipLevels, ArraySize, Format, SampleDesc,
		// D3D11_USAGE_STAGING, no binding, D3D11_CPU_ACCESS_READ.
		sd := [11]uint32{desc[0], desc[1], 1, 1, desc[4], 1, 0, 3, 0, 0x20000, 0}
		if hr := comCall(d.dev.dev, devCreateTexture2D, uintptr(unsafe.Pointer(&sd)), 0, uintptr(unsafe.Pointer(&d.staging))); failed(hr) {
			d.staging = 0
			return 0, 0, 0, hrError("CreateTexture2D", hr)
		}
		d.stagingFor = key
	}
	comCall(d.dev.ctx, ctxCopySubresource, d.staging, 0, 0, 0, 0, tex, uintptr(sub), 0)
	var m struct {
		data             uintptr
		rowPitch, depthP uint32
	}
	if hr := comCall(d.dev.ctx, ctxMap, d.staging, 0, 1, 0, uintptr(unsafe.Pointer(&m))); failed(hr) { // D3D11_MAP_READ
		return 0, 0, 0, hrError("ID3D11DeviceContext.Map", hr)
	}
	rows := int(desc[1])
	if desc[4] == dxgiFormatNV12 {
		rows += rows / 2
	}
	return m.data, int(m.rowPitch), int(m.rowPitch) * rows, nil
}
