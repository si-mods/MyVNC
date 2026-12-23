// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"image"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

type fakeCompanionDecoder struct {
	codec   media.Codec
	mu      *sync.Mutex
	decoded *[]fakeDecodeCall
}

type fakeDecodeCall struct {
	codec  media.Codec
	annexB []byte
}

func (d *fakeCompanionDecoder) Decode(annexB []byte, _ int64) ([]mf.Frame, error) {
	d.mu.Lock()
	*d.decoded = append(*d.decoded, fakeDecodeCall{codec: d.codec, annexB: slices.Clone(annexB)})
	d.mu.Unlock()
	return []mf.Frame{{RGBA: image.NewRGBA(image.Rect(0, 0, 16, 8))}}, nil
}

func (d *fakeCompanionDecoder) DecodeHidden(annexB []byte, _ int64) (int, error) {
	d.mu.Lock()
	*d.decoded = append(*d.decoded, fakeDecodeCall{codec: d.codec, annexB: slices.Clone(annexB)})
	d.mu.Unlock()
	return 1, nil
}

func (d *fakeCompanionDecoder) Info() mf.Info {
	return mf.Info{Name: "fake-" + d.codec.String(), Output: "NV12", GPU: "FakeGPU"}
}

func (d *fakeCompanionDecoder) Close() {}

type recordingCompanionServer struct {
	mu        sync.Mutex
	conn      *companion.ServerConn
	connCh    chan *companion.ServerConn
	displays  []companion.ConfigureDisplay
	gathers   []companion.GatherWindows
	pointers  []companion.PointerEvent
	scrolls   []companion.ScrollEvent
	keys      []companion.KeyEvent
	touches   [][]companion.TouchContact
	clips     []string
	feedback  []companion.Feedback
	keyframes int
}

func (h *recordingCompanionServer) OnConfigureDisplay(_ *companion.ServerConn, cfg companion.ConfigureDisplay) {
	h.mu.Lock()
	h.displays = append(h.displays, cfg)
	h.mu.Unlock()
}

func (h *recordingCompanionServer) OnGatherWindows(conn *companion.ServerConn, req companion.GatherWindows) {
	h.mu.Lock()
	h.gathers = append(h.gathers, req)
	h.mu.Unlock()
	if req.Restore {
		_ = conn.SendGatherResult(companion.GatherResult{Restored: 3, Status: companion.GatherOK})
	} else {
		_ = conn.SendGatherResult(companion.GatherResult{Moved: 3, Status: companion.GatherOK})
	}
}

func (h *recordingCompanionServer) OnPointer(_ *companion.ServerConn, ev companion.PointerEvent) {
	h.mu.Lock()
	h.pointers = append(h.pointers, ev)
	h.mu.Unlock()
}

func (h *recordingCompanionServer) OnScroll(_ *companion.ServerConn, ev companion.ScrollEvent) {
	h.mu.Lock()
	h.scrolls = append(h.scrolls, ev)
	h.mu.Unlock()
}

func (h *recordingCompanionServer) OnKey(_ *companion.ServerConn, ev companion.KeyEvent) {
	h.mu.Lock()
	h.keys = append(h.keys, ev)
	h.mu.Unlock()
}

func (h *recordingCompanionServer) OnTouch(_ *companion.ServerConn, contacts []companion.TouchContact) {
	h.mu.Lock()
	h.touches = append(h.touches, contacts)
	h.mu.Unlock()
}

func (h *recordingCompanionServer) OnClipboard(_ *companion.ServerConn, text string) {
	h.mu.Lock()
	h.clips = append(h.clips, text)
	h.mu.Unlock()
}

func (h *recordingCompanionServer) OnRequestKeyframe(_ *companion.ServerConn) {
	h.mu.Lock()
	h.keyframes++
	h.mu.Unlock()
}

func (h *recordingCompanionServer) OnFeedback(_ *companion.ServerConn, fb companion.Feedback) {
	h.mu.Lock()
	h.feedback = append(h.feedback, fb)
	h.mu.Unlock()
}
func (h *recordingCompanionServer) OnAudio(_ *companion.ServerConn, _ companion.AudioFrame) {}

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestSplitAnnexB(t *testing.T) {
	in := []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0, 1, 0x68, 0xce, 0, 0, 0, 1, 0x65, 0x88}
	got := splitAnnexB(in)
	want := [][]byte{{0x67, 0x42}, {0x68, 0xce}, {0x65, 0x88}}
	if len(got) != len(want) {
		t.Fatalf("splitAnnexB len = %d, want %d (%x)", len(got), len(want), got)
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Errorf("NAL %d = %x, want %x", i, got[i], want[i])
		}
	}
	raw := []byte{0x65, 0x01, 0x02}
	if got := splitAnnexB(raw); len(got) != 1 || !bytes.Equal(got[0], raw) {
		t.Errorf("splitAnnexB(raw) = %x, want [%x]", got, raw)
	}
	if got := splitAnnexB([]byte{0, 0, 0, 1}); len(got) != 0 {
		t.Errorf("splitAnnexB(empty NAL) = %x, want empty", got)
	}
}

func TestCompanionSessionEndToEnd(t *testing.T) {
	var decMu sync.Mutex
	var decCalls []fakeDecodeCall
	var decCreates atomic.Int32

	prevNewDec := newVideoDecoder
	newVideoDecoder = func(c media.Codec, _ mf.Mode) (videoDecoder, error) {
		decCreates.Add(1)
		return &fakeCompanionDecoder{codec: c, mu: &decMu, decoded: &decCalls}, nil
	}
	t.Cleanup(func() { newVideoDecoder = prevNewDec })

	cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := &recordingCompanionServer{connCh: make(chan *companion.ServerConn, 1)}
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig: companion.ServerTLSConfig(cert),
		Token:     "secret-token",
		Welcome: companion.Welcome{
			Caps: companion.CapH264 | companion.CapHEVC | companion.Cap120Hz |
				companion.CapVirtualDisplay | companion.CapAudioPCM |
				companion.CapWindowGather | companion.CapCoreHIDTouch | companion.CapClipboard,
			PixelW:     1920,
			PixelH:     1080,
			ScaleMilli: 2000,
			RefreshHz:  120,
			HostName:   "TestMac",
			OSVersion:  "15.0",
		},
		Handler: h,
		OnConnect: func(conn *companion.ServerConn, _ companion.Hello) {
			h.mu.Lock()
			h.conn = conn
			h.mu.Unlock()
			select {
			case h.connCh <- conn:
			default:
			}
		},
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

	var postMu sync.Mutex
	var postCount int
	post := func(fn func()) {
		postMu.Lock()
		postCount++
		fn()
		postMu.Unlock()
	}

	s, err := ConnectCompanion(context.Background(), ln.Addr().String(), companion.Options{
		ClientName:        "TestClient",
		Token:             "secret-token",
		MaxFPS:            120,
		VerifyCertificate: func([]*x509.Certificate, error) error { return nil },
	}, mf.Auto, post)
	if err != nil {
		t.Fatalf("ConnectCompanion: %v", err)
	}
	s.disableAudioDevice = true

	var gatherResults []companion.GatherResult
	var gatherMu sync.Mutex
	s.OnGatherResult = func(r companion.GatherResult) {
		gatherMu.Lock()
		gatherResults = append(gatherResults, r)
		gatherMu.Unlock()
	}
	var gotClip atomic.Value
	s.OnClipboard = func(text string) { gotClip.Store(text) }

	runDone := make(chan error, 1)
	go func() { runDone <- s.Run() }()

	if !s.IsCompanion() || !s.Encrypted() || s.SecurityKind() != "MDP · TLS 1.3" {
		t.Fatalf("session flags: companion=%v encrypted=%v kind=%q", s.IsCompanion(), s.Encrypted(), s.SecurityKind())
	}
	if s.CompanionRefreshHz() != 120 || !s.CompanionVirtual() || !s.DisplayConfigurationAvailable() {
		t.Fatalf("initial display state: hz=%d virtual=%v dispCfg=%v",
			s.CompanionRefreshHz(), s.CompanionVirtual(), s.DisplayConfigurationAvailable())
	}
	if capFPS := s.video.showCap(); capFPS != 0 {
		t.Fatalf("videoPipe showCap = %d at 120 Hz, want 0 (uncapped)", capFPS)
	}

	sc := <-h.connCh

	// 1. Video frames: H.264 then HEVC mid-session codec switch.
	h264AU := []byte{0, 0, 0, 1, 0x65, 0x11, 0x22}
	if err := sc.SendVideoFrame(companion.VideoFrame{
		PTSUs: 1000, Codec: companion.CodecH264, Chroma: companion.Chroma420,
		Flags: companion.VideoFlagKeyframe, Width: 100, Height: 50, Data: h264AU,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "H.264 decode", func() bool {
		decMu.Lock()
		defer decMu.Unlock()
		return len(decCalls) >= 1 && decCalls[0].codec == media.H264
	})
	decMu.Lock()
	if !bytes.Equal(decCalls[0].annexB, h264AU) {
		t.Errorf("H.264 AnnexB = %x, want %x (no double start code)", decCalls[0].annexB, h264AU)
	}
	decMu.Unlock()

	hevcAU := []byte{0, 0, 0, 1, 0x26, 0x01, 0xaa}
	if err := sc.SendVideoFrame(companion.VideoFrame{
		PTSUs: 2000, Codec: companion.CodecHEVC, Chroma: companion.Chroma444,
		Flags: companion.VideoFlagKeyframe, Width: 101, Height: 51, Data: hevcAU,
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "HEVC decode after codec switch", func() bool {
		decMu.Lock()
		defer decMu.Unlock()
		return len(decCalls) >= 2 && decCalls[1].codec == media.HEVC
	})
	if decCreates.Load() < 2 {
		t.Errorf("decoder recreations = %d, want >= 2 on codec change", decCreates.Load())
	}
	waitFor(t, "Media updated", func() bool {
		postMu.Lock()
		defer postMu.Unlock()
		return s.Media != "" && s.MediaDecoder.GPU == "FakeGPU"
	})

	// 2. Audio PCM buffer + invalid frame ignored + format recreation.
	pcm := make([]byte, 8)
	binary.LittleEndian.PutUint16(pcm[0:2], 0x4000)
	binary.LittleEndian.PutUint16(pcm[2:4], 0xc000)
	if err := sc.SendAudioFrame(companion.AudioFrame{SampleRate: 0, Channels: 2, Format: companion.AudioPCM16LE, Data: pcm}); err != nil {
		t.Fatal(err)
	}
	if err := sc.SendAudioFrame(companion.AudioFrame{SampleRate: 48000, Channels: 2, Format: companion.AudioPCM16LE, Data: pcm}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "48kHz PCM buffer created", func() bool {
		s.compMu.Lock()
		defer s.compMu.Unlock()
		return s.compAudio != nil && s.compAudioRate == 48000 && s.compAudioCh == 2
	})
	s.compMu.Lock()
	audioBuf := s.compAudio
	s.compMu.Unlock()
	out := make([]float32, 2)
	if n, err := audioBuf.Read(out); err != nil || n != 2 || out[0] != 0.5 || out[1] != -0.5 {
		t.Fatalf("audio Read = (%d, %v, %v), want (2, [0.5 -0.5], nil)", n, out, err)
	}

	// 3. DisplayChanged.
	if err := sc.SendDisplayChanged(companion.DisplayChanged{PixelW: 2560, PixelH: 1440, ScaleMilli: 2000, RefreshHz: 60, Virtual: false}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "DisplayChanged applied", func() bool {
		return s.CompanionRefreshHz() == 60 && !s.CompanionVirtual()
	})

	// 4. SetDesktopSize -> ConfigureDisplay.
	s.SetDesktopSize(1920, 1080, 2)
	waitFor(t, "ConfigureDisplay received", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.displays) == 1
	})
	h.mu.Lock()
	if got := h.displays[0]; got != (companion.ConfigureDisplay{LogicalW: 960, LogicalH: 540, ScaleMilli: 2000, RefreshHz: 120}) {
		t.Errorf("ConfigureDisplay = %+v", got)
	}
	h.mu.Unlock()

	// 5. GatherWindows & restore -> GatherResult updates CompanionGathered + callback.
	if err := s.GatherWindows(false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "GatherWindows result", func() bool {
		return s.CompanionGathered()
	})
	if err := s.GatherWindows(true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Restore windows result", func() bool {
		return !s.CompanionGathered()
	})
	gatherMu.Lock()
	if len(gatherResults) != 2 || gatherResults[0].Moved != 3 || gatherResults[1].Restored != 3 {
		t.Errorf("gatherResults = %+v", gatherResults)
	}
	gatherMu.Unlock()

	// 6. SendTouch.
	wantTouch := []companion.TouchContact{{ContactID: 7, Phase: companion.TouchBegan, X: 0.25, Y: 0.75, Pressure: 1}}
	if err := s.SendTouch(wantTouch); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "TouchEvent received", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.touches) == 1
	})
	h.mu.Lock()
	if !slices.Equal(h.touches[0], wantTouch) {
		t.Errorf("touches[0] = %+v, want %+v", h.touches[0], wantTouch)
	}
	h.mu.Unlock()

	// The host's cursor becomes the session's sprite, which hides the local one.
	if sc.Hello().Caps&companion.CapCursorShape == 0 {
		t.Error("client does not advertise CapCursorShape")
	}
	if err := sc.SendCursorShape(companion.CursorShape{
		Width: 3, Height: 2, HotX: 2, HotY: 1, Pix: bytes.Repeat([]byte{255}, 3*2*4),
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "cursor shape", func() bool {
		postMu.Lock()
		defer postMu.Unlock()
		if s.CursorImage == nil {
			return false
		}
		w, h := s.CursorImage.Size()
		return w == 3 && h == 2 && s.Hotspot == image.Pt(2, 1)
	})

	// 7. Pointer (normalized coords + RFB->Companion button mapping), Scroll, Key, Keyframe, Clipboard.
	// Note DisplayChanged above set size to 2560x1440.
	s.Pointer(0, 0, 0)
	s.Pointer(1, 2559, 1439) // RFB left (1) -> Companion 0x01, Down at (1, 1)
	s.Pointer(4, 0, 0)       // RFB right (4) -> Companion 0x02, Down at (0, 0)
	s.Pointer(2, 0, 0)       // RFB middle (2) -> Companion 0x04, Down
	s.Pointer(0, 0, 0)       // Up
	s.Scroll(1.5, -2.5, 2)
	s.Key(0x1e, 'a', true)
	s.RequestKeyframe()
	s.SetClipboard("hello companion")
	if err := sc.SendClipboard("hello from mac"); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "input/clipboard/keyframe received", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.pointers) == 5 && len(h.scrolls) == 1 && len(h.keys) == 1 && h.keyframes >= 1 && len(h.clips) == 1 && gotClip.Load() == "hello from mac"
	})
	h.mu.Lock()
	if p := h.pointers[1]; p.X != 1 || p.Y != 1 || p.Buttons != 0x01 || p.Kind != companion.PointerDown {
		t.Errorf("left down pointer = %+v", p)
	}
	if p := h.pointers[2]; p.Buttons != 0x02 || p.Kind != companion.PointerDown {
		t.Errorf("right down pointer = %+v", p)
	}
	if p := h.pointers[3]; p.Buttons != 0x04 || p.Kind != companion.PointerDown {
		t.Errorf("middle down pointer = %+v", p)
	}
	if p := h.pointers[4]; p.Buttons != 0 || p.Kind != companion.PointerUp {
		t.Errorf("release pointer = %+v", p)
	}
	if scEv := h.scrolls[0]; scEv.DX != 1.5 || scEv.DY != -2.5 || scEv.Phase != 2 {
		t.Errorf("scroll = %+v", scEv)
	}
	if k := h.keys[0]; k.KeySym != 'a' || k.ScanCode != 0x1e || !k.Down {
		t.Errorf("key = %+v", k)
	}
	if h.clips[0] != "hello companion" {
		t.Errorf("clip = %q, want %q", h.clips[0], "hello companion")
	}
	h.mu.Unlock()

	// 8. Clean shutdown.
	s.Close()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned %v, want nil after Close", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit after Close")
	}
	s.compMu.Lock()
	audioNil := s.compAudio == nil
	s.compMu.Unlock()
	if !audioNil {
		t.Error("compAudio was not cleaned up after Close/Run")
	}
}

func TestCompanionAudioValidationAndAlignment(t *testing.T) {
	s := &Session{
		done:               make(chan struct{}),
		disableAudioDevice: true,
	}
	defer s.closeCompanionAudio()

	// Out-of-range sample rates and channel counts must be rejected without creating compAudio.
	invalid := []companion.AudioFrame{
		{SampleRate: 0, Channels: 2, Format: companion.AudioPCM16LE, Data: make([]byte, 8)},
		{SampleRate: 7999, Channels: 2, Format: companion.AudioPCM16LE, Data: make([]byte, 8)},
		{SampleRate: 192001, Channels: 2, Format: companion.AudioPCM16LE, Data: make([]byte, 8)},
		{SampleRate: 48000, Channels: 0, Format: companion.AudioPCM16LE, Data: make([]byte, 8)},
		{SampleRate: 48000, Channels: 9, Format: companion.AudioPCM16LE, Data: make([]byte, 36)},
		{SampleRate: 48000, Channels: 2, Format: companion.AudioPCM16LE, Data: make([]byte, 3)}, // < 1 frame (4 bytes)
	}
	for _, f := range invalid {
		s.onCompanionAudio(f)
		if s.compAudio != nil {
			t.Fatalf("expected invalid audio frame %+v to be ignored", f)
		}
	}

	// 10 bytes at 2ch S16LE (frameBytes=4) must trim trailing 2 bytes and write 2 whole frames (4 samples).
	pcm := make([]byte, 10)
	binary.LittleEndian.PutUint16(pcm[0:2], 0x4000) // +0.5
	binary.LittleEndian.PutUint16(pcm[2:4], 0xc000) // -0.5
	binary.LittleEndian.PutUint16(pcm[4:6], 0x2000) // +0.25
	binary.LittleEndian.PutUint16(pcm[6:8], 0xe000) // -0.25
	pcm[8], pcm[9] = 0xde, 0xad
	s.onCompanionAudio(companion.AudioFrame{
		SampleRate: 48000,
		Channels:   2,
		Format:     companion.AudioPCM16LE,
		Data:       pcm,
	})
	if s.compAudio == nil {
		t.Fatal("expected compAudio to be created for valid frame")
	}
	out := make([]float32, 6)
	n, err := s.compAudio.Read(out)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := []float32{0.5, -0.5, 0.25, -0.25}
	if n != len(want) {
		t.Fatalf("Read count = %d, want %d (got %v)", n, len(want), out[:n])
	}
	for i := range want {
		if out[i] != want[i] {
			t.Errorf("sample[%d] = %v, want %v", i, out[i], want[i])
		}
	}
}

func TestCompanionSendTouchRotation(t *testing.T) {
	cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := &recordingCompanionServer{connCh: make(chan *companion.ServerConn, 1)}
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig: companion.ServerTLSConfig(cert),
		Token:     "tok",
		Welcome: companion.Welcome{
			Caps:      companion.CapH264 | companion.CapCoreHIDTouch,
			PixelW:    101,
			PixelH:    51,
			RefreshHz: 60,
		},
		Handler: h,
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
		Token:             "tok",
		VerifyCertificate: func([]*x509.Certificate, error) error { return nil },
	}, mf.Auto, func(fn func()) { fn() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	go func() { _ = s.Run() }()

	const sw, sh = 101, 51
	for i, deg := range []int{0, 90, 180, 270} {
		s.SetRotation(deg)
		dw, dh := sw, sh
		if deg%180 != 0 {
			dw, dh = sh, sw
		}
		sx, sy := 20, 40
		var dx, dy int
		switch deg {
		case 90:
			dx, dy = sh-1-sy, sx
		case 180:
			dx, dy = sw-1-sx, sh-1-sy
		case 270:
			dx, dy = sy, sw-1-sx
		default:
			dx, dy = sx, sy
		}
		// Cross-check against unrotatePoint.
		gx, gy := unrotatePoint(dx, dy, dw, dh, deg)
		if gx != sx || gy != sy {
			t.Fatalf("%d°: unrotatePoint mismatch: got (%d,%d), want (%d,%d)", deg, gx, gy, sx, sy)
		}
		nx := float32(dx) / float32(dw-1)
		ny := float32(dy) / float32(dh-1)
		contacts := []companion.TouchContact{{
			ContactID: uint16(i + 1),
			Phase:     companion.TouchBegan,
			X:         nx,
			Y:         ny,
			Pressure:  1,
		}}
		if err := s.SendTouch(contacts); err != nil {
			t.Fatalf("%d°: SendTouch: %v", deg, err)
		}
		// Mutate caller slice immediately to verify SendTouch clones before queueing.
		contacts[0].X = -999
		contacts[0].Y = -999

		wantX := float32(sx) / float32(sw-1)
		wantY := float32(sy) / float32(sh-1)
		waitFor(t, "touch event received", func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.touches) == i+1
		})
		h.mu.Lock()
		got := h.touches[i][0]
		h.mu.Unlock()
		if math.Abs(float64(got.X-wantX)) > 1e-5 || math.Abs(float64(got.Y-wantY)) > 1e-5 {
			t.Errorf("%d°: got (%.5f, %.5f), want (%.5f, %.5f)", deg, got.X, got.Y, wantX, wantY)
		}
	}
}

func TestCompanionEmptyAnnexBAndNoCodecDoesNotLatch(t *testing.T) {
	cert, _, err := companion.GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := &recordingCompanionServer{connCh: make(chan *companion.ServerConn, 1)}
	srv, err := companion.NewServer(companion.ServerConfig{
		TLSConfig: companion.ServerTLSConfig(cert),
		Token:     "tok",
		Welcome: companion.Welcome{
			Caps:      companion.CapH264 | companion.CapHEVC,
			PixelW:    64,
			PixelH:    64,
			RefreshHz: 60,
		},
		Handler: h,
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
		Token:             "tok",
		VerifyCertificate: func([]*x509.Certificate, error) error { return nil },
	}, mf.Auto, func(fn func()) { fn() })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	go func() { _ = s.Run() }()

	s.onCompanionVideo(companion.VideoFrame{
		Codec:  companion.CodecH264,
		Width:  64,
		Height: 64,
		Data:   []byte{0, 0, 0, 1},
	})
	if got := len(s.video.units); got != 0 {
		t.Fatalf("start-code-only frame pushed %d units, want 0", got)
	}

	var gotErr error
	s.OnMediaFallback = func(err error) { gotErr = err }
	wantErr := errors.New("no decoder")
	s.video.noCodec(wantErr)
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("OnMediaFallback err = %v, want %v", gotErr, wantErr)
	}
	if s.mediaOff.Load() {
		t.Fatal("Companion noCodec must not permanently latch mediaOff")
	}
}
