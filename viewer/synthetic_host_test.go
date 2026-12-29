// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"cmp"
	"context"
	"crypto/x509"
	"fmt"
	"image"
	"log/slog"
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
		Token: token, MaxFPS: 60, Caps: caps, Logger: slog.New(slog.NewTextHandler(os.Stdout, nil)),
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
		udp, key  bool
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
		got = append(got, arrival{now.Sub(start), time.Duration(now.UnixNano()) - time.Duration(f.PTSUs)*time.Microsecond, len(f.Data), targetNow(), s.compClient.Load().MediaUDP(), f.Keyframe(), f.PTSUs})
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
	// Pictures 0.1 s apart refine a still one; what counts is how late the next motion is.
	for _, a := range got {
		if a.key {
			t.Logf("keyframe at %d ms: %d kB, delay %d ms", a.at.Milliseconds(), a.bytes/1000, (a.delay - base).Milliseconds())
		}
	}
	var stills []string
	for i, still := 1, 0; i < len(got); i++ {
		if gap := got[i].pts - got[i-1].pts; gap > 60000 {
			stills = append(stills, fmt.Sprintf("%d kB/%d ms", got[i].bytes/1000, (got[i].delay-base).Milliseconds()))
			still++
			continue
		}
		if still >= 3 {
			t.Logf("motion after %d still pictures of %d kB: %d %d %d kB, delays %d %d %d ms", still, got[i-2].bytes/1000, got[i-1].bytes/1000, got[i].bytes/1000, got[min(i+1, len(got)-1)].bytes/1000, (got[i-1].delay - base).Milliseconds(), (got[i].delay - base).Milliseconds(), (got[min(i+1, len(got)-1)].delay - base).Milliseconds())
			t.Logf("its still pictures: %v", stills)
		}
		still, stills = 0, nil
	}
	// For a host that never pauses: every gap is one the user sees.
	var frozen, longest time.Duration
	all, bytes := []time.Duration{}, 0
	for i, a := range got {
		all = append(all, a.delay-base)
		bytes += a.bytes
		next := 20 * time.Second
		if i+1 < len(got) {
			next = got[i+1].at
		}
		if gap := next - a.at; gap > 200*time.Millisecond {
			frozen += gap
			longest = max(longest, gap)
		}
	}
	slices.Sort(all)
	span := (20*time.Second - got[0].at).Seconds()
	t.Logf("SUMMARY first %d ms, %.0f fps, frozen %d ms (longest %d), delay p50 %d p95 %d ms, %.0f kbit/s, target %d", got[0].at.Milliseconds(),
		float64(len(got))/span, frozen.Milliseconds(), longest.Milliseconds(), all[len(all)/2].Milliseconds(), all[len(all)*95/100].Milliseconds(), float64(bytes)*8/1000/span, got[len(got)-1].target)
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
