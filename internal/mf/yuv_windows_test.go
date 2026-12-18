// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"bytes"
	"errors"
	"image"
	"os"
	"testing"
)

// TestDecodeYUVMF decodes the red 128x72 clip with the Media Foundation
// MFT into 4:2:0 planes, one access unit at a time, as the RDP graphics
// pipeline does, and checks the samples of red.
func TestDecodeYUVMF(t *testing.T) {
	data, err := os.ReadFile("testdata/red420.h264")
	if err != nil {
		t.Fatal(err)
	}
	units := split(H264, data)
	// Red in BT.709, in the range the clip's SPS signals.
	want := [3]uint8{63, 102, 240}
	if h264FullRange(data[bytes.Index(data, []byte{0, 0, 1, 0x67})+3:]) {
		want = [3]uint8{54, 99, 255}
	}
	t.Logf("want Y, Cb, Cr %v", want)
	modes := []Mode{Software}
	if len(GPUs()) > 0 {
		modes = append(modes, Auto)
	}
	for _, m := range modes {
		d, err := NewDecoder(H264, m)
		if errors.Is(err, ErrNoDecoder) {
			t.Skip("no H.264 Media Foundation decoder here")
		}
		if err != nil {
			t.Fatal(err)
		}
		var pic YUV420
		n := 0
		for i, u := range units {
			ok, err := d.DecodeYUV(u, &pic)
			if err != nil {
				d.Close()
				t.Fatalf("%v: unit %d: %v", m, i, err)
			}
			if ok {
				n++
			}
		}
		info := d.Info()
		d.Close()
		t.Logf("%v: %s, %q, output %s, %d pictures", m, info.Decoding(), info.Name, info.Output, n)
		if n != len(units) {
			t.Errorf("%v: %d pictures of %d units", m, n, len(units))
		}
		if pic.Width != 128 || pic.Height != 72 || pic.YStride != 128 || pic.CStride != 64 {
			t.Fatalf("%v: picture %dx%d, strides %d, %d; want 128x72", m, pic.Width, pic.Height, pic.YStride, pic.CStride)
		}
		for i, y := range pic.Y {
			if !near(y, want[0]) {
				t.Fatalf("%v: Y(%d,%d) = %d, want %d", m, i%128, i/128, y, want[0])
			}
		}
		if c := 18*64 + 32; !near(pic.Cb[c], want[1]) || !near(pic.Cr[c], want[2]) {
			t.Errorf("%v: center Cb, Cr = %d, %d, want %d, %d", m, pic.Cb[c], pic.Cr[c], want[1], want[2])
		}
	}
}

// TestDecodeNV12MF decodes 4:2:0 H.264/HEVC clips via DecodeNV12, checks that
// converting the NV12 planes matches Decode's RGBA bit-for-bit, verifies plane
// and auBuf reuse, and verifies ErrNotNV12 on 4:4:4 HEVC.
func TestDecodeNV12MF(t *testing.T) {
	modes := []Mode{Software}
	if len(GPUs()) > 0 {
		modes = append(modes, Auto)
	}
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
		units := split(clip.c, data)
		for _, m := range modes {
			t.Run(clip.file+"/"+m.String(), func(t *testing.T) {
				dnv, err := NewDecoder(clip.c, m)
				if errors.Is(err, ErrNoDecoder) {
					t.Skipf("no %v decoder here", clip.c)
				}
				if err != nil {
					t.Fatal(err)
				}
				defer dnv.Close()

				drgba, err := NewDecoder(clip.c, m)
				if err != nil {
					t.Fatal(err)
				}
				defer drgba.Close()

				var nv NV12
				var keepY, keepUV, bufPtr *byte
				for i, u := range units {
					ok, err := dnv.DecodeNV12(u, &nv)
					if err != nil || !ok {
						t.Fatalf("unit %d DecodeNV12: ok=%v err=%v", i, ok, err)
					}
					frames, err := drgba.Decode(u, 0)
					if err != nil || len(frames) != 1 {
						t.Fatalf("unit %d Decode: %d frames err=%v", i, len(frames), err)
					}
					if nv.Width != 128 || nv.Height != 72 || nv.YStride != 128 || nv.UVStride != 128 {
						t.Fatalf("unit %d geometry: %dx%d strides %d,%d", i, nv.Width, nv.Height, nv.YStride, nv.UVStride)
					}
					var curBufPtr *byte
					dnv.do(func() {
						mftDec := dnv.b.(*mft)
						if len(mftDec.auBuf) > 0 {
							curBufPtr = &mftDec.auBuf[0]
						}
					})
					if i == 0 {
						keepY, keepUV, bufPtr = &nv.Y[0], &nv.UV[0], curBufPtr
					} else {
						if &nv.Y[0] != keepY || &nv.UV[0] != keepUV {
							t.Fatalf("unit %d reallocated NV12 planes", i)
						}
						if bufPtr != nil && curBufPtr != bufPtr {
							t.Fatalf("unit %d reallocated mft.auBuf", i)
						}
					}
					got := image.NewRGBA(image.Rect(0, 0, nv.Width, nv.Height))
					nv12PlanesToRGBA(got, nv.Y, nv.YStride, nv.UV, nv.UVStride, newYUV(nv.BT709, nv.FullRange))
					if !bytes.Equal(got.Pix, frames[0].Pix) {
						t.Fatalf("unit %d converted NV12 differs from Decode RGBA (bt709=%v fullRange=%v)", i, nv.BT709, nv.FullRange)
					}
				}
			})
		}
	}

	// 4:4:4 HEVC returns ErrNotNV12 pre-consumption (without touching MFT), and
	// Decode works afterward when feeding the keyframe once (plus subsequent P-frames
	// also return ErrNotNV12 immediately once d.sub != NV12).
	data444, err := os.ReadFile("testdata/red444.h265")
	if err != nil {
		t.Fatal(err)
	}
	units444 := split(HEVC, data444)
	d, err := NewDecoder(HEVC, Software)
	if errors.Is(err, ErrNoDecoder) {
		t.Skip("no HEVC decoder here")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var nv NV12
	nv.Fallback = image.NewRGBA(image.Rect(0, 0, 2, 2))
	ok, err := d.DecodeNV12(units444[0], &nv)
	if ok || !errors.Is(err, ErrNotNV12) {
		t.Fatalf("DecodeNV12 on 4:4:4 keyframe: ok=%v err=%v, want false, ErrNotNV12", ok, err)
	}
	if nv.Fallback != nil {
		t.Fatalf("pre-consumption ErrNotNV12 unexpectedly set Fallback")
	}
	if out := d.Info().Output; out != "NV12" {
		t.Fatalf("pre-consumption ErrNotNV12 changed MFT output to %q", out)
	}
	frames, err := d.Decode(units444[0], 0)
	if err != nil || len(frames) != 1 {
		if err != nil {
			t.Skipf("HEVC 4:4:4 not supported here (%s): %v", d.Info().Output, err)
		}
		t.Fatalf("Decode 4:4:4 keyframe after ErrNotNV12: %d frames, %v", len(frames), err)
	}
	// Now d.sub is AYUV: a P-frame without SPS must also return ErrNotNV12 pre-consumption.
	if ok, err := d.DecodeNV12(units444[1], &nv); ok || !errors.Is(err, ErrNotNV12) || nv.Fallback != nil {
		t.Fatalf("DecodeNV12 on 4:4:4 P-frame: ok=%v err=%v fallback=%v", ok, err, nv.Fallback != nil)
	}
	if frames, err := d.Decode(units444[1], 1); err != nil || len(frames) != 1 {
		t.Fatalf("Decode 4:4:4 P-frame after ErrNotNV12: %d frames, %v", len(frames), err)
	}

	// If MFT switches to non-NV12 during drain (after AU was fed), Fallback receives
	// the decoded RGBA frame and the MFT keeps its DPB state for the next AU.
	dDrain, err := NewDecoder(HEVC, Software)
	if err != nil {
		t.Fatal(err)
	}
	defer dDrain.Close()
	var fbNV NV12
	var drainErr error
	var drainFrames []Frame
	dDrain.do(func() {
		m := dDrain.b.(*mft)
		m.nv12Dst = &fbNV
		defer func() { m.nv12Dst = nil }()
		drainFrames, drainErr = m.Decode(units444[0], 0, false)
	})
	if len(drainFrames) != 0 || !errors.Is(drainErr, ErrNotNV12) {
		t.Fatalf("drain switch: frames=%d err=%v, want 0, ErrNotNV12", len(drainFrames), drainErr)
	}
	if fbNV.Fallback == nil || fbNV.Fallback.Rect != image.Rect(0, 0, 128, 72) {
		t.Fatalf("drain switch Fallback = %v, want 128x72 RGBA", fbNV.Fallback)
	}
	if !bytes.Equal(fbNV.Fallback.Pix, frames[0].Pix) {
		t.Fatalf("drain switch Fallback pixels differ from Decode RGBA")
	}
	// Verify units444[0] was consumed cleanly by decoding units444[1] without re-feeding units444[0].
	if pFrames, err := dDrain.Decode(units444[1], 1); err != nil || len(pFrames) != 1 {
		t.Fatalf("Decode P-frame after drain Fallback: %d frames, %v", len(pFrames), err)
	}
}
