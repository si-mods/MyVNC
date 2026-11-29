package viewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/fakerfb"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb"
)

// stalledSession is a session over a net.Pipe whose server does the
// handshake and then never reads again, as a stalled network.
func stalledSession(t *testing.T) *Session {
	t.Helper()
	cc, sc := net.Pipe()
	t.Cleanup(func() { cc.Close(); sc.Close() })
	go func() {
		read := func(n int) []byte {
			b := make([]byte, n)
			io.ReadFull(sc, b)
			return b
		}
		sc.Write([]byte("RFB 003.008\n"))
		read(12)
		sc.Write([]byte{1, 1}) // None
		read(1)
		sc.Write([]byte{0, 0, 0, 0})
		read(1) // ClientInit
		var b bytes.Buffer
		binary.Write(&b, binary.BigEndian, []uint16{64, 64})
		b.Write([]byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
		binary.Write(&b, binary.BigEndian, uint32(0))
		sc.Write(b.Bytes())
		read(20) // SetPixelFormat
		hdr := read(4)
		read(4 * int(binary.BigEndian.Uint16(hdr[2:])))
		read(10) // FramebufferUpdateRequest
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := connect(rfb.Options{}, mf.Software, func(func()) {}, func(opt rfb.Options, h rfb.Handler) (*rfb.Client, error) {
		return rfb.NewClient(ctx, cc, "pipe", opt, h)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func (s *Session) queued() []input {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []input
	for _, in := range s.queue {
		if in.ptr {
			out = append(out, in)
		}
	}
	return out
}

func TestPointerCoalescing(t *testing.T) {
	s := stalledSession(t)
	s.Key(0x1e, 'a', true) // the writer blocks sending it
	for i := range 10000 {
		s.Pointer(0, i%64, i%32)
	}
	if q := s.queued(); len(q) != 1 || q[0].x != 9999%64 || q[0].y != 9999%32 {
		t.Fatalf("10000 moves queued as %+v", q)
	}
	// Press, drag, release: the press and release stay where they were.
	s.Pointer(1, 5, 6)
	for i := range 100 {
		s.Pointer(1, i, i)
	}
	s.Pointer(0, 40, 41)
	want := []input{
		{ptr: true, move: true, mask: 0, x: 9999 % 64, y: 9999 % 32},
		{ptr: true, mask: 1, x: 5, y: 6},
		{ptr: true, move: true, mask: 1, x: 99, y: 99},
		{ptr: true, mask: 0, x: 40, y: 41},
	}
	q := s.queued()
	if len(q) != len(want) {
		t.Fatalf("queued %+v", q)
	}
	for i := range want {
		if q[i].ptr != want[i].ptr || q[i].move != want[i].move || q[i].mask != want[i].mask ||
			q[i].x != want[i].x || q[i].y != want[i].y {
			t.Errorf("event %d is %+v, want %+v", i, q[i], want[i])
		}
	}
}

func TestQueueLimit(t *testing.T) {
	s := stalledSession(t)
	for i := range maxQueue + 10 {
		s.Pointer(uint16(i%2), 1, 1) // every one changes the mask
	}
	s.mu.Lock()
	n, err := len(s.queue), s.err
	s.mu.Unlock()
	if n > maxQueue || !errors.Is(err, ErrStalled) {
		t.Errorf("queue %d, err %v", n, err)
	}
}

func TestDotCursor(t *testing.T) {
	var posted []func()
	s := &Session{post: func(f func()) { posted = append(posted, f) }}
	s.Cursor(image.NewRGBA(image.Rect(0, 0, 4, 4)), image.Point{})
	for _, f := range posted {
		f()
	}
	if s.CursorImage == nil || s.Hotspot.X != 2 || s.Hotspot.Y != 2 {
		t.Fatalf("cursor %v hotspot %v", s.CursorImage, s.Hotspot)
	}
	if w, h := s.CursorImage.Size(); w != 5 || h != 5 {
		t.Errorf("dot %dx%d", w, h)
	}
}

func TestPlace(t *testing.T) {
	// Fit is Fit.
	if f := Place("Fit", 100, 2, 400, 400, 200, 100); f != Fit(400, 400, 200, 100) {
		t.Errorf("fit %+v", f)
	}
	for _, tc := range []struct {
		scaling string
		zoom    int
		scale   float32
		want    ui.Rect
		// a point of the box and the pixel under it
		x, y   float32
		fx, fy int
	}{
		{"1:1", 100, 1, ui.Rect{W: 200, H: 100}, 150, 50, 150, 50},
		{"1:1", 100, 2, ui.Rect{W: 100, H: 50}, 50, 25, 100, 50}, // a pixel per device pixel
		{"Zoom", 50, 1, ui.Rect{W: 100, H: 50}, 50, 25, 100, 50},
		{"Zoom", 200, 1, ui.Rect{W: 400, H: 200}, 399, 1, 199, 0},
		{"Zoom", 150, 1.5, ui.Rect{W: 200, H: 100}, 10, 10, 10, 10},
		{"1:1", 100, 0, ui.Rect{W: 200, H: 100}, 300, 300, 199, 99}, // no scale yet; clamped
	} {
		f := Place(tc.scaling, tc.zoom, tc.scale, 50, 50, 200, 100)
		if f != tc.want {
			t.Errorf("%s %d%% ×%v: %+v, want %+v", tc.scaling, tc.zoom, tc.scale, f, tc.want)
			continue
		}
		if x, y := ToFramebuffer(tc.x, tc.y, f, 200, 100); x != tc.fx || y != tc.fy {
			t.Errorf("%s %d%%: (%v,%v) -> (%d,%d), want (%d,%d)", tc.scaling, tc.zoom, tc.x, tc.y, x, y, tc.fx, tc.fy)
		}
	}
}

func TestReconnectDelay(t *testing.T) {
	var got []time.Duration
	for n := 0; ; n++ {
		d, ok := ReconnectDelay(n)
		if !ok {
			break
		}
		got = append(got, d)
	}
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	if len(got) != len(want) {
		t.Fatalf("delays %v", got)
	}
	for i := range want {
		if got[i] != want[i]*time.Second {
			t.Errorf("attempt %d waits %v", i, got[i])
		}
	}
}

func TestSecurityLevel(t *testing.T) {
	for _, tc := range []struct {
		t         uint32
		encrypted bool
		want      string
	}{
		{rfb.SecTypeNone, false, LevelUnencrypted},
		{rfb.SecTypeVncAuth, false, LevelUnencrypted},
		{rfb.SecTypeDH, false, LevelUnencrypted},
		{rfb.SecTypeDH, true, LevelEncrypted},
		{rfb.SecTypeRA256, true, LevelSecure},
		{rfb.SecTypeX509Plain, true, LevelSecure},
	} {
		if got := SecurityLevel(tc.t, tc.encrypted); got != tc.want {
			t.Errorf("%s encrypted %v: %q", SecTypeName(tc.t), tc.encrypted, got)
		}
	}
	for _, weak := range []uint32{rfb.SecTypeNone, rfb.SecTypeVncAuth, rfb.SecTypePlain} {
		for _, s := range SecTypesSecure {
			if s == weak {
				t.Errorf("SecTypesSecure has %s", SecTypeName(weak))
			}
		}
	}
	if !PasswordUnprotected(rfb.SecTypeVncAuth) || !PasswordUnprotected(rfb.SecTypePlain) ||
		PasswordUnprotected(rfb.SecTypeX509Plain) || PasswordUnprotected(rfb.SecTypeRA256) {
		t.Error("PasswordUnprotected")
	}
}

// A server faster than the UI: the read loop hands the UI one frame at a
// time (UpdateDone waits for the one before to be taken up), so that no
// more than one waits, and every frame shown is a complete one, the
// newest, with the rectangles of the updates it replaced.
func TestFastProducerBoundedQueue(t *testing.T) {
	const w, h, frames = 64, 48, 400
	msgs, err := fakerfb.Frames(1, 1, fakerfb.Raw) // never read
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go fakerfb.Serve(l, w, h, msgs)

	type frame struct {
		show func()
		n    int
	}
	var (
		cur      atomic.Int32 // the frame being produced
		inFlight atomic.Int32 // posted, not yet taken up by the UI
		maxSeen  atomic.Int32
		posted   = make(chan frame, frames)
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Connect(ctx, l.Addr().String(), rfb.Options{}, mf.Auto, func(f func()) {
		if n := inFlight.Add(1); n > maxSeen.Load() {
			maxSeen.Store(n)
		}
		posted <- frame{f, int(cur.Load())}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Frame k paints three squares, so that what a frame changes is
	// several rectangles, and what it leaves is what earlier ones made.
	fb := s.client.Load().Framebuffer()
	want := make([]*image.RGBA, frames)
	squares := func(k int) [3]image.Rectangle {
		var r [3]image.Rectangle
		for i := range r {
			x, y := (k*7+i*19)%(w-8), (k*5+i*11)%(h-8)
			r[i] = image.Rect(x, y, x+8, y+8)
		}
		return r
	}
	{ // the expected screens, made on the side
		ref := image.NewRGBA(fb.Rect)
		copy(ref.Pix, fb.Pix)
		for k := range frames {
			for i, r := range squares(k) {
				paint(ref, r, byte(1+(k*3+i)%250))
			}
			want[k] = image.NewRGBA(ref.Rect)
			copy(want[k].Pix, ref.Pix)
		}
	}
	go func() {
		for k := range frames {
			cur.Store(int32(k))
			for i, r := range squares(k) {
				paint(fb, r, byte(1+(k*3+i)%250))
				s.Updated(r)
			}
			s.UpdateDone() // waits while the UI holds the last frame
		}
	}()

	last := -1
	for got := 0; got < frames; {
		select {
		case f := <-posted:
			if k := inFlight.Load(); k != 1 {
				t.Fatalf("%d frames wait for the UI", k)
			}
			if got%7 == 0 {
				time.Sleep(time.Millisecond) // a UI slower than the server
			}
			inFlight.Add(-1) // before show: it frees the next
			f.show()
			got++
			if f.n <= last {
				t.Fatalf("frame %d shown after %d", f.n, last)
			}
			last = f.n
			if !bytes.Equal(s.Shown.Pix, want[f.n].Pix) {
				t.Fatalf("frame %d shown incomplete: the rectangles of earlier updates are lost", f.n)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("stuck after %d frames", got)
		}
	}
	if maxSeen.Load() != 1 {
		t.Errorf("up to %d frames waited at once", maxSeen.Load())
	}
}

func paint(img *image.RGBA, r image.Rectangle, v byte) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			o := img.PixOffset(x, y)
			copy(img.Pix[o:o+4], []byte{v, v, v, 255})
		}
	}
}

func TestConnectFailureClosesHPAudio(t *testing.T) {
	var captured *Session
	dialErr := errors.New("dial failed")
	_, err := connect(rfb.Options{
		HighPerformance: &rfb.HighPerformance{},
	}, mf.Software, func(func()) {}, func(opt rfb.Options, h rfb.Handler) (*rfb.Client, error) {
		captured = h.(*Session)
		return nil, dialErr
	})
	if !errors.Is(err, dialErr) {
		t.Fatalf("connect err = %v, want %v", err, dialErr)
	}
	if captured == nil || captured.video == nil || captured.hpAudio == nil {
		t.Fatal("expected video and hpAudio to be initialized before dial")
	}
	select {
	case <-captured.video.done:
	default:
		t.Error("videoPipe not closed on dial failure")
	}
	select {
	case <-captured.hpAudio.closed:
	default:
		t.Error("hpAudio not closed on dial failure")
	}
}

func TestSessionNilClientSafe(t *testing.T) {
	var s Session
	if s.HighPerformance() {
		t.Error("HighPerformance() = true on nil client")
	}
	if s.SecurityType() != 0 {
		t.Error("SecurityType() != 0 on nil client")
	}
	if s.AppleWheelAvailable() {
		t.Error("AppleWheelAvailable() = true on nil client")
	}
	if s.DisplayConfigurationAvailable() {
		t.Error("DisplayConfigurationAvailable() = true on nil client")
	}
	if s.FileCopyAvailable() {
		t.Error("FileCopyAvailable() = true on nil client")
	}
	if s.mediaStream() != nil {
		t.Error("mediaStream() != nil on nil client")
	}
	_ = s.Stats()
	_ = s.Link()
}

func TestCursorHeadlessSkipsBitmap(t *testing.T) {
	s := &Session{
		OnFrame: func(*image.RGBA, []image.Rectangle) {},
		post: func(func()) {
			t.Fatal("post must not be called in headless mode")
		},
	}
	s.Cursor(image.NewRGBA(image.Rect(0, 0, 4, 4)), image.Point{})
	if s.CursorImage != nil {
		t.Fatal("CursorImage should remain nil in headless mode")
	}
}
