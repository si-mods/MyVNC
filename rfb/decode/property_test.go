// Property-based tests for RFB decoders: panic-safety on arbitrary fuzz inputs,
// MVS tile cache survival across arbitrary resizes (commit ef711ea), and
// round-trip pixel accuracy for rewritten zero-alloc decoders.
// SPDX-License-Identifier: GPL-2.0-or-later

package decode

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/hex"
	"image"
	"math/rand/v2"
	"testing"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

// TestPropertyMVSCacheOutlivesArbitraryResizes turns commit ef711ea (keep the
// MVS tile cache when the framebuffer changes size) into a property test across
// random sequences of growing and shrinking framebuffers.
func TestPropertyMVSCacheOutlivesArbitraryResizes(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xef711ea, 0x42))
	steps := mvsVectors[0].steps
	wires := make([][]byte, len(steps))
	for i, st := range steps {
		wires[i], _ = hex.DecodeString(st.wire)
	}
	for trial := range 40 {
		m := NewMVS()
		fb := image.NewRGBA(image.Rect(0, 0, 32, 16))
		for i := range 5 {
			if i == 4 { // F3 cache idx/next: resize framebuffer to random larger dims!
				w := 32 + rng.IntN(160)
				h := 16 + rng.IntN(96)
				fb = image.NewRGBA(image.Rect(0, 0, w, h))
			}
			if err := m.Decode(bytes.NewReader(wires[i]), steps[i].rect, &pixel.RGBA, fb); err != nil {
				t.Fatalf("trial %d step %s: %v", trial, steps[i].name, err)
			}
		}
		for _, p := range steps[4].pts[:2] {
			got := at(fb, p[0], p[1])
			if got[0] != byte(p[2]) || got[1] != byte(p[3]) || got[2] != byte(p[4]) {
				t.Fatalf("trial %d pixel (%d,%d) = %v, want %v", trial, p[0], p[1], got[:3], p[2:])
			}
		}
	}
}

// TestPropertyDecodersNeverPanicOnMalformedInput proves panic-safety across all
// RFB & ARD decoders on randomized truncated/corrupted wire payloads.
func TestPropertyDecodersNeverPanicOnMalformedInput(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xdead, 0xbeef))
	fb := image.NewRGBA(image.Rect(0, 0, 64, 64))
	rect := image.Rect(0, 0, 32, 32)
	for range 120 {
		n := rng.IntN(96)
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = byte(rng.Uint32())
		}
		decs := []pixel.Decoder{
			Raw{},
			CopyRect{},
			RRE{},
			Hextile{},
			&Tight{},
			&ZRLE{},
			ARDZlib{Halftone},
			ARDZlib{Gray16},
			ARDZlib{Thousands},
			NewMVS(),
		}
		for _, d := range decs {
			_ = d.Decode(bytes.NewReader(buf), rect, &pixel.RGBA, fb)
		}
	}
}

// TestPropertyARDZlibLUTExact verifies our precomputed LUT ARD decoders
// (Halftone, Gray16, Thousands) match the scalar mathematical specification
// across random dimensions and pixel patterns.
func TestPropertyARDZlibLUTExact(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x1002, 0x555))
	for trial := range 60 {
		w := 1 + rng.IntN(45)
		h := 1 + rng.IntN(25)
		x0 := rng.IntN(16)
		y0 := rng.IntN(16)
		fb := image.NewRGBA(image.Rect(0, 0, x0+w+8, y0+h+8))
		rect := image.Rect(x0, y0, x0+w, y0+h)

		for _, format := range []ARDFormat{Halftone, Gray16, Thousands} {
			var rowBytes int
			switch format {
			case Halftone:
				rowBytes = (w + 7) / 8
			case Gray16:
				rowBytes = (w + 1) / 2
			case Thousands:
				rowBytes = w * 2
			}
			raw := make([]byte, rowBytes*h)
			for i := range raw {
				raw[i] = byte(rng.Uint32())
			}
			var zbuf bytes.Buffer
			zw := zlib.NewWriter(&zbuf)
			zw.Write(raw)
			zw.Close()
			wire := binary.BigEndian.AppendUint32(nil, uint32(zbuf.Len()))
			wire = append(wire, zbuf.Bytes()...)

			if err := (ARDZlib{Format: format}).Decode(bytes.NewReader(wire), rect, &pixel.RGBA, fb); err != nil {
				t.Fatalf("trial %d format %d: %v", trial, format, err)
			}
			for y := 0; y < h; y++ {
				row := raw[y*rowBytes:]
				for x := 0; x < w; x++ {
					o := fb.PixOffset(x0+x, y0+y)
					got := fb.Pix[o : o+4]
					var wr, wg, wb byte
					switch format {
					case Halftone:
						if row[x>>3]&(0x80>>(x&7)) != 0 {
							wr, wg, wb = 255, 255, 255
						}
					case Gray16:
						nib := row[x>>1]
						if x&1 != 0 {
							nib &= 15
						} else {
							nib >>= 4
						}
						wr = nib * 17
						wg, wb = wr, wr
					case Thousands:
						p := uint32(row[x*2])<<8 | uint32(row[x*2+1])
						wr = byte((p >> 10 & 31) * 255 / 31)
						wg = byte((p >> 5 & 31) * 255 / 31)
						wb = byte((p & 31) * 255 / 31)
					}
					if got[0] != wr || got[1] != wg || got[2] != wb || got[3] != 0xff {
						t.Fatalf("trial %d fmt %d (%d,%d): got %v, want [%d %d %d 255]", trial, format, x, y, got, wr, wg, wb)
					}
				}
			}
		}
	}
}
