// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"context"
	"crypto/x509"
	"net"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
)

// simLink is a host behind a link of kbps with a FIFO queue, sending 60
// pictures a second at the host's bitrate, which follows the target as the Mac
// host's BitrateController does.
type simLink struct {
	r       *companionRate
	kbps    float64
	path    time.Duration // one way
	host    float64       // kbit/s
	now     time.Time     // of capture
	free    time.Time     // when the link has sent what is queued
	delay   time.Duration // of the last picture
	arrived []func()
}

func newSimLink(kbps float64, path time.Duration, maxKbps int) *simLink {
	t := time.Unix(1_800_000_000, 0)
	return &simLink{r: newCompanionRate(maxKbps), kbps: kbps, path: path, host: compRateStart, now: t, free: t}
}

func (l *simLink) picture(bytes int) {
	if l.free.Before(l.now) {
		l.free = l.now
	}
	l.free = l.free.Add(time.Duration(float64(bytes) * 8 / l.kbps * float64(time.Millisecond)))
	at := l.free.Add(l.path)
	l.delay = at.Sub(l.now)
	// The Mac's clock started an hour ago.
	pts := time.Duration(l.now.UnixNano()) - time.Duration(time.Unix(1_800_000_000, 0).UnixNano()) + time.Hour
	if l.r.observe(at, pts, bytes) {
		l.host = min(l.host+min(max(l.host/10, 250), 2000), float64(l.r.target))
	}
}

func (l *simLink) run(d time.Duration, load float64) {
	const interval = time.Second / 60
	for end := l.now.Add(d); l.now.Before(end); l.now = l.now.Add(interval) {
		l.picture(int(l.host * load * 1000 / 8 / 60))
	}
}

func TestCompanionRateConverges(t *testing.T) {
	for _, kbps := range []float64{1500, 4000, 8000} {
		l := newSimLink(kbps, 40*time.Millisecond, 0)
		l.run(8*time.Second, 1)
		var worst time.Duration
		for range 20 {
			l.run(time.Second, 1)
			worst = max(worst, l.delay)
		}
		if worst > 300*time.Millisecond {
			t.Errorf("%v kbit/s: delay %v after convergence", kbps, worst)
		}
		if l.host < kbps*0.5 || l.host > kbps*1.3 {
			t.Errorf("%v kbit/s: bitrate %v", kbps, l.host)
		}
	}
}

// A cut shows only once the pictures queued before it have arrived. That long
// queue must not pass for a longer path.
func TestCompanionRateDrainsADeepQueue(t *testing.T) {
	l := newSimLink(4000, 5*time.Millisecond, 0)
	l.free = l.now.Add(5 * time.Second)
	l.r.observe(l.now, time.Hour, 1000) // the delay without a queue
	l.run(30*time.Second, 1)
	if l.delay > 300*time.Millisecond || l.host < 1500 {
		t.Errorf("delay %v at %v kbit/s", l.delay, l.host)
	}
}

// Large pictures at more than a second's distance fill the link; the gaps are
// no still screen.
func TestCompanionRateSeesSparseLatePictures(t *testing.T) {
	l := newSimLink(1500, 5*time.Millisecond, 0)
	l.picture(1000)
	for range 6 {
		l.now = l.now.Add(1500 * time.Millisecond)
		l.picture(250_000) // 1.33 s on the link
	}
	if l.r.target > 1500 || l.r.target < 500 {
		t.Errorf("target %d on a 1500 kbit/s link", l.r.target)
	}
}

func TestCompanionRateRisesAndFollowsTheLink(t *testing.T) {
	l := newSimLink(100_000, 5*time.Millisecond, 0)
	l.run(15*time.Second, 1)
	if l.host != compRateMax {
		t.Errorf("fast link: %v kbit/s, want %d", l.host, compRateMax)
	}
	l.kbps = 6000
	l.run(20*time.Second, 1)
	if l.host > 8000 || l.delay > 300*time.Millisecond {
		t.Errorf("after the link slowed: %v kbit/s, delay %v", l.host, l.delay)
	}
	l.kbps = 100_000
	l.run(40*time.Second, 1)
	if l.host < 30_000 {
		t.Errorf("after the link recovered: %v kbit/s", l.host)
	}
}

func TestCompanionRateStaysBelowTheMeasuredLink(t *testing.T) {
	l := newSimLink(5000, 20*time.Millisecond, 0)
	l.r.measured(5000)
	l.host = float64(l.r.target)
	if l.r.target != 3500 {
		t.Fatalf("starts at %d", l.r.target)
	}
	l.run(30*time.Second, 0.8) // the screen does not use all of it
	if l.r.target > 4500 || l.r.target < 4000 {
		t.Errorf("target %d on a link of 5000", l.r.target)
	}

	// The measurement was too low: what arrives proves it.
	l = newSimLink(100_000, 5*time.Millisecond, 0)
	l.r.measured(5000)
	l.host = float64(l.r.target)
	l.run(40*time.Second, 1)
	if l.r.target < 30_000 {
		t.Errorf("target %d on a fast link measured as 5000", l.r.target)
	}
}

// A way that loses the same share of anything is not made better by sending less.
func TestCompanionRateKeepsUpWithRandomLoss(t *testing.T) {
	l := newSimLink(100_000, 20*time.Millisecond, 0)
	l.r.loss = 100
	l.run(20*time.Second, 1)
	if l.r.target < 8000 {
		t.Errorf("target %d with 10%% random loss", l.r.target)
	}
}

// Datagrams that a full link drops end once less is sent.
func TestCompanionRateGivesWayToAFullLink(t *testing.T) {
	const kbps = 3000
	l := newSimLink(100_000, 20*time.Millisecond, 0)
	for range 60 {
		l.r.loss = int(max(0, l.host-kbps) / l.host * 1000)
		l.run(500*time.Millisecond, 1)
	}
	if l.host > kbps*1.2 || l.host < kbps*0.5 {
		t.Errorf("%v kbit/s on a link of %d", l.host, kbps)
	}
}

// Past the measured speed only after a while, and less often after each failure.
func TestCompanionRateSeldomTriesPastTheMeasuredLink(t *testing.T) {
	l := newSimLink(2000, 20*time.Millisecond, 0)
	l.r.measured(2000)
	l.host = float64(l.r.target)
	l.run(9*time.Second, 1)
	if l.r.target > 1800 {
		t.Errorf("target %d after 9 s on a link of 2000", l.r.target)
	}
	l.r.tries = 2
	l.r.quietFrom = l.now
	l.run(30*time.Second, 1)
	if l.r.target > 1800 {
		t.Errorf("target %d 30 s after two failed tries", l.r.target)
	}
}

// arrive records pictures of n bytes, one each 50 ms for d, all delayed by queued.
func arrive(r *companionRate, now time.Time, d, queued time.Duration, n int) time.Time {
	for end := now.Add(d); now.Before(end); now = now.Add(50 * time.Millisecond) {
		r.observe(now, time.Duration(now.UnixNano())-queued, n)
	}
	return now
}

func TestCompanionRateKeepsWhatTheLinkCarries(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)

	// 1500 kbit/s arrive for a target of 1000: the queue is the Mac's own.
	r := newCompanionRate(1000)
	now := arrive(r, start, time.Second, 0, 1000)
	arrive(r, now, 5*time.Second, 120*time.Millisecond, 9375)
	if r.target != 1000 {
		t.Errorf("target %d while more than it arrives", r.target)
	}

	// A long queue on a link of 1000: go below it, not far below.
	r = newCompanionRate(2000)
	now = arrive(r, start, time.Second, 0, 1000)
	arrive(r, now, 1100*time.Millisecond, 1500*time.Millisecond, 6250)
	if r.target < 600 || r.target >= 1000 {
		t.Errorf("target %d on a link of 1000", r.target)
	}
}

func TestCompanionRateHoldsWithoutDemand(t *testing.T) {
	l := newSimLink(100_000, 5*time.Millisecond, 0)
	l.run(20*time.Second, 0.1)
	if l.r.target != compRateStart {
		t.Errorf("target %d without demand, want %d", l.r.target, compRateStart)
	}
	// Pictures seconds apart, one of them large.
	for range 5 {
		l.now = l.now.Add(3 * time.Second)
		l.picture(400_000)
	}
	if l.r.target != compRateStart {
		t.Errorf("target %d after sparse pictures, want %d", l.r.target, compRateStart)
	}
}

func TestCompanionRateIgnoresALargePicture(t *testing.T) {
	l := newSimLink(30_000, 5*time.Millisecond, 12000)
	for range 10 {
		l.picture(500_000) // 133 ms on the link, then the queue drains
		l.run(2*time.Second, 0.9)
	}
	if l.r.target != 12000 {
		t.Errorf("target %d after key pictures, want 12000", l.r.target)
	}
}

func TestCompanionRateSurvivesALongerPath(t *testing.T) {
	l := newSimLink(100_000, 5*time.Millisecond, 0)
	l.run(10*time.Second, 1)
	l.path = 200 * time.Millisecond // a roam to another network
	l.run(30*time.Second, 1)
	if l.host < 20_000 {
		t.Errorf("%v kbit/s after the path got longer", l.host)
	}
}

// The Mac's encoder takes three more pictures of time once it runs for a while.
func TestCompanionRateIgnoresASteadyEncoderDelay(t *testing.T) {
	l := newSimLink(100_000, 5*time.Millisecond, 0)
	l.run(3*time.Second, 1)
	l.path += 50 * time.Millisecond
	l.run(15*time.Second, 1)
	if l.r.target != compRateMax {
		t.Errorf("target %d, want %d", l.r.target, compRateMax)
	}
}

func TestCompanionRateLimit(t *testing.T) {
	l := newSimLink(100_000, 5*time.Millisecond, 8000)
	if l.r.target != 8000 {
		t.Errorf("start %d, want the limit", l.r.target)
	}
	l.run(10*time.Second, 1)
	if l.r.target != 8000 {
		t.Errorf("target %d, want the limit", l.r.target)
	}
}

// The session reports a target to the host, limited by the user's setting and
// by the decoder.
func TestCompanionSendsFeedback(t *testing.T) {
	cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := &recordingCompanionServer{connCh: make(chan *companion.ServerConn, 1)}
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig: companion.ServerTLSConfig(cert),
		Token:     "tok",
		Welcome:   companion.Welcome{Caps: companion.CapH264, PixelW: 100, PixelH: 50, RefreshHz: 60},
		Handler:   h,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
	s, err := ConnectCompanion(context.Background(), ln.Addr().String(), companion.Options{
		Token: "tok", MaxFPS: 60, MaxKbps: 9000,
		VerifyCertificate: func([]*x509.Certificate, error) error { return nil },
	}, mf.Auto, func(fn func()) { fn() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// This test's goroutine stands in for Run's.
	start := time.Now()
	send := func(from, to int) {
		for i := from; i < to; i++ {
			at := time.Duration(i) * 20 * time.Millisecond
			s.companionFeedback(start.Add(at), companion.VideoFrame{PTSUs: uint64((time.Hour + at).Microseconds()), Data: []byte{1}})
		}
	}
	got := func(i int) companion.Feedback {
		waitFor(t, "feedback", func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.feedback) > i
		})
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.feedback[i]
	}
	send(0, 26)
	if fb := got(0); fb != (companion.Feedback{TargetBitrateKbps: 9000, MaxFPS: 60}) {
		t.Errorf("feedback = %+v", fb)
	}
	s.n.mediaCapKbps.Store(2000)
	send(26, 51)
	if fb := got(1); fb.TargetBitrateKbps != 2000 {
		t.Errorf("feedback with a decode limit = %+v", fb)
	}
}
