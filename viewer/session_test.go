// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/fakerfb"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/ard/media"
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

func TestStickyFBStaleClearedOnFirstPartial(t *testing.T) {
	const w, h = 64, 48
	msgs, err := fakerfb.Frames(1, 1, fakerfb.Raw)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go fakerfb.Serve(l, w, h, msgs)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Connect(ctx, l.Addr().String(), rfb.Options{}, mf.Auto, func(f func()) { f() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := s.client.Load()
	full := c.Framebuffer().Rect
	ref := image.NewRGBA(full)

	// 1. Full-cover update swaps framebuffers and leaves fbStale = true.
	fb := c.Framebuffer()
	paint(fb, full, 10)
	paint(fb, image.Rect(8, 8, 24, 24), 42)
	copy(ref.Pix, fb.Pix)
	s.Updated(full)
	s.UpdateDone()
	if !s.fbStale || s.fbSource == nil {
		t.Fatalf("after full-cover: fbStale=%v fbSource=%v, want true/non-nil", s.fbStale, s.fbSource)
	}
	if !bytes.Equal(s.Shown.Pix, ref.Pix) {
		t.Fatal("full-cover frame pixels mismatch")
	}

	// 2. Partial 1 syncs c.fb once and clears fbStale.
	fb = c.Framebuffer()
	r1 := image.Rect(0, 0, 16, 16)
	paint(fb, r1, 100)
	paint(ref, r1, 100)
	s.Updated(r1)
	s.UpdateDone()
	if s.fbStale || s.fbSource != nil {
		t.Fatalf("after partial 1: fbStale=%v fbSource=%v, want false/nil", s.fbStale, s.fbSource)
	}
	if !bytes.Equal(s.Shown.Pix, ref.Pix) {
		t.Fatal("partial 1 Shown pixels mismatch")
	}
	if !bytes.Equal(c.Framebuffer().Pix, ref.Pix) {
		t.Fatal("partial 1 did not sync c.Framebuffer()")
	}

	// 3. Partial 2 (overlapping r1) uses the fast dirty-rect path.
	fb = c.Framebuffer()
	r2 := image.Rect(8, 8, 32, 28)
	paint(fb, r2, 150)
	paint(ref, r2, 150)
	s.Updated(r2)
	s.UpdateDone()
	if s.fbStale {
		t.Fatal("fbStale became true on partial 2")
	}
	if !bytes.Equal(s.Shown.Pix, ref.Pix) {
		t.Fatal("partial 2 Shown pixels mismatch")
	}

	// 4. Partial 3 keeps both double buffers exact.
	fb = c.Framebuffer()
	r3 := image.Rect(40, 20, 60, 44)
	paint(fb, r3, 210)
	paint(ref, r3, 210)
	s.Updated(r3)
	s.UpdateDone()
	if s.fbStale {
		t.Fatal("fbStale became true on partial 3")
	}
	if !bytes.Equal(s.Shown.Pix, ref.Pix) {
		t.Fatal("partial 3 Shown pixels mismatch")
	}
}

func makeTestNV12(w, h int, yVal, uVal, vVal byte, bt709, full bool) *mf.NV12 {
	uvW := (w + 1) &^ 1
	ch := (h + 1) / 2
	y := make([]byte, w*h)
	for i := range y {
		y[i] = yVal
	}
	uv := make([]byte, uvW*ch)
	for i := 0; i < len(uv); i += 2 {
		uv[i], uv[i+1] = uVal, vVal
	}
	return &mf.NV12{
		Width: w, Height: h,
		YStride: w, UVStride: uvW,
		Y: y, UV: uv,
		BT709: bt709, FullRange: full,
	}
}

func TestShowMediaYUVAndSnapshot(t *testing.T) {
	s := &Session{
		post: func(f func()) { f() },
		free: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	// Empty free token -> returns false without presenting.
	nv := makeTestNV12(16, 8, 200, 128, 128, true, true)
	if s.ShowMediaYUV(nv, "HEVC 4:2:0 16×8", mf.Info{Output: "NV12"}) {
		t.Fatal("ShowMediaYUV succeeded with busy free channel")
	}
	s.free <- struct{}{}

	if !s.ShowMediaYUV(nv, "HEVC 4:2:0 16×8", mf.Info{Output: "NV12"}) {
		t.Fatal("ShowMediaYUV failed with free token available")
	}
	if s.Screen == nil {
		t.Fatal("Screen is nil after ShowMediaYUV")
	}
	if bw, bh := s.Screen.Size(); bw != 16 || bh != 8 {
		t.Fatalf("Screen size = %dx%d, want 16x8", bw, bh)
	}
	if s.Presented != 1 || s.Shown != nil || s.lastMediaNV12 != nv || s.videoOn {
		t.Fatalf("unexpected state after ShowMediaYUV: Presented=%d Shown=%v lastMediaNV12=%v videoOn=%v",
			s.Presented, s.Shown != nil, s.lastMediaNV12 == nv, s.videoOn)
	}
	snap := s.Snapshot()
	if snap == nil || snap.Rect != image.Rect(0, 0, 16, 8) {
		t.Fatalf("Snapshot = %v, want 16x8", snap)
	}
	if px := snap.RGBAAt(0, 0); px.R < 190 || px.G < 190 || px.B < 190 || px.A != 255 {
		t.Fatalf("Snapshot pixel = %v, want neutral near-white", px)
	}
}

func TestSetFramePoster(t *testing.T) {
	var postCalls, frameCalls, stateCalls int
	s := &Session{
		post: func(f func()) { postCalls++; f() },
		free: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	s.free <- struct{}{}
	s.SetFramePoster(
		func(f func()) { frameCalls++; f() },
		func() { stateCalls++ },
	)

	// First ShowMedia changes dimensions (0x0 -> 16x8) and Media -> triggers stateCalls.
	img16 := image.NewRGBA(image.Rect(0, 0, 16, 8))
	info := mf.Info{Output: "AYUV", Outputs: []string{"AYUV"}}
	s.ShowMedia(img16, "HEVC 4:4:4 16×8", info)
	if postCalls != 0 || frameCalls != 1 || stateCalls != 1 {
		t.Fatalf("after frame 1: post=%d frame=%d state=%d, want 0/1/1", postCalls, frameCalls, stateCalls)
	}

	// Second ShowMedia at same size/mode/decoder only repaints canvas -> no stateCalls.
	s.ShowMedia(img16, "HEVC 4:4:4 16×8", info)
	if postCalls != 0 || frameCalls != 2 || stateCalls != 1 {
		t.Fatalf("after frame 2: post=%d frame=%d state=%d, want 0/2/1", postCalls, frameCalls, stateCalls)
	}

	// ShowMediaYUV with new size/mode/decoder triggers stateCalls.
	nv := makeTestNV12(32, 16, 128, 128, 128, true, false)
	s.ShowMediaYUV(nv, "HEVC 4:2:0 32×16", mf.Info{Output: "NV12"})
	if postCalls != 0 || frameCalls != 3 || stateCalls != 2 {
		t.Fatalf("after YUV frame: post=%d frame=%d state=%d, want 0/3/2", postCalls, frameCalls, stateCalls)
	}

	// Non-frame events still go through s.post.
	s.Bell()
	if postCalls != 1 || frameCalls != 3 {
		t.Fatalf("after Bell: post=%d frame=%d, want 1/3", postCalls, frameCalls)
	}
}

func TestShowMediaBufferColorSpaceRetentionAndSnapshot(t *testing.T) {
	oldRel := releasePixelBuffer
	oldRead := readPixelBuffer
	oldUpd := updateVideo
	t.Cleanup(func() {
		releasePixelBuffer = oldRel
		readPixelBuffer = oldRead
		updateVideo = oldUpd
	})

	refs := map[uintptr]int{}
	releasePixelBuffer = func(ref uintptr) { refs[ref]-- }

	planesByRef := map[uintptr]mf.YUV420{}
	readPixelBuffer = func(buf mf.PixelBuffer, dst *mf.YUV420) error {
		p, ok := planesByRef[buf.Ref]
		if !ok {
			return mf.ErrNoPixelBuffer
		}
		*dst = p
		return nil
	}

	var updates []ui.VideoUpdate
	updateVideo = func(_ *ui.Bitmap, f *ui.VideoUpdate) {
		updates = append(updates, *f)
	}

	s := &Session{
		post: func(f func()) { f() },
		free: make(chan struct{}, 1),
		done: make(chan struct{}),
	}

	// Busy free token drops and releases incoming buffer immediately.
	refs[100] = 1
	s.ShowMediaBuffer(mf.PixelBuffer{Ref: 100, Width: 16, Height: 8}, "HEVC 4:2:0 16×8", mf.Info{Output: "420v"})
	if refs[100] != 0 {
		t.Fatalf("dropped buffer ref count = %d, want 0", refs[100])
	}
	s.free <- struct{}{}

	// First buffer: BT.601 full range -> UpdateVideo gets ui.BT601 / FullRange=true,
	// and ref stays retained as lastMediaBuf.
	refs[101] = 1
	s.ShowMediaBuffer(mf.PixelBuffer{Ref: 101, Width: 16, Height: 8, BT709: false, FullRange: true}, "HEVC 4:2:0 16×8", mf.Info{Output: "420f"})
	if len(updates) != 1 || updates[0].Matrix != ui.BT601 || !updates[0].FullRange || updates[0].Main.PixelBuffer != 101 {
		t.Fatalf("first UpdateVideo = %+v, want BT601 FullRange=true Ref=101", updates)
	}
	if refs[101] != 1 || s.lastMediaBuf.Ref != 101 {
		t.Fatalf("after first buffer: refs[101]=%d lastMediaBuf=%+v", refs[101], s.lastMediaBuf)
	}

	// Second buffer: BT.709 limited range -> releases 101 and retains 102.
	refs[102] = 1
	nv := makeTestNV12(16, 8, 200, 128, 128, true, false)
	cw, ch := (16+1)/2, (8+1)/2
	cb, cr := make([]byte, cw*ch), make([]byte, cw*ch)
	for i := range cb {
		cb[i], cr[i] = 128, 128
	}
	planesByRef[102] = mf.YUV420{Width: 16, Height: 8, Y: nv.Y, Cb: cb, Cr: cr, YStride: 16, CStride: cw}
	s.ShowMediaBuffer(mf.PixelBuffer{Ref: 102, Width: 16, Height: 8, BT709: true, FullRange: false}, "HEVC 4:2:0 16×8", mf.Info{Output: "420v"})
	if len(updates) != 2 || updates[1].Matrix != ui.BT709 || updates[1].FullRange || updates[1].Main.PixelBuffer != 102 {
		t.Fatalf("second UpdateVideo = %+v, want BT709 FullRange=false Ref=102", updates[1])
	}
	if refs[101] != 0 || refs[102] != 1 || s.lastMediaBuf.Ref != 102 {
		t.Fatalf("after second buffer: refs[101]=%d refs[102]=%d lastMediaBuf=%+v", refs[101], refs[102], s.lastMediaBuf)
	}

	// Snapshot reads planes from retained lastMediaBuf.
	snap := s.Snapshot()
	if snap == nil || snap.Rect != image.Rect(0, 0, 16, 8) {
		t.Fatalf("Snapshot from lastMediaBuf = %v, want 16x8", snap)
	}
	if px := snap.RGBAAt(0, 0); px.R < 200 || px.G < 200 || px.B < 200 || px.A != 255 {
		t.Fatalf("Snapshot pixel = %v, want near-white", px)
	}

	// SetRotation(90) converts lastMediaBuf to RGBA, presents rotated 8x16, and releases 102.
	s.SetRotation(90)
	if s.Shown == nil || s.Shown.Rect != image.Rect(0, 0, 8, 16) || refs[102] != 0 || s.lastMediaBuf.Ref != 0 {
		t.Fatalf("after SetRotation(90): Shown=%v refs[102]=%d lastMediaBuf=%+v", s.Shown, refs[102], s.lastMediaBuf)
	}
	s.SetRotation(0)

	// ShowMediaYUV releases lastMediaBuf.
	refs[103] = 1
	s.ShowMediaBuffer(mf.PixelBuffer{Ref: 103, Width: 16, Height: 8, BT709: true, FullRange: true}, "HEVC 4:2:0 16×8", mf.Info{Output: "420f"})
	if refs[103] != 1 {
		t.Fatalf("refs[103] = %d, want 1", refs[103])
	}
	if !s.ShowMediaYUV(nv, "HEVC 4:2:0 16×8", mf.Info{Output: "NV12"}) {
		t.Fatal("ShowMediaYUV failed")
	}
	if refs[103] != 0 || s.lastMediaBuf.Ref != 0 {
		t.Fatalf("ShowMediaYUV did not release lastMediaBuf: refs[103]=%d lastMediaBuf=%+v", refs[103], s.lastMediaBuf)
	}

	// ShowMedia (present) releases lastMediaBuf.
	refs[104] = 1
	s.ShowMediaBuffer(mf.PixelBuffer{Ref: 104, Width: 16, Height: 8, BT709: true}, "HEVC 4:2:0 16×8", mf.Info{Output: "420v"})
	s.ShowMedia(image.NewRGBA(image.Rect(0, 0, 16, 8)), "HEVC 4:4:4 16×8", mf.Info{Output: "AYUV"})
	if refs[104] != 0 || s.lastMediaBuf.Ref != 0 {
		t.Fatalf("ShowMedia did not release lastMediaBuf: refs[104]=%d lastMediaBuf=%+v", refs[104], s.lastMediaBuf)
	}

	// ReleaseVideo releases lastMediaBuf, and subsequent ShowMediaBuffer releases immediately.
	refs[105] = 1
	s.ShowMediaBuffer(mf.PixelBuffer{Ref: 105, Width: 16, Height: 8, BT709: true}, "HEVC 4:2:0 16×8", mf.Info{Output: "420v"})
	if refs[105] != 1 || s.lastMediaBuf.Ref != 105 {
		t.Fatalf("before ReleaseVideo: refs[105]=%d lastMediaBuf=%+v", refs[105], s.lastMediaBuf)
	}
	s.ReleaseVideo()
	if refs[105] != 0 || s.lastMediaBuf.Ref != 0 {
		t.Fatalf("after ReleaseVideo: refs[105]=%d lastMediaBuf=%+v", refs[105], s.lastMediaBuf)
	}
	refs[106] = 1
	s.ShowMediaBuffer(mf.PixelBuffer{Ref: 106, Width: 16, Height: 8, BT709: true}, "HEVC 4:2:0 16×8", mf.Info{Output: "420v"})
	if refs[106] != 0 || s.lastMediaBuf.Ref != 0 {
		t.Fatalf("after post-ReleaseVideo ShowMediaBuffer: refs[106]=%d lastMediaBuf=%+v", refs[106], s.lastMediaBuf)
	}
}

func makeSplitNV12(w, h int) *mf.NV12 {
	uvW := (w + 1) &^ 1
	ch := (h + 1) / 2
	y := make([]byte, w*h)
	for row := range h {
		for col := range w {
			if col < w/2 {
				y[row*w+col] = 220 // bright left half
			} else {
				y[row*w+col] = 30 // dark right half
			}
		}
	}
	uv := make([]byte, uvW*ch)
	for i := range uv {
		uv[i] = 128
	}
	return &mf.NV12{
		Width: w, Height: h,
		YStride: w, UVStride: uvW,
		Y: y, UV: uv,
		BT709: true, FullRange: true,
	}
}

func TestShowMediaRotationOrderingRace(t *testing.T) {
	t.Run("ShowMediaBuffer", func(t *testing.T) {
		oldRel := releasePixelBuffer
		oldRead := readPixelBuffer
		oldUpd := updateVideo
		t.Cleanup(func() {
			releasePixelBuffer = oldRel
			readPixelBuffer = oldRead
			updateVideo = oldUpd
		})

		refs := map[uintptr]int{201: 1}
		releasePixelBuffer = func(ref uintptr) { refs[ref]-- }

		nv := makeSplitNV12(16, 8)
		cw, ch := (16+1)/2, (8+1)/2
		cb, cr := make([]byte, cw*ch), make([]byte, cw*ch)
		for i := range cb {
			cb[i], cr[i] = 128, 128
		}
		readPixelBuffer = func(buf mf.PixelBuffer, dst *mf.YUV420) error {
			*dst = mf.YUV420{Width: 16, Height: 8, Y: nv.Y, Cb: cb, Cr: cr, YStride: 16, CStride: cw}
			return nil
		}
		updateCalls := 0
		updateVideo = func(_ *ui.Bitmap, _ *ui.VideoUpdate) { updateCalls++ }

		var frameQueue []func()
		s := &Session{
			post: func(f func()) { f() },
			free: make(chan struct{}, 1),
			done: make(chan struct{}),
		}
		s.free <- struct{}{}
		s.SetFramePoster(func(f func()) { frameQueue = append(frameQueue, f) }, nil)

		// Enqueue ShowMediaBuffer while rotation == 0.
		s.ShowMediaBuffer(mf.PixelBuffer{Ref: 201, Width: 16, Height: 8, BT709: true, FullRange: true}, "HEVC 4:2:0 16×8", mf.Info{Output: "420f"})
		if len(frameQueue) != 1 {
			t.Fatalf("queued frame closures = %d, want 1", len(frameQueue))
		}

		// Rotate 90° clockwise BEFORE the queued UI closure executes.
		s.SetRotation(90)
		frameQueue[0]()

		if updateCalls != 0 {
			t.Fatalf("updateVideo called %d times while rotated, want 0", updateCalls)
		}
		if refs[201] != 0 || s.lastMediaBuf.Ref != 0 {
			t.Fatalf("pixel buffer not released: refs[201]=%d lastMediaBuf=%+v", refs[201], s.lastMediaBuf)
		}
		if s.w != 8 || s.h != 16 {
			t.Fatalf("session size = %dx%d, want 8x16", s.w, s.h)
		}
		if bw, bh := s.Screen.Size(); bw != 8 || bh != 16 {
			t.Fatalf("Screen size = %dx%d, want 8x16", bw, bh)
		}
		if s.Shown == nil || s.Shown.Rect != image.Rect(0, 0, 8, 16) {
			t.Fatalf("Shown = %v, want 8x16", s.Shown)
		}
		// 90° CW maps bright left half (x<8) to top half (y<8) and dark right half to bottom half.
		if top := s.Shown.RGBAAt(0, 0); top.R < 180 {
			t.Fatalf("rotated top pixel = %v, want bright", top)
		}
		if bot := s.Shown.RGBAAt(0, 15); bot.R > 60 {
			t.Fatalf("rotated bottom pixel = %v, want dark", bot)
		}
		select {
		case <-s.free:
		default:
			t.Fatal("free token was not returned")
		}

		// Rotating back to 0° uses s.lastSrc cleanly.
		s.SetRotation(0)
		if s.w != 16 || s.h != 8 || s.Shown.Rect != image.Rect(0, 0, 16, 8) {
			t.Fatalf("after unrotate: size=%dx%d Shown=%v, want 16x8", s.w, s.h, s.Shown)
		}
	})

	t.Run("ShowMediaYUV", func(t *testing.T) {
		var frameQueue []func()
		s := &Session{
			post: func(f func()) { f() },
			free: make(chan struct{}, 1),
			done: make(chan struct{}),
		}
		s.free <- struct{}{}
		s.SetFramePoster(func(f func()) { frameQueue = append(frameQueue, f) }, nil)

		nv := makeSplitNV12(16, 8)
		if !s.ShowMediaYUV(nv, "HEVC 4:2:0 16×8", mf.Info{Output: "NV12"}) {
			t.Fatal("ShowMediaYUV failed")
		}
		if len(frameQueue) != 1 {
			t.Fatalf("queued frame closures = %d, want 1", len(frameQueue))
		}

		// Rotate 90° clockwise BEFORE the queued UI closure executes.
		s.SetRotation(90)
		frameQueue[0]()

		if s.lastMediaNV12 != nil {
			t.Fatal("lastMediaNV12 should be cleared after rotated present")
		}
		if s.w != 8 || s.h != 16 {
			t.Fatalf("session size = %dx%d, want 8x16", s.w, s.h)
		}
		if bw, bh := s.Screen.Size(); bw != 8 || bh != 16 {
			t.Fatalf("Screen size = %dx%d, want 8x16", bw, bh)
		}
		if s.Shown == nil || s.Shown.Rect != image.Rect(0, 0, 8, 16) {
			t.Fatalf("Shown = %v, want 8x16", s.Shown)
		}
		if top := s.Shown.RGBAAt(0, 0); top.R < 180 {
			t.Fatalf("rotated top pixel = %v, want bright", top)
		}
		if bot := s.Shown.RGBAAt(0, 15); bot.R > 60 {
			t.Fatalf("rotated bottom pixel = %v, want dark", bot)
		}
		select {
		case <-s.free:
		default:
			t.Fatal("free token was not returned")
		}

		s.SetRotation(0)
		if s.w != 16 || s.h != 8 || s.Shown.Rect != image.Rect(0, 0, 16, 8) {
			t.Fatalf("after unrotate: size=%dx%d Shown=%v, want 16x8", s.w, s.h, s.Shown)
		}
	})
}

func TestSessionPreferH264Wiring(t *testing.T) {
	// Mock connect dial via a minimal VNC server; check whether
	// videoPipe.preferH264 is wired only for Auto codec + non-Software decode.
	newConn := func(codecs []media.Codec, mode mf.Mode) *Session {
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
			sc.Write([]byte{1, 1})
			read(1)
			sc.Write([]byte{0, 0, 0, 0})
			read(1)
			var b bytes.Buffer
			binary.Write(&b, binary.BigEndian, []uint16{64, 64})
			b.Write([]byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
			binary.Write(&b, binary.BigEndian, uint32(0))
			sc.Write(b.Bytes())
			read(20)
			hdr := read(4)
			read(4 * int(binary.BigEndian.Uint16(hdr[2:])))
			read(10)
		}()
		hp := &rfb.HighPerformance{Offer: media.Params{Codecs: codecs}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := connect(rfb.Options{HighPerformance: hp}, mode, func(func()) {}, func(opt rfb.Options, h rfb.Handler) (*rfb.Client, error) {
			return rfb.NewClient(ctx, cc, "pipe", opt, h)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}

	if s := newConn(nil, mf.Auto); s.video == nil || s.video.preferH264 == nil {
		t.Fatalf("Auto + mf.Auto should wire preferH264")
	}
	if s := newConn(nil, mf.Hardware); s.video == nil || s.video.preferH264 == nil {
		t.Fatalf("Auto + mf.Hardware should wire preferH264")
	}
	if s := newConn(nil, mf.Software); s.video == nil || s.video.preferH264 != nil {
		t.Fatalf("Auto + mf.Software must NOT wire preferH264")
	}
	if s := newConn([]media.Codec{media.HEVC}, mf.Auto); s.video == nil || s.video.preferH264 != nil {
		t.Fatalf("explicit HEVC must NOT wire preferH264")
	}
	if s := newConn([]media.Codec{media.H264}, mf.Auto); s.video == nil || s.video.preferH264 != nil {
		t.Fatalf("explicit H.264 must NOT wire preferH264")
	}
}

func makeTestAYUV(w, h int, v, u, y byte, bt709, full bool) *mf.AYUV {
	stride := 4 * w
	pix := make([]byte, stride*h)
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+1], pix[i+2], pix[i+3] = v, u, y, 0xff
	}
	return &mf.AYUV{Width: w, Height: h, Stride: stride, Pix: pix, BT709: bt709, FullRange: full}
}

func makeSplitAYUV(w, h int) *mf.AYUV {
	stride := 4 * w
	pix := make([]byte, stride*h)
	for row := range h {
		for col := range w {
			y := byte(30)
			if col < w/2 {
				y = 220
			}
			o := row*stride + 4*col
			pix[o], pix[o+1], pix[o+2], pix[o+3] = 128, 128, y, 0xff
		}
	}
	return &mf.AYUV{Width: w, Height: h, Stride: stride, Pix: pix, BT709: true, FullRange: true}
}

func TestUpdateDirtyPartialAndFallbacks(t *testing.T) {
	oldDirty := updateDirty
	oldUpdate := updateBitmap
	t.Cleanup(func() {
		updateDirty = oldDirty
		updateBitmap = oldUpdate
	})
	var dirtyCalls int
	var lastRects []image.Rectangle
	var fullCalls int
	updateDirty = func(b *ui.Bitmap, img *image.RGBA, rects []image.Rectangle) {
		dirtyCalls++
		lastRects = slices.Clone(rects)
		oldDirty(b, img, rects)
	}
	updateBitmap = func(b *ui.Bitmap, img image.Image) {
		fullCalls++
		oldUpdate(b, img)
	}

	const w, h = 64, 48
	msgs, err := fakerfb.Frames(1, 1, fakerfb.Raw)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go fakerfb.Serve(l, w, h, msgs)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Connect(ctx, l.Addr().String(), rfb.Options{}, mf.Auto, func(f func()) { f() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := s.client.Load()
	full := c.Framebuffer().Rect

	// 1. Initial full-cover creates s.Screen (no UpdateDirty).
	paint(c.Framebuffer(), full, 10)
	s.Updated(full)
	s.UpdateDone()
	if dirtyCalls != 0 || fullCalls != 0 {
		t.Fatalf("initial full-cover: dirty=%d full=%d, want 0/0", dirtyCalls, fullCalls)
	}

	// 2. Partial after full-cover (fbStale branch) calls UpdateDirty with r1.
	r1 := image.Rect(4, 4, 20, 20)
	paint(c.Framebuffer(), r1, 50)
	s.Updated(r1)
	s.UpdateDone()
	if dirtyCalls != 1 || fullCalls != 0 || !slices.Equal(lastRects, []image.Rectangle{r1}) {
		t.Fatalf("fbStale partial: dirty=%d full=%d rects=%v, want 1/0/[%v]", dirtyCalls, fullCalls, lastRects, r1)
	}

	// 3. Steady-state multi-rect partial calls UpdateDirty with r2, r3.
	r2, r3 := image.Rect(2, 2, 10, 12), image.Rect(30, 18, 52, 40)
	paint(c.Framebuffer(), r2, 90)
	paint(c.Framebuffer(), r3, 120)
	s.Updated(r2)
	s.Updated(r3)
	s.UpdateDone()
	if dirtyCalls != 2 || fullCalls != 0 || !slices.Equal(lastRects, []image.Rectangle{r2, r3}) {
		t.Fatalf("steady partial: dirty=%d full=%d rects=%v", dirtyCalls, fullCalls, lastRects)
	}

	// 4. Full-cover update falls back to full Update.
	paint(c.Framebuffer(), full, 140)
	s.Updated(full)
	s.UpdateDone()
	if dirtyCalls != 2 || fullCalls != 1 {
		t.Fatalf("full-cover swap: dirty=%d full=%d, want 2/1", dirtyCalls, fullCalls)
	}

	// 5. Rotated display falls back to full Update instead of UpdateDirty.
	s.SetRotation(90)
	r4 := image.Rect(0, 0, 8, 8)
	paint(c.Framebuffer(), r4, 160)
	s.Updated(r4)
	s.UpdateDone()
	if dirtyCalls != 2 {
		t.Fatalf("rotated partial unexpectedly called UpdateDirty (%d)", dirtyCalls)
	}
	s.SetRotation(0)
	fullBefore := fullCalls

	// 6. videoOn == true forces full Update instead of UpdateDirty.
	s.videoOn = true
	r5 := image.Rect(1, 1, 9, 9)
	paint(c.Framebuffer(), r5, 180)
	s.Updated(r5)
	s.UpdateDone()
	if dirtyCalls != 2 || fullCalls != fullBefore+1 {
		t.Fatalf("videoOn partial: dirty=%d full=%d, want 2/%d", dirtyCalls, fullCalls, fullBefore+1)
	}

	// 7. Resize forces full present (new Bitmap), not UpdateDirty.
	s.Resize(32, 24)
	r6 := image.Rect(0, 0, 32, 24)
	s.Updated(r6)
	s.UpdateDone()
	if dirtyCalls != 2 {
		t.Fatalf("resized update unexpectedly called UpdateDirty (%d)", dirtyCalls)
	}
}

func TestShowMediaAYUVSnapshotAndRotationRace(t *testing.T) {
	oldUpd := updateVideo
	t.Cleanup(func() { updateVideo = oldUpd })
	var updates []ui.VideoUpdate
	updateVideo = func(_ *ui.Bitmap, f *ui.VideoUpdate) {
		updates = append(updates, *f)
	}

	s := &Session{
		post: func(f func()) { f() },
		free: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	ay := makeTestAYUV(16, 8, 128, 128, 200, true, true)
	if s.ShowMediaAYUV(ay, "HEVC 4:4:4 16×8", mf.Info{Output: "AYUV"}) {
		t.Fatal("ShowMediaAYUV succeeded with busy free channel")
	}
	s.free <- struct{}{}
	if s.ShowMediaAYUV(&mf.AYUV{Width: 16, Height: 8, Stride: 16, Pix: make([]byte, 16*8)}, "HEVC 4:4:4 16×8", mf.Info{Output: "AYUV"}) {
		t.Fatal("ShowMediaAYUV accepted invalid stride")
	}
	if !s.ShowMediaAYUV(ay, "HEVC 4:4:4 16×8", mf.Info{Output: "AYUV"}) {
		t.Fatal("ShowMediaAYUV failed with free token")
	}
	if len(updates) != 1 || updates[0].Mode != ui.VideoAYUV444 || updates[0].Main.Planes == nil || updates[0].Main.Planes.Format != ui.AYUV || updates[0].Matrix != ui.BT709 || !updates[0].FullRange {
		t.Fatalf("unexpected AYUV VideoUpdate: %+v", updates)
	}
	if s.lastMediaAYUV != ay || s.lastMediaNV12 != nil || s.lastMediaShared.Handle != 0 || s.Shown != nil || s.videoOn {
		t.Fatalf("unexpected state after ShowMediaAYUV")
	}
	snap := s.Snapshot()
	if snap == nil || snap.Rect != image.Rect(0, 0, 16, 8) {
		t.Fatalf("Snapshot = %v, want 16x8", snap)
	}
	if px := snap.RGBAAt(0, 0); px.R < 190 || px.G < 190 || px.B < 190 || px.A != 255 {
		t.Fatalf("Snapshot pixel = %v, want near-white", px)
	}
	s.SetRotation(90)
	if s.Shown == nil || s.Shown.Rect != image.Rect(0, 0, 8, 16) || s.lastMediaAYUV != nil {
		t.Fatalf("SetRotation(90) on AYUV failed: Shown=%v lastMediaAYUV=%v", s.Shown, s.lastMediaAYUV)
	}

	// Rotation ordering race: enqueue while rotation==0, rotate before UI closure runs.
	var frameQueue []func()
	s2 := &Session{
		post: func(f func()) { f() },
		free: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	s2.free <- struct{}{}
	s2.SetFramePoster(func(f func()) { frameQueue = append(frameQueue, f) }, nil)
	updates = nil
	split := makeSplitAYUV(16, 8)
	if !s2.ShowMediaAYUV(split, "HEVC 4:4:4 16×8", mf.Info{Output: "AYUV"}) {
		t.Fatal("ShowMediaAYUV failed")
	}
	s2.SetRotation(90)
	frameQueue[0]()
	if len(updates) != 0 || s2.lastMediaAYUV != nil || s2.w != 8 || s2.h != 16 || s2.Shown == nil || s2.Shown.Rect != image.Rect(0, 0, 8, 16) {
		t.Fatalf("ShowMediaAYUV rotation race failed: updates=%d w=%d h=%d Shown=%v", len(updates), s2.w, s2.h, s2.Shown)
	}
	if top := s2.Shown.RGBAAt(0, 0); top.R < 180 {
		t.Fatalf("rotated top = %v, want bright", top)
	}
	if bot := s2.Shown.RGBAAt(0, 15); bot.R > 60 {
		t.Fatalf("rotated bottom = %v, want dark", bot)
	}
	select {
	case <-s2.free:
	default:
		t.Fatal("free token not returned")
	}
}

func TestShowMediaSharedAndRotationRace(t *testing.T) {
	oldUpd := updateVideo
	t.Cleanup(func() { updateVideo = oldUpd })
	var updates []ui.VideoUpdate
	updateVideo = func(_ *ui.Bitmap, f *ui.VideoUpdate) {
		updates = append(updates, *f)
	}

	var frameQueue []func()
	s := &Session{
		post: func(f func()) { f() },
		free: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	sfNV12 := mf.SharedFrame{Handle: 0x101, ID: (1 << 63) | 1, Width: 127, Height: 71, TexWidth: 128, TexHeight: 72, Format: "NV12", BT709: true, FullRange: false}
	if s.ShowMediaShared(sfNV12, "HEVC 4:2:0 127×71", mf.Info{Output: "NV12", GPU: "Test GPU"}) {
		t.Fatal("ShowMediaShared succeeded with busy free channel")
	}
	s.free <- struct{}{}
	if s.ShowMediaShared(mf.SharedFrame{}, "HEVC 4:2:0 16×8", mf.Info{}) {
		t.Fatal("ShowMediaShared accepted zero Handle")
	}
	if !s.ShowMediaShared(sfNV12, "HEVC 4:2:0 127×71", mf.Info{Output: "NV12", GPU: "Test GPU"}) {
		t.Fatal("ShowMediaShared NV12 failed")
	}
	if len(updates) != 1 || updates[0].Mode != ui.VideoYUV420 || updates[0].Width != 127 || updates[0].Height != 71 ||
		updates[0].Main.SharedHandle != sfNV12.Handle || updates[0].Main.SharedID != sfNV12.ID ||
		updates[0].Main.Width != 128 || updates[0].Main.Height != 72 || updates[0].Matrix != ui.BT709 || updates[0].FullRange {
		t.Fatalf("unexpected NV12 shared VideoUpdate: %+v", updates)
	}
	if s.Snapshot() != nil || s.lastMediaShared != sfNV12 || s.videoOn {
		t.Fatalf("unexpected state after NV12 ShowMediaShared")
	}

	sfAYUV := mf.SharedFrame{Handle: 0x202, ID: (1 << 63) | 2, Width: 32, Height: 16, Format: "AYUV", BT709: false, FullRange: true}
	if !s.ShowMediaShared(sfAYUV, "HEVC 4:4:4 32×16", mf.Info{Output: "AYUV", GPU: "Test GPU"}) {
		t.Fatal("ShowMediaShared AYUV failed")
	}
	if len(updates) != 2 || updates[1].Mode != ui.VideoAYUV444 || updates[1].Main.Width != 32 || updates[1].Main.Height != 16 ||
		updates[1].Matrix != ui.BT601 || !updates[1].FullRange {
		t.Fatalf("unexpected AYUV shared VideoUpdate: %+v", updates[1])
	}

	// Rotation ordering race: enqueue while rotation==0, rotate before UI closure runs.
	s.SetFramePoster(func(f func()) { frameQueue = append(frameQueue, f) }, nil)
	if !s.ShowMediaShared(sfNV12, "HEVC 4:2:0 127×71", mf.Info{Output: "NV12", GPU: "Test GPU"}) {
		t.Fatal("queued ShowMediaShared failed")
	}
	s.SetRotation(90)
	frameQueue[0]()
	if len(updates) != 2 {
		t.Fatalf("updateVideo called while rotated: %d", len(updates))
	}
	select {
	case <-s.free:
	default:
		t.Fatal("free token not returned on rotated ShowMediaShared")
	}

	// ReleaseVideo clears lastMediaShared and blocks subsequent updates.
	s.free <- struct{}{}
	s.ReleaseVideo()
	if s.lastMediaShared.Handle != 0 {
		t.Fatal("ReleaseVideo did not clear lastMediaShared")
	}
	s.SetRotation(0)
	s.SetFramePoster(nil, nil)
	if !s.ShowMediaShared(sfNV12, "HEVC 4:2:0 127×71", mf.Info{Output: "NV12", GPU: "Test GPU"}) {
		t.Fatal("post-ReleaseVideo ShowMediaShared returned false unexpectedly")
	}
	if len(updates) != 2 || s.lastMediaShared.Handle != 0 {
		t.Fatalf("post-ReleaseVideo ShowMediaShared mutated state: updates=%d shared=%+v", len(updates), s.lastMediaShared)
	}
}

func TestShowMediaFallbackForcesFullUpdate(t *testing.T) {
	oldDirty := updateDirty
	oldUpdate := updateBitmap
	t.Cleanup(func() {
		updateDirty = oldDirty
		updateBitmap = oldUpdate
	})
	var dirtyCalls, fullCalls int
	updateDirty = func(b *ui.Bitmap, img *image.RGBA, rects []image.Rectangle) {
		dirtyCalls++
		oldDirty(b, img, rects)
	}
	updateBitmap = func(b *ui.Bitmap, img image.Image) {
		fullCalls++
		oldUpdate(b, img)
	}

	const w, h = 64, 48
	msgs, err := fakerfb.Frames(1, 1, fakerfb.Raw)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go fakerfb.Serve(l, w, h, msgs)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := Connect(ctx, l.Addr().String(), rfb.Options{}, mf.Auto, func(f func()) { f() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := s.client.Load()
	full := c.Framebuffer().Rect

	// 1. Initial framebuffer frame sets fbShown = true.
	paint(c.Framebuffer(), full, 20)
	s.Updated(full)
	s.UpdateDone()
	if !s.fbShown {
		t.Fatal("expected fbShown=true after initial framebuffer update")
	}

	// 2. ShowMedia (RGBA) replaces Screen at the same dimensions and clears fbShown.
	mediaImg := image.NewRGBA(full)
	paint(mediaImg, full, 200)
	s.ShowMedia(mediaImg, "HEVC 4:4:4 64×48", mf.Info{Output: "AYUV"})
	if s.fbShown || s.Shown != mediaImg {
		t.Fatalf("after ShowMedia: fbShown=%v Shown==mediaImg=%v, want false/true", s.fbShown, s.Shown == mediaImg)
	}
	fullBefore := fullCalls

	// 3. mediaFallback -> partial framebuffer update must force a full Update, not UpdateDirty.
	s.mediaFallback(errors.New("fallback"))
	if s.fbShown {
		t.Fatal("expected fbShown=false after mediaFallback")
	}
	r := image.Rect(4, 4, 16, 16)
	paint(c.Framebuffer(), r, 99)
	s.Updated(r)
	s.UpdateDone()
	if dirtyCalls != 0 || fullCalls != fullBefore+1 {
		t.Fatalf("after mediaFallback partial: dirty=%d full=%d, want 0/%d", dirtyCalls, fullCalls, fullBefore+1)
	}
	if got := s.Shown.RGBAAt(40, 40); got.R != 20 {
		t.Fatalf("pixel outside dirty rect = %v, want framebuffer value 20", got)
	}
	if !s.fbShown {
		t.Fatal("expected fbShown=true after full framebuffer update")
	}

	// 4. Subsequent partial update resumes UpdateDirty.
	r2 := image.Rect(20, 20, 32, 32)
	paint(c.Framebuffer(), r2, 123)
	s.Updated(r2)
	s.UpdateDone()
	if dirtyCalls != 1 {
		t.Fatalf("subsequent partial did not resume UpdateDirty: dirty=%d, want 1", dirtyCalls)
	}
}

func TestSetRotationRequestsKeyframeForSharedMedia(t *testing.T) {
	oldUpd := updateVideo
	t.Cleanup(func() { updateVideo = oldUpd })
	updateVideo = func(*ui.Bitmap, *ui.VideoUpdate) {}

	var keyframes int
	s := &Session{
		post:  func(f func()) { f() },
		free:  make(chan struct{}, 1),
		done:  make(chan struct{}),
		video: &videoPipe{keyframe: func() { keyframes++ }},
	}
	s.free <- struct{}{}
	sf := mf.SharedFrame{Handle: 0x303, ID: (1 << 63) | 3, Width: 32, Height: 16, Format: "NV12"}
	if !s.ShowMediaShared(sf, "HEVC 4:2:0 32×16", mf.Info{Output: "NV12", GPU: "Test GPU"}) {
		t.Fatal("ShowMediaShared failed")
	}
	s.SetRotation(0)
	if keyframes != 0 {
		t.Fatalf("SetRotation(0) unexpectedly requested %d keyframes", keyframes)
	}
	s.SetRotation(90)
	if keyframes != 1 {
		t.Fatalf("SetRotation(90) requested %d keyframes, want 1", keyframes)
	}
	s.ReleaseVideo()
	s.SetRotation(180)
	if keyframes != 1 {
		t.Fatalf("SetRotation(180) after ReleaseVideo requested %d keyframes, want 1", keyframes)
	}
}
