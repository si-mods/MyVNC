// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"bytes"
	"errors"
	"image"
	"os"
	"testing"
	"unsafe"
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

// TestDecodeAYUVMF decodes 4:4:4 HEVC clips via DecodeAYUV, verifies AYUV
// buffer reuse and bit-exact match with Decode's RGBA, verifies pre-consumption
// ErrNotAYUV on 4:2:0 clips, and checks drain-time Fallback on NV12 switch.
func TestDecodeAYUVMF(t *testing.T) {
	modes := []Mode{Software}
	if len(GPUs()) > 0 {
		modes = append(modes, Auto)
	}
	for _, clip := range []string{"testdata/red444.h265", "testdata/ard444.h265"} {
		data, err := os.ReadFile(clip)
		if err != nil {
			t.Fatal(err)
		}
		units := split(HEVC, data)
		for _, m := range modes {
			t.Run(clip+"/"+m.String(), func(t *testing.T) {
				day, err := NewDecoder(HEVC, m)
				if errors.Is(err, ErrNoDecoder) {
					t.Skip("no HEVC decoder here")
				}
				if err != nil {
					t.Fatal(err)
				}
				defer day.Close()

				drgba, err := NewDecoder(HEVC, m)
				if err != nil {
					t.Fatal(err)
				}
				defer drgba.Close()

				var ay AYUV
				var keepPix *byte
				gotFrames := 0
				for i, u := range units {
					ok, err := day.DecodeAYUV(u, &ay)
					if err != nil {
						t.Skipf("DecodeAYUV unsupported on %s (%s): %v", m, day.Info().Output, err)
					}
					frames, rerr := drgba.Decode(u, 0)
					if rerr != nil {
						t.Fatalf("unit %d Decode: %v", i, rerr)
					}
					if !ok && len(frames) == 0 {
						continue
					}
					if !ok || len(frames) != 1 {
						t.Fatalf("unit %d mismatch: ok=%v, rgba frames=%d", i, ok, len(frames))
					}
					gotFrames++
					if info := day.Info(); info.Output != "AYUV" {
						t.Fatalf("unit %d output = %q, want AYUV", i, info.Output)
					}
					if ay.Width != frames[0].Rect.Dx() || ay.Height != frames[0].Rect.Dy() || ay.Stride != 4*ay.Width {
						t.Fatalf("unit %d geometry: %dx%d stride %d, want %dx%d", i, ay.Width, ay.Height, ay.Stride, frames[0].Rect.Dx(), frames[0].Rect.Dy())
					}
					if keepPix == nil {
						keepPix = &ay.Pix[0]
					} else if &ay.Pix[0] != keepPix {
						t.Fatalf("unit %d reallocated AYUV.Pix", i)
					}
					got := ay.ToRGBA(nil)
					if got == nil || !bytes.Equal(got.Pix, frames[0].Pix) {
						t.Fatalf("unit %d AYUV.ToRGBA differs from Decode RGBA (bt709=%v fullRange=%v)", i, ay.BT709, ay.FullRange)
					}
					reused := ay.ToRGBA(got)
					if reused != got {
						t.Fatalf("AYUV.ToRGBA did not reuse matching dst")
					}
				}
				if gotFrames == 0 {
					t.Fatal("DecodeAYUV produced no frames")
				}
			})
		}
	}

	// Pre-consumption ErrNotAYUV on 4:2:0 H.264 and HEVC leaves MFT output as NV12.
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
		d, err := NewDecoder(clip.c, Software)
		if errors.Is(err, ErrNoDecoder) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		var ay AYUV
		ay.Fallback = image.NewRGBA(image.Rect(0, 0, 2, 2))
		if ok, err := d.DecodeAYUV(units[0], &ay); ok || !errors.Is(err, ErrNotAYUV) || ay.Fallback != nil {
			t.Fatalf("%s DecodeAYUV: ok=%v err=%v fallback=%v", clip.file, ok, err, ay.Fallback != nil)
		}
		if out := d.Info().Output; out != "NV12" {
			t.Fatalf("%s DecodeAYUV changed output to %q", clip.file, out)
		}
		if frames, err := d.Decode(units[0], 0); err != nil || len(frames) != 1 {
			t.Fatalf("%s Decode after ErrNotAYUV: %d frames, %v", clip.file, len(frames), err)
		}
	}

	// Drain-time switch from 4:4:4 AYUV to 4:2:0 NV12 populates Fallback and returns ErrNotAYUV.
	data444, err := os.ReadFile("testdata/red444.h265")
	if err != nil {
		t.Fatal(err)
	}
	data420, err := os.ReadFile("testdata/red420.h265")
	if err != nil {
		t.Fatal(err)
	}
	units444 := split(HEVC, data444)
	units420 := split(HEVC, data420)
	dSwitch, err := NewDecoder(HEVC, Software)
	if errors.Is(err, ErrNoDecoder) {
		t.Skip("no HEVC decoder here")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer dSwitch.Close()
	var ay AYUV
	if ok, err := dSwitch.DecodeAYUV(units444[0], &ay); err != nil || !ok {
		t.Skipf("HEVC 4:4:4 AYUV not supported here: ok=%v err=%v", ok, err)
	}
	if ok, err := dSwitch.DecodeAYUV(units420[0], &ay); ok || !errors.Is(err, ErrNotAYUV) {
		t.Fatalf("4:4:4 -> 4:2:0 switch: ok=%v err=%v, want false, ErrNotAYUV", ok, err)
	}
	if ay.Fallback == nil || ay.Fallback.Rect != image.Rect(0, 0, 128, 72) {
		t.Fatalf("4:4:4 -> 4:2:0 switch Fallback = %v, want 128x72", ay.Fallback)
	}
}

// TestDecodeSharedMF exercises DXGI NT shared texture export on the real
// Windows decoder: software returns ErrNoSharedTexture cleanly, while hardware
// exports usable shared handles with keyed mutexes cycling across a 3-slot ring.
func TestDecodeSharedMF(t *testing.T) {
	data420, err := os.ReadFile("testdata/red420.h264")
	if err != nil {
		t.Fatal(err)
	}
	units420 := split(H264, data420)

	// Software mode always returns ErrNoSharedTexture cleanly without breaking Decode.
	dsw, err := NewDecoder(H264, Software)
	if errors.Is(err, ErrNoDecoder) {
		t.Skip("no H.264 decoder here")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer dsw.Close()
	if sf, ok, err := dsw.DecodeShared(units420[0]); ok || !errors.Is(err, ErrNoSharedTexture) || sf.Handle != 0 {
		t.Fatalf("software DecodeShared: sf=%+v ok=%v err=%v", sf, ok, err)
	}
	if frames, err := dsw.Decode(units420[0], 0); err != nil || len(frames) != 1 {
		t.Fatalf("software Decode after ErrNoSharedTexture: %d frames, %v", len(frames), err)
	}

	if len(GPUs()) == 0 {
		t.Skip("no GPU with a video decoder here")
	}
	prevLUID := getSharedAdapterLUID()
	t.Cleanup(func() { SetSharedAdapterLUID(prevLUID.low, prevLUID.high, prevLUID.ok) })

	for _, clip := range []struct {
		c      Codec
		file   string
		format string
	}{
		{H264, "testdata/red420.h264", "NV12"},
		{HEVC, "testdata/red420.h265", "NV12"},
		{HEVC, "testdata/red444.h265", "AYUV"},
	} {
		t.Run(clip.file, func(t *testing.T) {
			data, err := os.ReadFile(clip.file)
			if err != nil {
				t.Fatal(err)
			}
			units := split(clip.c, data)
			d, err := NewDecoder(clip.c, Hardware)
			if errors.Is(err, ErrNoDecoder) {
				t.Skipf("no %v decoder here", clip.c)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()

			var devLUID adapterLUID
			d.do(func() {
				if m, ok := d.b.(*mft); ok && m.dev != nil {
					devLUID = m.dev.luid
				}
			})
			if !devLUID.ok {
				t.Skip("hardware decoder did not expose a DXGI adapter LUID")
			}

			// Unset and mismatched adapter LUIDs must refuse shared handle export
			// without latching shared textures off permanently.
			SetSharedAdapterLUID(0, 0, false)
			if sf, ok, err := d.DecodeShared(units[0]); ok || !errors.Is(err, ErrNoSharedTexture) || sf.Handle != 0 {
				t.Fatalf("unset LUID DecodeShared: sf=%+v ok=%v err=%v", sf, ok, err)
			}
			SetSharedAdapterLUID(devLUID.low^0x12345678, devLUID.high, true)
			if sf, ok, err := d.DecodeShared(units[0]); ok || !errors.Is(err, ErrNoSharedTexture) || sf.Handle != 0 {
				t.Fatalf("mismatched LUID DecodeShared: sf=%+v ok=%v err=%v", sf, ok, err)
			}
			SetSharedAdapterLUID(devLUID.low, devLUID.high, true)

			var seen [4]SharedFrame
			count := 0
			for i := 0; count < len(seen) && i < 8; i++ {
				u := units[i%len(units)]
				sf, ok, err := d.DecodeShared(u)
				if errors.Is(err, ErrNoSharedTexture) {
					t.Logf("shared texture unavailable for %s (info=%+v, fallback=%v)", clip.file, d.Info(), sf.Fallback != nil)
					t.Skip("shared texture export unavailable on this GPU/driver for this format")
				}
				if err != nil {
					t.Fatalf("unit %d DecodeShared: %v", i, err)
				}
				if !ok {
					continue
				}
				if sf.Handle == 0 || sf.ID == 0 || sf.ID&(1<<63) == 0 {
					t.Fatalf("unit %d invalid shared handle/ID: %+v", i, sf)
				}
				if sf.Width <= 0 || sf.Height <= 0 || sf.TexWidth < sf.Width || sf.TexHeight < sf.Height {
					t.Fatalf("unit %d invalid shared dimensions: %+v", i, sf)
				}
				if sf.Format != clip.format {
					t.Fatalf("unit %d format = %q, want %q", i, sf.Format, clip.format)
				}
				if count == 0 {
					// Without CommitShared, the next DecodeShared must reuse slot 0.
					sfRepeat, okRepeat, errRepeat := d.DecodeShared(units[(i+1)%len(units)])
					if errRepeat != nil || !okRepeat {
						t.Fatalf("repeat DecodeShared without CommitShared: ok=%v err=%v", okRepeat, errRepeat)
					}
					if sfRepeat.ID != sf.ID || sfRepeat.Handle != sf.Handle {
						t.Fatalf("DecodeShared advanced ring without CommitShared: got (%d,%#x), want (%d,%#x)", sfRepeat.ID, sfRepeat.Handle, sf.ID, sf.Handle)
					}
				}
				d.CommitShared()
				seen[count] = sf
				count++
			}
			if count < 4 {
				t.Fatalf("only decoded %d shared frames, want 4", count)
			}
			if seen[0].ID == seen[1].ID || seen[1].ID == seen[2].ID || seen[0].ID == seen[2].ID {
				t.Fatalf("expected 3 distinct ring slots, got IDs %d, %d, %d", seen[0].ID, seen[1].ID, seen[2].ID)
			}
			if seen[3].ID != seen[0].ID || seen[3].Handle != seen[0].Handle {
				t.Fatalf("4th frame did not wrap to slot 0: slot0=(%d,%#x) frame3=(%d,%#x)", seen[0].ID, seen[0].Handle, seen[3].ID, seen[3].Handle)
			}

			// Verify ID3D11Device1::OpenSharedResource1 + IDXGIKeyedMutex works on the exported handle,
			// and holding the keyed mutex causes DecodeShared to return ErrSharedBusy (transient).
			var openErr error
			var openedFmt uint32
			var heldTex, heldMtx uintptr
			d.do(func() {
				m := d.b.(*mft)
				iidDev1 := guid{0xa04bfb29, 0x08ef, 0x43d6, [8]byte{0xa4, 0x9c, 0xa9, 0xbd, 0xbd, 0xcb, 0xe6, 0x86}}
				var dev1, tex, mtx uintptr
				if hr := comCall(m.dev.dev, 0, uintptr(unsafe.Pointer(&iidDev1)), uintptr(unsafe.Pointer(&dev1))); failed(hr) {
					openErr = hrError("QueryInterface(ID3D11Device1)", hr)
					return
				}
				defer release(dev1)
				if hr := comCall(dev1, 48, seen[1].Handle, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&tex))); failed(hr) {
					openErr = hrError("OpenSharedResource1", hr)
					return
				}
				if hr := comCall(tex, 0, uintptr(unsafe.Pointer(&iidIDXGIKeyedMutex)), uintptr(unsafe.Pointer(&mtx))); failed(hr) {
					release(tex)
					openErr = hrError("QueryInterface(IDXGIKeyedMutex)", hr)
					return
				}
				var desc [11]uint32
				comCall(tex, texGetDesc, uintptr(unsafe.Pointer(&desc)))
				openedFmt = desc[4]
				if int(desc[0]) != seen[1].TexWidth || int(desc[1]) != seen[1].TexHeight {
					release(mtx)
					release(tex)
					openErr = errors.New("opened shared texture dimensions mismatch")
					return
				}
				if hr := comCall(mtx, keyedAcquireSync, 0, sharedAcquireTimeout); failed(hr) || uint32(hr) == waitTimeout {
					release(mtx)
					release(tex)
					openErr = hrError("AcquireSync", hr)
					return
				}
				heldTex, heldMtx = tex, mtx
			})
			if openErr != nil {
				t.Fatalf("OpenSharedResource1 check failed: %v", openErr)
			}
			// After 4 commits, sharedIdx points to slot 1 (seen[1]).
			sfBusy, okBusy, errBusy := d.DecodeShared(units[0])
			d.do(func() {
				comCall(heldMtx, keyedReleaseSync, 0)
				release(heldMtx)
				release(heldTex)
			})
			if okBusy || !errors.Is(errBusy, ErrSharedBusy) || sfBusy.Fallback == nil {
				t.Fatalf("held mutex DecodeShared: ok=%v err=%v fallback=%v, want false/ErrSharedBusy/non-nil", okBusy, errBusy, sfBusy.Fallback != nil)
			}
			var latched bool
			d.do(func() {
				m := d.b.(*mft)
				latched = m.noSharedNV12 || m.noSharedAYUV
			})
			if latched {
				t.Fatal("ErrSharedBusy unexpectedly latched shared textures off")
			}
			sfAfter, okAfter, errAfter := d.DecodeShared(units[0])
			if errAfter != nil || !okAfter || sfAfter.Handle != seen[1].Handle {
				t.Fatalf("DecodeShared after mutex release: sf=%+v ok=%v err=%v, want handle %#x", sfAfter, okAfter, errAfter, seen[1].Handle)
			}
			d.CommitShared()
			t.Logf("%s: shared DXGI format=%d size=%dx%d tex=%dx%d info=%s", clip.file, openedFmt, seen[0].Width, seen[0].Height, seen[0].TexWidth, seen[0].TexHeight, d.Info().Decoding())
		})
	}
}
