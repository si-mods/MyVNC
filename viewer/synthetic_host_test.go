package viewer

import (
	"cmp"
	"context"
	"crypto/x509"
	"image"
	"net"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

// slowConn reads at most kbps, with little buffered on this side, so the
// sender's TCP sees a slow link.
type slowConn struct {
	net.Conn
	kbps float64
	next time.Time
}

func (c *slowConn) Read(b []byte) (int, error) {
	if len(b) > 4096 {
		b = b[:4096]
	}
	time.Sleep(time.Until(c.next))
	n, err := c.Conn.Read(b)
	if now := time.Now(); c.next.Before(now) {
		c.next = now
	}
	c.next = c.next.Add(time.Duration(float64(n) * 8 / c.kbps * float64(time.Millisecond)))
	return n, err
}

// TestSyntheticHost measures a session with the Swift host's
// testServeSyntheticHost over a slow link. MYVNC_TEST_HOST is its address,
// MYVNC_TEST_KBPS the speed of the link; MYVNC_TEST_NO_FEEDBACK=1 keeps the
// client silent, as before 0.10.5, and MYVNC_TEST_TCP=1 refuses UDP. With MYVNC_TEST_TOKEN, a pairing code, it
// measures a real host.
func TestSyntheticHost(t *testing.T) {
	addr := os.Getenv("MYVNC_TEST_HOST")
	if addr == "" {
		t.Skip("set MYVNC_TEST_HOST to the address of the Swift test host")
	}
	token := cmp.Or(os.Getenv("MYVNC_TEST_TOKEN"), "synthetic")
	kbps, err := strconv.ParseFloat(os.Getenv("MYVNC_TEST_KBPS"), 64)
	if err != nil {
		t.Fatal(err)
	}
	prev := newVideoDecoder
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) { return nopDecoder{}, nil }
	t.Cleanup(func() { newVideoDecoder = prev })
	var caps companion.Caps // the default
	if os.Getenv("MYVNC_TEST_TCP") == "1" {
		caps = defaultCompanionCaps &^ companion.CapUDPMedia
	}
	s, err := ConnectCompanion(context.Background(), addr, companion.Options{
		Token: token, MaxFPS: 60, Caps: caps,
		VerifyCertificate: func([]*x509.Certificate, error) error { return nil },
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			_ = c.(*net.TCPConn).SetReadBuffer(32 << 10)
			return &slowConn{Conn: c, kbps: kbps}, nil
		},
	}, mf.Auto, func(fn func()) { fn() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.muted.Store(true)
	if os.Getenv("MYVNC_TEST_NO_FEEDBACK") == "1" {
		s.compRate = nil
	}
	type arrival struct {
		at, delay time.Duration
		bytes     int
		target    int // before this picture
		udp       bool
		pts       uint64
	}
	var got []arrival
	targetNow := func() int {
		if s.compRate == nil {
			return 0
		}
		return s.compRate.target
	}
	start := time.Now()
	s.onVideoForTest = func(f companion.VideoFrame) {
		now := time.Now()
		got = append(got, arrival{now.Sub(start), time.Duration(now.UnixNano()) - time.Duration(f.PTSUs)*time.Microsecond, len(f.Data), targetNow(), s.compClient.Load().MediaUDP(), f.PTSUs})
	}
	done := make(chan struct{})
	go func() { _ = s.Run(); close(done) }()
	time.Sleep(20 * time.Second)
	s.compAAC.mu.Lock()
	t.Logf("compressed sound: %v", s.compAAC.dec != nil)
	s.compAAC.mu.Unlock()
	s.compMu.Lock()
	t.Logf("sound: %v", s.compAudio != nil)
	s.compMu.Unlock()
	s.Close()
	<-done
	if len(got) == 0 {
		t.Fatal("no pictures")
	}
	t.Logf("first picture after %d ms, %d kB; first 5 by %d ms", got[0].at.Milliseconds(), got[0].bytes/1000, got[min(4, len(got)-1)].at.Milliseconds())
	t.Logf("last picture captured at %d ms", got[len(got)-1].pts/1000)
	base := slices.MinFunc(got, func(a, b arrival) int { return int(a.delay - b.delay) }).delay
	for sec := range 20 {
		var delays []time.Duration
		bytes, target, udp := 0, 0, 0
		for _, a := range got {
			if int(a.at.Seconds()) == sec {
				delays = append(delays, a.delay-base)
				bytes += a.bytes
				target = a.target
				if a.udp {
					udp++
				}
			}
		}
		if len(delays) == 0 {
			t.Logf("%2ds nothing", sec)
			continue
		}
		slices.Sort(delays)
		t.Logf("%2ds %3d pictures (%3d UDP) %6d kbit/s delay p50 %4d ms max %4d ms target %5d", sec, len(delays), udp, bytes*8/1000,
			delays[len(delays)/2].Milliseconds(), delays[len(delays)-1].Milliseconds(), target)
	}
}

// nopDecoder gives a small picture for each unit: without one, the pipe would
// ask for key pictures.
type nopDecoder struct{}

func (nopDecoder) Decode([]byte, int64) ([]mf.Frame, error) {
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, 16, 8))}}, nil
}
func (nopDecoder) DecodeHidden([]byte, int64) (int, error) { return 1, nil }
func (nopDecoder) Info() mf.Info                           { return mf.Info{} }
func (nopDecoder) Close()                                  {}
