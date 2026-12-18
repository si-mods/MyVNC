// SPDX-License-Identifier: GPL-2.0-or-later

//go:build darwin

package mf

import (
	"bytes"
	"errors"
	"image"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"
)

// TestVTMidStreamFormatSwitch checks that a single hardware Decoder handles
// a live change in resolution and chroma format (4:2:0 128x72 -> 4:4:4
// 1920x1080 -> 4:2:0 128x72) and preserves each frame's timestamp.
func TestVTMidStreamFormatSwitch(t *testing.T) {
	clip420, err := os.ReadFile("testdata/red420.h265")
	if err != nil {
		t.Fatal(err)
	}
	clip444, err := os.ReadFile("testdata/ard444.h265")
	if err != nil {
		t.Fatal(err)
	}

	d, err := NewDecoder(HEVC, Auto)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	units420 := split(HEVC, clip420)
	// Non-keyframe before any parameter set must be ignored without error.
	if frames, err := d.Decode(units420[1], 111); err != nil || len(frames) != 0 {
		t.Fatalf("pre-keyframe unit: %d frames, %v", len(frames), err)
	}

	frames, err := d.Decode(units420[0], 1000)
	if err != nil || len(frames) != 1 {
		t.Fatalf("4:2:0 keyframe: %d frames, %v", len(frames), err)
	}
	if frames[0].Rect.Dx() != 128 || frames[0].Rect.Dy() != 72 || frames[0].Time != 1000 {
		t.Fatalf("4:2:0 frame: rect=%v time=%d", frames[0].Rect, frames[0].Time)
	}
	if out := d.Info().Output; out != "420v" && out != "420f" {
		t.Fatalf("4:2:0 output=%q", out)
	}

	// Switch to 1920x1080 4:4:4 on the same decoder.
	frames, err = d.Decode(clip444, 2000)
	if err != nil || len(frames) != 1 {
		t.Fatalf("4:4:4 switch: %d frames, %v", len(frames), err)
	}
	if frames[0].Rect.Dx() != 1920 || frames[0].Rect.Dy() != 1080 || frames[0].Time != 2000 {
		t.Fatalf("4:4:4 frame: rect=%v time=%d", frames[0].Rect, frames[0].Time)
	}
	if info := d.Info(); info.GPU == "" || (info.Output != "444f" && info.Output != "444v") {
		t.Fatalf("4:4:4 info: %+v", info)
	}

	// Switch back to 128x72 4:2:0.
	frames, err = d.Decode(units420[0], 3000)
	if err != nil || len(frames) != 1 {
		t.Fatalf("switch back 4:2:0: %d frames, %v", len(frames), err)
	}
	if frames[0].Rect.Dx() != 128 || frames[0].Rect.Dy() != 72 || frames[0].Time != 3000 {
		t.Fatalf("switch back frame: rect=%v time=%d", frames[0].Rect, frames[0].Time)
	}
}

// TestVTConcurrentDecoders exercises multiple simultaneous hardware
// VideoToolbox sessions, as viewer's multi-band composer uses.
func TestVTConcurrentDecoders(t *testing.T) {
	clip, err := os.ReadFile("testdata/ard444.h265")
	if err != nil {
		t.Fatal(err)
	}
	const n = 4
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			d, err := NewDecoder(HEVC, Hardware)
			if err != nil {
				errs <- err
				return
			}
			defer d.Close()
			for j := range 5 {
				frames, err := d.Decode(clip, int64(idx*100+j))
				if err != nil {
					errs <- err
					return
				}
				if len(frames) != 1 || frames[0].Rect.Dx() != 1920 || frames[0].Rect.Dy() != 1080 {
					errs <- errStalled
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// TestVTARD444DecodeTiming logs hardware decode + RGBA conversion latency
// on the real macOS ARD 1080p 4:4:4 keyframe.
func TestVTARD444DecodeTiming(t *testing.T) {
	clip, err := os.ReadFile("testdata/ard444.h265")
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDecoder(HEVC, Hardware)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// Warm up session creation.
	if frames, err := d.Decode(clip, 0); err != nil || len(frames) != 1 {
		t.Fatalf("warmup: %d frames, %v", len(frames), err)
	}
	const iters = 20
	start := time.Now()
	for i := range iters {
		if n, err := d.DecodeHidden(clip, int64(i+1)); err != nil || n != 1 {
			t.Fatalf("hidden iter %d: %d frames, %v", i, n, err)
		}
	}
	hiddenAvg := time.Since(start) / iters

	start = time.Now()
	for i := range iters {
		frames, err := d.Decode(clip, int64(iters+i+1))
		if err != nil || len(frames) != 1 {
			t.Fatalf("iter %d: %d frames, %v", i, len(frames), err)
		}
	}
	avg := time.Since(start) / iters
	t.Logf("HEVC 4:4:4 1920x1080 on %s (%s): hidden %v/frame, full %v/frame", d.Info().Decoding(), d.Info().Output, hiddenAvg, avg)
}

// TestVTDecodeBuffer decodes the red clip into pixel buffers, as the RDP
// graphics pipeline does on macOS, and reads them back as DecodeYUV gives
// the same pictures.
func TestVTDecodeBuffer(t *testing.T) {
	data, err := os.ReadFile("testdata/red420.h264")
	if err != nil {
		t.Fatal(err)
	}
	bd, err := NewDecoder(H264, Auto)
	if err != nil {
		t.Fatal(err)
	}
	defer bd.Close()
	yd, err := NewDecoder(H264, Auto)
	if err != nil {
		t.Fatal(err)
	}
	defer yd.Close()
	var want, got YUV420
	for i, u := range split(H264, data) {
		b, ok, err := bd.DecodeBuffer(u)
		if err != nil || !ok {
			t.Fatalf("unit %d: %v, %v", i, ok, err)
		}
		if ok, err := yd.DecodeYUV(u, &want); err != nil || !ok {
			t.Fatalf("unit %d, DecodeYUV: %v, %v", i, ok, err)
		}
		if b.Width < 128 || b.Height < 72 {
			t.Fatalf("unit %d: a %dx%d buffer", i, b.Width, b.Height)
		}
		if wantFull := bd.Info().Output == "420f"; b.FullRange != wantFull {
			t.Fatalf("unit %d: FullRange=%v, want %v (output %q)", i, b.FullRange, wantFull, bd.Info().Output)
		}
		RetainPixelBuffer(b.Ref)
		err = ReadPixelBuffer(b, &got)
		ReleasePixelBuffer(b.Ref)
		if err != nil {
			t.Fatalf("unit %d: %v", i, err)
		}
		if got.Width != want.Width || got.Height != want.Height || !bytes.Equal(got.Y, want.Y) || !bytes.Equal(got.Cb, want.Cb) || !bytes.Equal(got.Cr, want.Cr) {
			t.Fatalf("unit %d: the buffer's planes (%dx%d) differ from DecodeYUV's (%dx%d)", i, got.Width, got.Height, want.Width, want.Height)
		}
		ReleasePixelBuffer(b.Ref)
	}
	if out := bd.Info().Output; out != "420v" && out != "420f" {
		t.Fatalf("output %q", out)
	}
}

// TestVTDecodeNV12 checks DecodeNV12 on H.264 and HEVC 4:2:0 clips, ErrNotNV12
// on 4:4:4 HEVC (for both DecodeNV12 and DecodeBuffer), HEVC 4:2:0 DecodeBuffer,
// and avccBuf reuse.
func TestVTDecodeNV12(t *testing.T) {
	for _, clip := range []struct {
		c    Codec
		file string
	}{
		{H264, "testdata/red420.h264"},
		{HEVC, "testdata/red420.h265"},
	} {
		data, err := os.ReadFile(clip.file)
		if err != nil {
			t.Fatal(err)
		}
		dnv, err := NewDecoder(clip.c, Auto)
		if err != nil {
			t.Fatal(err)
		}
		drgba, err := NewDecoder(clip.c, Auto)
		if err != nil {
			dnv.Close()
			t.Fatal(err)
		}
		dbuf, err := NewDecoder(clip.c, Auto)
		if err != nil {
			dnv.Close()
			drgba.Close()
			t.Fatal(err)
		}

		var nv NV12
		var keepY, keepUV *byte
		for i, u := range split(clip.c, data) {
			ok, err := dnv.DecodeNV12(u, &nv)
			if err != nil || !ok {
				t.Fatalf("%s unit %d DecodeNV12: ok=%v err=%v", clip.file, i, ok, err)
			}
			frames, err := drgba.Decode(u, 0)
			if err != nil || len(frames) != 1 {
				t.Fatalf("%s unit %d Decode: %d frames err=%v", clip.file, i, len(frames), err)
			}
			b, ok, err := dbuf.DecodeBuffer(u)
			if err != nil || !ok {
				t.Fatalf("%s unit %d DecodeBuffer: ok=%v err=%v", clip.file, i, ok, err)
			}
			ReleasePixelBuffer(b.Ref)

			if nv.Width != 128 || nv.Height != 72 || nv.YStride != 128 || nv.UVStride != 128 {
				t.Fatalf("%s unit %d geometry: %dx%d strides %d,%d", clip.file, i, nv.Width, nv.Height, nv.YStride, nv.UVStride)
			}
			if i == 0 {
				keepY, keepUV = &nv.Y[0], &nv.UV[0]
			} else if &nv.Y[0] != keepY || &nv.UV[0] != keepUV {
				t.Fatalf("%s unit %d reallocated NV12 planes", clip.file, i)
			}
			got := image.NewRGBA(image.Rect(0, 0, nv.Width, nv.Height))
			nv12PlanesToRGBA(got, nv.Y, nv.YStride, nv.UV, nv.UVStride, newYUV(nv.BT709, nv.FullRange))
			if !bytes.Equal(got.Pix, frames[0].Pix) {
				t.Fatalf("%s unit %d NV12->RGBA differs from Decode RGBA", clip.file, i)
			}
		}
		dnv.Close()
		drgba.Close()
		dbuf.Close()
	}

	// 4:4:4 HEVC returns ErrNotNV12 on DecodeNV12 and DecodeBuffer, and Decode still works.
	clip444, err := os.ReadFile("testdata/ard444.h265")
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDecoder(HEVC, Auto)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var nv NV12
	nv.Fallback = image.NewRGBA(image.Rect(0, 0, 2, 2))
	if ok, err := d.DecodeNV12(clip444, &nv); ok || !errors.Is(err, ErrNotNV12) {
		t.Fatalf("4:4:4 DecodeNV12: ok=%v err=%v, want false, ErrNotNV12", ok, err)
	}
	if nv.Fallback != nil {
		t.Fatalf("4:4:4 DecodeNV12 pre-consumption check left Fallback non-nil")
	}
	if b, ok, err := d.DecodeBuffer(clip444); ok || !errors.Is(err, ErrNotNV12) {
		if ok {
			ReleasePixelBuffer(b.Ref)
		}
		t.Fatalf("4:4:4 DecodeBuffer: ok=%v err=%v, want false, ErrNotNV12", ok, err)
	}
	var session uintptr
	var ptsSeq int64
	d.do(func() {
		vt := d.b.(*vtDecoder)
		session, ptsSeq = vt.session, vt.ptsSeq
	})
	if session != 0 || ptsSeq != 0 {
		t.Fatalf("4:4:4 ErrNotNV12 touched VideoToolbox: session=%v ptsSeq=%d", session, ptsSeq)
	}
	if frames, err := d.Decode(clip444, 0); err != nil || len(frames) != 1 || frames[0].Rect.Dx() != 1920 {
		t.Fatalf("4:4:4 Decode after ErrNotNV12: %d frames err=%v", len(frames), err)
	}
}

// TestVTDecodeBufferNon420Fallback verifies that when VideoToolbox consumes an AU
// in DecodeBuffer and produces a non-4:2:0 buffer (e.g. BGRA) without is444 set,
// DecodeBuffer converts the decoded picture into PixelBuffer.Fallback and
// returns ErrNotNV12 without retaining the CoreVideo buffer.
func TestVTDecodeBufferNon420Fallback(t *testing.T) {
	const fakeBuf uintptr = 0x1234
	bgra := []byte{
		10, 20, 30, 255, 40, 50, 60, 255,
		70, 80, 90, 255, 100, 110, 120, 255,
	}
	var retained, released int
	var d *vtDecoder
	api := &vtAPI{
		poolPush: func() uintptr { return 0 },
		poolPop:  func(uintptr) {},
		cfRetain: func(cf uintptr) uintptr {
			retained++
			return cf
		},
		cfRelease: func(cf uintptr) {
			released++
		},
		cmBlockCreate:  func(_, _, _, _, _, _, _ uintptr, _ uint32, out *uintptr) int32 { *out = 1; return 0 },
		cmBlockReplace: func(_ unsafe.Pointer, _, _, _ uintptr) int32 { return 0 },
		cmSampleCreate: func(_, _, _ uintptr, _, _ int, _ *cmSampleTimingInfo, _ int, _ *uintptr, out *uintptr) int32 {
			*out = 2
			return 0
		},
		vtWaitForAsync: func(uintptr) int32 { return 0 },
		cvLockBase:     func(uintptr, uint64) int32 { return 0 },
		cvUnlockBase:   func(uintptr, uint64) int32 { return 0 },
		cvGetPixelFormat: func(uintptr) uint32 {
			return cvPixFmt32BGRA
		},
		cvGetWidth:       func(uintptr) uintptr { return 2 },
		cvGetHeight:      func(uintptr) uintptr { return 2 },
		cvGetBytesPerRow: func(uintptr) uintptr { return 8 },
		cvGetBaseAddr:    func(uintptr) uintptr { return uintptr(unsafe.Pointer(&bgra[0])) },
	}
	api.vtDecodeFrame = func(_, _ uintptr, _ uint32, srcRefCon uintptr, _ *uint32) int32 {
		vtOutputCallback(d.id, srcRefCon, 0, 0, fakeBuf, cmTime{}, cmTime{})
		return 0
	}

	d = &vtDecoder{
		api:        api,
		codec:      HEVC,
		id:         vtSeq.Add(1),
		vps:        [][]byte{{0x40, 0x01}},
		sps:        [][]byte{{0x42, 0x01}},
		pps:        [][]byte{{0x44, 0x01}},
		activePS:   [][]byte{{0x40, 0x01}, {0x42, 0x01}, {0x44, 0x01}},
		formatDesc: 10,
		session:    20,
		yuvOut:     true,
	}
	vtRegMu.Lock()
	vtReg[d.id] = d
	vtRegMu.Unlock()
	t.Cleanup(func() {
		vtRegMu.Lock()
		delete(vtReg, d.id)
		vtRegMu.Unlock()
	})

	b, ok, err := d.DecodeBuffer([]byte{0, 0, 1, 0x26, 0x01})
	runtime.KeepAlive(bgra)
	if ok || !errors.Is(err, ErrNotNV12) {
		t.Fatalf("DecodeBuffer non-4:2:0: ok=%v err=%v, want false, ErrNotNV12", ok, err)
	}
	if b.Ref != 0 || retained != 0 {
		t.Fatalf("non-4:2:0 fallback retained pixel buffer: Ref=%v retained=%d", b.Ref, retained)
	}
	if b.Fallback == nil || b.Fallback.Rect != image.Rect(0, 0, 2, 2) {
		t.Fatalf("Fallback = %v, want 2x2 RGBA", b.Fallback)
	}
	if got := b.Fallback.RGBAAt(0, 0); got.R != 30 || got.G != 20 || got.B != 10 || got.A != 255 {
		t.Fatalf("Fallback(0,0) = %v, want RGBA{30,20,10,255}", got)
	}
	if got := b.Fallback.RGBAAt(1, 1); got.R != 120 || got.G != 110 || got.B != 100 || got.A != 255 {
		t.Fatalf("Fallback(1,1) = %v, want RGBA{120,110,100,255}", got)
	}
	if out := d.Info().Output; out != "BGRA" {
		t.Fatalf("Info().Output = %q, want BGRA", out)
	}

	// Pre-consumption 4:4:4 still returns ErrNotNV12 with Fallback == nil.
	d.is444 = true
	b2, ok2, err2 := d.DecodeBuffer([]byte{0, 0, 1, 0x26, 0x01})
	if ok2 || !errors.Is(err2, ErrNotNV12) || b2.Fallback != nil {
		t.Fatalf("pre-consumption 4:4:4: ok=%v err=%v fallback=%v", ok2, err2, b2.Fallback)
	}
}
