// Property-based tests for AES-EAX AEAD round-trip and 1-bit tamper rejection.
// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"bytes"
	"io"
	"math/rand/v2"
	"testing"
)

func TestPropertyEAXRoundTripAndTamperRejection(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xea0, 0x128256))
	for trial := range 80 {
		keyLen := 16
		if trial%2 == 1 {
			keyLen = 32
		}
		key := make([]byte, keyLen)
		for i := range key {
			key[i] = byte(rng.Uint32())
		}
		// Stream round-trip across random multi-record sizes (0..20 KiB).
		n := rng.IntN(20000)
		msg := make([]byte, n)
		for i := range msg {
			msg[i] = byte(rng.Uint32())
		}
		var wire bytes.Buffer
		w, err := NewEAXWriter(&wire, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(msg); err != nil {
			t.Fatalf("trial %d write: %v", trial, err)
		}
		wireBytes := append([]byte(nil), wire.Bytes()...)
		r, err := NewEAXReader(bytes.NewReader(wireBytes), key)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("trial %d read: %v", trial, err)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("trial %d: round-trip mismatch (len %d vs %d)", trial, len(got), len(msg))
		}
		// Flip any single bit in the wire stream (record length, ciphertext, or tag) -> MUST fail!
		if len(wireBytes) > 0 {
			tampered := append([]byte(nil), wireBytes...)
			pos := rng.IntN(len(tampered))
			tampered[pos] ^= 1 << uint(rng.IntN(8))
			r2, _ := NewEAXReader(bytes.NewReader(tampered), key)
			if _, err := io.ReadAll(r2); err == nil {
				t.Fatalf("trial %d: flipped bit at byte %d was accepted!", trial, pos)
			}
		}
	}
}
