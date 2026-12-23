// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func TestMediaMessages(t *testing.T) {
	o := MediaOffer{Port: 5910, Session: 7}
	o.HostToClient[0], o.ClientToHost[31] = 1, 2
	if got, err := UnmarshalMediaOffer(MarshalMediaOffer(o)); err != nil || got != o {
		t.Fatalf("offer: %+v, %v", got, err)
	}
	s := MediaSwitch{UDP: true, NextVideo: 9, NextAudio: 1 << 31}
	if got, err := UnmarshalMediaSwitch(MarshalMediaSwitch(s)); err != nil || got != s {
		t.Fatalf("switch: %+v, %v", got, err)
	}
	if _, err := UnmarshalMediaSwitch([]byte{2, 0, 0, 0, 0, 0, 0, 0, 0}); err == nil {
		t.Fatal("unknown path accepted")
	}
}

func TestMediaSeal(t *testing.T) {
	var key [32]byte
	key[3] = 9
	out, _ := newMediaSeal(key, 5)
	in, _ := newMediaSeal(key, 5)
	b := out.seal([]byte("picture"))
	forged := bytes.Clone(b)
	forged[5] ^= 1 // the counter is authenticated too
	if _, _, ok := in.open(forged); ok {
		t.Fatal("forged datagram accepted")
	}
	if n, plain, ok := in.open(b); !ok || n != 1 || string(plain) != "picture" {
		t.Fatalf("open: %d %q %v", n, plain, ok)
	}
	other, _ := newMediaSeal(key, 6)
	if _, _, ok := in.open(other.seal([]byte("x"))); ok {
		t.Fatal("datagram of another session accepted")
	}
}

// The Mac host seals the same (MediaPathTests.swift).
func TestMediaSealVector(t *testing.T) {
	var key [32]byte
	for i := range key {
		key[i] = byte(i)
	}
	s, _ := newMediaSeal(key, 5)
	const want = "00000005000000000000000165bfdc88318655ee79878d1b4810bfed9bfed32ca6f96b"
	if got := hex.EncodeToString(s.seal([]byte("picture"))); got != want {
		t.Fatalf("got %s", got)
	}
}

// testPicture is a picture payload whose content tells its number.
func testPicture(n uint32, key bool, size int) []byte {
	b := make([]byte, 16+size)
	if key {
		b[10] = VideoFlagKeyframe
	}
	binary.BigEndian.PutUint32(b[16:], n)
	return b
}

func testPieces(stream uint8, n uint32, payload []byte) (out [][]byte) {
	count := (len(payload) + mediaMaxPiece - 1) / mediaMaxPiece
	for i := range count {
		b := []byte{stream}
		b = binary.BigEndian.AppendUint32(b, n)
		b = binary.BigEndian.AppendUint16(b, uint16(i))
		b = binary.BigEndian.AppendUint16(b, uint16(count))
		out = append(out, append(b, payload[i*mediaMaxPiece:min((i+1)*mediaMaxPiece, len(payload))]...))
	}
	return out
}

func testTip(video, audio uint32) []byte {
	return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, video), audio)
}

// Pictures cross a link that loses, repeats and reorders; the host answers
// requests. Every picture must arrive once, whole and in order.
func TestMediaReceiverRepairsLosses(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	var got []uint32
	r := newMediaReceiver(func(b []byte) { got = append(got, binary.BigEndian.Uint32(b[16:])) }, func([]byte) {})
	r.switched(MediaSwitch{UDP: true, NextVideo: 1, NextAudio: 1})
	type flight struct {
		at time.Duration
		b  []byte
	}
	var wire []flight
	sent := map[uint32][][]byte{}
	send := func(at time.Duration, b []byte) {
		if rng.IntN(100) < 15 {
			return
		}
		wire = append(wire, flight{at + 10*time.Millisecond + time.Duration(rng.IntN(4000))*time.Microsecond, b})
		if rng.IntN(100) < 3 {
			wire = append(wire, wire[len(wire)-1])
		}
	}
	start := time.Unix(100, 0)
	const pictures = 120
	for at := time.Duration(0); at < 6*time.Second; at += time.Millisecond {
		if n := uint32(at/(16*time.Millisecond)) + 1; at%(16*time.Millisecond) == 0 && n <= pictures {
			sent[n] = testPieces(streamVideo, n, testPicture(n, n == 1, rng.IntN(20000)+4))
			for _, b := range sent[n] {
				send(at, append([]byte{mediaPiece}, b...))
			}
		}
		if at%(50*time.Millisecond) == 0 {
			send(at, append([]byte{mediaTip}, testTip(uint32(len(sent)), 0)...))
		}
		rest := wire[:0]
		for _, f := range wire {
			switch {
			case f.at > at:
				rest = append(rest, f)
			case f.b[0] == mediaPiece:
				r.piece(start.Add(at), f.b[1:])
			default:
				r.tips(f.b[1:])
			}
		}
		wire = rest
		if at%(5*time.Millisecond) == 0 {
			asks, _ := r.tick(start.Add(at))
			for _, a := range asks {
				p := sent[a.number]
				first, count := int(a.first), int(a.count)
				if count == 0 {
					first, count = 0, len(p)
				}
				for _, b := range p[first : first+count] {
					send(at+10*time.Millisecond, append([]byte{mediaPiece}, b...))
				}
			}
		}
	}
	if len(got) != pictures {
		t.Fatalf("%d of %d pictures", len(got), pictures)
	}
	for i, n := range got {
		if n != uint32(i+1) {
			t.Fatalf("picture %d in place of %d", n, i+1)
		}
	}
	if r.held != 0 || len(r.video.items) != 0 {
		t.Fatalf("%d bytes, %d items left", r.held, len(r.video.items))
	}
}

func TestMediaReceiverNeedsKeyframe(t *testing.T) {
	var got []uint32
	r := newMediaReceiver(func(b []byte) { got = append(got, binary.BigEndian.Uint32(b[16:])) }, func([]byte) {})
	now := time.Unix(100, 0)
	give := func(n uint32, key bool) {
		for _, b := range testPieces(streamVideo, n, testPicture(n, key, 4)) {
			r.piece(now, b)
		}
	}
	give(5, false) // before the switch
	if len(got) != 0 {
		t.Fatal("delivered before the switch")
	}
	r.switched(MediaSwitch{UDP: true, NextVideo: 5, NextAudio: 1})
	r.deliver(now)
	give(7, false) // 6 is lost for good
	if len(got) != 1 || got[0] != 5 {
		t.Fatalf("delivered %v", got)
	}
	if _, key := r.tick(now); key {
		t.Fatal("asked for a keyframe at once")
	}
	now = now.Add(time.Second)
	if _, key := r.tick(now); !key {
		t.Fatal("no keyframe asked for")
	}
	give(8, true)
	give(6, false) // too late
	give(9, false)
	if len(got) != 3 || got[1] != 8 || got[2] != 9 {
		t.Fatalf("delivered %v", got)
	}

	// Back on TCP a picture encoded before the keyframe cannot be decoded.
	r.switched(MediaSwitch{NextVideo: 11, NextAudio: 1})
	if r.acceptTCP(false) || !r.acceptTCP(true) || !r.acceptTCP(false) {
		t.Fatal("wrong pictures accepted after falling back")
	}
}

func TestMediaReceiverSoundGoesOn(t *testing.T) {
	var got []byte
	r := newMediaReceiver(func([]byte) {}, func(b []byte) { got = append(got, b[0]) })
	r.switched(MediaSwitch{UDP: true, NextVideo: 1, NextAudio: 1})
	now := time.Unix(100, 0)
	for _, n := range []uint32{1, 3} {
		r.piece(now, testPieces(streamAudio, n, []byte{byte(n)})[0])
	}
	r.tick(now)
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	r.tick(now.Add(2 * mediaAudioWait))
	if len(got) != 2 || got[1] != 3 {
		t.Fatalf("got %v", got)
	}
}

func TestLinkTrain(t *testing.T) {
	at := time.Unix(1000, 0)
	for _, tt := range []struct {
		name        string
		every       time.Duration
		n           int
		lost        int // the last ones
		low, high   int
		silentAfter bool
	}{
		{"1 Mbit/s", 9800 * time.Microsecond, 32, 0, 900, 1100, false},
		{"40 Mbit/s, end lost", 245 * time.Microsecond, 32, 5, 36000, 44000, true},
		{"too few", time.Millisecond, 32, 26, 0, 0, true},
	} {
		var tr linkTrain
		now := at
		for i := range tt.n - tt.lost {
			now = at.Add(time.Duration(i) * tt.every)
			tr.add(now, mediaMaxPlain, i == tt.n-1)
		}
		if early := tr.rate(now); tt.silentAfter && early != 0 {
			t.Errorf("%s: %d before the end", tt.name, early)
		} else if tt.silentAfter {
			now = now.Add(mediaTrainEnd)
			early = tr.rate(now)
			if early < tt.low || early > tt.high {
				t.Errorf("%s: %d kbit/s", tt.name, early)
			}
		} else if early < tt.low || early > tt.high {
			t.Errorf("%s: %d kbit/s", tt.name, early)
		}
		if again := tr.rate(now.Add(time.Second)); again != 0 {
			t.Errorf("%s: told twice", tt.name)
		}
	}
}

func TestMediaReceiverWaitsForASlowKeyframe(t *testing.T) {
	r := newMediaReceiver(func([]byte) {}, func([]byte) {})
	now := time.Unix(1000, 0)
	r.switched(MediaSwitch{UDP: true, NextVideo: 1, NextAudio: 1})
	r.needKey = true
	keys := 0
	tick := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); now = now.Add(mediaTick) {
			if _, key := r.tick(now); key {
				keys++
			}
		}
	}
	tick(time.Second)
	if keys != 2 {
		t.Fatalf("%d requests while nothing comes", keys)
	}
	keys = 0
	const count = 100
	for i := range count { // 3 seconds
		b := make([]byte, mediaPieceHeader-1+20)
		b[4], b[6], b[8] = 1, byte(i), count
		if i == 0 {
			b[mediaPieceHeader-1+10] = VideoFlagKeyframe
		}
		r.piece(now, b)
		tick(30 * time.Millisecond)
	}
	if keys != 0 || r.needKey || r.video.next != 2 {
		t.Fatalf("%d requests, needKey %v, next %d", keys, r.needKey, r.video.next)
	}
}

// testParity is what the host adds to pieces.
func testParity(stream uint8, n uint32, pieces [][]byte, groups int) [][]byte {
	const head = mediaPieceHeader - 1
	var out [][]byte
	for g := range groups {
		b := binary.BigEndian.AppendUint32([]byte{stream}, n)
		b = append(b, byte(g), byte(groups))
		b = binary.BigEndian.AppendUint16(b, uint16(len(pieces)))
		b = binary.BigEndian.AppendUint16(b, uint16(len(pieces[len(pieces)-1])-head))
		x := make([]byte, len(pieces[0])-head)
		for i := g; i < len(pieces); i += groups {
			for j, v := range pieces[i][head:] {
				x[j] ^= v
			}
		}
		out = append(out, append(b, x...))
	}
	return out
}

func TestMediaParity(t *testing.T) {
	var got []byte
	start := func() *mediaReceiver {
		got = nil
		r := newMediaReceiver(func(b []byte) { got = b }, func([]byte) {})
		r.switched(MediaSwitch{UDP: true, NextVideo: 1, NextAudio: 1})
		r.needKey = true
		return r
	}
	want := testPicture(1, true, 11*mediaMaxPiece+500)
	for i := 20; i < len(want); i++ {
		want[i] = byte(i * i >> 3)
	}
	pieces := testPieces(streamVideo, 1, want)
	parity := testParity(streamVideo, 1, pieces, 3)
	now := time.Unix(100, 0)
	for _, lost := range [][]int{{}, {0}, {len(pieces) - 1}, {3, 4, 5}, {0, 1}} {
		r := start()
		for i, b := range pieces {
			if !slices.Contains(lost, i) {
				r.piece(now, b)
			}
		}
		for _, b := range parity {
			r.parity(now, b)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("lost %v of %d: %d of %d bytes", lost, len(pieces), len(got), len(want))
		}
		if r.held != 0 {
			t.Errorf("lost %v: %d bytes held", lost, r.held)
		}
	}

	// Two of a group: one comes again, and the parity gives the other.
	r := start()
	for _, b := range parity {
		r.parity(now, b)
	}
	for i, b := range pieces {
		if i != 2 && i != 5 {
			r.piece(now, b)
		}
	}
	if got != nil {
		t.Fatal("delivered with two gaps")
	}
	r.piece(now, pieces[5])
	if !bytes.Equal(got, want) {
		t.Fatal("not repaired after one piece came again")
	}
}
