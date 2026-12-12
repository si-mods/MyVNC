// Property-based tests for historical media bug fixes and formally audited
// invariants (SRTP replay/ROC, RTP reorder, compound multi-band, PresentationClock,
// RTCP SR deadlock freedom, Escalator, and AIMD rateControl).
// SPDX-License-Identifier: GPL-2.0-or-later

package media

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
	"time"
)

// TestPropertySRTPPerSSRCAndROCNoUnderflow turns commit f959764 (per-SSRC replay)
// and our RFC 3711 ROC=0 underflow counterexample into a property test.
func TestPropertySRTPPerSSRCAndROCNoUnderflow(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xf959764, 0x3711))
	sec := testSecrets()
	keys := newSessionKeys(&sec.Video.Down, 0)
	recv := NewSRTPReceiver(&sec.Video.Down)

	makePkt := func(ssrc uint32, roc uint32, seq uint16, body []byte) []byte {
		hdr := make([]byte, 12+len(body))
		hdr[0] = 0x80
		hdr[1] = 100
		binary.BigEndian.PutUint16(hdr[2:], seq)
		binary.BigEndian.PutUint32(hdr[4:], uint32(seq)*90)
		binary.BigEndian.PutUint32(hdr[8:], ssrc)
		copy(hdr[12:], body)
		return protectRTP(keys, roc, hdr)
	}

	// Counterexample check: at ROC=0 with lastSeq < 0x8000, a late wrapped
	// sequence number (seq - lastSeq > 0x8000) MUST NOT underflow ROC to 0xFFFFFFFF.
	if _, err := recv.Unprotect(makePkt(0xAA01, 0, 10, []byte{1, 2, 3})); err != nil {
		t.Fatalf("initial packet rejected: %v", err)
	}
	if _, err := recv.Unprotect(makePkt(0xAA01, 0xffffffff, 65530, []byte{4, 5, 6})); err != ErrStale {
		t.Fatalf("ROC=0 underflow packet: got err=%v, want ErrStale", err)
	}
	if st := recv.states[0xAA01]; st.roc != 0 || st.lastSeq != 10 {
		t.Fatalf("ROC=0 state corrupted after underflow attempt: roc=%d lastSeq=%d", st.roc, st.lastSeq)
	}

	// Property: K interleaved SSRCs maintain independent replay states;
	// every unique in-window packet decrypts to its exact payload, and every
	// duplicate is rejected with ErrStale.
	const numSSRCs = 4
	ssrcs := [numSSRCs]uint32{0x1001, 0x1002, 0x1003, 0x1004}
	seen := make([]map[uint16]bool, numSSRCs)
	for i := range seen {
		seen[i] = map[uint16]bool{}
	}
	for step := range 400 {
		si := rng.IntN(numSSRCs)
		base := uint16(100 + step/2)
		seq := base + uint16(rng.IntN(16)) - 8
		payload := []byte{byte(si), byte(seq >> 8), byte(seq), byte(step)}
		pkt := makePkt(ssrcs[si], 0, seq, payload)
		h, err := recv.Unprotect(pkt)
		if seen[si][seq] {
			if err != ErrStale {
				t.Fatalf("ssrc=%x seq=%d duplicate: got %v, want ErrStale", ssrcs[si], seq, err)
			}
		} else {
			if err != nil {
				t.Fatalf("ssrc=%x seq=%d fresh in-window packet failed: %v", ssrcs[si], seq, err)
			}
			if !bytes.Equal(pkt[h.Payload[0]:h.Payload[1]], payload) {
				t.Fatalf("ssrc=%x seq=%d decrypted payload mismatch", ssrcs[si], seq)
			}
			seen[si][seq] = true
		}
	}
}

// TestPropertyReorderMonotonicity turns commit eb38ed7 (put reordered picture
// packets back in order) into a randomized property test across uint16 wraparound.
func TestPropertyReorderMonotonicity(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xeb38ed7, 0xbeef))
	for trial := range 100 {
		var r reorder
		start := uint16(rng.Uint32())
		n := 20 + rng.IntN(100)
		// Build a sequence, randomly drop ~10%, duplicate ~10%, and shuffle locally.
		var wire []uint16
		for i := range n {
			s := start + uint16(i)
			if rng.IntN(10) == 0 {
				continue // drop
			}
			wire = append(wire, s)
			if rng.IntN(10) == 0 {
				wire = append(wire, s) // duplicate
			}
		}
		// Local permutation within window 8.
		for i := range wire {
			j := min(len(wire)-1, i+rng.IntN(8))
			wire[i], wire[j] = wire[j], wire[i]
		}
		var out []uint16
		for _, seq := range wire {
			h, p := rtpPacket(100, false, seq, uint32(seq), 0x42, hevcNAL(1, byte(seq)))
			for _, op := range r.push(h, p) {
				out = append(out, op.h.Sequence)
			}
			if rng.IntN(15) == 0 {
				for _, op := range r.Expire() {
					out = append(out, op.h.Sequence)
				}
			}
		}
		for range 4 {
			for _, op := range r.Expire() {
				out = append(out, op.h.Sequence)
			}
		}
		// Invariant: emitted sequence numbers are strictly increasing mod 2^16.
		for i := 1; i < len(out); i++ {
			diff := out[i] - out[i-1]
			if diff == 0 || diff >= 0x8000 {
				t.Fatalf("trial %d: non-monotonic output at %d: %d -> %d", trial, i, out[i-1], out[i])
			}
		}
	}
}

// TestPropertyCompoundMultiBandInvariants verifies all three counterexamples
// fixed in compound.go:
//  1. Multi-NAL bands (e.g. VPS+SPS+PPS+IDR) preserve BandNALs & BandSizes.
//  2. Merged DON equals the minimum non-zero DON across bands.
//  3. Incomplete pictures on timestamp jump drop cleanly (never emit empty Units).
//  4. Key is true iff every band's unit is a key picture.
func TestPropertyCompoundMultiBandInvariants(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xc0a0, 0xbaad))
	for trial := range 100 {
		nBands := 2 + rng.IntN(4)
		c := newCompound(nBands)
		seqs := make([]uint16, nBands)
		baseSSRC := uint32(0x2000)

		// Startup frame: every band sends IDR with multiple NALs and distinct DONs.
		ts := uint32(1000)
		perm := rng.Perm(nBands)
		wantMinDON := uint16(0xffff)
		wantBandCounts := make([]int, nBands)
		dons := make([]uint16, nBands)
		for b := range nBands {
			dons[b] = uint16(10 + rng.IntN(500))
			if dons[b] < wantMinDON {
				wantMinDON = dons[b]
			}
			wantBandCounts[b] = 1 + rng.IntN(4) // 1..4 NALs per band!
		}
		var merged *Unit
		for _, b := range perm {
			seqs[b]++
			var nals [][]byte
			for k := 0; k < wantBandCounts[b]-1; k++ {
				nals = append(nals, hevcNAL(32+byte(k%3), byte(b), byte(k)))
			}
			nals = append(nals, hevcNAL(19, byte(b)))
			var payload []byte
			if len(nals) == 1 {
				payload = donPayload(nals[0], dons[b])
			} else {
				payload = apDON(dons[b], nals...)
			}
			h, p := rtpPacket(100, true, seqs[b], ts, baseSSRC+uint32(b), payload)
			u, lost := c.push(h, p)
			if lost {
				t.Fatalf("trial %d: unexpected loss during complete startup", trial)
			}
			if u != nil {
				merged = u
			}
		}
		if merged == nil {
			t.Fatalf("trial %d: complete %d-band frame did not emit", trial, nBands)
		}
		if !merged.Key {
			t.Fatalf("trial %d: all-IDR frame not marked Key", trial)
		}
		if merged.DON != wantMinDON {
			t.Fatalf("trial %d: DON=%d, want min DON=%d (dons=%v)", trial, merged.DON, wantMinDON, dons)
		}
		if len(merged.BandSizes) != nBands {
			t.Fatalf("trial %d: len(BandSizes)=%d, want %d (BandNALs wiped on multi-NAL!)", trial, len(merged.BandSizes), nBands)
		}
		sum := 0
		for b, sz := range merged.BandSizes {
			if sz != wantBandCounts[b] {
				t.Fatalf("trial %d band %d: BandSizes=%d, want %d", trial, b, sz, wantBandCounts[b])
			}
			sum += sz
		}
		if len(merged.BandNALs) != sum || len(merged.NALs) != sum {
			t.Fatalf("trial %d: NAL count mismatch BandNALs=%d NALs=%d sum=%d", trial, len(merged.BandNALs), len(merged.NALs), sum)
		}

		// Now test incomplete frame followed by timestamp jump: MUST return (nil, true), NEVER empty Unit!
		seqs[0]++
		h1, p1 := rtpPacket(100, true, seqs[0], ts+100, baseSSRC, donPayload(hevcNAL(1, 7), 600))
		if u, lost := c.push(h1, p1); u != nil || lost {
			t.Fatalf("trial %d: single band staged got (%v, %v)", trial, u, lost)
		}
		seqs[0]++
		h2, p2 := rtpPacket(100, true, seqs[0], ts+200, baseSSRC, donPayload(hevcNAL(1, 8), 601))
		u, lost := c.push(h2, p2)
		if u != nil || !lost {
			t.Fatalf("trial %d: timestamp jump on incomplete frame got (u=%+v, lost=%v), want (nil, true)", trial, u, lost)
		}
	}
}

// TestPropertyPresentationClockWrapAndBounds verifies overflow-freedom and
// mod-2^32 monotonicity of PresentationClock.Deadline plus safe rate<=0 handling.
func TestPropertyPresentationClockWrapAndBounds(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xd27f432, 0x24000))
	// Zero/negative rate must never panic with divide-by-zero.
	bad := NewPresentationClock(0)
	bad.Note(1, ntpUnixEpochOffset+100, 0, 1000)
	if _, ok := bad.Deadline(2000); ok {
		t.Fatal("zero-rate clock returned ok=true")
	}

	clk := NewPresentationClock(videoClockRate)
	for trial := range 200 {
		anchor := rng.Uint32()
		ntpSec := uint32(ntpUnixEpochOffset + 1_700_000_000 + rng.IntN(1_000_000))
		clk.Note(1, ntpSec, rng.Uint32(), anchor)
		t0, ok := clk.Deadline(anchor)
		if !ok {
			t.Fatal("synced clock returned ok=false")
		}
		// Pick signed delta within half the 32-bit wrap space.
		d1 := int32(rng.IntN(1<<28) - (1 << 27))
		d2 := d1 + int32(1+rng.IntN(1<<20))
		t1, _ := clk.Deadline(anchor + uint32(d1))
		t2, _ := clk.Deadline(anchor + uint32(d2))
		if !t2.After(t1) && d2 > d1 {
			t.Fatalf("trial %d: Deadline not monotonic across wrap: d1=%d (%v), d2=%d (%v)", trial, d1, t1, d2, t2)
		}
		wantDiff := time.Duration(d1) * time.Second / time.Duration(videoClockRate)
		if gotDiff := t1.Sub(t0); gotDiff != wantDiff {
			t.Fatalf("trial %d: delta mismatch got %v, want %v", trial, gotDiff, wantDiff)
		}
	}
}

// TestPropertyEscalatorAndRateControlBounds checks formal invariants of
// Escalator (at-most-once per stall, reset on recovery) and rateControl
// (rateMin <= effective <= min(max, decodeCap)).
func TestPropertyEscalatorAndRateControlBounds(t *testing.T) {
	rng := rand.New(rand.NewPCG(0xf536e4c, 0x9d733b6))
	// Escalator property.
	esc := NewEscalator()
	now := time.Unix(1_700_000_000, 0)
	lowerCount, rebuildCount := 0, 0
	for range 500 {
		stalled := rng.IntN(10) < 7
		now = now.Add(time.Duration(100+rng.IntN(2500)) * time.Millisecond)
		act, _ := esc.Observe(stalled, now)
		if !stalled {
			if act != EscalateNone {
				t.Fatalf("non-stalled observe returned %v", act)
			}
			lowerCount, rebuildCount = 0, 0
			continue
		}
		switch act {
		case EscalateLowerTarget:
			lowerCount++
			if lowerCount > 1 {
				t.Fatal("EscalateLowerTarget fired more than once in one stall")
			}
		case EscalateRebuild:
			rebuildCount++
			if rebuildCount > 1 {
				t.Fatal("EscalateRebuild fired more than once in one stall")
			}
		}
	}

	// RateControl boundedness property.
	maxCap := 1000 + rng.IntN(50000)
	rc := newRateControl(maxCap)
	var bytesTotal, missingTotal uint64
	ts := time.Unix(1_700_000_000, 0)
	for range 300 {
		ts = ts.Add(time.Duration(500+rng.IntN(2000)) * time.Millisecond)
		bytesTotal += uint64(rng.IntN(500_000))
		if rng.IntN(8) == 0 {
			missingTotal += uint64(1 + rng.IntN(5))
		}
		decodeCap := 0
		if rng.IntN(3) == 0 {
			decodeCap = 100 + rng.IntN(20000)
		}
		rc.setDecodeCap(decodeCap)
		eff := rc.step(ts, bytesTotal, missingTotal, rng.Float64()*0.3)
		upper := rc.max
		if rc.decodeCap > 0 {
			upper = min(upper, rc.decodeCap)
		}
		if eff < rateMin || eff > upper {
			t.Fatalf("rateControl.effective()=%d out of [%d, %d]", eff, rateMin, upper)
		}
	}
}
