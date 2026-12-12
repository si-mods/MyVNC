// Property-based tests for pixel format invariants, zero-max counterexample,
// and exact equivalence of LUT/SWAR conversions against reference arithmetic.
// SPDX-License-Identifier: GPL-2.0-or-later

package pixel

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func refUpconv(v Pixel, max uint16) uint8 {
	if max == 0 {
		return 0
	}
	return uint8((v & Pixel(max)) * 255 / Pixel(max))
}

func refDownconv(v uint8, max uint16) Pixel {
	return (Pixel(v)*Pixel(max) + 128) / 255
}

func refRGBFromPixel(f *Format, p Pixel) (uint8, uint8, uint8) {
	return refUpconv(p>>f.RedShift, f.RedMax), refUpconv(p>>f.GreenShift, f.GreenMax), refUpconv(p>>f.BlueShift, f.BlueMax)
}

func refPixelFromRGB(f *Format, r, g, b uint8) Pixel {
	return refDownconv(r, f.RedMax)<<f.RedShift | refDownconv(g, f.GreenMax)<<f.GreenShift | refDownconv(b, f.BlueMax)<<f.BlueShift
}

// TestPropertyZeroMaxTrueColorInvalid pins the invariant counterexample we found:
// TrueColor formats with any 0 channel max MUST fail IsValid() and MUST NEVER
// cause integer divide-by-zero panics in RGBFromPixel / BufferFromBuffer.
func TestPropertyZeroMaxTrueColorInvalid(t *testing.T) {
	badFormats := []Format{
		pf(32, 24, false, true, 0, 255, 255, 0, 8, 16),
		pf(32, 24, false, true, 255, 0, 255, 0, 8, 16),
		pf(32, 24, false, true, 255, 255, 0, 0, 8, 16),
		pf(16, 16, false, true, 0, 63, 31, 0, 5, 11),
		pf(8, 8, false, true, 0, 0, 0, 0, 0, 0),
	}
	for _, f := range badFormats {
		if f.IsValid() {
			t.Errorf("TrueColor format with zero max accepted as valid: %+v", f)
		}
		// Must not panic even if called directly.
		_, _, _ = f.RGBFromPixel(0x12345678)
	}
}

// TestPropertyConversionEquivalence verifies that our compiled LUT/SWAR paths
// in BufferFromBuffer, RGBFromBuffer, and BufferFromRGB match the scalar
// reference bit-for-bit across all format pairs and random dimensions/strides.
func TestPropertyConversionEquivalence(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x501, 0x9981))
	formats := []Format{
		mustParse("rgb888"),
		mustParse("bgr888"),
		mustParse("rgb565"),
		mustParse("bgr565"),
		mustParse("rgb332"),
		mustParse("rgb232"),
		mustParse("bgr232"),
		pf(32, 24, true, true, 255, 255, 255, 0, 8, 16),
		pf(32, 24, true, true, 255, 255, 255, 16, 8, 0),
		pf(32, 24, false, true, 255, 255, 255, 24, 16, 8),
		pf(16, 16, true, true, 31, 63, 31, 0, 5, 11),
		pf(16, 15, false, true, 31, 31, 31, 10, 5, 0),
		pf(32, 16, false, true, 31, 63, 31, 0, 5, 11),
	}
	for trial := range 150 {
		src := formats[rng.IntN(len(formats))]
		dst := formats[rng.IntN(len(formats))]
		w := 1 + rng.IntN(33)
		h := 1 + rng.IntN(17)
		srcStride := w + rng.IntN(9)
		dstStride := w + rng.IntN(9)
		ssz, dsz := int(src.BPP)/8, int(dst.BPP)/8

		sBuf := make([]byte, srcStride*h*ssz)
		for i := range sBuf {
			sBuf[i] = byte(rng.Uint32())
		}

		// 1. BufferFromBuffer
		got := make([]byte, dstStride*h*dsz)
		want := make([]byte, dstStride*h*dsz)
		dst.BufferFromBuffer(got, &src, sBuf, w, h, dstStride, srcStride)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				sp := src.PixelFromBuffer(sBuf[(y*srcStride+x)*ssz:])
				r, g, b := refRGBFromPixel(&src, sp)
				dp := refPixelFromRGB(&dst, r, g, b)
				if dst == src {
					dp = sp
				}
				dst.BufferFromPixel(want[(y*dstStride+x)*dsz:], dp)
			}
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("trial %d BufferFromBuffer %v -> %v (%dx%d) mismatch", trial, src, dst, w, h)
		}

		// 2. RGBFromBuffer
		gotRGB := make([]byte, w*h*3)
		wantRGB := make([]byte, w*h*3)
		src.RGBFromBuffer(gotRGB, sBuf, w, srcStride, h)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, b := refRGBFromPixel(&src, src.PixelFromBuffer(sBuf[(y*srcStride+x)*ssz:]))
				o := (y*w + x) * 3
				wantRGB[o], wantRGB[o+1], wantRGB[o+2] = r, g, b
			}
		}
		if !bytes.Equal(gotRGB, wantRGB) {
			t.Fatalf("trial %d RGBFromBuffer %v (%dx%d) mismatch", trial, src, w, h)
		}

		// 3. BufferFromRGB
		gotBack := make([]byte, dstStride*h*dsz)
		wantBack := make([]byte, dstStride*h*dsz)
		dst.BufferFromRGB(gotBack, wantRGB, w, dstStride, h)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o := (y*w + x) * 3
				dp := refPixelFromRGB(&dst, wantRGB[o], wantRGB[o+1], wantRGB[o+2])
				dst.BufferFromPixel(wantBack[(y*dstStride+x)*dsz:], dp)
			}
		}
		if !bytes.Equal(gotBack, wantBack) {
			t.Fatalf("trial %d BufferFromRGB %v (%dx%d) mismatch", trial, dst, w, h)
		}
	}
}
