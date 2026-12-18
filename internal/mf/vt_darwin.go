// SPDX-License-Identifier: GPL-2.0-or-later

//go:build darwin

package mf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// VideoToolbox, CoreMedia, CoreVideo and CoreFoundation bindings loaded
// through purego (no cgo), implementing the package mf backend on macOS.

const (
	// CoreFoundation CFNumberType
	cfNumberSInt32Type = 3

	// CMVideoCodecType FourCCs
	cmCodecH264 uint32 = 'a'<<24 | 'v'<<16 | 'c'<<8 | '1'
	cmCodecHEVC uint32 = 'h'<<24 | 'v'<<16 | 'c'<<8 | '1'

	// CVPixelFormatType FourCCs
	cvPixFmt32BGRA uint32 = 'B'<<24 | 'G'<<16 | 'R'<<8 | 'A'
	cvPixFmt32RGBA uint32 = 'R'<<24 | 'G'<<16 | 'B'<<8 | 'A'
	cvPixFmt420v   uint32 = '4'<<24 | '2'<<16 | '0'<<8 | 'v'
	cvPixFmt420f   uint32 = '4'<<24 | '2'<<16 | '0'<<8 | 'f'
	cvPixFmt444v   uint32 = '4'<<24 | '4'<<16 | '4'<<8 | 'v'
	cvPixFmt444f   uint32 = '4'<<24 | '4'<<16 | '4'<<8 | 'f'

	cvPixelBufferLockReadOnly uint64 = 1

	cmTimeFlagsValid uint32 = 1

	vtDecodeInfoFrameDropped uint32 = 1 << 1
)

// cmTime matches CoreMedia's CMTime (24 bytes, #pragma pack(push, 4)).
type cmTime struct {
	value     int64
	timescale int32
	flags     uint32
	epoch     int64
}

// cmSampleTimingInfo matches CoreMedia's CMSampleTimingInfo (72 bytes).
type cmSampleTimingInfo struct {
	duration              cmTime
	presentationTimeStamp cmTime
	decodeTimeStamp       cmTime
}

// vtOutputCallbackRecord matches VideoToolbox's VTDecompressionOutputCallbackRecord.
type vtOutputCallbackRecord struct {
	callback uintptr
	refCon   uintptr
}

type vtAPI struct {
	// CoreFoundation
	cfRetain       func(cf uintptr) uintptr
	cfRelease      func(cf uintptr)
	cfEqual        func(a, b uintptr) bool
	cfDictCreate   func(alloc uintptr, keys, values *uintptr, num int, keyCB, valCB uintptr) uintptr
	cfArrayCreate  func(alloc uintptr, values *uintptr, num int, cb uintptr) uintptr
	cfNumberCreate func(alloc uintptr, typ int, valuePtr unsafe.Pointer) uintptr
	cfBoolGetValue func(b uintptr) bool
	cfBoolTrue     uintptr
	cfBoolFalse    uintptr
	cfDictKeyCB    uintptr
	cfDictValCB    uintptr
	cfArrayCB      uintptr

	// CoreMedia
	cmH264FormatDesc func(alloc uintptr, count uintptr, ptrs *uintptr, sizes *uintptr, nalLen int32, out *uintptr) int32
	cmHEVCFormatDesc func(alloc uintptr, count uintptr, ptrs *uintptr, sizes *uintptr, nalLen int32, ext uintptr, out *uintptr) int32
	cmBlockCreate    func(structAlloc, memBlock, blockLen, blockAlloc, customSrc, offset, dataLen uintptr, flags uint32, out *uintptr) int32
	cmBlockReplace   func(src unsafe.Pointer, dst uintptr, offset, dataLen uintptr) int32
	cmSampleCreate   func(alloc, dataBuf, formatDesc uintptr, numSamples, numTimings int, timings *cmSampleTimingInfo, numSizes int, sizes *uintptr, out *uintptr) int32

	// CoreVideo
	cvLockBase       func(buf uintptr, flags uint64) int32
	cvUnlockBase     func(buf uintptr, flags uint64) int32
	cvGetPixelFormat func(buf uintptr) uint32
	cvGetWidth       func(buf uintptr) uintptr
	cvGetHeight      func(buf uintptr) uintptr
	cvGetBytesPerRow func(buf uintptr) uintptr
	cvGetBaseAddr    func(buf uintptr) uintptr
	cvIsPlanar       func(buf uintptr) bool
	cvGetPlaneCount  func(buf uintptr) uintptr
	cvGetPlaneBase   func(buf uintptr, plane uintptr) uintptr
	cvGetPlaneBPR    func(buf uintptr, plane uintptr) uintptr
	cvGetPlaneHeight func(buf uintptr, plane uintptr) uintptr
	cvCopyAttachment func(buf, key uintptr, mode *uint32) uintptr

	keyPixelFormatType uintptr
	keyIOSurfaceProps  uintptr
	keyMetalCompatible uintptr
	keyYCbCrMatrix     uintptr
	matrixITU709       uintptr
	matrixITU601       uintptr

	// VideoToolbox
	vtCreateSession     func(alloc, formatDesc, decSpec, dstAttrs uintptr, cb *vtOutputCallbackRecord, out *uintptr) int32
	vtDecodeFrame       func(session, sampleBuf uintptr, flags uint32, srcRefCon uintptr, infoFlags *uint32) int32
	vtWaitForAsync      func(session uintptr) int32
	vtCanAcceptFormat   func(session, formatDesc uintptr) bool
	vtInvalidateSession func(session uintptr)
	vtSetProperty       func(session, key, val uintptr) int32
	vtCopyProperty      func(session, key, alloc uintptr, out *uintptr) int32
	vtIsHWDecodeSupport func(codecType uint32) bool

	keyEnableHW  uintptr
	keyRequireHW uintptr
	keyUsingHW   uintptr
	keyRealTime  uintptr

	// libobjc
	poolPush func() uintptr
	poolPop  func(pool uintptr)

	// Single process-wide callback trampoline.
	callbackPtr uintptr
}

var (
	vtOnce sync.Once
	vtLib  *vtAPI
	vtErr  error

	vtRegMu sync.RWMutex
	vtReg   = map[uintptr]*vtDecoder{}
	vtSeq   atomic.Uintptr

	darwinGPUOnce sync.Once
	darwinGPUs    []*GPU
)

func derefSym(lib uintptr, name string) (uintptr, error) {
	p, err := purego.Dlsym(lib, name)
	if err != nil || p == 0 {
		return 0, fmt.Errorf("dlsym %s: %w", name, err)
	}
	return **(**uintptr)(unsafe.Pointer(&p)), nil
}

func loadVT() (*vtAPI, error) {
	vtOnce.Do(func() {
		open := func(path string) (uintptr, error) {
			return purego.Dlopen(path, purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		}
		cf, err := open("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation")
		if err != nil {
			vtErr = fmt.Errorf("mf: load CoreFoundation: %w", err)
			return
		}
		cm, err := open("/System/Library/Frameworks/CoreMedia.framework/CoreMedia")
		if err != nil {
			vtErr = fmt.Errorf("mf: load CoreMedia: %w", err)
			return
		}
		cv, err := open("/System/Library/Frameworks/CoreVideo.framework/CoreVideo")
		if err != nil {
			vtErr = fmt.Errorf("mf: load CoreVideo: %w", err)
			return
		}
		vt, err := open("/System/Library/Frameworks/VideoToolbox.framework/VideoToolbox")
		if err != nil {
			vtErr = fmt.Errorf("mf: load VideoToolbox: %w", err)
			return
		}
		objc, err := open("/usr/lib/libobjc.A.dylib")
		if err != nil {
			vtErr = fmt.Errorf("mf: load libobjc: %w", err)
			return
		}

		a := &vtAPI{}
		for _, f := range []struct {
			lib  uintptr
			fn   any
			name string
		}{
			{cf, &a.cfRetain, "CFRetain"},
			{cf, &a.cfRelease, "CFRelease"},
			{cf, &a.cfEqual, "CFEqual"},
			{cf, &a.cfDictCreate, "CFDictionaryCreate"},
			{cf, &a.cfArrayCreate, "CFArrayCreate"},
			{cf, &a.cfNumberCreate, "CFNumberCreate"},
			{cf, &a.cfBoolGetValue, "CFBooleanGetValue"},

			{cm, &a.cmH264FormatDesc, "CMVideoFormatDescriptionCreateFromH264ParameterSets"},
			{cm, &a.cmHEVCFormatDesc, "CMVideoFormatDescriptionCreateFromHEVCParameterSets"},
			{cm, &a.cmBlockCreate, "CMBlockBufferCreateWithMemoryBlock"},
			{cm, &a.cmBlockReplace, "CMBlockBufferReplaceDataBytes"},
			{cm, &a.cmSampleCreate, "CMSampleBufferCreateReady"},

			{cv, &a.cvLockBase, "CVPixelBufferLockBaseAddress"},
			{cv, &a.cvUnlockBase, "CVPixelBufferUnlockBaseAddress"},
			{cv, &a.cvGetPixelFormat, "CVPixelBufferGetPixelFormatType"},
			{cv, &a.cvGetWidth, "CVPixelBufferGetWidth"},
			{cv, &a.cvGetHeight, "CVPixelBufferGetHeight"},
			{cv, &a.cvGetBytesPerRow, "CVPixelBufferGetBytesPerRow"},
			{cv, &a.cvGetBaseAddr, "CVPixelBufferGetBaseAddress"},
			{cv, &a.cvIsPlanar, "CVPixelBufferIsPlanar"},
			{cv, &a.cvGetPlaneCount, "CVPixelBufferGetPlaneCount"},
			{cv, &a.cvGetPlaneBase, "CVPixelBufferGetBaseAddressOfPlane"},
			{cv, &a.cvGetPlaneBPR, "CVPixelBufferGetBytesPerRowOfPlane"},
			{cv, &a.cvGetPlaneHeight, "CVPixelBufferGetHeightOfPlane"},
			{cv, &a.cvCopyAttachment, "CVBufferCopyAttachment"},

			{vt, &a.vtCreateSession, "VTDecompressionSessionCreate"},
			{vt, &a.vtDecodeFrame, "VTDecompressionSessionDecodeFrame"},
			{vt, &a.vtWaitForAsync, "VTDecompressionSessionWaitForAsynchronousFrames"},
			{vt, &a.vtCanAcceptFormat, "VTDecompressionSessionCanAcceptFormatDescription"},
			{vt, &a.vtInvalidateSession, "VTDecompressionSessionInvalidate"},
			{vt, &a.vtSetProperty, "VTSessionSetProperty"},
			{vt, &a.vtCopyProperty, "VTSessionCopyProperty"},
			{vt, &a.vtIsHWDecodeSupport, "VTIsHardwareDecodeSupported"},

			{objc, &a.poolPush, "objc_autoreleasePoolPush"},
			{objc, &a.poolPop, "objc_autoreleasePoolPop"},
		} {
			p, err := purego.Dlsym(f.lib, f.name)
			if err != nil || p == 0 {
				vtErr = fmt.Errorf("mf: symbol %s: %w", f.name, err)
				return
			}
			purego.RegisterFunc(f.fn, p)
		}

		// Exported struct addresses (not dereferenced).
		for _, s := range []struct {
			dst  *uintptr
			name string
		}{
			{&a.cfDictKeyCB, "kCFTypeDictionaryKeyCallBacks"},
			{&a.cfDictValCB, "kCFTypeDictionaryValueCallBacks"},
			{&a.cfArrayCB, "kCFTypeArrayCallBacks"},
		} {
			p, err := purego.Dlsym(cf, s.name)
			if err != nil || p == 0 {
				vtErr = fmt.Errorf("mf: symbol %s: %w", s.name, err)
				return
			}
			*s.dst = p
		}

		// Exported CFTypeRef/CFStringRef constants (dereferenced).
		for _, c := range []struct {
			lib  uintptr
			dst  *uintptr
			name string
		}{
			{cf, &a.cfBoolTrue, "kCFBooleanTrue"},
			{cf, &a.cfBoolFalse, "kCFBooleanFalse"},
			{cv, &a.keyPixelFormatType, "kCVPixelBufferPixelFormatTypeKey"},
			{cv, &a.keyIOSurfaceProps, "kCVPixelBufferIOSurfacePropertiesKey"},
			{cv, &a.keyMetalCompatible, "kCVPixelBufferMetalCompatibilityKey"},
			{cv, &a.keyYCbCrMatrix, "kCVImageBufferYCbCrMatrixKey"},
			{cv, &a.matrixITU709, "kCVImageBufferYCbCrMatrix_ITU_R_709_2"},
			{cv, &a.matrixITU601, "kCVImageBufferYCbCrMatrix_ITU_R_601_4"},
			{vt, &a.keyEnableHW, "kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder"},
			{vt, &a.keyRequireHW, "kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder"},
			{vt, &a.keyUsingHW, "kVTDecompressionPropertyKey_UsingHardwareAcceleratedVideoDecoder"},
			{vt, &a.keyRealTime, "kVTDecompressionPropertyKey_RealTime"},
		} {
			v, err := derefSym(c.lib, c.name)
			if err != nil {
				vtErr = fmt.Errorf("mf: constant %s: %w", c.name, err)
				return
			}
			*c.dst = v
		}

		a.callbackPtr = purego.NewCallback(vtOutputCallback)
		vtLib = a
	})
	return vtLib, vtErr
}

func vtFourCC(v uint32) string {
	return string([]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

func vtNative(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

func initThread() error {
	_, err := loadVT()
	return err
}

func darwinGPUName() string {
	if s, err := unix.Sysctl("machdep.cpu.brand_string"); err == nil {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return "Apple VideoToolbox"
}

func listGPUs() []*GPU {
	darwinGPUOnce.Do(func() {
		api, err := loadVT()
		if err != nil {
			return
		}
		var profiles []string
		if api.vtIsHWDecodeSupport(cmCodecH264) {
			profiles = append(profiles, ProfileH264)
		}
		if api.vtIsHWDecodeSupport(cmCodecHEVC) {
			profiles = append(profiles,
				ProfileHEVCMain,
				ProfileHEVCMain10,
				ProfileHEVCMain444,
				ProfileHEVCMain10444,
				ProfileHEVCSCC,
			)
		}
		if len(profiles) > 0 {
			darwinGPUs = []*GPU{{Name: darwinGPUName(), Profiles: profiles}}
		}
	})
	return darwinGPUs
}

func openMFT(c Codec, g *GPU) (backend, error) {
	if c != H264 && c != HEVC {
		return nil, ErrNoDecoder
	}
	api, err := loadVT()
	if err != nil {
		return nil, errors.Join(err, ErrNoDecoder)
	}
	d := &vtDecoder{
		api:    api,
		codec:  c,
		wantHW: g != nil,
		id:     vtSeq.Add(1),
		info: Info{
			Name: "VideoToolbox " + c.String(),
		},
	}
	if g != nil {
		d.info.GPU = g.Name
	}
	vtRegMu.Lock()
	vtReg[d.id] = d
	vtRegMu.Unlock()
	return d, nil
}

func probeInput(c Codec, _ uint32) (string, error) {
	if c != H264 && c != HEVC {
		return "", ErrNoDecoder
	}
	if _, err := loadVT(); err != nil {
		return "", errors.Join(err, ErrNoDecoder)
	}
	return "VideoToolbox " + c.String(), nil
}

// vtDecoder decodes one H.264 or HEVC stream via Apple's VideoToolbox on
// Decoder's dedicated OS thread.
type vtDecoder struct {
	api    *vtAPI
	codec  Codec
	wantHW bool
	id     uintptr
	info   Info

	// Active parameter sets (without Annex B start codes).
	vps, sps, pps [][]byte
	// Parameter sets currently baked into formatDesc.
	activePS   [][]byte
	psPending  bool
	is444      bool
	session444 bool
	// yuvOut: DecodeYUV uses the decoder, whose session then outputs 4:2:0
	// in the range the SPS signals (fullRange), so VideoToolbox passes the
	// samples through rather than converting them.
	yuvOut    bool
	fullRange bool

	formatDesc uintptr
	session    uintptr
	avccBuf    []byte

	// Monotonic PTS counter for VideoToolbox (duplicate PTS is undefined
	// in CMSampleBuffer); Frame.Time always carries the caller's t.
	ptsSeq int64

	// Per-Decode callback state. Guarded by cbMu / atomic so Go's race
	// detector is satisfied even when VideoToolbox invokes the callback
	// from an internal worker thread before returning synchronously.
	hidden        atomic.Bool
	cbMu          sync.Mutex
	cbFrames      []Frame
	cbErr         error
	cbYUV         *YUV420       // DecodeYUV's destination; nil for RGBA
	cbNV12        *NV12         // decodeNV12's destination; nil for RGBA
	cbBuf         bool          // DecodeBuffer's: keep the pixel buffers
	cbBufs        []PixelBuffer // retained by the callback for DecodeBuffer
	cbBufFallback *image.RGBA   // non-4:2:0 decoded image when DecodeBuffer consumed au
}

func (d *vtDecoder) resetCB(hidden bool) {
	d.hidden.Store(hidden)
	d.cbMu.Lock()
	d.cbFrames = nil
	d.cbErr = nil
	d.cbBufFallback = nil
	d.cbMu.Unlock()
}

func (d *vtDecoder) takeCB() ([]Frame, error) {
	d.cbMu.Lock()
	out, err := d.cbFrames, d.cbErr
	d.cbFrames, d.cbErr = nil, nil
	d.cbMu.Unlock()
	return out, err
}

func (d *vtDecoder) Info() Info {
	d.cbMu.Lock()
	i := d.info
	d.cbMu.Unlock()
	i.Outputs = slices.Clone(i.Outputs)
	return i
}

func (d *vtDecoder) closeSession() {
	if d.session != 0 {
		d.api.vtWaitForAsync(d.session)
		d.api.vtInvalidateSession(d.session)
		d.api.cfRelease(d.session)
		d.session = 0
	}
}

func (d *vtDecoder) close() {
	pool := d.api.poolPush()
	defer d.api.poolPop(pool)

	d.closeSession()
	if d.formatDesc != 0 {
		d.api.cfRelease(d.formatDesc)
		d.formatDesc = 0
	}
	vtRegMu.Lock()
	delete(vtReg, d.id)
	vtRegMu.Unlock()
}

func (d *vtDecoder) Flush() ([]Frame, error) {
	if d.session == 0 {
		return nil, nil
	}
	pool := d.api.poolPush()
	defer d.api.poolPop(pool)

	d.resetCB(false)
	if st := d.api.vtWaitForAsync(d.session); st != 0 {
		d.takeCB()
		return nil, fmt.Errorf("mf: VTDecompressionSessionWaitForAsynchronousFrames failed (OSStatus %d)", st)
	}
	return d.takeCB()
}

func (d *vtDecoder) Decode(au []byte, t int64, hidden bool) ([]Frame, error) {
	if len(au) == 0 {
		return nil, nil
	}
	pool := d.api.poolPush()
	defer d.api.poolPop(pool)

	units := splitAnnexBUnits(d.codec, au)
	var all []Frame
	for _, nals := range units {
		frames, err := d.decodeUnit(nals, t, hidden)
		all = append(all, frames...)
		if err != nil {
			return all, err
		}
	}
	return all, nil
}

// DecodeYUV decodes au as Decode does and copies its picture into dst as
// 4:2:0 planes.
func (d *vtDecoder) DecodeYUV(au []byte, dst *YUV420) (bool, error) {
	d.useYUV()
	d.cbMu.Lock()
	d.cbYUV = dst
	d.cbMu.Unlock()
	frames, err := d.Decode(au, 0, false)
	d.cbMu.Lock()
	d.cbYUV = nil
	d.cbMu.Unlock()
	return len(frames) > 0, err
}

// decodeNV12 decodes au as Decode does and copies its picture into dst as
// bi-planar 4:2:0 NV12.
func (d *vtDecoder) decodeNV12(au []byte, dst *NV12) (bool, error) {
	dst.Fallback = nil
	d.cbMu.Lock()
	d.cbNV12 = dst
	d.cbMu.Unlock()
	frames, err := d.Decode(au, 0, false)
	d.cbMu.Lock()
	d.cbNV12 = nil
	d.cbMu.Unlock()
	return len(frames) > 0, err
}

// DecodeBuffer decodes au as Decode does and returns its picture's pixel
// buffer, retained, without copying its planes.
func (d *vtDecoder) DecodeBuffer(au []byte) (PixelBuffer, bool, error) {
	d.cbMu.Lock()
	d.cbBuf = true
	d.cbBufFallback = nil
	d.cbMu.Unlock()
	_, err := d.Decode(au, 0, false)
	d.cbMu.Lock()
	bufs := d.cbBufs
	fb := d.cbBufFallback
	d.cbBuf, d.cbBufs, d.cbBufFallback = false, nil, nil
	d.cbMu.Unlock()
	if err != nil || len(bufs) == 0 {
		for _, b := range bufs {
			if b.Ref != 0 {
				d.api.cfRelease(b.Ref)
			}
		}
		return PixelBuffer{Fallback: fb}, false, err
	}
	// One unit gives one picture; should more come, the last is it.
	for _, b := range bufs[:len(bufs)-1] {
		if b.Ref != 0 {
			d.api.cfRelease(b.Ref)
		}
	}
	return bufs[len(bufs)-1], true, nil
}

// useYUV has the session output 4:2:0 as the stream codes it, for
// DecodeYUV and DecodeBuffer, in buffers Metal reads (IOSurfaces).
func (d *vtDecoder) useYUV() {
	if !d.yuvOut {
		d.yuvOut = true
		if d.session != 0 {
			pool := d.api.poolPush()
			d.closeSession() // the next unit opens one with 4:2:0 output
			d.api.poolPop(pool)
		}
	}
}

func (d *vtDecoder) scanNALs(nals [][]byte) (vcl [][]byte, totalLen int, psChanged bool) {
	var newVPS, newSPS, newPPS [][]byte
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		if d.codec == HEVC {
			if len(nal) < 2 {
				continue
			}
			typ := (nal[0] >> 1) & 0x3f
			switch typ {
			case 32:
				newVPS = append(newVPS, nal)
			case 33:
				newSPS = append(newSPS, nal)
			case 34:
				newPPS = append(newPPS, nal)
			case 35: // AUD
			default:
				vcl = append(vcl, nal)
				totalLen += 4 + len(nal)
			}
		} else {
			typ := nal[0] & 0x1f
			switch typ {
			case 7:
				newSPS = append(newSPS, nal)
			case 8:
				newPPS = append(newPPS, nal)
			case 9: // AUD
			default:
				vcl = append(vcl, nal)
				totalLen += 4 + len(nal)
			}
		}
	}

	if len(newVPS) > 0 {
		d.vps = cloneNALs(newVPS)
		psChanged = true
	}
	if len(newSPS) > 0 {
		d.sps = cloneNALs(newSPS)
		psChanged = true
		if d.codec == HEVC {
			p, chroma := hevcSPS(newSPS[0])
			d.is444 = chroma == 3 || p == ProfileHEVCMain444 || p == ProfileHEVCMain10444 || p == ProfileHEVCSCC
		} else {
			d.is444 = h264Profile(newSPS[0]) == ProfileH264Ext
			d.fullRange = h264FullRange(newSPS[0])
		}
	}
	if len(newPPS) > 0 {
		d.pps = cloneNALs(newPPS)
		psChanged = true
	}
	if psChanged {
		d.psPending = true
	}
	return vcl, totalLen, psChanged
}

func (d *vtDecoder) decodeUnit(nals [][]byte, t int64, hidden bool) ([]Frame, error) {
	vcl, totalLen, psChanged := d.scanNALs(nals)

	if d.cbNV12 != nil || d.cbBuf {
		if d.is444 {
			return nil, ErrNotNV12
		}
		d.useYUV()
	}

	if psChanged || d.psPending || d.session == 0 {
		if err := d.ensureSession(); err != nil {
			return nil, err
		}
	}

	if d.session == 0 || len(vcl) == 0 {
		return nil, nil
	}

	// Frame NAL units into 4-byte length-prefixed AVCC/HVCC sample data.
	if cap(d.avccBuf) < totalLen {
		d.avccBuf = make([]byte, totalLen)
	}
	avcc := d.avccBuf[:totalLen]
	off := 0
	for _, nal := range vcl {
		binary.BigEndian.PutUint32(avcc[off:], uint32(len(nal)))
		off += 4
		off += copy(avcc[off:], nal)
	}

	var blockBuf uintptr
	if st := d.api.cmBlockCreate(0, 0, uintptr(len(avcc)), 0, 0, 0, uintptr(len(avcc)), 0, &blockBuf); st != 0 {
		return nil, fmt.Errorf("mf: CMBlockBufferCreateWithMemoryBlock failed (OSStatus %d)", st)
	}
	defer d.api.cfRelease(blockBuf)

	if st := d.api.cmBlockReplace(unsafe.Pointer(&avcc[0]), blockBuf, 0, uintptr(len(avcc))); st != 0 {
		return nil, fmt.Errorf("mf: CMBlockBufferReplaceDataBytes failed (OSStatus %d)", st)
	}
	runtime.KeepAlive(avcc)

	d.ptsSeq++
	timing := cmSampleTimingInfo{
		presentationTimeStamp: cmTime{
			value:     d.ptsSeq,
			timescale: 60000,
			flags:     cmTimeFlagsValid,
		},
	}
	sampleSize := uintptr(len(avcc))
	var sampleBuf uintptr
	if st := d.api.cmSampleCreate(0, blockBuf, d.formatDesc, 1, 1, &timing, 1, &sampleSize, &sampleBuf); st != 0 {
		return nil, fmt.Errorf("mf: CMSampleBufferCreateReady failed (OSStatus %d)", st)
	}
	defer d.api.cfRelease(sampleBuf)

	d.resetCB(hidden)

	var infoFlags uint32
	// decodeFlags = 0: synchronous decode without temporal reordering; the
	// output callback runs before VTDecompressionSessionDecodeFrame returns.
	if st := d.api.vtDecodeFrame(d.session, sampleBuf, 0, uintptr(t), &infoFlags); st != 0 {
		d.takeCB()
		return nil, fmt.Errorf("mf: VTDecompressionSessionDecodeFrame failed (OSStatus %d)", st)
	}
	if d.yuvOut {
		// DecodeYUV's callers need the picture now: should VideoToolbox
		// have deferred it, wait for it. VideoToolbox bounds the wait.
		d.api.vtWaitForAsync(d.session)
	}

	return d.takeCB()
}

func (d *vtDecoder) parameterSets() [][]byte {
	if d.codec == HEVC {
		if len(d.vps) == 0 || len(d.sps) == 0 || len(d.pps) == 0 {
			return nil
		}
		ps := make([][]byte, 0, len(d.vps)+len(d.sps)+len(d.pps))
		ps = append(ps, d.vps...)
		ps = append(ps, d.sps...)
		ps = append(ps, d.pps...)
		return ps
	}
	if len(d.sps) == 0 || len(d.pps) == 0 {
		return nil
	}
	ps := make([][]byte, 0, len(d.sps)+len(d.pps))
	ps = append(ps, d.sps...)
	ps = append(ps, d.pps...)
	return ps
}

func (d *vtDecoder) ensureSession() error {
	ps := d.parameterSets()
	if len(ps) == 0 {
		return nil
	}
	if d.session != 0 && equalNALs(ps, d.activePS) {
		d.psPending = false
		return nil
	}

	fd, err := d.createFormatDescription(ps)
	if err != nil {
		return err
	}

	if d.session != 0 && d.session444 == d.is444 && d.api.vtCanAcceptFormat(d.session, fd) {
		if d.formatDesc != 0 {
			d.api.cfRelease(d.formatDesc)
		}
		d.formatDesc = fd
		d.activePS = cloneNALs(ps)
		d.psPending = false
		return nil
	}

	d.closeSession()
	if d.formatDesc != 0 {
		d.api.cfRelease(d.formatDesc)
		d.formatDesc = 0
	}

	session, offered, err := d.createSession(fd)
	if err != nil {
		d.api.cfRelease(fd)
		return err
	}

	d.formatDesc = fd
	d.session = session
	d.session444 = d.is444
	d.activePS = cloneNALs(ps)
	d.psPending = false
	d.info.Outputs = offered
	return nil
}

func (d *vtDecoder) createFormatDescription(ps [][]byte) (uintptr, error) {
	ptrs := make([]uintptr, len(ps))
	sizes := make([]uintptr, len(ps))
	for i, n := range ps {
		ptrs[i] = uintptr(unsafe.Pointer(&n[0]))
		sizes[i] = uintptr(len(n))
	}
	var fd uintptr
	var st int32
	if d.codec == HEVC {
		st = d.api.cmHEVCFormatDesc(0, uintptr(len(ps)), &ptrs[0], &sizes[0], 4, 0, &fd)
	} else {
		st = d.api.cmH264FormatDesc(0, uintptr(len(ps)), &ptrs[0], &sizes[0], 4, &fd)
	}
	runtime.KeepAlive(ps)
	runtime.KeepAlive(ptrs)
	runtime.KeepAlive(sizes)
	if st != 0 || fd == 0 {
		return 0, fmt.Errorf("mf: CMVideoFormatDescriptionCreate failed (OSStatus %d)", st)
	}
	return fd, nil
}

func (d *vtDecoder) createSession(fd uintptr) (uintptr, []string, error) {
	// Video decoder specification dictionary.
	var specKeys, specVals []uintptr
	if d.wantHW {
		specKeys = []uintptr{d.api.keyEnableHW, d.api.keyRequireHW}
		specVals = []uintptr{d.api.cfBoolTrue, d.api.cfBoolTrue}
	} else {
		specKeys = []uintptr{d.api.keyEnableHW}
		specVals = []uintptr{d.api.cfBoolFalse}
	}
	spec := d.api.cfDictCreate(0, &specKeys[0], &specVals[0], len(specKeys), d.api.cfDictKeyCB, d.api.cfDictValCB)
	if spec == 0 {
		return 0, nil, errors.New("mf: CFDictionaryCreate(decoderSpec) failed")
	}
	defer d.api.cfRelease(spec)

	// Destination pixel format preferences. Asking for bi-planar YCbCr
	// preserves native chroma (4:4:4 vs 4:2:0) and avoids wasted conversion
	// on DecodeHidden frames, with BGRA as universal fallback.
	var fmts []uint32
	switch {
	case d.is444:
		fmts = []uint32{cvPixFmt444f, cvPixFmt444v, cvPixFmt32BGRA}
	case d.yuvOut && d.fullRange:
		fmts = []uint32{cvPixFmt420f, cvPixFmt420v}
	case d.yuvOut:
		fmts = []uint32{cvPixFmt420v, cvPixFmt420f}
	default:
		fmts = []uint32{cvPixFmt420f, cvPixFmt420v, cvPixFmt32BGRA}
	}
	offered := make([]string, len(fmts))
	cfNums := make([]uintptr, len(fmts))
	for i, f := range fmts {
		offered[i] = vtFourCC(f)
		v := int32(f)
		n := d.api.cfNumberCreate(0, cfNumberSInt32Type, unsafe.Pointer(&v))
		if n == 0 {
			for j := range i {
				d.api.cfRelease(cfNums[j])
			}
			return 0, nil, errors.New("mf: CFNumberCreate(pixelFormat) failed")
		}
		cfNums[i] = n
	}
	defer func() {
		for _, n := range cfNums {
			d.api.cfRelease(n)
		}
	}()

	fmtArray := d.api.cfArrayCreate(0, &cfNums[0], len(cfNums), d.api.cfArrayCB)
	if fmtArray == 0 {
		return 0, nil, errors.New("mf: CFArrayCreate(pixelFormats) failed")
	}
	defer d.api.cfRelease(fmtArray)

	dstKeys := []uintptr{d.api.keyPixelFormatType}
	dstVals := []uintptr{fmtArray}
	if d.yuvOut {
		// Pictures for the GPU (DecodeBuffer): in IOSurfaces Metal reads.
		ioProps := d.api.cfDictCreate(0, nil, nil, 0, d.api.cfDictKeyCB, d.api.cfDictValCB)
		if ioProps == 0 {
			return 0, nil, errors.New("mf: CFDictionaryCreate(IOSurfaceProperties) failed")
		}
		defer d.api.cfRelease(ioProps)
		dstKeys = append(dstKeys, d.api.keyIOSurfaceProps, d.api.keyMetalCompatible)
		dstVals = append(dstVals, ioProps, d.api.cfBoolTrue)
	}
	dstAttrs := d.api.cfDictCreate(0, &dstKeys[0], &dstVals[0], len(dstKeys), d.api.cfDictKeyCB, d.api.cfDictValCB)
	if dstAttrs == 0 {
		return 0, nil, errors.New("mf: CFDictionaryCreate(dstAttrs) failed")
	}
	defer d.api.cfRelease(dstAttrs)

	cb := vtOutputCallbackRecord{
		callback: d.api.callbackPtr,
		refCon:   d.id,
	}
	var session uintptr
	if st := d.api.vtCreateSession(0, fd, spec, dstAttrs, &cb, &session); st != 0 || session == 0 {
		return 0, nil, fmt.Errorf("mf: VTDecompressionSessionCreate failed (OSStatus %d)", st)
	}

	// Best-effort low-latency real-time hint.
	d.api.vtSetProperty(session, d.api.keyRealTime, d.api.cfBoolTrue)

	if d.wantHW {
		var usingHW uintptr
		if st := d.api.vtCopyProperty(session, d.api.keyUsingHW, 0, &usingHW); st == 0 && usingHW != 0 {
			hw := d.api.cfBoolGetValue(usingHW)
			d.api.cfRelease(usingHW)
			if !hw {
				d.api.vtInvalidateSession(session)
				d.api.cfRelease(session)
				return 0, nil, errNotOnGPU
			}
		}
	}

	return session, offered, nil
}

// vtOutputCallback is the single process-wide VTDecompressionOutputCallback
// trampoline registered with purego.NewCallback.
func vtOutputCallback(refCon, srcRefCon uintptr, status int32, infoFlags uint32, imageBuf uintptr, _, _ cmTime) {
	vtRegMu.RLock()
	d := vtReg[refCon]
	vtRegMu.RUnlock()
	if d == nil {
		return
	}
	if status != 0 {
		d.cbMu.Lock()
		if d.cbErr == nil {
			d.cbErr = fmt.Errorf("mf: VideoToolbox decode output failed (OSStatus %d)", status)
		}
		d.cbMu.Unlock()
		return
	}
	if infoFlags&vtDecodeInfoFrameDropped != 0 || imageBuf == 0 {
		return
	}

	frameTime := int64(srcRefCon)
	d.cbMu.Lock()
	yuv, nv12, keep := d.cbYUV, d.cbNV12, d.cbBuf
	d.cbMu.Unlock()
	if keep {
		pixFmt := d.api.cvGetPixelFormat(imageBuf)
		if pixFmt != cvPixFmt420v && pixFmt != cvPixFmt420f {
			img, output, err := d.extractImage(imageBuf)
			if err == nil {
				err = fmt.Errorf("%w: VideoToolbox gave %s, not 4:2:0 YCbCr", ErrNotNV12, output)
			}
			d.cbMu.Lock()
			if output != "" {
				d.info.Output = output
			}
			if err != nil && d.cbErr == nil {
				d.cbErr = err
			}
			if img != nil {
				d.cbBufFallback = img
			}
			d.cbMu.Unlock()
			return
		}
		// imageBuf is VideoToolbox's only during the call: retain it.
		b, output, err := d.api.yuvBuffer(imageBuf)
		d.cbMu.Lock()
		if output != "" {
			d.info.Output = output
		}
		if err != nil {
			if d.cbErr == nil {
				d.cbErr = err
			}
		} else {
			d.api.cfRetain(imageBuf)
			d.cbBufs = append(d.cbBufs, b)
			d.cbFrames = append(d.cbFrames, Frame{Time: frameTime})
		}
		d.cbMu.Unlock()
		return
	}
	if yuv != nil {
		output, err := d.extractYUV(imageBuf, yuv)
		d.recordCBResult(frameTime, output, nil, err)
		return
	}
	if nv12 != nil {
		pixFmt := d.api.cvGetPixelFormat(imageBuf)
		if pixFmt != cvPixFmt420v && pixFmt != cvPixFmt420f {
			img, output, err := d.extractImage(imageBuf)
			if err == nil {
				nv12.Fallback = img
				err = fmt.Errorf("%w: VideoToolbox gave %s, not 4:2:0 YCbCr", ErrNotNV12, output)
			}
			d.recordCBResult(frameTime, output, nil, err)
			return
		}
		output, err := d.extractNV12(imageBuf, nv12)
		d.recordCBResult(frameTime, output, nil, err)
		return
	}
	if d.hidden.Load() {
		d.cbMu.Lock()
		d.cbFrames = append(d.cbFrames, Frame{Time: frameTime})
		d.cbMu.Unlock()
		return
	}

	img, output, err := d.extractImage(imageBuf)
	d.recordCBResult(frameTime, output, img, err)
}

func (d *vtDecoder) recordCBResult(frameTime int64, output string, img *image.RGBA, err error) {
	d.cbMu.Lock()
	if output != "" {
		d.info.Output = output
	}
	if err != nil {
		if d.cbErr == nil {
			d.cbErr = err
		}
	} else {
		d.cbFrames = append(d.cbFrames, Frame{RGBA: img, Time: frameTime})
	}
	d.cbMu.Unlock()
}

func (d *vtDecoder) extractImage(pixelBuf uintptr) (*image.RGBA, string, error) {
	if rc := d.api.cvLockBase(pixelBuf, cvPixelBufferLockReadOnly); rc != 0 {
		return nil, "", fmt.Errorf("mf: CVPixelBufferLockBaseAddress failed (%d)", rc)
	}
	defer d.api.cvUnlockBase(pixelBuf, cvPixelBufferLockReadOnly)

	pixFmt := d.api.cvGetPixelFormat(pixelBuf)
	w := int(d.api.cvGetWidth(pixelBuf))
	h := int(d.api.cvGetHeight(pixelBuf))
	if w <= 0 || h <= 0 {
		return nil, "", fmt.Errorf("mf: invalid decoded size %dx%d", w, h)
	}
	outName := vtFourCC(pixFmt)

	dst := image.NewRGBA(image.Rect(0, 0, w, h))

	switch pixFmt {
	case cvPixFmt32BGRA, cvPixFmt32RGBA:
		base := d.api.cvGetBaseAddr(pixelBuf)
		pitch := int(d.api.cvGetBytesPerRow(pixelBuf))
		if base == 0 || pitch < w*4 {
			return nil, "", errors.New("mf: invalid packed pixel buffer")
		}
		src := unsafe.Slice((*byte)(vtNative(base)), pitch*h)
		if pixFmt == cvPixFmt32BGRA {
			bgraToRGBA(dst, src, pitch)
		} else {
			rgbaToRGBA(dst, src, pitch)
		}
		return dst, outName, nil

	case cvPixFmt420v, cvPixFmt420f, cvPixFmt444v, cvPixFmt444f:
		if !d.api.cvIsPlanar(pixelBuf) || d.api.cvGetPlaneCount(pixelBuf) < 2 {
			return nil, "", fmt.Errorf("mf: expected bi-planar buffer for %s", outName)
		}
		yBase := d.api.cvGetPlaneBase(pixelBuf, 0)
		uvBase := d.api.cvGetPlaneBase(pixelBuf, 1)
		yPitch := int(d.api.cvGetPlaneBPR(pixelBuf, 0))
		uvPitch := int(d.api.cvGetPlaneBPR(pixelBuf, 1))
		yH := int(d.api.cvGetPlaneHeight(pixelBuf, 0))
		uvH := int(d.api.cvGetPlaneHeight(pixelBuf, 1))
		if yBase == 0 || uvBase == 0 || yPitch < w || yH < h {
			return nil, "", fmt.Errorf("mf: invalid YCbCr planes for %s", outName)
		}
		yp := unsafe.Slice((*byte)(vtNative(yBase)), yPitch*yH)
		uv := unsafe.Slice((*byte)(vtNative(uvBase)), uvPitch*uvH)

		bt709 := d.isBT709(pixelBuf)
		fullRange := pixFmt == cvPixFmt420f || pixFmt == cvPixFmt444f
		m := newYUV(bt709, fullRange)

		if pixFmt == cvPixFmt444v || pixFmt == cvPixFmt444f {
			if uvPitch < w*2 || uvH < h {
				return nil, "", fmt.Errorf("mf: invalid 4:4:4 UV plane (%dx%d, pitch %d)", w, uvH, uvPitch)
			}
			ycbcr444BiPlanarToRGBA(dst, yp, yPitch, uv, uvPitch, m)
		} else {
			if uvPitch < (w+1)&^1 || uvH < (h+1)/2 {
				return nil, "", fmt.Errorf("mf: invalid 4:2:0 UV plane (%dx%d, pitch %d)", w, uvH, uvPitch)
			}
			nv12PlanesToRGBA(dst, yp, yPitch, uv, uvPitch, m)
		}
		return dst, outName, nil

	default:
		return nil, "", fmt.Errorf("mf: unsupported CoreVideo pixel format %s", outName)
	}
}

// extractYUV copies a 4:2:0 pixel buffer's planes into dst.
func (d *vtDecoder) extractYUV(pixelBuf uintptr, dst *YUV420) (string, error) {
	return d.api.readYUV(pixelBuf, dst)
}

// extractNV12 copies a 4:2:0 pixel buffer's planes into dst as NV12.
func (d *vtDecoder) extractNV12(pixelBuf uintptr, dst *NV12) (string, error) {
	return d.api.withNV12Planes(pixelBuf, func(yp []byte, yPitch int, uv []byte, uvPitch int, w, h int, pixFmt uint32) {
		copyNV12Direct(dst, yp, yPitch, uv, uvPitch, w, h, d.isBT709(pixelBuf), pixFmt == cvPixFmt420f)
	})
}

// yuvBuffer checks that pixelBuf holds a 4:2:0 picture, bi-planar, and
// returns it as a PixelBuffer, not retained, with its pixel format.
func (a *vtAPI) yuvBuffer(pixelBuf uintptr) (PixelBuffer, string, error) {
	pixFmt := a.cvGetPixelFormat(pixelBuf)
	name := vtFourCC(pixFmt)
	if pixFmt != cvPixFmt420v && pixFmt != cvPixFmt420f {
		return PixelBuffer{}, name, fmt.Errorf("%w: VideoToolbox gave %s, not 4:2:0 YCbCr", ErrNotNV12, name)
	}
	w := int(a.cvGetWidth(pixelBuf))
	h := int(a.cvGetHeight(pixelBuf))
	if w <= 0 || h <= 0 || !a.cvIsPlanar(pixelBuf) || a.cvGetPlaneCount(pixelBuf) < 2 {
		return PixelBuffer{}, name, fmt.Errorf("mf: invalid %s buffer %dx%d", name, w, h)
	}
	return PixelBuffer{
		Ref:       pixelBuf,
		Width:     w,
		Height:    h,
		BT709:     a.isBT709(pixelBuf),
		FullRange: pixFmt == cvPixFmt420f,
	}, name, nil
}

// withNV12Planes locks pixelBuf for reading, checks that it is 4:2:0 NV12,
// and hands its Y and interleaved CbCr plane slices to fn.
func (a *vtAPI) withNV12Planes(pixelBuf uintptr, fn func(yp []byte, yPitch int, uv []byte, uvPitch int, w, h int, pixFmt uint32)) (string, error) {
	if rc := a.cvLockBase(pixelBuf, cvPixelBufferLockReadOnly); rc != 0 {
		return "", fmt.Errorf("mf: CVPixelBufferLockBaseAddress failed (%d)", rc)
	}
	defer a.cvUnlockBase(pixelBuf, cvPixelBufferLockReadOnly)

	b, name, err := a.yuvBuffer(pixelBuf)
	if err != nil {
		return name, err
	}
	w, h := b.Width, b.Height
	yBase := a.cvGetPlaneBase(pixelBuf, 0)
	uvBase := a.cvGetPlaneBase(pixelBuf, 1)
	yPitch := int(a.cvGetPlaneBPR(pixelBuf, 0))
	uvPitch := int(a.cvGetPlaneBPR(pixelBuf, 1))
	yH := int(a.cvGetPlaneHeight(pixelBuf, 0))
	uvH := int(a.cvGetPlaneHeight(pixelBuf, 1))
	if yBase == 0 || uvBase == 0 || yPitch < w || yH < h || uvPitch < (w+1)&^1 || uvH < (h+1)/2 {
		return "", fmt.Errorf("mf: invalid YCbCr planes for %s", name)
	}
	yp := unsafe.Slice((*byte)(vtNative(yBase)), yPitch*yH)
	uv := unsafe.Slice((*byte)(vtNative(uvBase)), uvPitch*uvH)
	fn(yp, yPitch, uv, uvPitch, w, h, a.cvGetPixelFormat(pixelBuf))
	return name, nil
}

// readYUV copies a 4:2:0 pixel buffer's planes into dst, locked for
// reading meanwhile.
func (a *vtAPI) readYUV(pixelBuf uintptr, dst *YUV420) (string, error) {
	return a.withNV12Planes(pixelBuf, func(yp []byte, yPitch int, uv []byte, uvPitch int, w, h int, _ uint32) {
		copyNV12(dst, yp, yPitch, uv, uvPitch, w, h)
	})
}

func (d *vtDecoder) isBT709(pixelBuf uintptr) bool {
	return d.api.isBT709(pixelBuf)
}

func (a *vtAPI) isBT709(pixelBuf uintptr) bool {
	att := a.cvCopyAttachment(pixelBuf, a.keyYCbCrMatrix, nil)
	if att == 0 {
		return true // Mac ARD defaults to BT.709
	}
	defer a.cfRelease(att)
	if a.cfEqual(att, a.matrixITU601) {
		return false
	}
	return true
}

// splitAnnexBNALs returns each NAL unit in an Annex B byte stream without
// its 00 00 01 / 00 00 00 01 start code.
func splitAnnexBNALs(b []byte) [][]byte {
	var nals [][]byte
	nalStart := -1
	for i := 0; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			scStart := i
			if scStart > 0 && b[scStart-1] == 0 {
				scStart--
			}
			if nalStart >= 0 && scStart > nalStart {
				nals = append(nals, b[nalStart:scStart])
			}
			nalStart = i + 3
			i += 2
		}
	}
	if nalStart >= 0 && nalStart < len(b) {
		nals = append(nals, b[nalStart:])
	}
	return nals
}

// splitAnnexBUnits groups Annex B NAL units into access units (one picture
// each), so callers can pass either a single live access unit or a whole
// multi-frame clip in one Decode call.
func splitAnnexBUnits(c Codec, b []byte) [][][]byte {
	nals := splitAnnexBNALs(b)
	if len(nals) == 0 {
		return nil
	}
	var units [][][]byte
	var cur [][]byte
	seenSlice := false
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		var isSlice, firstSlice, startsNew bool
		if c == HEVC {
			if len(nal) < 2 {
				continue
			}
			t := (nal[0] >> 1) & 0x3f
			isSlice = t < 32
			firstSlice = isSlice && len(nal) > 2 && nal[2]&0x80 != 0
			startsNew = t == 32 || t == 33 || t == 34 || t == 35 || t == 39
		} else {
			t := nal[0] & 0x1f
			isSlice = t >= 1 && t <= 5
			firstSlice = (t == 1 || t == 5) && len(nal) > 1 && nal[1]&0x80 != 0
			startsNew = t == 6 || t == 7 || t == 8 || t == 9
		}
		if seenSlice && (firstSlice || startsNew) {
			units = append(units, cur)
			cur = nil
			seenSlice = false
		}
		cur = append(cur, nal)
		if isSlice {
			seenSlice = true
		}
	}
	if len(cur) > 0 {
		units = append(units, cur)
	}
	return units
}

func cloneNALs(src [][]byte) [][]byte {
	out := make([][]byte, len(src))
	for i, n := range src {
		out[i] = bytes.Clone(n)
	}
	return out
}

func equalNALs(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}
