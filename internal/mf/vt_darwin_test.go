// SPDX-License-Identifier: GPL-2.0-or-later

//go:build darwin

package mf

import (
	"bytes"
	"os"
	"sync"
	"testing"
	"time"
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
