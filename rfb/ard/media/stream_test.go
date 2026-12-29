// SPDX-License-Identifier: GPL-2.0-or-later

package media

import (
	"encoding/binary"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func freeUDPPort(t *testing.T) int {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// TestStreamLoopback runs a Stream against a fake Mac on 127.0.0.2 using
// the same port numbers, as the real one does.
func TestStreamLoopback(t *testing.T) {
	sec := testSecrets()
	aport, vport := freeUDPPort(t), freeUDPPort(t)
	local, peer := net.IPv4(127, 0, 0, 1), net.IPv4(127, 0, 0, 2)
	units := make(chan *Unit, 4)
	s, err := Listen(StreamConfig{Local: local, Peer: peer, AudioPort: aport, VideoPort: vport, Secrets: sec,
		OnUnit: func(u *Unit) { units <- u }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mac, err := net.DialUDP("udp", &net.UDPAddr{IP: peer, Port: vport}, &net.UDPAddr{IP: local, Port: vport})
	if err != nil {
		t.Skipf("no 127.0.0.2 here: %v", err)
	}
	defer mac.Close()

	keys := newSessionKeys(&sec.Video.Down, 0)
	seq := uint16(10)
	send := func(marker bool, payload []byte) {
		b := []byte{0x80, 100, byte(seq >> 8), byte(seq), 0, 0, 0x10, 0, 0xca, 0xfe, 0, 1}
		if marker {
			b[1] |= 0x80
		}
		seq++
		if _, err := mac.Write(protectRTP(keys, 0, append(b, payload...))); err != nil {
			t.Fatal(err)
		}
	}
	send(false, ap(hevcNAL(32, 1), hevcNAL(33, 2), hevcNAL(34, 3)))
	send(true, hevcNAL(19, 4, 5, 6))
	select {
	case u := <-units:
		if !u.Key || u.SSRC != 0xcafe0001 || len(u.NALs) != 4 {
			t.Errorf("unit %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no unit; stats %+v", s.Stats())
	}

	// The Mac hears an ack, RCTL and a receiver report, all SRTCP under
	// the viewer-to-server key.
	auth := NewSRTCPReceiver(&sec.Video.Up)
	seen := map[string]bool{}
	mac.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 2048)
	for !(seen["ack"] && seen["rctl"] && seen["rr"]) {
		n, err := mac.Read(buf)
		if err != nil {
			t.Fatalf("feedback %v: %v; stats %+v", seen, err, s.Stats())
		}
		p := buf[:n]
		if err := auth.Authenticate(p); err != nil {
			t.Fatalf("feedback not authentic: %v", err)
		}
		switch {
		case p[1] == 201:
			seen["rr"] = true
		case p[1] == 204 && n == 16+4+TagLen:
			seen["ack"] = true
		case p[1] == 204 && n == 32+4+TagLen:
			seen["rctl"] = true
		}
	}
	st := s.Stats()
	if st.Video.SRTPOK != 2 || st.Units != 1 || st.Keys != 1 || st.Video.PayloadType != 100 {
		t.Errorf("stats %+v", st)
	}
	wantKey := uint64(len(hevcNAL(32, 1)) + len(hevcNAL(33, 2)) + len(hevcNAL(34, 3)) + len(hevcNAL(19, 4, 5, 6)))
	if st.KeyBytes != wantKey || st.SinceKey != 0 {
		t.Errorf("key bytes %d, since key %d; want %d, 0", st.KeyBytes, st.SinceKey, wantKey)
	}
}

// TestNormalizePeer pins the address-family normalization dialLeg applies:
// a v4-mapped v6 literal from the TCP connection must dial as plain v4, a
// real v6 stays v6, so no leg re-resolves the peer host.
func TestNormalizePeer(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"192.168.1.10", "192.168.1.10"},
		{"::ffff:192.168.1.10", "192.168.1.10"},
		{"::ffff:c0a8:10a", "192.168.1.10"},
		{"2001:db8::1", "2001:db8::1"},
	}
	for _, c := range cases {
		got := normalizePeer(net.ParseIP(c.in))
		if got == nil || got.String() != c.want {
			t.Errorf("normalizePeer(%s) = %v; want %s", c.in, got, c.want)
		}
	}
}

// TestDialLegFamilyMismatch locks the guarantee that the UDP legs always
// dial the same address family as the TCP connection's local address, as
// they do in production where hpListen passes both TCP endpoints.
func TestDialLegFamilyMismatch(t *testing.T) {
	if _, err := dialLeg(net.ParseIP("192.168.1.10"), net.ParseIP("2001:db8::1"), 0, 0); err == nil {
		t.Error("v4 local dialing v6 peer: want error")
	}
	if _, err := dialLeg(net.ParseIP("2001:db8::1"), net.ParseIP("::ffff:192.168.1.10"), 0, 0); err == nil {
		t.Error("v6 local dialing v4-mapped peer: want error")
	}
	// Matching families dial fine.
	port := freeUDPPort(t)
	if _, err := dialLeg(net.ParseIP("127.0.0.1"), net.ParseIP("127.0.0.1"), port, 0); err != nil {
		t.Errorf("v4 to v4 loopback: %v", err)
	}
}

// TestDialLegPeerLiteral checks the connected remote address is the peer IP
// literal itself, never a re-resolved host.
func TestDialLegPeerLiteral(t *testing.T) {
	peer := net.ParseIP("::ffff:127.0.0.1")
	c, err := dialLeg(net.ParseIP("127.0.0.1"), peer, freeUDPPort(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ra := c.RemoteAddr().(*net.UDPAddr)
	if !ra.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Errorf("remote %v; want 127.0.0.1", ra.IP)
	}
}

// pipeDialer is an injected UDPDialer handing back net.Pipe conns: the
// test holds the far end of each leg.
type pipeDatagram struct {
	c    net.Conn
	data []byte
}

type pipeDialer struct {
	t     *testing.T
	ports []int
	far   map[int]net.Conn
	reads chan pipeDatagram // forwarded datagrams, one leg's far end tagged
}

func (p *pipeDialer) Dial(local, peer net.IP, port, rcvbuf int) (net.Conn, error) {
	c1, c2 := net.Pipe()
	p.far[port] = c2
	p.ports = append(p.ports, port)
	// Listen sends an empty datagram per leg before the offer; net.Pipe
	// is synchronous, so take those now and forward every datagram to a
	// buffered channel: a second reader would race the drain for the
	// pipe's next read and deadlock.
	go func() {
		buf := make([]byte, 2048)
		for {
			n, err := c2.Read(buf)
			if err != nil {
				return
			}
			dg := append([]byte(nil), buf[:n]...)
			select {
			case p.reads <- pipeDatagram{c: c2, data: dg}:
			default:
			}
		}
	}()
	return c1, nil
}

// TestStreamInjectedDialer runs the whole loop through a fake dialer, no
// host UDP anywhere: feed SRTP packets into the piped legs, expect units
// out and SRTCP feedback back.
func TestStreamInjectedDialer(t *testing.T) {
	sec := testSecrets()
	units := make(chan *Unit, 4)
	d := &pipeDialer{t: t, far: map[int]net.Conn{}, reads: make(chan pipeDatagram, 16)}
	// net.Pipe is synchronous; a pipe per direction keeps the reads and
	// the feedback writes from deadlocking each other.
	s, err := Listen(StreamConfig{Local: net.IPv4(127, 0, 0, 1), Peer: net.IPv4(127, 0, 0, 2),
		AudioPort: 5004, VideoPort: 5006, Secrets: sec, Dialer: d,
		OnUnit: func(u *Unit) { units <- u }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(d.ports) != 2 || d.ports[0] != 5004 || d.ports[1] != 5006 {
		t.Fatalf("dialer used for %v", d.ports)
	}
	if s.audio.LocalAddr() == nil {
		t.Error("injected leg has no local address")
	}
	keys := newSessionKeys(&sec.Video.Down, 0)
	seq := uint16(10)
	video := d.far[5006]
	send := func(marker bool, payload []byte) {
		b := []byte{0x80, 100, byte(seq >> 8), byte(seq), 0, 0, 0x10, 0, 0xca, 0xfe, 0, 1}
		if marker {
			b[1] |= 0x80
		}
		seq++
		if _, err := video.Write(protectRTP(keys, 0, append(b, payload...))); err != nil {
			t.Error(err)
		}
	}
	send(false, ap(hevcNAL(32, 1), hevcNAL(33, 2), hevcNAL(34, 3)))
	send(true, hevcNAL(19, 4, 5, 6))
	select {
	case u := <-units:
		if !u.Key || u.SSRC != 0xcafe0001 || len(u.NALs) != 4 {
			t.Errorf("unit %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no unit; stats %+v", s.Stats())
	}

	// Feedback: the ack and receiver report must come out the video pipe;
	// the drain goroutine announces each datagram on d.reads.
	auth := NewSRTCPReceiver(&sec.Video.Up)
	var sawRR, sawAck bool
	for !(sawRR && sawAck) {
		var p []byte
		select {
		case dg := <-d.reads:
			p = dg.data
		case <-time.After(3 * time.Second):
			t.Fatalf("no feedback %v; stats %+v", map[string]bool{"rr": sawRR, "ack": sawAck}, s.Stats())
		}
		n := len(p)
		if len(p) < 2 || auth.Authenticate(p) != nil {
			continue
		}
		switch {
		case p[1] == 201:
			sawRR = true
		case p[1] == 204 && n == 16+4+TagLen:
			sawAck = true
		}
	}
	st := s.Stats()
	if st.Video.SRTPOK != 2 || st.Units != 1 || st.Keys != 1 || st.Acks == 0 || st.RR == 0 {
		t.Errorf("stats %+v", st)
	}
}

// TestStreamRequestKeyframeResyncsBands checks that RequestKeyframe resyncs
// the active compound depacketizer (s.bands) so subsequent P-frames are
// dropped until a fresh IDR arrives.
func TestStreamRequestKeyframeResyncsBands(t *testing.T) {
	sec := testSecrets()
	units := make(chan *Unit, 8)
	d := &pipeDialer{t: t, far: map[int]net.Conn{}, reads: make(chan pipeDatagram, 32)}
	s, err := Listen(StreamConfig{
		Local: net.IPv4(127, 0, 0, 1), Peer: net.IPv4(127, 0, 0, 2),
		AudioPort: 5004, VideoPort: 5006, Secrets: sec, Dialer: d,
		OnUnit: func(u *Unit) { units <- u },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	keys := newSessionKeys(&sec.Video.Down, 0)
	video := d.far[5006]
	seq := uint16(1)
	ts := uint32(0x1000)
	send := func(payload []byte) {
		b := []byte{0x80, 100 | 0x80, byte(seq >> 8), byte(seq),
			byte(ts >> 24), byte(ts >> 16), byte(ts >> 8), byte(ts),
			0xca, 0xfe, 0, 1}
		seq++
		ts += 3000
		if _, err := video.Write(protectRTP(keys, 0, append(b, payload...))); err != nil {
			t.Error(err)
		}
	}

	// Initial IDR syncs the stream; P-frame is delivered.
	send(ap(hevcNAL(32, 1), hevcNAL(19, 2)))
	select {
	case u := <-units:
		if !u.Key {
			t.Fatalf("first unit not key: %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial IDR")
	}
	send(hevcNAL(1, 3))
	select {
	case u := <-units:
		if u.Key {
			t.Fatalf("second unit unexpectedly key: %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for P-frame")
	}

	// RequestKeyframe must resync s.bands and send a PLI (PT 206, FMT 1).
	s.RequestKeyframe()
	auth := NewSRTCPReceiver(&sec.Video.Up)
	deadline := time.After(3 * time.Second)
	for {
		select {
		case dg := <-d.reads:
			p := dg.data
			if len(p) >= 2 && auth.Authenticate(p) == nil && p[1] == 206 && p[0]&0x1f == 1 {
				goto pliSeen
			}
		case <-deadline:
			t.Fatalf("no PLI after RequestKeyframe; stats %+v", s.Stats())
		}
	}
pliSeen:

	// A P-frame after RequestKeyframe must be dropped; the next IDR resumes.
	send(hevcNAL(1, 4))
	send(ap(hevcNAL(32, 1), hevcNAL(19, 5)))
	select {
	case u := <-units:
		if !u.Key {
			t.Fatalf("P-frame after RequestKeyframe was not dropped: %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for recovery IDR; stats %+v", s.Stats())
	}
	if st := s.Stats(); st.Units != 3 || st.Keys != 2 {
		t.Errorf("stats = %+v, want Units=3 Keys=2", st)
	}
}

// TestStreamMultiSSRCInterleaving checks 4-band SSRC interleaving on Stream:
// per-SSRC reorder queues survive interleaving, NACKs fire promptly without a
// 200 ms delay targeting the missing packet's SSRC, RCTL preserves packet counts,
// and RR reports the remote media SSRC rather than our own VideoSSRC.
func TestStreamMultiSSRCInterleaving(t *testing.T) {
	sec := testSecrets()
	units := make(chan *Unit, 8)
	d := &pipeDialer{t: t, far: map[int]net.Conn{}, reads: make(chan pipeDatagram, 64)}
	s, err := Listen(StreamConfig{
		Local: net.IPv4(127, 0, 0, 1), Peer: net.IPv4(127, 0, 0, 2),
		AudioPort: 5004, VideoPort: 5006, Secrets: sec, Dialer: d, DONL: true,
		OnUnit: func(u *Unit) { units <- u },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetBandCount(4)

	keys := newSessionKeys(&sec.Video.Down, 0)
	video := d.far[5006]
	ssrcs := [4]uint32{0x101, 0x102, 0x103, 0x104}
	sendPkt := func(ssrc uint32, marker bool, seq uint16, ts uint32, payload []byte) {
		pt := byte(100)
		if marker {
			pt |= 0x80
		}
		b := []byte{0x80, pt, byte(seq >> 8), byte(seq),
			byte(ts >> 24), byte(ts >> 16), byte(ts >> 8), byte(ts),
			byte(ssrc >> 24), byte(ssrc >> 16), byte(ssrc >> 8), byte(ssrc)}
		if _, err := video.Write(protectRTP(keys, 0, append(b, payload...))); err != nil {
			t.Error(err)
		}
	}

	// Frame 1 (ts=1000): IDR across all 4 bands, interleaved.
	sendPkt(ssrcs[0], true, 1, 1000, apDON(5, hevcNAL(32, 1), hevcNAL(19, 1)))
	sendPkt(ssrcs[1], true, 1, 1000, donPayload(hevcNAL(19, 2), 5))
	sendPkt(ssrcs[2], true, 1, 1000, donPayload(hevcNAL(19, 3), 5))
	sendPkt(ssrcs[3], true, 1, 1000, donPayload(hevcNAL(19, 4), 5))
	select {
	case u := <-units:
		if !u.Key || len(u.BandSizes) != 4 {
			t.Fatalf("frame 1: %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for frame 1; stats %+v", s.Stats())
	}

	// Frame 2 (ts=4000): band 0x102 skips seq 2 (sends seq 3 ahead of seq 2)
	// while other bands interleave packets for frame 2.
	sendPkt(ssrcs[0], true, 2, 4000, donPayload(hevcNAL(1, 1), 6))
	sendPkt(ssrcs[1], true, 3, 4000, donPayload(hevcNAL(1, 20), 6)) // seq 2 missing!
	sendPkt(ssrcs[2], true, 2, 4000, donPayload(hevcNAL(1, 3), 6))
	sendPkt(ssrcs[3], true, 2, 4000, donPayload(hevcNAL(1, 4), 6))

	auth := NewSRTCPReceiver(&sec.Video.Up)
	srtcpKeys := newSessionKeys(&sec.Video.Up, 3)
	decryptSRTCP := func(p []byte) []byte {
		if auth.Authenticate(p) != nil {
			return nil
		}
		plain := append([]byte(nil), p[:len(p)-4-TagLen]...)
		idx := uint64(binary.BigEndian.Uint32(p[len(p)-4-TagLen:]) & 0x7fffffff)
		srtcpKeys.xor(binary.BigEndian.Uint32(plain[4:8]), idx, plain[8:])
		return plain
	}

	deadline := time.After(4 * time.Second)
	var sawNACK, sawRCTL, sawRR bool
	checkRR := func(plain []byte) bool {
		if len(plain) >= 12 && plain[1] == 201 && plain[0]&0x1f == 1 {
			reported := binary.BigEndian.Uint32(plain[8:12])
			if reported == sec.VideoSSRC {
				t.Fatalf("RR report block carried local VideoSSRC %#x", reported)
			}
			if reported != ssrcs[0] && reported != ssrcs[1] && reported != ssrcs[2] && reported != ssrcs[3] {
				t.Fatalf("RR report block carried unexpected SSRC %#x", reported)
			}
			return true
		}
		return false
	}
	for !(sawNACK && sawRCTL) {
		select {
		case dg := <-d.reads:
			plain := decryptSRTCP(dg.data)
			if len(plain) < 8 {
				continue
			}
			switch {
			case checkRR(plain):
				sawRR = true
			case plain[1] == 205 && plain[0]&0x1f == 1:
				media := binary.BigEndian.Uint32(plain[8:12])
				pid := binary.BigEndian.Uint16(plain[12:14])
				if media != ssrcs[1] || pid != 2 {
					t.Fatalf("unexpected NACK: mediaSSRC=%#x pid=%d, want %#x pid=2", media, pid, ssrcs[1])
				}
				sawNACK = true
			case plain[1] == 204 && len(plain) == 32 && string(plain[8:12]) == "RCTL":
				pkts := binary.BigEndian.Uint16(plain[28:30])
				if pkts >= 8 {
					sawRCTL = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for NACK/RCTL (nack=%v rctl=%v); stats %+v", sawNACK, sawRCTL, s.Stats())
		}
	}

	// Deliver retransmitted seq 2 on 0x102; reorder completes frame 2 with Late=1.
	sendPkt(ssrcs[1], false, 2, 4000, donPayload(hevcNAL(1, 2), 6))
	select {
	case u := <-units:
		if u.Timestamp != 4000 || len(u.BandSizes) != 4 {
			t.Fatalf("recovered frame 2: %+v", u)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for recovered frame 2; stats %+v", s.Stats())
	}
	st := s.Stats()
	for end := time.Now().Add(2 * time.Second); st.Late != 1 && time.Now().Before(end); st = s.Stats() {
		time.Sleep(5 * time.Millisecond) // the statistics follow the picture
	}
	if st.Late != 1 || st.Missing != 0 {
		t.Errorf("stats Late=%d Missing=%d, want Late=1 Missing=0", st.Late, st.Missing)
	}

	// Receiver report must carry a remote band SSRC, never sec.VideoSSRC.
	if sawRR {
		return
	}
	rrDeadline := time.After(5 * time.Second)
	for {
		select {
		case dg := <-d.reads:
			plain := decryptSRTCP(dg.data)
			if checkRR(plain) {
				return
			}
		case <-rrDeadline:
			t.Fatalf("timed out waiting for RR with report block; stats %+v", s.Stats())
		}
	}
}

func TestFIRTriggersAfterTwoSeconds(t *testing.T) {
	var f firState
	t0 := time.Unix(1000, 0)

	// Unanswered PLIs spaced 500 ms apart must trigger FIR once elapsed >= 2 s.
	for i := range 4 {
		send, _ := f.notePLI(t0.Add(time.Duration(i) * 500 * time.Millisecond))
		if send {
			t.Fatalf("FIR triggered early at step %d (%v)", i, time.Duration(i)*500*time.Millisecond)
		}
	}
	send, seq := f.notePLI(t0.Add(2 * time.Second))
	if !send || seq != 0 {
		t.Fatalf("FIR at 2s: send=%v seq=%d, want true seq=0", send, seq)
	}

	// Next episode triggers again after 2s with incremented seq.
	for i := range 4 {
		if send, _ := f.notePLI(t0.Add(2500*time.Millisecond + time.Duration(i)*500*time.Millisecond)); send {
			t.Fatalf("second episode triggered early at step %d", i)
		}
	}
	send, seq = f.notePLI(t0.Add(4500 * time.Millisecond))
	if !send || seq != 1 {
		t.Fatalf("second FIR: send=%v seq=%d, want true seq=1", send, seq)
	}

	// Reset on unit arrival clears PLI count and timer, but preserves FIR seq.
	f.notePLI(t0.Add(5 * time.Second))
	f.reset()
	if send, _ := f.notePLI(t0.Add(8 * time.Second)); send {
		t.Fatal("FIR triggered on single PLI right after reset")
	}
	if send, seq := f.notePLI(t0.Add(10 * time.Second)); !send || seq != 2 {
		t.Fatalf("FIR after reset: send=%v seq=%d, want true seq=2", send, seq)
	}
}

func TestStreamEvictIdleSSRCPreservesMonotonicLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sec := testSecrets()
		d := &pipeDialer{t: t, far: map[int]net.Conn{}, reads: make(chan pipeDatagram, 256)}
		// Drain pipeDialer reads continuously so feedback never fills reads.
		done := make(chan struct{})
		go func() {
			for {
				select {
				case <-d.reads:
				case <-done:
					return
				}
			}
		}()
		defer close(done)

		s, err := Listen(StreamConfig{
			Local: net.IPv4(127, 0, 0, 1), Peer: net.IPv4(127, 0, 0, 2),
			AudioPort: 5004, VideoPort: 5006, Secrets: sec, Dialer: d,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.SetBandCount(4)

		keys := newSessionKeys(&sec.Video.Down, 0)
		video := d.far[5006]
		sendPkt := func(ssrc uint32, seq uint16, ts uint32) {
			b := []byte{0x80, 100 | 0x80, byte(seq >> 8), byte(seq),
				byte(ts >> 24), byte(ts >> 16), byte(ts >> 8), byte(ts),
				byte(ssrc >> 24), byte(ssrc >> 16), byte(ssrc >> 8), byte(ssrc)}
			if _, err := video.Write(protectRTP(keys, 0, append(b, hevcNAL(1, 1)...))); err != nil {
				t.Fatal(err)
			}
		}

		// SSRC 0x100 records Late=1 (seq 3 then seq 2) and Missing=1 (seq 5 skips seq 4).
		const idleSSRC = uint32(0x100)
		sendPkt(idleSSRC, 1, 1000)
		sendPkt(idleSSRC, 3, 2000)
		sendPkt(idleSSRC, 2, 2000) // fills gap before 3 -> Late=1
		sendPkt(idleSSRC, 5, 3000) // skips seq 4
		synctest.Wait()

		// Advance past 2 rateInterval ticks so Expire() marks seq 4 Missing=1.
		time.Sleep(150 * time.Millisecond)
		synctest.Wait()

		// Bring up 4 other SSRCs so len(sources)==5 > max(bandN,4) and mediaSSRC != idleSSRC.
		for i, ssrc := range []uint32{0x201, 0x202, 0x203, 0x204} {
			sendPkt(ssrc, 1, uint32(4000+i*1000))
		}
		synctest.Wait()

		stBefore := s.Stats()
		if stBefore.Late != 1 || stBefore.Missing != 1 {
			t.Fatalf("before eviction: Late=%d Missing=%d, want 1, 1", stBefore.Late, stBefore.Missing)
		}

		// Step past rateEvery (1s) so rateCtl records Missing=1 and cuts once to 6000 kbps,
		// then past nackGiveUp (2s) and idle eviction (5s) so 0x100 is evicted from sources.
		time.Sleep(1100 * time.Millisecond)
		synctest.Wait()
		cutTarget := s.Stats().TargetKbps
		if cutTarget != int(float64(rateStart)*rateCut) {
			t.Fatalf("initial loss cut TargetKbps = %d, want %d", cutTarget, int(float64(rateStart)*rateCut))
		}

		time.Sleep(6 * time.Second)
		synctest.Wait()

		stAfterEvict := s.Stats()
		if stAfterEvict.Late < stBefore.Late || stAfterEvict.Missing < stBefore.Missing {
			t.Fatalf("after idle SSRC eviction: Late=%d Missing=%d dropped below %d, %d",
				stAfterEvict.Late, stAfterEvict.Missing, stBefore.Late, stBefore.Missing)
		}
		if stAfterEvict.TargetKbps < cutTarget {
			t.Fatalf("TargetKbps dropped after eviction from %d to %d (rateControl underflow)", cutTarget, stAfterEvict.TargetKbps)
		}

		// Receive another video packet on 0x204 to exercise the videoIn stats update path.
		prevOK := stAfterEvict.Video.SRTPOK
		sendPkt(0x204, 2, 8000)
		synctest.Wait()
		stAfterPkt := s.Stats()
		if stAfterPkt.Video.SRTPOK <= prevOK {
			t.Fatalf("video packet was not processed: SRTPOK=%d <= %d", stAfterPkt.Video.SRTPOK, prevOK)
		}
		if stAfterPkt.Late < stAfterEvict.Late || stAfterPkt.Missing < stAfterEvict.Missing {
			t.Fatalf("after videoIn packet: Late=%d Missing=%d dropped below %d, %d",
				stAfterPkt.Late, stAfterPkt.Missing, stAfterEvict.Late, stAfterEvict.Missing)
		}
	})
}

func TestStreamPerSSRCFrameExtTracking(t *testing.T) {
	// 1. Interleaved trackFrame and frameMisses across two SSRCs stay isolated
	// without overwriting each other's in-flight frame state.
	s := &Stream{}
	src1 := &videoSource{ssrc: 0x101}
	src2 := &videoSource{ssrc: 0x102}
	hdr := func(ssrc uint32, seq, total uint16, ts uint32) RTPHeader {
		return RTPHeader{SSRC: ssrc, FrameSeq: seq, FramePackets: total, HasFrameExt: true, Timestamp: ts}
	}

	s.trackFrame(src1, hdr(src1.ssrc, 10, 8, 1000))
	s.trackFrame(src2, hdr(src2.ssrc, 50, 4, 1000))
	if src1.frameSeq != 10 || src1.framePackets != 8 || src2.frameSeq != 50 || src2.framePackets != 4 {
		t.Fatalf("interleaved trackFrame overwrote state: src1=%+v src2=%+v", src1, src2)
	}
	if d := s.takeDamage(); d != nil {
		t.Fatalf("unexpected damage before any frame closed: %+v", d)
	}

	s.frameMisses(src1, 2)
	s.frameMisses(src2, 1)
	if src1.frameLost != 2 || src2.frameLost != 1 {
		t.Fatalf("frameLost src1=%d src2=%d, want 2 and 1", src1.frameLost, src2.frameLost)
	}

	// Closing src2's frame reports damage for 0x102 without disturbing src1.
	s.trackFrame(src2, hdr(src2.ssrc, 51, 6, 4000))
	d := s.takeDamage()
	if d == nil || d.ssrc != src2.ssrc || d.seq != 50 || d.total != 4 || d.lost != 1 || d.ts != 1000 {
		t.Fatalf("src2 damage = %+v, want ssrc=%#x seq=50 total=4 lost=1 ts=1000", d, src2.ssrc)
	}
	if src1.frameSeq != 10 || src1.framePackets != 8 || src1.frameLost != 2 {
		t.Fatalf("closing src2 touched src1: %+v", src1)
	}

	// Closing src1's frame reports damage for 0x101.
	s.trackFrame(src1, hdr(src1.ssrc, 11, 9, 4000))
	d = s.takeDamage()
	if d == nil || d.ssrc != src1.ssrc || d.seq != 10 || d.total != 8 || d.lost != 2 || d.ts != 1000 {
		t.Fatalf("src1 damage = %+v, want ssrc=%#x seq=10 total=8 lost=2 ts=1000", d, src1.ssrc)
	}

	// 2. End-to-end Stream test: interleaved 2-SSRC packets carrying Apple's
	// media-control frame extension; packet loss on 0x101 sends FrameLoss
	// targeting 0x101 even when 0x102 was received last.
	synctest.Test(t, func(t *testing.T) {
		sec := testSecrets()
		d := &pipeDialer{t: t, far: map[int]net.Conn{}, reads: make(chan pipeDatagram, 256)}
		units := make(chan *Unit, 8)
		st, err := Listen(StreamConfig{
			Local: net.IPv4(127, 0, 0, 1), Peer: net.IPv4(127, 0, 0, 2),
			AudioPort: 5004, VideoPort: 5006, Secrets: sec, Dialer: d, DONL: true,
			OnUnit: func(u *Unit) { units <- u },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		st.SetBandCount(2)

		keys := newSessionKeys(&sec.Video.Down, 0)
		video := d.far[5006]
		sendExt := func(ssrc uint32, marker, hasExt bool, seq uint16, ts uint32, framePkts, frameSeq uint16, payload []byte) {
			b0 := byte(0x80)
			if hasExt {
				b0 = 0x90
			}
			pt := byte(100)
			if marker {
				pt |= 0x80
			}
			b := []byte{b0, pt, byte(seq >> 8), byte(seq),
				byte(ts >> 24), byte(ts >> 16), byte(ts >> 8), byte(ts),
				byte(ssrc >> 24), byte(ssrc >> 16), byte(ssrc >> 8), byte(ssrc)}
			if hasExt {
				b = append(b, 2<<6, 0x01, 0, 1,
					byte(framePkts>>8), byte(framePkts),
					byte(frameSeq>>8), byte(frameSeq))
			}
			if _, err := video.Write(protectRTP(keys, 0, append(b, payload...))); err != nil {
				t.Fatal(err)
			}
		}

		const ssrc1, ssrc2 = uint32(0x101), uint32(0x102)
		// Frame 1 (ts=1000): IDR syncs both bands.
		sendExt(ssrc1, true, true, 1, 1000, 1, 1, apDON(5, hevcNAL(32, 1), hevcNAL(19, 1)))
		sendExt(ssrc2, true, true, 1, 1000, 1, 20, donPayload(hevcNAL(19, 2), 5))
		synctest.Wait()
		select {
		case u := <-units:
			if !u.Key {
				t.Fatalf("expected initial keyframe, got %+v", u)
			}
		default:
			t.Fatal("missing initial keyframe")
		}

		// Frame 2 (ts=4000): band 0x101 drops pkt 1 (seq 2 missing) while band 0x102
		// completes ts=4000, leaving compound waiting on ts=4000.
		sendExt(ssrc2, true, true, 2, 4000, 1, 200, donPayload(hevcNAL(1, 2), 6))
		synctest.Wait()

		// Frame 3 (ts=7000): band 0x102 finishes ts=7000 (FrameSeq=201, FramePackets=5),
		// causing compound to report lost=true for incomplete ts=4000 -> frameMisses(src2, 1)
		// and PLI (sets asked). Interleaved 0x101 (FrameSeq=3, FramePackets=9) arrives next
		// and must NOT overwrite 0x102's in-flight FrameSeq=201 / frameLost=1.
		sendExt(ssrc2, true, true, 3, 7000, 5, 201, donPayload(hevcNAL(1, 3), 7))
		sendExt(ssrc1, true, true, 3, 7000, 9, 3, donPayload(hevcNAL(1, 4), 7))
		synctest.Wait()

		// Frame 4 (ts=10000) arrives within keyframeInterval: 0x102 closes FrameSeq=201
		// with damage (ssrc=0x102, seq=201, total=5, lost=1); then 0x101 arrives last so
		// mediaSSRC becomes 0x101 != d.ssrc.
		sendExt(ssrc2, true, true, 4, 10000, 1, 202, donPayload(hevcNAL(1, 5), 8))
		sendExt(ssrc1, true, true, 4, 10000, 1, 4, donPayload(hevcNAL(1, 6), 8))
		synctest.Wait()

		// Advance past keyframeInterval (1s) so rate tick emits FrameLoss targeting d.ssrc (0x102).
		time.Sleep(1100 * time.Millisecond)
		synctest.Wait()

		auth := NewSRTCPReceiver(&sec.Video.Up)
		srtcpKeys := newSessionKeys(&sec.Video.Up, 3)
		var gotFrameLoss bool
		for len(d.reads) > 0 {
			dg := <-d.reads
			p := dg.data
			if len(p) < 4+TagLen || auth.Authenticate(p) != nil {
				continue
			}
			plain := append([]byte(nil), p[:len(p)-4-TagLen]...)
			idx := uint64(binary.BigEndian.Uint32(p[len(p)-4-TagLen:]) & 0x7fffffff)
			srtcpKeys.xor(binary.BigEndian.Uint32(plain[4:8]), idx, plain[8:])
			if len(plain) == 24 && plain[1] == 206 && plain[0]&0x1f == 15 && binary.BigEndian.Uint32(plain[12:16]) == 6 {
				media := binary.BigEndian.Uint32(plain[8:12])
				frameTS := binary.BigEndian.Uint32(plain[16:20])
				frameSeq := binary.BigEndian.Uint16(plain[20:22])
				totalPkts := plain[22]
				lostPkts := plain[23]
				if media != ssrc2 || frameTS != 7000 || frameSeq != 201 || totalPkts != 5 || lostPkts != 1 {
					t.Fatalf("FrameLoss = media:%#x ts:%d seq:%d total:%d lost:%d, want media:%#x ts:7000 seq:201 total:5 lost:1",
						media, frameTS, frameSeq, totalPkts, lostPkts, ssrc2)
				}
				gotFrameLoss = true
			}
		}
		if !gotFrameLoss {
			t.Fatalf("expected FrameLoss RTCP for damaged band %#x; stats %+v", ssrc2, st.Stats())
		}
	})
}

func TestStreamRCTLFeedbackLossAndQueueTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sec := testSecrets()
		d := &pipeDialer{t: t, far: map[int]net.Conn{}, reads: make(chan pipeDatagram, 256)}
		s, err := Listen(StreamConfig{
			Local: net.IPv4(127, 0, 0, 1), Peer: net.IPv4(127, 0, 0, 2),
			AudioPort: 5004, VideoPort: 5006, Secrets: sec, Dialer: d,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		keys := newSessionKeys(&sec.Video.Down, 0)
		video := d.far[5006]
		sendPkt := func(seq uint16, ts uint32, nal []byte) {
			b := []byte{0x80, 100 | 0x80, byte(seq >> 8), byte(seq),
				byte(ts >> 24), byte(ts >> 16), byte(ts >> 8), byte(ts),
				0xca, 0xfe, 0, 1}
			if _, err := video.Write(protectRTP(keys, 0, append(b, nal...))); err != nil {
				t.Fatal(err)
			}
		}

		auth := NewSRTCPReceiver(&sec.Video.Up)
		srtcpKeys := newSessionKeys(&sec.Video.Up, 3)
		drainRCTL := func() [][2]uint16 {
			var out [][2]uint16 // [0]=queueTarget byte 13, [1]=word28 (loss<<12|pkts)
			for len(d.reads) > 0 {
				dg := <-d.reads
				p := dg.data
				if len(p) < 4+TagLen || auth.Authenticate(p) != nil {
					continue
				}
				plain := append([]byte(nil), p[:len(p)-4-TagLen]...)
				idx := uint64(binary.BigEndian.Uint32(p[len(p)-4-TagLen:]) & 0x7fffffff)
				srtcpKeys.xor(binary.BigEndian.Uint32(plain[4:8]), idx, plain[8:])
				if len(plain) == 32 && plain[1] == 204 && string(plain[8:12]) == "RCTL" {
					out = append(out, [2]uint16{uint16(plain[13]), binary.BigEndian.Uint16(plain[28:30])})
				}
			}
			return out
		}

		// Sync stream, then create a gap (skip seq 2, send seq 3..5) so 3 packets
		// sit in reorder -> queueTarget should rise to 3 (60 ms).
		sendPkt(1, 1000, ap(hevcNAL(32, 1), hevcNAL(19, 1)))
		sendPkt(3, 4000, hevcNAL(1, 3))
		sendPkt(4, 4000, hevcNAL(1, 4))
		sendPkt(5, 4000, hevcNAL(1, 5))
		synctest.Wait()

		// First rate tick (50 ms): reorder depth = 3 -> queueTarget = 3, loss = 0.
		time.Sleep(rateInterval)
		synctest.Wait()
		rctls := drainRCTL()
		if len(rctls) == 0 {
			t.Fatal("expected RCTL on first rate tick")
		}
		last := rctls[len(rctls)-1]
		if last[0] != 3 || last[1]>>12 != 0 {
			t.Fatalf("after reorder depth 3: queueTarget=%d loss=%d, want 3 and 0", last[0], last[1]>>12)
		}

		// Second rate tick (100 ms): Expire() marks seq 2 as Missing=1 (1 of 5 packets -> nibble >= 1)
		// and drains 3..5 so reorder clears -> queueTarget decays smoothly from 3 -> 2.
		time.Sleep(rateInterval)
		synctest.Wait()
		rctls = drainRCTL()
		if len(rctls) == 0 {
			t.Fatal("expected RCTL on second rate tick")
		}
		last = rctls[len(rctls)-1]
		if last[0] != 2 || last[1]>>12 == 0 {
			t.Fatalf("after expiry: queueTarget=%d loss=%d, want queueTarget=2 and loss>0", last[0], last[1]>>12)
		}

		// Two clean rate ticks: queueTarget decays smoothly down to 0, loss returns to 0.
		time.Sleep(2 * rateInterval)
		synctest.Wait()
		rctls = drainRCTL()
		if len(rctls) < 2 {
			t.Fatalf("expected 2 RCTL reports during decay, got %d", len(rctls))
		}
		if rctls[0][0] != 1 || rctls[1][0] != 0 || rctls[1][1]>>12 != 0 {
			t.Fatalf("decay sequence = %+v, want queueTarget 1 -> 0 with loss=0", rctls)
		}
	})
}
