// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

type fakeDecoder struct {
	codec  media.Codec
	block  chan struct{} // Decode waits on it when set
	fail   bool
	closed *int
	hidden *int
	mu     *sync.Mutex
}

func (d *fakeDecoder) Decode(b []byte, t int64) ([]mf.Frame, error) {
	if d.block != nil {
		<-d.block
	}
	if d.fail {
		return nil, errors.New("bad picture")
	}
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, 16, 8))}}, nil
}
func (d *fakeDecoder) DecodeHidden(b []byte, t int64) (int, error) {
	f, err := d.Decode(b, t)
	d.mu.Lock()
	*d.hidden++
	d.mu.Unlock()
	return len(f), err
}
func (d *fakeDecoder) Info() mf.Info { return mf.Info{Output: "AYUV"} }
func (d *fakeDecoder) Close()        { d.mu.Lock(); *d.closed++; d.mu.Unlock() }

// The pipeline: a full queue drops the unit and asks for a keyframe, as
// does a decoding error; a picture with newer ones queued is not shown; a
// new codec gets a new decoder; no decoder for it gives High Performance
// up; pictures go on with how they came.
func TestVideoPipe(t *testing.T) {
	var mu sync.Mutex
	closed, hidden, opened := 0, 0, []media.Codec{}
	block := make(chan struct{})
	var failing bool
	old := newVideoDecoder
	t.Cleanup(func() { newVideoDecoder = old })
	newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
		if m != mf.Hardware {
			t.Errorf("decoder mode %v, want the pipe's", m)
		}
		mu.Lock()
		defer mu.Unlock()
		if c == media.Codec(99) {
			return nil, mf.ErrNoDecoder
		}
		opened = append(opened, c)
		d := &fakeDecoder{codec: c, closed: &closed, hidden: &hidden, mu: &mu, fail: failing}
		if len(opened) == 1 {
			d.block = block
		}
		return d, nil
	}

	var n counters
	keys := make(chan struct{}, 100)
	shown := make(chan string, 100)
	noCodec := make(chan error, 2)
	p := newVideoPipe(mf.Hardware, 0, func() { keys <- struct{}{} },
		func(img *image.RGBA, mode string, _ mf.Info) { shown <- mode },
		func(err error) { noCodec <- err }, nil, nil, &n)
	t.Cleanup(p.close)

	unit := func(c media.Codec) *media.Unit { return &media.Unit{Codec: c, NALs: [][]byte{{0x26, 1}}} }
	// The first Decode blocks: one unit in the decoder, a queue full, the
	// next dropped with a keyframe request, without blocking.
	p.push(unit(media.HEVC))
	for len(p.units) > 0 { // until the decoder took the first
		time.Sleep(time.Millisecond)
	}
	for range videoQueue {
		p.push(unit(media.HEVC))
	}
	if len(keys) != 0 {
		t.Fatal("keyframe asked for before the queue was full")
	}
	p.push(unit(media.HEVC))
	if len(keys) != 1 {
		t.Errorf("full queue: %d keyframe requests, want 1", len(keys))
	}
	<-keys
	close(block)
	// The blocked picture and the newest unseenBehind are shown; those
	// between are not.
	for range 1 + unseenBehind {
		if m := <-shown; m != "HEVC 4:4:4 16×8" {
			t.Errorf("mode %q", m)
		}
	}
	mu.Lock()
	if hidden != videoQueue-unseenBehind {
		t.Errorf("%d pictures decoded unseen, want %d", hidden, videoQueue-unseenBehind)
	}
	mu.Unlock()

	// The counters: bytes of every unit that was pushed (the dropped one
	// too), a picture decoded per unit, hidden or not.
	if b := n.mediaBytes.Load(); b != int64(2*(videoQueue+2)) {
		t.Errorf("%d media bytes, want %d", b, 2*(videoQueue+2))
	}
	if d := n.mediaDecoded.Load(); d != int64(1+videoQueue) {
		t.Errorf("%d pictures decoded, want %d", d, 1+videoQueue)
	}
	if n.mediaDecodeNs.Load() <= 0 {
		t.Error("no decode time")
	}

	// A new codec: the old decoder closes, a new one opens, and fails.
	mu.Lock()
	failing = true
	mu.Unlock()
	p.push(unit(media.H264))
	<-keys
	mu.Lock()
	if closed != 1 || len(opened) != 2 || opened[1] != media.H264 {
		t.Errorf("closed %d, opened %v", closed, opened)
	}
	mu.Unlock()

	// No decoder for the codec.
	p.push(unit(media.Codec(99)))
	var nd *NoDecoderError
	if err := <-noCodec; !errors.As(err, &nd) || !errors.Is(err, mf.ErrNoDecoder) {
		t.Errorf("no decoder: %v", err)
	}
}

func TestMediaMode(t *testing.T) {
	r := image.Rect(0, 0, 1920, 1080)
	for _, tc := range []struct {
		codec  media.Codec
		output string
		want   string
	}{
		{media.HEVC, "AYUV", "HEVC 4:4:4 1920×1080"},
		{media.HEVC, "444f", "HEVC 4:4:4 1920×1080"},
		{media.HEVC, "444v", "HEVC 4:4:4 1920×1080"},
		{media.H264, "NV12", "H.264 4:2:0 1920×1080"},
		{media.H264, "420v", "H.264 4:2:0 1920×1080"},
		{media.HEVC, "420f", "HEVC 4:2:0 1920×1080"},
		{media.HEVC, "BGRA", "HEVC 1920×1080"},
	} {
		if got := mediaMode(tc.codec, tc.output, r); got != tc.want {
			t.Errorf("mediaMode(%v, %q) = %q, want %q", tc.codec, tc.output, got, tc.want)
		}
	}
}

// scripted is a decoder whose Decode results come from a list; the last
// repeats.
type scripted struct {
	gpu     bool
	results []error
	i       int
	closed  *atomic.Int32
}

func (d *scripted) Decode(b []byte, t int64) ([]mf.Frame, error) {
	err := d.results[min(d.i, len(d.results)-1)]
	d.i++
	if err != nil {
		return nil, err
	}
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, 16, 8))}}, nil
}
func (d *scripted) DecodeHidden(b []byte, t int64) (int, error) {
	f, err := d.Decode(b, t)
	return len(f), err
}
func (d *scripted) Info() mf.Info {
	if d.gpu {
		return mf.Info{Output: "AYUV", GPU: "Test GPU"}
	}
	return mf.Info{Output: "AYUV"}
}
func (d *scripted) Close() { d.closed.Add(1) }

func allKeys(int) bool { return true }

var errBad = errors.New("bad picture")

// runScripted pushes units one at a time through a pipe whose decoders mk
// makes, and returns the modes decoders were opened in, the Info of the
// last picture shown and the keyframes asked for.
func runScripted(t *testing.T, mode mf.Mode, units int, key func(i int) bool, mk func(m mf.Mode) videoDecoder) (modes []mf.Mode, last mf.Info, keys int) {
	t.Helper()
	old := newVideoDecoder
	t.Cleanup(func() { newVideoDecoder = old })
	var mu sync.Mutex
	newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
		mu.Lock()
		defer mu.Unlock()
		modes = append(modes, m)
		return mk(m), nil
	}
	var n counters
	keyC := make(chan struct{}, 100)
	shown := make(chan mf.Info, 100)
	p := newVideoPipe(mode, 0, func() { keyC <- struct{}{} },
		func(_ *image.RGBA, _ string, info mf.Info) { shown <- info }, func(error) {}, nil, nil, &n)
	t.Cleanup(p.close)
	for i := range units {
		p.push(&media.Unit{Codec: media.HEVC, Key: key(i), NALs: [][]byte{{0x26, 1}}})
		for len(p.units) > 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(5 * time.Millisecond) // the unit in the decoder
	}
	mu.Lock()
	defer mu.Unlock()
	for len(shown) > 0 {
		last = <-shown
	}
	return append([]mf.Mode(nil), modes...), last, len(keyC)
}

// A hardware decoder failing its first unit goes to software at once, and
// the reason shows in the picture's Info.
func TestVideoPipeFirstFrameFallsBack(t *testing.T) {
	var closed atomic.Int32
	modes, last, keys := runScripted(t, mf.Hardware, 3, allKeys, func(m mf.Mode) videoDecoder {
		if m == mf.Hardware {
			return &scripted{gpu: true, results: []error{errBad}, closed: &closed}
		}
		return &scripted{results: []error{nil}, closed: &closed}
	})
	if len(modes) != 2 || modes[0] != mf.Hardware || modes[1] != mf.Software {
		t.Errorf("decoders opened in %v, want hardware then software", modes)
	}
	if closed.Load() != 1 || keys != 1 {
		t.Errorf("closed %d, keyframes %d, want 1 and 1", closed.Load(), keys)
	}
	if !strings.Contains(last.Fallback, "hardware decode failed") {
		t.Errorf("fallback %q", last.Fallback)
	}
}

// Three errors in a row after a good start end a hardware decoder, and a
// good picture before the third resets the count. Software is never
// replaced, whatever it does.
func TestVideoPipeThreeFailuresFallBack(t *testing.T) {
	var closed atomic.Int32
	// ok, 2 bad, ok (reset), 3 bad: the last of those ends it.
	script := []error{nil, errBad, errBad, nil, errBad, errBad, errBad}
	modes, _, _ := runScripted(t, mf.Auto, len(script)+15, allKeys, func(m mf.Mode) videoDecoder {
		if m == mf.Software {
			return &scripted{results: []error{errBad}, closed: &closed}
		}
		return &scripted{gpu: true, results: script, closed: &closed}
	})
	if len(modes) != 2 || modes[0] != mf.Auto || modes[1] != mf.Software {
		t.Errorf("decoders opened in %v, want the pipe's mode then software", modes)
	}
}

// A hardware decoder that fails twice and recovers is kept.
func TestVideoPipeRecoveryKeepsHardware(t *testing.T) {
	var closed atomic.Int32
	modes, last, _ := runScripted(t, mf.Hardware, 6, allKeys, func(m mf.Mode) videoDecoder {
		return &scripted{gpu: true, results: []error{nil, errBad, errBad, nil, errBad, nil}, closed: &closed}
	})
	if len(modes) != 1 || closed.Load() != 0 || last.Fallback != "" {
		t.Errorf("opened %v, closed %d, fallback %q; want one kept hardware decoder", modes, closed.Load(), last.Fallback)
	}
}

// Predicted pictures fail while a lost one is awaited; that never ends a
// decoder, before a key picture decoded or after, while a key picture
// comes in time.
func TestVideoPipeNonKeyFailuresKeepHardware(t *testing.T) {
	var closed atomic.Int32
	// 10 predicted failing before any key picture, then a key picture,
	// 30 predicted failing, a key picture and a good one.
	script := append(append(repeat(errBad, 10), nil), repeat(errBad, 30)...)
	script = append(script, nil, nil)
	key := func(i int) bool { return i == 10 || i == 41 }
	modes, _, _ := runScripted(t, mf.Hardware, len(script), key, func(m mf.Mode) videoDecoder {
		return &scripted{gpu: true, results: script, closed: &closed}
	})
	if len(modes) != 1 || closed.Load() != 0 {
		t.Errorf("opened %v, closed %d; want the hardware decoder kept", modes, closed.Load())
	}
}

// A key picture decoded and then 60 predicted ones failing in a row, with
// no key picture between, is one hardware failure; 59 are not.
func TestVideoPipeStuckAfterKey(t *testing.T) {
	for _, tc := range []struct {
		fails int
		modes int
	}{{hwStuck - 1, 1}, {hwStuck, 2}} {
		var closed atomic.Int32
		script := append([]error{nil}, repeat(errBad, tc.fails)...)
		modes, _, _ := runScripted(t, mf.Hardware, len(script)+1, func(i int) bool { return i == 0 }, func(m mf.Mode) videoDecoder {
			if m == mf.Software {
				return &scripted{results: []error{nil}, closed: &closed}
			}
			return &scripted{gpu: true, results: script, closed: &closed}
		})
		if len(modes) != tc.modes {
			t.Errorf("%d predicted failures: opened %v, want %d decoders", tc.fails, modes, tc.modes)
		}
	}
}

func repeat(err error, n int) []error {
	out := make([]error, n)
	for i := range out {
		out[i] = err
	}
	return out
}

type fakeNV12Decoder struct {
	mu          sync.Mutex
	notNV12     bool
	fallbackImg *image.RGBA
	gpu         string
	nv12Calls   int
	decodeCalls int
	hiddenCalls int
	seq         byte
	closed      bool
	output      string
}

func (d *fakeNV12Decoder) DecodeNV12(_ []byte, dst *mf.NV12) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nv12Calls++
	if d.notNV12 {
		dst.Fallback = d.fallbackImg
		return false, mf.ErrNotNV12
	}
	d.seq++
	dst.Width, dst.Height = 16, 8
	dst.YStride, dst.UVStride = 16, 16
	dst.Y = make([]byte, 16*8)
	dst.UV = make([]byte, 16*4)
	dst.Y[0] = d.seq
	dst.BT709 = true
	return true, nil
}

func (d *fakeNV12Decoder) Decode([]byte, int64) ([]mf.Frame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.decodeCalls++
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, 16, 8))}}, nil
}

func (d *fakeNV12Decoder) DecodeHidden(b []byte, t int64) (int, error) {
	d.mu.Lock()
	d.hiddenCalls++
	d.mu.Unlock()
	return 1, nil
}

func (d *fakeNV12Decoder) Info() mf.Info {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.output
	if out == "" {
		out = "NV12"
	}
	return mf.Info{Output: out, GPU: d.gpu}
}

func (d *fakeNV12Decoder) Close() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
}

func TestVideoPipeNV12Path(t *testing.T) {
	oldPB := pixelBuffers
	oldNew := newVideoDecoder
	t.Cleanup(func() {
		pixelBuffers = oldPB
		newVideoDecoder = oldNew
	})
	pixelBuffers = false

	var mu sync.Mutex
	var decs []*fakeNV12Decoder
	newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
		mu.Lock()
		defer mu.Unlock()
		d := &fakeNV12Decoder{}
		decs = append(decs, d)
		return d, nil
	}

	type nvEvent struct {
		ptr *mf.NV12
		val byte
		how string
	}
	nvCh := make(chan nvEvent, 16)
	rgbaCh := make(chan string, 16)
	var accept atomic.Bool
	accept.Store(true)
	var rotated atomic.Bool

	var n counters
	p := newVideoPipeWithHooks(mf.Hardware, 0, func() {},
		func(img *image.RGBA, how string, _ mf.Info) {
			rgbaCh <- how
		},
		videoHooks{
			showNV12: func(img *mf.NV12, how string, _ mf.Info) bool {
				ok := accept.Load()
				nvCh <- nvEvent{ptr: img, val: img.Y[0], how: how}
				return ok
			},
			rotated: func() bool { return rotated.Load() },
		},
		func(error) {}, nil, nil, &n, nil, nil)
	t.Cleanup(p.close)

	pushHEVC := func() {
		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
	}

	// 1. Four accepted frames cycle through 3-slot nv12Ring: 0, 1, 2, 0.
	var seenPtrs [4]*mf.NV12
	for i := range 4 {
		pushHEVC()
		ev := <-nvCh
		seenPtrs[i] = ev.ptr
		if ev.how != "HEVC 4:2:0 16×8" {
			t.Fatalf("frame %d mode %q, want HEVC 4:2:0 16×8", i, ev.how)
		}
	}
	if seenPtrs[0] == seenPtrs[1] || seenPtrs[1] == seenPtrs[2] || seenPtrs[0] == seenPtrs[2] {
		t.Fatalf("expected 3 distinct ring slots, got %v", seenPtrs[:3])
	}
	if seenPtrs[3] != seenPtrs[0] {
		t.Fatalf("frame 3 did not wrap to slot 0")
	}

	// 2. Rejected showNV12 keeps nv12Idx on slot 1 for the next accepted frame.
	accept.Store(false)
	pushHEVC()
	rej := <-nvCh
	if rej.ptr != seenPtrs[1] {
		t.Fatalf("rejected frame used wrong slot")
	}
	accept.Store(true)
	pushHEVC()
	acc := <-nvCh
	if acc.ptr != seenPtrs[1] {
		t.Fatalf("accepted frame after rejection did not reuse slot 1")
	}

	// 3. Rotation falls back to RGBA Decode, then returns to DecodeNV12 when unrotated.
	rotated.Store(true)
	pushHEVC()
	select {
	case <-rgbaCh:
	case <-time.After(time.Second):
		t.Fatal("expected RGBA frame while rotated")
	}
	rotated.Store(false)
	pushHEVC()
	select {
	case ev := <-nvCh:
		if ev.ptr != seenPtrs[2] {
			t.Fatalf("expected slot 2 after unrotating")
		}
	case <-time.After(time.Second):
		t.Fatal("expected NV12 frame after unrotating")
	}

	// 4. ErrNotNV12 sets nonNV12 and immediately falls through to Decode on the same AU.
	mu.Lock()
	d0 := decs[0]
	d0.mu.Lock()
	d0.notNV12 = true
	d0.output = "AYUV"
	d0.mu.Unlock()
	mu.Unlock()

	pushHEVC()
	select {
	case how := <-rgbaCh:
		if how != "HEVC 4:4:4 16×8" {
			t.Fatalf("4:4:4 fallback mode = %q", how)
		}
	case <-time.After(time.Second):
		t.Fatal("expected immediate RGBA fallback on ErrNotNV12")
	}
	d0.mu.Lock()
	nvBefore := d0.nv12Calls
	decBefore := d0.decodeCalls
	d0.mu.Unlock()
	// Next HEVC unit skips DecodeNV12 because nonNV12 is latched.
	pushHEVC()
	<-rgbaCh
	d0.mu.Lock()
	if d0.nv12Calls != nvBefore || d0.decodeCalls != decBefore+1 {
		t.Fatalf("latched nonNV12 still called DecodeNV12 (%d -> %d)", nvBefore, d0.nv12Calls)
	}
	d0.mu.Unlock()

	// 5. Codec switch opens a new decoder and resets nonNV12 = false.
	p.push(&media.Unit{Codec: media.H264, Key: true, NALs: [][]byte{{0x65, 1}}})
	select {
	case ev := <-nvCh:
		if !strings.HasPrefix(ev.how, "H.264 4:2:0") {
			t.Fatalf("after codec switch mode = %q", ev.how)
		}
	case <-time.After(time.Second):
		t.Fatal("expected DecodeNV12 after codec change")
	}
}

type fakeBufferDecoder struct {
	mu          sync.Mutex
	notNV12     bool
	fallbackImg *image.RGBA
	gpu         string
	output      string
	seq         uintptr
	bufCalls    int
	decodeCalls int
}

func (d *fakeBufferDecoder) DecodeBuffer([]byte) (mf.PixelBuffer, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bufCalls++
	if d.notNV12 {
		if d.fallbackImg != nil {
			return mf.PixelBuffer{Fallback: d.fallbackImg}, false, fmt.Errorf("%w: VideoToolbox gave %s, not 4:2:0 YCbCr", mf.ErrNotNV12, d.output)
		}
		return mf.PixelBuffer{}, false, mf.ErrNotNV12
	}
	d.seq++
	return mf.PixelBuffer{Ref: d.seq, Width: 16, Height: 8}, true, nil
}

func (d *fakeBufferDecoder) Decode([]byte, int64) ([]mf.Frame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.decodeCalls++
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, 16, 8))}}, nil
}

func (d *fakeBufferDecoder) DecodeHidden([]byte, int64) (int, error) { return 1, nil }
func (d *fakeBufferDecoder) Info() mf.Info {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.notNV12 {
		out := d.output
		if out == "" {
			out = "444f"
		}
		return mf.Info{Output: out, GPU: d.gpu}
	}
	return mf.Info{Output: "420f", GPU: d.gpu}
}
func (d *fakeBufferDecoder) Close() {}

func TestVideoPipeBufferPath(t *testing.T) {
	oldPB := pixelBuffers
	oldRel := releasePixelBuffer
	oldNew := newVideoDecoder
	t.Cleanup(func() {
		pixelBuffers = oldPB
		releasePixelBuffer = oldRel
		newVideoDecoder = oldNew
	})
	pixelBuffers = true

	released := make(chan uintptr, 16)
	releasePixelBuffer = func(ref uintptr) { released <- ref }

	dec := &fakeBufferDecoder{}
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) { return dec, nil }

	bufCh := make(chan mf.PixelBuffer, 16)
	rgbaCh := make(chan string, 16)
	var n counters
	p := newVideoPipeWithHooks(mf.Hardware, 0, func() {},
		func(_ *image.RGBA, how string, _ mf.Info) { rgbaCh <- how },
		videoHooks{
			showBuffer: func(buf mf.PixelBuffer, _ string, _ mf.Info) { bufCh <- buf },
		},
		func(error) {}, nil, nil, &n, nil, nil)
	t.Cleanup(p.close)

	pushHEVC := func() {
		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
	}

	// Normal buffer path.
	pushHEVC()
	b := <-bufCh
	if b.Ref != 1 || b.Width != 16 || b.Height != 8 {
		t.Fatalf("unexpected buffer %+v", b)
	}

	// Background FPS cap (2 fps) drops the immediate next buffer and releases it.
	p.setBackground(true)
	pushHEVC() // 1st in background allowed
	<-bufCh
	pushHEVC() // 2nd in background throttled and released
	select {
	case ref := <-released:
		if ref != 3 {
			t.Fatalf("released ref %d, want 3", ref)
		}
	case <-time.After(time.Second):
		t.Fatal("throttled pixel buffer was not released")
	}
	if len(bufCh) != 0 {
		t.Fatalf("throttled buffer reached showBuffer")
	}
	p.setBackground(false)

	// ErrNotNV12 falls through immediately to Decode on the same AU.
	dec.mu.Lock()
	dec.notNV12 = true
	dec.mu.Unlock()
	pushHEVC()
	select {
	case how := <-rgbaCh:
		if how != "HEVC 4:4:4 16×8" {
			t.Fatalf("fallback mode = %q", how)
		}
	case <-time.After(time.Second):
		t.Fatal("expected immediate RGBA fallback on ErrNotNV12")
	}
}

func TestVideoPipeNV12FallbackNoReDecode(t *testing.T) {
	oldPB := pixelBuffers
	oldNew := newVideoDecoder
	t.Cleanup(func() {
		pixelBuffers = oldPB
		newVideoDecoder = oldNew
	})
	pixelBuffers = false

	fbImg := image.NewRGBA(image.Rect(0, 0, 16, 8))
	fbImg.Pix[0] = 0xab
	dec := &fakeNV12Decoder{
		notNV12:     true,
		fallbackImg: fbImg,
		output:      "AYUV",
		gpu:         "Test GPU",
	}
	var opened atomic.Int32
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		opened.Add(1)
		return dec, nil
	}

	type rgbaShown struct {
		img  *image.RGBA
		how  string
		info mf.Info
	}
	rgbaCh := make(chan rgbaShown, 4)
	keys := make(chan struct{}, 4)
	var n counters
	p := newVideoPipeWithHooks(mf.Hardware, 0, func() { keys <- struct{}{} },
		func(img *image.RGBA, how string, info mf.Info) {
			rgbaCh <- rgbaShown{img: img, how: how, info: info}
		},
		videoHooks{
			showNV12: func(*mf.NV12, string, mf.Info) bool {
				t.Error("showNV12 must not be called when DecodeNV12 returns ErrNotNV12")
				return true
			},
		},
		func(error) {}, nil, nil, &n, nil, nil)
	t.Cleanup(p.close)

	pushHEVC := func() {
		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
	}

	// First AU: DecodeNV12 returns ErrNotNV12 with Fallback != nil.
	// videoPipe must show Fallback directly without re-feeding AU into Decode.
	pushHEVC()
	select {
	case ev := <-rgbaCh:
		if ev.img != fbImg {
			t.Fatalf("shown img = %p, want Fallback %p", ev.img, fbImg)
		}
		if ev.how != "HEVC 4:4:4 16×8" || ev.info.Fallback != "" {
			t.Fatalf("shown mode=%q fallback=%q, want HEVC 4:4:4 16×8 and empty fallback", ev.how, ev.info.Fallback)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Fallback RGBA")
	}
	dec.mu.Lock()
	nv1, dec1 := dec.nv12Calls, dec.decodeCalls
	dec.mu.Unlock()
	if nv1 != 1 || dec1 != 0 {
		t.Fatalf("after first AU: nv12Calls=%d decodeCalls=%d, want 1 and 0", nv1, dec1)
	}
	if got := n.mediaDecoded.Load(); got != 1 {
		t.Fatalf("mediaDecoded after Fallback = %d, want 1", got)
	}
	if len(keys) != 0 || opened.Load() != 1 {
		t.Fatalf("unexpected keyframe=%d opened=%d", len(keys), opened.Load())
	}
	// Ensure nv12Ring did not retain the Fallback pointer.
	for i := range p.nv12Ring {
		if p.nv12Ring[i].Fallback != nil {
			t.Fatalf("nv12Ring[%d].Fallback was not cleared", i)
		}
	}

	// Second AU: nonNV12 is latched, so DecodeNV12 is skipped and Decode runs.
	pushHEVC()
	select {
	case ev := <-rgbaCh:
		if ev.img == fbImg {
			t.Fatal("second AU unexpectedly reused Fallback image")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for second AU Decode")
	}
	dec.mu.Lock()
	nv2, dec2 := dec.nv12Calls, dec.decodeCalls
	dec.mu.Unlock()
	if nv2 != 1 || dec2 != 1 {
		t.Fatalf("after second AU: nv12Calls=%d decodeCalls=%d, want 1 and 1", nv2, dec2)
	}
}

func TestVideoPipeAutoDowngradesHEVC(t *testing.T) {
	t.Run("SoftwareHEVCFirstFrameAndOneShot", func(t *testing.T) {
		oldPB := pixelBuffers
		oldNew := newVideoDecoder
		t.Cleanup(func() {
			pixelBuffers = oldPB
			newVideoDecoder = oldNew
		})
		pixelBuffers = false

		var closed atomic.Int32
		newVideoDecoder = func(c media.Codec, _ mf.Mode) (videoDecoder, error) {
			return &scripted{gpu: false, results: []error{nil}, closed: &closed}, nil
		}

		var preferCalls atomic.Int32
		shown := make(chan string, 8)
		var n counters
		p := newVideoPipeWithHooks(mf.Auto, 0, func() {},
			func(_ *image.RGBA, how string, _ mf.Info) { shown <- how },
			videoHooks{preferH264: func() { preferCalls.Add(1) }},
			func(error) {}, nil, nil, &n, nil, nil)
		t.Cleanup(p.close)

		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
		<-shown
		if got := preferCalls.Load(); got != 1 {
			t.Fatalf("preferH264 calls after 1st software HEVC = %d, want 1", got)
		}
		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
		<-shown
		p.push(&media.Unit{Codec: media.H264, Key: true, NALs: [][]byte{{0x65, 1}}})
		<-shown
		if got := preferCalls.Load(); got != 1 {
			t.Fatalf("preferH264 calls after follow-up units = %d, want 1", got)
		}
	})

	t.Run("HardwareHEVCFailsThenRestoresModeForH264", func(t *testing.T) {
		oldPB := pixelBuffers
		oldNew := newVideoDecoder
		t.Cleanup(func() {
			pixelBuffers = oldPB
			newVideoDecoder = oldNew
		})
		pixelBuffers = false

		var mu sync.Mutex
		var openedModes []mf.Mode
		var openedCodecs []media.Codec
		var closed atomic.Int32
		newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
			mu.Lock()
			openedModes = append(openedModes, m)
			openedCodecs = append(openedCodecs, c)
			mu.Unlock()
			if c == media.HEVC && m != mf.Software {
				return &scripted{gpu: true, results: []error{nil, errBad}, closed: &closed}, nil
			}
			return &scripted{gpu: c == media.H264, results: []error{nil}, closed: &closed}, nil
		}

		preferCh := make(chan struct{}, 4)
		shown := make(chan mf.Info, 8)
		var n counters
		p := newVideoPipeWithHooks(mf.Auto, 0, func() {},
			func(_ *image.RGBA, _ string, info mf.Info) { shown <- info },
			videoHooks{preferH264: func() { preferCh <- struct{}{} }},
			func(error) {}, nil, nil, &n, nil, nil)
		t.Cleanup(p.close)

		// Frame 0 succeeds on GPU HEVC: must not trigger H.264 switch.
		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
		<-shown
		if len(preferCh) != 0 {
			t.Fatal("preferH264 triggered while GPU HEVC was healthy")
		}

		// hwFailures keyframe errors force mid-stream fallback -> triggers preferH264.
		for range hwFailures {
			p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
		}
		select {
		case <-preferCh:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for preferH264 after GPU HEVC failure")
		}

		// When H.264 arrives, decoder must reopen in mf.Auto (initMode), not mf.Software.
		p.push(&media.Unit{Codec: media.H264, Key: true, NALs: [][]byte{{0x65, 1}}})
		var h264Info mf.Info
		deadline := time.After(time.Second)
		for {
			select {
			case info := <-shown:
				if info.GPU == "Test GPU" && info.Fallback == "" {
					h264Info = info
					goto done
				}
			case <-deadline:
				t.Fatal("timed out waiting for GPU H.264 frame")
			}
		}
	done:
		if h264Info.GPU != "Test GPU" || h264Info.Fallback != "" {
			t.Fatalf("H264 info = %+v, want GPU with empty Fallback", h264Info)
		}
		mu.Lock()
		lastCodec := openedCodecs[len(openedCodecs)-1]
		lastMode := openedModes[len(openedModes)-1]
		mu.Unlock()
		if lastCodec != media.H264 || lastMode != mf.Auto {
			t.Fatalf("last reopened decoder = (%v, %v), want (H.264, auto)", lastCodec, lastMode)
		}
	})

	t.Run("H264SoftwareStaysQuietAndNoDecoderSwitches", func(t *testing.T) {
		oldPB := pixelBuffers
		oldNew := newVideoDecoder
		t.Cleanup(func() {
			pixelBuffers = oldPB
			newVideoDecoder = oldNew
		})
		pixelBuffers = false

		var closed atomic.Int32
		newVideoDecoder = func(c media.Codec, _ mf.Mode) (videoDecoder, error) {
			if c == media.HEVC {
				return nil, mf.ErrNoDecoder
			}
			return &scripted{gpu: false, results: []error{nil}, closed: &closed}, nil
		}

		var preferCalls, noCodecCalls atomic.Int32
		shown := make(chan string, 4)
		var n counters
		p := newVideoPipeWithHooks(mf.Auto, 0, func() {},
			func(_ *image.RGBA, how string, _ mf.Info) { shown <- how },
			videoHooks{preferH264: func() { preferCalls.Add(1) }},
			func(error) { noCodecCalls.Add(1) }, nil, nil, &n, nil, nil)
		t.Cleanup(p.close)

		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
		p.push(&media.Unit{Codec: media.H264, Key: true, NALs: [][]byte{{0x65, 1}}})
		<-shown
		if got := preferCalls.Load(); got != 1 {
			t.Fatalf("preferH264 calls = %d, want 1", got)
		}
		if got := noCodecCalls.Load(); got != 0 {
			t.Fatalf("noCodec calls = %d, want 0 when Auto switched to H.264", got)
		}
	})

	t.Run("CompoundSoftwareHEVC", func(t *testing.T) {
		oldPB := pixelBuffers
		oldNew := newVideoDecoder
		t.Cleanup(func() {
			pixelBuffers = oldPB
			newVideoDecoder = oldNew
		})
		pixelBuffers = false

		var closed atomic.Int32
		newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
			return &scripted{gpu: false, results: []error{nil}, closed: &closed}, nil
		}

		var preferCalls atomic.Int32
		shown := make(chan string, 4)
		var n counters
		p := newVideoPipeWithHooks(mf.Auto, 0, func() {},
			func(_ *image.RGBA, how string, _ mf.Info) { shown <- how },
			videoHooks{preferH264: func() { preferCalls.Add(1) }},
			func(error) {}, nil, nil, &n, nil, nil)
		t.Cleanup(p.close)

		p.push(&media.Unit{
			Codec:     media.HEVC,
			Key:       true,
			BandSizes: []int{1},
			BandNALs:  [][]byte{{0x26, 1}},
		})
		<-shown
		if got := preferCalls.Load(); got != 1 {
			t.Fatalf("preferH264 calls on compound software HEVC = %d, want 1", got)
		}
	})
}

func TestVideoPipeBufferFallbackNoReDecode(t *testing.T) {
	oldPB := pixelBuffers
	oldRel := releasePixelBuffer
	oldNew := newVideoDecoder
	t.Cleanup(func() {
		pixelBuffers = oldPB
		releasePixelBuffer = oldRel
		newVideoDecoder = oldNew
	})
	pixelBuffers = true
	releasePixelBuffer = func(uintptr) {}

	fbImg := image.NewRGBA(image.Rect(0, 0, 16, 8))
	fbImg.Pix[0] = 0xcd
	dec := &fakeBufferDecoder{
		notNV12:     true,
		fallbackImg: fbImg,
		output:      "BGRA",
		gpu:         "Apple VideoToolbox",
	}
	var opened atomic.Int32
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		opened.Add(1)
		return dec, nil
	}

	type rgbaShown struct {
		img  *image.RGBA
		how  string
		info mf.Info
	}
	rgbaCh := make(chan rgbaShown, 4)
	keys := make(chan struct{}, 4)
	var n counters
	p := newVideoPipeWithHooks(mf.Hardware, 0, func() { keys <- struct{}{} },
		func(img *image.RGBA, how string, info mf.Info) {
			rgbaCh <- rgbaShown{img: img, how: how, info: info}
		},
		videoHooks{
			showBuffer: func(mf.PixelBuffer, string, mf.Info) {
				t.Error("showBuffer must not be called when DecodeBuffer returns ErrNotNV12")
			},
		},
		func(error) {}, nil, nil, &n, nil, nil)
	t.Cleanup(p.close)

	pushHEVC := func() {
		p.push(&media.Unit{Codec: media.HEVC, Key: true, NALs: [][]byte{{0x26, 1}}})
	}

	// First AU: DecodeBuffer returns ErrNotNV12 with Fallback != nil.
	// videoPipe must show Fallback directly without re-feeding AU into Decode.
	pushHEVC()
	select {
	case ev := <-rgbaCh:
		if ev.img != fbImg {
			t.Fatalf("shown img = %p, want Fallback %p", ev.img, fbImg)
		}
		if ev.how != "HEVC 16×8" || ev.info.Fallback != "" {
			t.Fatalf("shown mode=%q fallback=%q, want HEVC 16×8 and empty fallback", ev.how, ev.info.Fallback)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Fallback RGBA")
	}
	dec.mu.Lock()
	buf1, dec1 := dec.bufCalls, dec.decodeCalls
	dec.mu.Unlock()
	if buf1 != 1 || dec1 != 0 {
		t.Fatalf("after first AU: bufCalls=%d decodeCalls=%d, want 1 and 0", buf1, dec1)
	}
	if got := n.mediaDecoded.Load(); got != 1 {
		t.Fatalf("mediaDecoded after Fallback = %d, want 1", got)
	}
	if len(keys) != 0 || opened.Load() != 1 {
		t.Fatalf("unexpected keyframe=%d opened=%d", len(keys), opened.Load())
	}

	// Second AU: nonNV12 is latched, so DecodeBuffer is skipped and Decode runs.
	pushHEVC()
	select {
	case ev := <-rgbaCh:
		if ev.img == fbImg {
			t.Fatal("second AU unexpectedly reused Fallback image")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for second AU Decode")
	}
	dec.mu.Lock()
	buf2, dec2 := dec.bufCalls, dec.decodeCalls
	dec.mu.Unlock()
	if buf2 != 1 || dec2 != 1 {
		t.Fatalf("after second AU: bufCalls=%d decodeCalls=%d, want 1 and 1", buf2, dec2)
	}
}

type fakeSharedAYUVDecoder struct {
	mu           sync.Mutex
	sharedErr    error
	sharedFB     *image.RGBA
	notNV12      bool
	notAYUV      bool
	ayuvFB       *image.RGBA
	sharedCalls  int
	commitCalls  int
	hiddenCalls  int
	nv12Calls    int
	ayuvCalls    int
	decodeCalls  int
	seq          byte
	sharedFormat string
}

func (d *fakeSharedAYUVDecoder) CommitShared() {
	d.mu.Lock()
	d.commitCalls++
	d.mu.Unlock()
}

func (d *fakeSharedAYUVDecoder) DecodeShared([]byte) (mf.SharedFrame, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sharedCalls++
	if d.sharedErr != nil {
		return mf.SharedFrame{Fallback: d.sharedFB}, false, d.sharedErr
	}
	d.seq++
	fmtName := d.sharedFormat
	if fmtName == "" {
		fmtName = "NV12"
	}
	return mf.SharedFrame{Handle: uintptr(d.seq), ID: (1 << 63) | uint64(d.seq), Width: 16, Height: 8, Format: fmtName}, true, nil
}

func (d *fakeSharedAYUVDecoder) DecodeNV12(_ []byte, _ *mf.NV12) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nv12Calls++
	return false, mf.ErrNotNV12
}

func (d *fakeSharedAYUVDecoder) DecodeAYUV(_ []byte, dst *mf.AYUV) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ayuvCalls++
	if d.notAYUV {
		dst.Fallback = d.ayuvFB
		return false, mf.ErrNotAYUV
	}
	d.seq++
	dst.Width, dst.Height, dst.Stride = 16, 8, 64
	dst.Pix = make([]byte, 64*8)
	dst.Pix[2] = d.seq
	dst.BT709, dst.FullRange = true, true
	return true, nil
}

func (d *fakeSharedAYUVDecoder) Decode([]byte, int64) ([]mf.Frame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.decodeCalls++
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, 16, 8))}}, nil
}

func (d *fakeSharedAYUVDecoder) DecodeHidden([]byte, int64) (int, error) {
	d.mu.Lock()
	d.hiddenCalls++
	d.mu.Unlock()
	return 1, nil
}
func (d *fakeSharedAYUVDecoder) Info() mf.Info {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := "AYUV"
	if !d.notNV12 {
		out = "NV12"
	}
	return mf.Info{Output: out, GPU: "Test GPU"}
}
func (d *fakeSharedAYUVDecoder) Close() {}

func TestVideoPipeSharedAndAYUVPath(t *testing.T) {
	oldPB := pixelBuffers
	oldST := sharedTextures
	oldNew := newVideoDecoder
	t.Cleanup(func() {
		pixelBuffers = oldPB
		sharedTextures = oldST
		newVideoDecoder = oldNew
	})
	pixelBuffers = false
	sharedTextures = true

	var mu sync.Mutex
	var decs []*fakeSharedAYUVDecoder
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		mu.Lock()
		defer mu.Unlock()
		d := &fakeSharedAYUVDecoder{sharedFormat: "AYUV", notNV12: true}
		decs = append(decs, d)
		return d, nil
	}

	sharedCh := make(chan string, 16)
	type ayEvent struct {
		ptr *mf.AYUV
		how string
	}
	ayCh := make(chan ayEvent, 16)
	rgbaCh := make(chan *image.RGBA, 16)
	var acceptAYUV atomic.Bool
	acceptAYUV.Store(true)

	var n counters
	p := newVideoPipeWithHooks(mf.Hardware, 0, func() {},
		func(img *image.RGBA, _ string, _ mf.Info) { rgbaCh <- img },
		videoHooks{
			showShared: func(_ mf.SharedFrame, how string, _ mf.Info) bool {
				sharedCh <- how
				return true
			},
			showNV12: func(*mf.NV12, string, mf.Info) bool { return true },
			showAYUV: func(img *mf.AYUV, how string, _ mf.Info) bool {
				ok := acceptAYUV.Load()
				ayCh <- ayEvent{ptr: img, how: how}
				return ok
			},
		},
		func(error) {}, nil, nil, &n, nil, nil)
	t.Cleanup(p.close)

	push := func(c media.Codec) {
		p.push(&media.Unit{Codec: c, Key: true, NALs: [][]byte{{0x26, 1}}})
	}

	// 1. Shared texture succeeds first.
	push(media.HEVC)
	if how := <-sharedCh; how != "HEVC 4:4:4 16×8" {
		t.Fatalf("shared mode = %q, want HEVC 4:4:4 16×8", how)
	}

	// 2. ErrNoSharedTexture with Fallback delivers Fallback without re-decoding and latches noShared.
	fbImg := image.NewRGBA(image.Rect(0, 0, 16, 8))
	mu.Lock()
	d0 := decs[0]
	mu.Unlock()
	d0.mu.Lock()
	d0.sharedErr = mf.ErrNoSharedTexture
	d0.sharedFB = fbImg
	d0.mu.Unlock()

	push(media.HEVC)
	if got := <-rgbaCh; got != fbImg {
		t.Fatalf("ErrNoSharedTexture did not deliver Fallback image directly")
	}

	// 3. Subsequent frames bypass DecodeShared, skip NV12 (ErrNotNV12), and cycle 3-slot ayuvRing.
	var seen [4]*mf.AYUV
	for i := range 4 {
		push(media.HEVC)
		ev := <-ayCh
		seen[i] = ev.ptr
		if ev.how != "HEVC 4:4:4 16×8" {
			t.Fatalf("AYUV frame %d mode = %q", i, ev.how)
		}
	}
	if seen[0] == seen[1] || seen[1] == seen[2] || seen[0] == seen[2] || seen[3] != seen[0] {
		t.Fatalf("AYUV ring did not cycle 3 slots: %v", seen)
	}

	// 4. Rejected showAYUV does not advance ayuvIdx.
	acceptAYUV.Store(false)
	push(media.HEVC)
	rej := <-ayCh
	acceptAYUV.Store(true)
	push(media.HEVC)
	acc := <-ayCh
	if rej.ptr != acc.ptr || acc.ptr != seen[1] {
		t.Fatalf("rejected AYUV advanced ring slot")
	}

	d0.mu.Lock()
	if d0.sharedCalls != 2 || d0.decodeCalls != 0 {
		t.Fatalf("after AYUV frames: sharedCalls=%d decodeCalls=%d, want 2 and 0", d0.sharedCalls, d0.decodeCalls)
	}
	d0.notAYUV = true
	d0.mu.Unlock()

	// 5. ErrNotAYUV falls through to Decode.
	push(media.HEVC)
	<-rgbaCh

	// 6. Codec switch resets noShared / nonNV12 / nonAYUV.
	push(media.H264)
	if how := <-sharedCh; !strings.HasPrefix(how, "H.264 4:4:4") {
		t.Fatalf("after codec switch shared mode = %q", how)
	}
	d0.mu.Lock()
	c0 := d0.commitCalls
	d0.mu.Unlock()
	if c0 != 1 {
		t.Fatalf("d0 commitCalls = %d, want 1", c0)
	}
}

func TestVideoPipeSharedBusyThrottleAndCommit(t *testing.T) {
	oldPB := pixelBuffers
	oldST := sharedTextures
	oldNew := newVideoDecoder
	t.Cleanup(func() {
		pixelBuffers = oldPB
		sharedTextures = oldST
		newVideoDecoder = oldNew
	})
	pixelBuffers = false
	sharedTextures = true

	dec := &fakeSharedAYUVDecoder{sharedFormat: "NV12"}
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) { return dec, nil }

	var acceptShared atomic.Bool
	sharedCh := make(chan bool, 16)
	rgbaCh := make(chan *image.RGBA, 16)
	var kfCalls atomic.Int32
	var n counters
	p := newVideoPipeWithHooks(mf.Hardware, 1,
		func() { kfCalls.Add(1) },
		func(img *image.RGBA, _ string, _ mf.Info) { rgbaCh <- img },
		videoHooks{
			showShared: func(_ mf.SharedFrame, _ string, _ mf.Info) bool {
				ok := acceptShared.Load()
				sharedCh <- ok
				return ok
			},
		},
		func(error) {}, nil, nil, &n, nil, nil)

	push := func() {
		p.push(&media.Unit{Codec: media.H264, Key: true, NALs: [][]byte{{0x65, 1}}})
	}

	// 1. Rejected showShared must not call CommitShared or consume lastShow.
	acceptShared.Store(false)
	push()
	if got := <-sharedCh; got {
		p.close()
		t.Fatal("expected rejected showShared")
	}
	dec.mu.Lock()
	if dec.commitCalls != 0 {
		dec.mu.Unlock()
		p.close()
		t.Fatalf("rejected showShared called CommitShared (%d)", dec.commitCalls)
	}
	dec.mu.Unlock()

	// 2. ErrSharedBusy with Fallback delivers Fallback without latching noShared or calling Decode.
	fb := image.NewRGBA(image.Rect(0, 0, 16, 8))
	dec.mu.Lock()
	dec.sharedErr = mf.ErrSharedBusy
	dec.sharedFB = fb
	dec.mu.Unlock()
	push()
	if got := <-rgbaCh; got != fb {
		p.close()
		t.Fatal("ErrSharedBusy did not deliver Fallback image")
	}
	p.close()

	dec2 := &fakeSharedAYUVDecoder{sharedFormat: "NV12"}
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) { return dec2, nil }
	sharedCh2 := make(chan bool, 16)
	var kf2 atomic.Int32
	var n2 counters
	p2 := newVideoPipeWithHooks(mf.Hardware, 1,
		func() { kf2.Add(1) },
		func(img *image.RGBA, _ string, _ mf.Info) { rgbaCh <- img },
		videoHooks{
			showShared: func(_ mf.SharedFrame, _ string, _ mf.Info) bool {
				ok := acceptShared.Load()
				sharedCh2 <- ok
				return ok
			},
		},
		func(error) {}, nil, nil, &n2, nil, nil)
	t.Cleanup(p2.close)
	push2 := func() {
		p2.push(&media.Unit{Codec: media.H264, Key: true, NALs: [][]byte{{0x65, 1}}})
	}

	// ErrSharedBusy without Fallback must not latch noShared, must not call Decode, and must not request a keyframe.
	dec2.mu.Lock()
	dec2.sharedErr = mf.ErrSharedBusy
	dec2.sharedFB = nil
	dec2.mu.Unlock()
	push2()
	// Next frame accepts shared: proves noShared was NOT latched and rejected frame didn't throttle it.
	time.Sleep(20 * time.Millisecond)
	dec2.mu.Lock()
	dec2.sharedErr = nil
	dec2.mu.Unlock()
	acceptShared.Store(true)
	push2()
	if got := <-sharedCh2; !got {
		t.Fatal("expected accepted showShared after ErrSharedBusy")
	}

	// Immediate next frame is throttled by maxFPS=1: must call DecodeHidden instead of DecodeShared.
	push2()
	deadline := time.Now().Add(2 * time.Second)
	for {
		dec2.mu.Lock()
		h := dec2.hiddenCalls
		dec2.mu.Unlock()
		if h >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("throttled frame did not call DecodeHidden")
		}
		time.Sleep(5 * time.Millisecond)
	}
	dec2.mu.Lock()
	sc, cc, dc, hc := dec2.sharedCalls, dec2.commitCalls, dec2.decodeCalls, dec2.hiddenCalls
	dec2.mu.Unlock()
	if sc != 2 || cc != 1 || dc != 0 || hc != 1 {
		t.Fatalf("dec2 counts: shared=%d commit=%d decode=%d hidden=%d, want 2/1/0/1", sc, cc, dc, hc)
	}
	if kf2.Load() != 0 {
		t.Fatalf("ErrSharedBusy unexpectedly requested %d keyframes", kf2.Load())
	}
}
