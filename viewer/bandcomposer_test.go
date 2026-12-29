// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"bytes"
	"image"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

// bandDecoder is a fake videoDecoder that hands back one RGBA per Decode,
// of the size its band was told.
type bandDecoder struct {
	w, h int
}

func (d *bandDecoder) Decode(annexB []byte, t int64) ([]mf.Frame, error) {
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, d.w, d.h)), Time: t}}, nil
}
func (d *bandDecoder) DecodeHidden(annexB []byte, t int64) (int, error) { return 0, nil }
func (d *bandDecoder) Info() mf.Info                                    { return mf.Info{Output: "AYUV"} }
func (d *bandDecoder) Close()                                           {}

// bandUnit builds a compound unit of n bands, band i carrying i+1 NALs.
func bandUnit(n int) *media.Unit {
	u := &media.Unit{Codec: media.HEVC, Timestamp: 1, Key: true}
	for i := range n {
		for range i + 1 {
			u.BandNALs = append(u.BandNALs, []byte{0x02, 1})
		}
		u.BandSizes = append(u.BandSizes, i+1)
		u.NALs = append(u.NALs, u.BandNALs[len(u.BandNALs)-i-1:]...)
	}
	// NALs must be all of them, in order; rebuild it plainly.
	u.NALs = nil
	for _, n := range u.BandNALs {
		u.NALs = append(u.NALs, n)
	}
	return u
}

func TestBandComposerStacksBands(t *testing.T) {
	old := newVideoDecoder
	defer func() { newVideoDecoder = old }()
	sizes := []struct{ w, h int }{{64, 32}, {64, 32}, {64, 16}}
	i := 0
	newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
		s := sizes[min(i, len(sizes)-1)]
		i++
		return &bandDecoder{w: s.w, h: s.h}, nil
	}
	var c bandComposer
	defer c.close()
	img, info, err := c.decode(bandUnit(3), 0, mf.Auto)
	if err != nil {
		t.Fatal(err)
	}
	if img == nil {
		t.Fatal("no picture")
	}
	if img.Rect.Dx() != 64 || img.Rect.Dy() != 80 {
		t.Fatalf("stacked %v, want 64×80", img.Rect)
	}
	if info.Output != "AYUV" {
		t.Fatalf("info %v", info)
	}
}

func TestBandComposerWaitsForAllBands(t *testing.T) {
	old := newVideoDecoder
	defer func() { newVideoDecoder = old }()
	newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
		return &bandDecoder{w: 16, h: 8}, nil
	}
	var c bandComposer
	defer c.close()
	// A unit without BandSizes is not compound: the caller decodes it whole.
	u := &media.Unit{Codec: media.HEVC, NALs: [][]byte{{2}}}
	if _, _, err := c.decode(u, 0, mf.Auto); err != errNotCompound {
		t.Fatalf("single-stream unit: %v", err)
	}
}

func TestBandNALsSplitsBySizes(t *testing.T) {
	u := bandUnit(3)
	parts := bandNALs(u)
	if len(parts) != 3 || len(parts[0]) != 1 || len(parts[1]) != 2 || len(parts[2]) != 3 {
		t.Fatalf("parts %v", parts)
	}
	// Sizes past the NALs: no split.
	u.BandSizes[2] = 99
	if bandNALs(u) != nil {
		t.Fatal("oversize split")
	}
}

// The pipe's compound branch shows the stacked picture through the same
// show callback as the single-stream one.
func TestVideoPipeCompoundShow(t *testing.T) {
	old := newVideoDecoder
	defer func() { newVideoDecoder = old }()
	newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
		return &bandDecoder{w: 8, h: 4}, nil
	}
	shown := make(chan *image.RGBA, 1)
	p := newVideoPipe(mf.Software, 0, func() {}, func(img *image.RGBA, how string, dec mf.Info) {
		shown <- img
	}, func(error) {}, nil, nil, &counters{})
	defer p.close()
	p.push(bandUnit(2))
	select {
	case img := <-shown:
		if img.Rect.Dy() != 8 {
			t.Fatalf("stacked %v, want 8 rows", img.Rect)
		}
	case <-time.After(time.Second):
		t.Fatal("no picture shown")
	}
}

type failingBandDecoder struct {
	bandDecoder
	fail bool
}

func (d *failingBandDecoder) Decode(annexB []byte, t int64) ([]mf.Frame, error) {
	if d.fail {
		return nil, errBad
	}
	return d.bandDecoder.Decode(annexB, t)
}

// videoPipe propagates its decode mode into bandComposer on initial open
// and after falling back from hardware to software.
func TestVideoPipeBandModePropagation(t *testing.T) {
	old := newVideoDecoder
	defer func() { newVideoDecoder = old }()
	var modes []mf.Mode
	newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
		modes = append(modes, m)
		return &failingBandDecoder{
			bandDecoder: bandDecoder{w: 8, h: 4},
			fail:        m == mf.Hardware,
		}, nil
	}
	shown := make(chan mf.Info, 1)
	p := newVideoPipe(mf.Hardware, 0, func() {}, func(_ *image.RGBA, _ string, info mf.Info) {
		shown <- info
	}, func(error) {}, nil, nil, &counters{})
	defer p.close()

	// First compound keyframe fails in Hardware mode and triggers fallback.
	p.push(bandUnit(2))
	// Second compound keyframe must open band decoders in Software mode.
	p.push(bandUnit(2))
	select {
	case info := <-shown:
		if info.Fallback == "" {
			t.Fatal("expected fallback reason in Info")
		}
	case <-time.After(time.Second):
		t.Fatal("no picture shown after software fallback")
	}
	var sawHW, sawSW bool
	for _, m := range modes {
		if m == mf.Hardware {
			sawHW = true
		}
		if m == mf.Software {
			sawSW = true
		}
	}
	if !sawHW || !sawSW {
		t.Fatalf("decoder modes %v, want both Hardware and Software", modes)
	}
}

type parallelBandDecoder struct {
	w, h        int
	onDecode    func()
	onHidden    func()
	empty       atomic.Bool
	fail        atomic.Bool
	hiddenCount atomic.Int32
	decodeCount atomic.Int32
}

func (d *parallelBandDecoder) Decode(annexB []byte, t int64) ([]mf.Frame, error) {
	d.decodeCount.Add(1)
	if d.onDecode != nil {
		d.onDecode()
	}
	if d.fail.Load() {
		return nil, errBad
	}
	if d.empty.Load() {
		return nil, nil
	}
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, d.w, d.h)), Time: t}}, nil
}

func (d *parallelBandDecoder) DecodeHidden(annexB []byte, t int64) (int, error) {
	d.hiddenCount.Add(1)
	if d.onHidden != nil {
		d.onHidden()
	}
	if d.fail.Load() {
		return 0, errBad
	}
	if d.empty.Load() {
		return 0, nil
	}
	return 1, nil
}

func (d *parallelBandDecoder) Info() mf.Info { return mf.Info{Output: "AYUV"} }
func (d *parallelBandDecoder) Close()        {}

// All band Decode calls run concurrently: each band waits at a barrier until
// every other band has entered Decode before any returns.
func TestBandComposerParallelDecode(t *testing.T) {
	old := newVideoDecoder
	t.Cleanup(func() { newVideoDecoder = old })
	const bands = 4
	var entered sync.WaitGroup
	entered.Add(bands)
	release := make(chan struct{})
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		return &parallelBandDecoder{
			w: 32,
			h: 16,
			onDecode: func() {
				entered.Done()
				<-release
			},
		}, nil
	}
	var c bandComposer
	defer c.close()
	done := make(chan struct{})
	var img *image.RGBA
	var err error
	go func() {
		img, _, err = c.decode(bandUnit(bands), 0, mf.Auto)
		close(done)
	}()
	barrierDone := make(chan struct{})
	go func() {
		entered.Wait()
		close(barrierDone)
	}()
	select {
	case <-barrierDone:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("band decoders did not enter Decode concurrently")
	}
	close(release)
	<-done
	if err != nil || img == nil || img.Rect != image.Rect(0, 0, 32, 64) {
		t.Fatalf("decode = (%v, %v), want 32x64", img, err)
	}
}

func TestBandComposerStackReuse(t *testing.T) {
	old := newVideoDecoder
	t.Cleanup(func() { newVideoDecoder = old })
	const bands = 3
	var decs []*parallelBandDecoder
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		d := &parallelBandDecoder{w: 32, h: 16}
		decs = append(decs, d)
		return d, nil
	}
	var c bandComposer
	defer c.close()
	u := bandUnit(bands)

	var ring [3]*image.RGBA
	for i := range 3 {
		img, _, err := c.decode(u, int64(i), mf.Auto)
		if err != nil || img == nil {
			t.Fatalf("frame %d: (%v, %v)", i, img, err)
		}
		ring[i] = img
		c.advance()
		for j := range i {
			if ring[j] == img {
				t.Fatalf("frame %d reused slot %d prematurely", i, j)
			}
		}
	}
	// Fourth frame reuses slot 0 without allocating.
	img3, _, err := c.decode(u, 3, mf.Auto)
	if err != nil || img3 != ring[0] || &img3.Pix[0] != &ring[0].Pix[0] {
		t.Fatalf("frame 3 did not reuse stack slot 0")
	}
	c.advance()
	// Empty band frame does not advance stackIdx.
	decs[1].empty.Store(true)
	if imgEmpty, _, err := c.decode(u, 4, mf.Auto); err != nil || imgEmpty != nil {
		t.Fatalf("empty band returned (%v, %v), want (nil, nil)", imgEmpty, err)
	}
	decs[1].empty.Store(false)
	img4, _, err := c.decode(u, 5, mf.Auto)
	if err != nil || img4 != ring[1] {
		t.Fatalf("frame after empty did not land in slot 1")
	}
	c.advance()
	// Resolution change reallocates only that slot.
	for _, d := range decs {
		d.w, d.h = 40, 20
	}
	img5, _, err := c.decode(u, 6, mf.Auto)
	if err != nil || img5 == nil || img5 == ring[2] || img5.Rect != image.Rect(0, 0, 40, 60) {
		t.Fatalf("resized frame = %v (%v), want new 40x60", img5, err)
	}
	c.advance()
}

type fillBandDecoder struct {
	w, h int
	val  atomic.Uint32
}

func (d *fillBandDecoder) Decode(_ []byte, t int64) ([]mf.Frame, error) {
	img := image.NewRGBA(image.Rect(0, 0, d.w, d.h))
	v := byte(d.val.Load())
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = v, v, v, 0xff
	}
	return []mf.Frame{{RGBA: img, Time: t}}, nil
}
func (d *fillBandDecoder) DecodeHidden([]byte, int64) (int, error) { return 1, nil }
func (d *fillBandDecoder) Info() mf.Info                           { return mf.Info{Output: "AYUV"} }
func (d *fillBandDecoder) Close()                                  {}

func TestBandComposerDroppedFramesKeepCommittedSlot(t *testing.T) {
	old := newVideoDecoder
	t.Cleanup(func() { newVideoDecoder = old })
	var decs []*fillBandDecoder
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		d := &fillBandDecoder{w: 16, h: 8}
		decs = append(decs, d)
		return d, nil
	}

	var c bandComposer
	defer c.close()
	u := bandUnit(2)

	// Decode and commit slot 0 with pixel value 10.
	img0, _, err := c.decode(u, 0, mf.Auto)
	if err != nil || img0 == nil {
		t.Fatalf("initial decode = (%v, %v)", img0, err)
	}
	for _, d := range decs {
		d.val.Store(10)
	}
	img0, _, err = c.decode(u, 0, mf.Auto)
	if err != nil || img0 == nil {
		t.Fatalf("slot 0 decode = (%v, %v)", img0, err)
	}
	c.advance()

	// Repeated decodes without advance() reuse slot 1 and never overwrite slot 0.
	var uncommitted *image.RGBA
	for i := range 6 {
		v := byte(20 + i)
		for _, d := range decs {
			d.val.Store(uint32(v))
		}
		img, _, err := c.decode(u, int64(i+1), mf.Auto)
		if err != nil || img == nil {
			t.Fatalf("dropped decode %d = (%v, %v)", i, img, err)
		}
		if img == img0 || &img.Pix[0] == &img0.Pix[0] {
			t.Fatalf("dropped decode %d overwrote committed slot 0", i)
		}
		if uncommitted == nil {
			uncommitted = img
		} else if img != uncommitted || &img.Pix[0] != &uncommitted.Pix[0] {
			t.Fatalf("dropped decode %d did not reuse uncommitted slot 1", i)
		}
		if img0.Pix[0] != 10 || img.Pix[0] != v {
			t.Fatalf("pixels after dropped decode %d: slot0=%d slot1=%d, want 10 and %d", i, img0.Pix[0], img.Pix[0], v)
		}
	}

	// Advancing after acceptance moves to slot 2; slot 0 stays intact.
	c.advance()
	for _, d := range decs {
		d.val.Store(30)
	}
	img2, _, err := c.decode(u, 10, mf.Auto)
	if err != nil || img2 == nil {
		t.Fatalf("slot 2 decode = (%v, %v)", img2, err)
	}
	if img2 == img0 || img2 == uncommitted {
		t.Fatalf("slot 2 reused slot 0 or slot 1 prematurely")
	}
	if img0.Pix[0] != 10 {
		t.Fatalf("slot 0 pixel changed to %d, want 10", img0.Pix[0])
	}

	// End-to-end through videoPipe: rejected showRGBA does not advance bandComposer.
	var decsMu sync.Mutex
	decs = nil
	var seq atomic.Uint32
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		d := &fillBandDecoder{w: 16, h: 8}
		d.val.Store(seq.Load())
		decsMu.Lock()
		decs = append(decs, d)
		decsMu.Unlock()
		return d, nil
	}
	var accept atomic.Bool
	accept.Store(true)
	type shownPic struct {
		img *image.RGBA
		val byte
	}
	shownCh := make(chan shownPic, 16)
	attempted := make(chan byte, 16)
	p := newVideoPipeWithHooks(mf.Software, 0, func() {}, nil, videoHooks{
		showRGBA: func(img *image.RGBA, _ string, _ mf.Info) bool {
			v, ok := img.Pix[0], accept.Load() // read before the test may go on
			attempted <- v
			if !ok {
				return false
			}
			shownCh <- shownPic{img: img, val: v}
			return true
		},
	}, func(error) {}, nil, nil, &counters{}, nil, nil)
	defer p.close()

	setPipeVal := func(v byte) {
		seq.Store(uint32(v))
		decsMu.Lock()
		for _, d := range decs {
			d.val.Store(uint32(v))
		}
		decsMu.Unlock()
	}
	setPipeVal(40)
	p.push(bandUnit(2))
	<-attempted
	first := <-shownCh
	if first.val != 40 {
		t.Fatalf("first shown pixel = %d, want 40", first.val)
	}

	accept.Store(false)
	for i := range 5 {
		setPipeVal(byte(50 + i))
		p.push(bandUnit(2))
		select {
		case got := <-attempted:
			if got != byte(50+i) {
				t.Fatalf("attempted %d pixel = %d, want %d", i, got, 50+i)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for dropped compound frame %d", i)
		}
		if first.img.Pix[0] != 40 {
			t.Fatalf("accepted slot 0 overwritten to %d during dropped frame %d", first.img.Pix[0], i)
		}
	}

	accept.Store(true)
	setPipeVal(77)
	p.push(bandUnit(2))
	<-attempted
	second := <-shownCh
	if second.img == first.img || second.val != 77 || first.img.Pix[0] != 40 {
		t.Fatalf("after drops: second=(%p,%d) first=(%p,%d)", second.img, second.val, first.img, first.img.Pix[0])
	}
}

func TestBandComposerDecodeHiddenAndBacklog(t *testing.T) {
	old := newVideoDecoder
	t.Cleanup(func() { newVideoDecoder = old })
	const bands = 4
	var decs []*parallelBandDecoder
	var hiddenEntered sync.WaitGroup
	hiddenEntered.Add(bands)
	hiddenRelease := make(chan struct{})
	firstDecodeBlock := make(chan struct{})
	firstDecodeEntered := make(chan struct{}, bands)
	var firstUnit atomic.Bool
	firstUnit.Store(true)
	newVideoDecoder = func(media.Codec, mf.Mode) (videoDecoder, error) {
		d := &parallelBandDecoder{
			w: 16,
			h: 8,
			onDecode: func() {
				if firstUnit.CompareAndSwap(true, false) {
					firstDecodeEntered <- struct{}{}
					<-firstDecodeBlock
				}
			},
			onHidden: func() {
				if hiddenRelease != nil {
					hiddenEntered.Done()
					<-hiddenRelease
				}
			},
		}
		decs = append(decs, d)
		return d, nil
	}

	// Direct decodeHidden concurrency + empty/error checks.
	var c bandComposer
	done := make(chan struct{})
	var hiddenN int
	var hiddenErr error
	go func() {
		hiddenN, hiddenErr = c.decodeHidden(bandUnit(bands), 1, mf.Auto)
		close(done)
	}()
	hWait := make(chan struct{})
	go func() {
		hiddenEntered.Wait()
		close(hWait)
	}()
	select {
	case <-hWait:
	case <-time.After(time.Second):
		close(hiddenRelease)
		t.Fatal("decodeHidden did not execute bands concurrently")
	}
	close(hiddenRelease)
	<-done
	hiddenRelease = nil
	if hiddenErr != nil || hiddenN != 1 {
		t.Fatalf("decodeHidden = (%d, %v), want (1, nil)", hiddenN, hiddenErr)
	}
	decs[2].empty.Store(true)
	if n, err := c.decodeHidden(bandUnit(bands), 2, mf.Auto); err != nil || n != 0 {
		t.Fatalf("decodeHidden with empty band = (%d, %v), want (0, nil)", n, err)
	}
	decs[2].empty.Store(false)
	decs[3].fail.Store(true)
	if _, err := c.decodeHidden(bandUnit(bands), 3, mf.Auto); err == nil {
		t.Fatal("decodeHidden with failing band returned nil error")
	}
	c.close()

	// videoPipe compound backlog: depth >= unseenBehind runs DecodeHidden without Decode.
	decs = nil
	hiddenRelease = nil
	firstUnit.Store(true)
	var n counters
	shown := make(chan *image.RGBA, 16)
	p := newVideoPipe(mf.Software, 0, func() {}, func(img *image.RGBA, _ string, _ mf.Info) {
		shown <- img
	}, func(error) {}, nil, nil, &n)
	defer p.close()

	p.push(bandUnit(bands))
	<-firstDecodeEntered
	const backlog = 5
	for range backlog {
		p.push(bandUnit(bands))
	}
	close(firstDecodeBlock)

	wantShown := 1 + unseenBehind
	for range wantShown {
		select {
		case <-shown:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for non-hidden compound frames")
		}
	}
	// Band decoders start after the single-band decoder is opened (slot 0 in decs).
	bandDecs := decs[1:]
	if len(bandDecs) != bands {
		t.Fatalf("opened %d band decoders, want %d", len(bandDecs), bands)
	}
	for i, d := range bandDecs {
		if got := d.hiddenCount.Load(); got != backlog-unseenBehind {
			t.Fatalf("band %d DecodeHidden = %d, want %d", i, got, backlog-unseenBehind)
		}
		if got := int(d.decodeCount.Load()); got != wantShown {
			t.Fatalf("band %d Decode = %d, want %d", i, got, wantShown)
		}
	}
	if got := n.mediaDecoded.Load(); got != int64(1+backlog) {
		t.Fatalf("mediaDecoded = %d, want %d", got, 1+backlog)
	}
}

func TestAnnexB(t *testing.T) {
	if got := annexB(nil); got != nil {
		t.Fatalf("annexB(nil) = %v, want nil", got)
	}
	got := annexB([][]byte{{0x02, 0x01}, {0x40, 0x02, 0x03}})
	want := []byte{0, 0, 0, 1, 0x02, 0x01, 0, 0, 0, 1, 0x40, 0x02, 0x03}
	if !bytes.Equal(got, want) {
		t.Fatalf("annexB = %x, want %x", got, want)
	}
}
