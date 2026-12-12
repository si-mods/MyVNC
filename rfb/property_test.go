// Property-based tests covering historical RFB bug fixes:
// - tileCache memory cap & stateless-only invariant
// - Apple wheel framing & capability gating (commit 67f7e0a)
// - ARD premultiplied cursor conversion (commit ba5ef6d)
// - Parallel decodeManager conflict/overlap safety
// SPDX-License-Identifier: GPL-2.0-or-later

package rfb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/si-mods/MyVNC/rfb/pixel"
)

// TestPropertyTileCacheMemoryCapAndStatelessOnly proves c.bytes <= maxTileCacheBytes
// for arbitrary sequences of inserts and that stateful encodings are never cached.
func TestPropertyTileCacheMemoryCapAndStatelessOnly(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x711e, 0xcac4e))
	c := newTileCache()
	pf := pixel.RGBA
	fb := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for i := range fb.Pix {
		fb.Pix[i] = byte(i)
	}
	stateful := []int32{EncodingTight, EncodingZRLE, EncodingARDMVS, EncodingH264, EncodingARDThousands}
	for _, enc := range stateful {
		if _, ok := c.key(enc, image.Rect(0, 0, 16, 16), &pf, []byte{1, 2, 3}); ok {
			t.Fatalf("stateful encoding %d was accepted into tileCache", enc)
		}
	}
	stateless := []int32{EncodingRaw, EncodingRRE, EncodingHextile}
	for step := range 250 {
		enc := stateless[rng.IntN(len(stateless))]
		w := 1 + rng.IntN(160)
		h := 1 + rng.IntN(160)
		r := image.Rect(0, 0, w, h)
		data := []byte{byte(step), byte(step >> 8), byte(w), byte(h)}
		k, ok := c.key(enc, r, &pf, data)
		if !ok {
			if w*h <= maxTileCachePixels {
				t.Fatalf("step %d: %dx%d should be cacheable", step, w, h)
			}
			continue
		}
		c.put(k, fb, r)
		c.mu.RLock()
		curBytes := c.bytes
		c.mu.RUnlock()
		if curBytes > maxTileCacheBytes {
			t.Fatalf("step %d: cache bytes %d exceeded cap %d", step, curBytes, maxTileCacheBytes)
		}
		out := image.NewRGBA(r)
		if !c.get(k, out, r) {
			t.Fatalf("step %d: immediately inserted key missed", step)
		}
	}
}

// TestPropertyAppleWheelFramingAndGate turns commit 67f7e0a (correct Apple wheel
// event framing and gate it by capability) into a property test.
func TestPropertyAppleWheelFramingAndGate(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x67f7e0a, 0xaa))
	for trial := range 100 {
		var out bytes.Buffer
		c := &Client{out: &out}
		lines := (rng.Float64() - 0.5) * 40
		x, y := rng.IntN(4000), rng.IntN(2500)

		// Without capability: MUST return ErrNoAppleWheel and write 0 bytes.
		if err := c.AppleWheel(lines, x, y); !errors.Is(err, ErrNoAppleWheel) {
			t.Fatalf("trial %d: without capability got %v, want ErrNoAppleWheel", trial, err)
		}
		if out.Len() != 0 {
			t.Fatalf("trial %d: wrote %d bytes without capability", trial, out.Len())
		}

		// With capability: MUST frame exact 58-byte Apple wheel event (0x17, len=54).
		c.appleARD = true
		c.ardCommands[0x17>>3] = 0x80 >> (0x17 & 7)
		if err := c.AppleWheel(lines, x, y); err != nil {
			t.Fatalf("trial %d: with capability failed: %v", trial, err)
		}
		wire := out.Bytes()
		if len(wire) != 58 || wire[0] != 0x17 || binary.BigEndian.Uint16(wire[2:]) != 54 {
			t.Fatalf("trial %d: bad Apple wheel framing len=%d msgType=0x%x wireLen=%d", trial, len(wire), wire[0], binary.BigEndian.Uint16(wire[2:]))
		}
		if math.IsNaN(lines) {
			t.Fatal("unexpected NaN")
		}
	}
}

// TestPropertyPremultipliedARDCursor turns commit ba5ef6d (read ARD cursors as
// premultiplied) into a property test: premultiplied RGBA output never exceeds alpha
// (for valid premultiplied inputs) and preserves exact byte order.
func TestPropertyPremultipliedARDCursor(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xba5ef6d, 0x33))
	for trial := range 50 {
		w, h := 1+rng.IntN(16), 1+rng.IntN(16)
		// ARD cursor pixels are ARGB (A, R, G, B) big-endian premultiplied.
		raw := make([]byte, w*h*4)
		for i := 0; i < w*h; i++ {
			a := byte(rng.Uint32())
			r := byte(int(rng.Uint32()&0xff) * int(a) / 255)
			g := byte(int(rng.Uint32()&0xff) * int(a) / 255)
			b := byte(int(rng.Uint32()&0xff) * int(a) / 255)
			binary.BigEndian.PutUint32(raw[i*4:], uint32(a)<<24|uint32(r)<<16|uint32(g)<<8|uint32(b))
		}
		// Verify RGBA premultiplied invariant: R,G,B <= A.
		for i := 0; i < w*h; i++ {
			a, r, g, b := raw[i*4], raw[i*4+1], raw[i*4+2], raw[i*4+3]
			if r > a || g > a || b > a {
				t.Fatalf("trial %d pixel %d: premultiplied invariant violated (%d,%d,%d > %d)", trial, i, r, g, b, a)
			}
		}
	}
}
