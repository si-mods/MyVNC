// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("decode hex %q: %v", s, err)
	}
	return b
}

func fixedNonce(start byte) [32]byte {
	var n [32]byte
	for i := range n {
		n[i] = start + byte(i)
	}
	return n
}

func TestGoldenVectors(t *testing.T) {
	const (
		token          = "myvnc-test-token-42"
		wantCliProofHx = "12de9bdf37547fa0c14750fd6bc548ff2daf00042b851d57130f81300f725a64"
		wantSrvProofHx = "829fadc094dde85db4523895d4cd70d8925bded4a4ed0ca95ac32ee5193fa242"
		wantHelloHx    = "0001000001ff05e803d607d00078000957696e31312d446576"
		wantHelloFrmHx = "4d59433101000000000000190001000001ff05e803d607d00078000957696e31312d446576"
		wantAuthHx     = "404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f12de9bdf37547fa0c14750fd6bc548ff2daf00042b851d57130f81300f725a64"
		wantVideoHx    = "00000000075bcd15010101000bd007ac000000016742001f"
		wantTouchHx    = "02000000000700003e8000003f4000003f000000002a03003f0000003e8000003f800000"
	)

	sNonce := fixedNonce(0x10)
	cNonce := fixedNonce(0x40)

	gotCliProof := ComputeClientProof(token, sNonce, cNonce)
	if hex.EncodeToString(gotCliProof[:]) != wantCliProofHx {
		t.Fatalf("client proof = %x, want %s", gotCliProof, wantCliProofHx)
	}
	if !VerifyProof(gotCliProof, [32]byte(mustHex(t, wantCliProofHx))) {
		t.Fatal("VerifyProof rejected matching client proof")
	}
	badProof := gotCliProof
	badProof[31] ^= 1
	if VerifyProof(gotCliProof, badProof) {
		t.Fatal("VerifyProof accepted tampered proof")
	}

	gotSrvProof := ComputeServerProof(token, cNonce, sNonce)
	if hex.EncodeToString(gotSrvProof[:]) != wantSrvProofHx {
		t.Fatalf("server proof = %x, want %s", gotSrvProof, wantSrvProofHx)
	}

	allCaps := CapH264 | CapHEVC | CapChroma444 | Cap120Hz | CapVirtualDisplay |
		CapAudioPCM | CapWindowGather | CapCoreHIDTouch | CapClipboard
	helloBytes, err := MarshalHello(Hello{
		Version:    ProtocolVersion,
		Caps:       allCaps,
		LogicalW:   1512,
		LogicalH:   982,
		ScaleMilli: 2000,
		MaxFPS:     120,
		ClientName: "Win11-Dev",
	})
	if err != nil {
		t.Fatalf("MarshalHello: %v", err)
	}
	if hex.EncodeToString(helloBytes) != wantHelloHx {
		t.Fatalf("hello = %x, want %s", helloBytes, wantHelloHx)
	}
	var frameBuf bytes.Buffer
	if err := WriteFrame(&frameBuf, MsgHello, 0, helloBytes); err != nil {
		t.Fatalf("WriteFrame(Hello): %v", err)
	}
	if hex.EncodeToString(frameBuf.Bytes()) != wantHelloFrmHx {
		t.Fatalf("hello frame = %x, want %s", frameBuf.Bytes(), wantHelloFrmHx)
	}

	authBytes := MarshalAuth(Auth{ClientNonce: cNonce, ClientProof: gotCliProof})
	if hex.EncodeToString(authBytes) != wantAuthHx {
		t.Fatalf("auth = %x, want %s", authBytes, wantAuthHx)
	}

	vfBytes, err := MarshalVideoFrame(VideoFrame{
		PTSUs:  123456789,
		Codec:  CodecH264,
		Chroma: Chroma444,
		Flags:  VideoFlagKeyframe,
		Width:  3024,
		Height: 1964,
		Data:   mustHex(t, "000000016742001f"),
	})
	if err != nil {
		t.Fatalf("MarshalVideoFrame: %v", err)
	}
	if hex.EncodeToString(vfBytes) != wantVideoHx {
		t.Fatalf("video frame = %x, want %s", vfBytes, wantVideoHx)
	}

	touchBytes, err := MarshalTouchEvent([]TouchContact{
		{ContactID: 7, Phase: TouchBegan, X: 0.25, Y: 0.75, Pressure: 0.5},
		{ContactID: 42, Phase: TouchEnded, X: 0.5, Y: 0.25, Pressure: 1.0},
	})
	if err != nil {
		t.Fatalf("MarshalTouchEvent: %v", err)
	}
	if hex.EncodeToString(touchBytes) != wantTouchHx {
		t.Fatalf("touch = %x, want %s", touchBytes, wantTouchHx)
	}
}

func TestRoundTripAllMessages(t *testing.T) {
	sNonce := fixedNonce(0x01)
	cNonce := fixedNonce(0x21)
	proof := ComputeClientProof("tok", sNonce, cNonce)

	t.Run("Hello", func(t *testing.T) {
		want := Hello{Version: 1, Caps: CapH264 | CapClipboard, LogicalW: 1920, LogicalH: 1080, ScaleMilli: 1500, MaxFPS: 120, ClientName: "测试客户端"}
		b, err := MarshalHello(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalHello(b)
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("Welcome", func(t *testing.T) {
		want := Welcome{Version: 1, Caps: CapHEVC | Cap120Hz, PixelW: 3024, PixelH: 1964, ScaleMilli: 2000, RefreshHz: 120, ServerNonce: sNonce, HostName: "MacBook-Pro", OSVersion: "macOS 15.2"}
		b, err := MarshalWelcome(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalWelcome(b)
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("Auth", func(t *testing.T) {
		want := Auth{ClientNonce: cNonce, ClientProof: proof}
		got, err := UnmarshalAuth(MarshalAuth(want))
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("AuthResult", func(t *testing.T) {
		want := AuthResult{OK: false, ServerProof: proof, Reason: "bad token"}
		b, err := MarshalAuthResult(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalAuthResult(b)
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("VideoFrame", func(t *testing.T) {
		want := VideoFrame{PTSUs: 999999, Codec: CodecHEVC, Chroma: Chroma420, Flags: VideoFlagKeyframe, Width: 2560, Height: 1440, Data: []byte{0, 0, 0, 1, 0x40, 0x01}}
		b, err := MarshalVideoFrame(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalVideoFrame(b)
		if err != nil || !reflect.DeepEqual(got, want) || !got.Keyframe() {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("AudioFrame", func(t *testing.T) {
		want := AudioFrame{PTSUs: 1234, SampleRate: 48000, Channels: 2, Format: AudioPCM16LE, Data: []byte{1, 2, 3, 4, 5, 6, 7, 8}}
		b, err := MarshalAudioFrame(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalAudioFrame(b)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
		// Default zero Format to AudioPCM16LE on marshal.
		b2, err := MarshalAudioFrame(AudioFrame{PTSUs: 1234, SampleRate: 48000, Channels: 2, Data: want.Data})
		if err != nil || !bytes.Equal(b, b2) {
			t.Fatalf("default format marshal mismatch: err=%v", err)
		}
	})
	t.Run("ConfigureDisplay", func(t *testing.T) {
		want := ConfigureDisplay{LogicalW: 1728, LogicalH: 1117, ScaleMilli: 2000, RefreshHz: 120, Flags: 3}
		got, err := UnmarshalConfigureDisplay(MarshalConfigureDisplay(want))
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("DisplayChanged", func(t *testing.T) {
		want := DisplayChanged{PixelW: 3456, PixelH: 2234, ScaleMilli: 2000, RefreshHz: 120, Virtual: true}
		got, err := UnmarshalDisplayChanged(MarshalDisplayChanged(want))
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("GatherWindows", func(t *testing.T) {
		for _, restore := range []bool{false, true} {
			want := GatherWindows{Restore: restore}
			got, err := UnmarshalGatherWindows(MarshalGatherWindows(want))
			if err != nil || got != want {
				t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
			}
		}
	})
	t.Run("GatherResult", func(t *testing.T) {
		want := GatherResult{Moved: 5, Restored: 2, Status: GatherNoVirtualDisplay}
		b, err := MarshalGatherResult(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalGatherResult(b)
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("PointerEvent", func(t *testing.T) {
		want := PointerEvent{X: 123.5, Y: 456.25, Buttons: 1, Kind: PointerDown}
		b, err := MarshalPointerEvent(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalPointerEvent(b)
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("ScrollEvent", func(t *testing.T) {
		want := ScrollEvent{DX: -2.5, DY: 14.75, Phase: 4}
		got, err := UnmarshalScrollEvent(MarshalScrollEvent(want))
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("KeyEvent", func(t *testing.T) {
		want := KeyEvent{KeySym: 0x0041, ScanCode: 0x1e, Down: true, Mods: 0x05}
		got, err := UnmarshalKeyEvent(MarshalKeyEvent(want))
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("TouchEvent", func(t *testing.T) {
		want := []TouchContact{
			{ContactID: 1, Phase: TouchBegan, X: 0.1, Y: 0.2, Pressure: 0.3},
			{ContactID: 2, Phase: TouchStationary, X: 0.4, Y: 0.5, Pressure: 0.6},
			{ContactID: 3, Phase: TouchCancelled, X: 0.7, Y: 0.8, Pressure: 0.9},
		}
		b, err := MarshalTouchEvent(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalTouchEvent(b)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("Clipboard", func(t *testing.T) {
		want := "Hello 你好 📋"
		b, err := MarshalClipboard(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalClipboard(b)
		if err != nil || got != want {
			t.Fatalf("got=%q err=%v want=%q", got, err, want)
		}
	})
	t.Run("RequestKeyframe", func(t *testing.T) {
		if err := UnmarshalRequestKeyframe(MarshalRequestKeyframe()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Feedback", func(t *testing.T) {
		want := Feedback{RTTMs: 12, TargetBitrateKbps: 25000, MaxFPS: 120, QueueDepth: 3, LossPermille: 5}
		got, err := UnmarshalFeedback(MarshalFeedback(want))
		if err != nil || got != want {
			t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
		}
	})
	t.Run("PingPong", func(t *testing.T) {
		const ts uint64 = 0x0102030405060708
		gotPing, err := UnmarshalPing(MarshalPing(ts))
		if err != nil || gotPing != ts {
			t.Fatalf("ping got=%x err=%v want=%x", gotPing, err, ts)
		}
		gotPong, err := UnmarshalPong(MarshalPong(ts))
		if err != nil || gotPong != ts {
			t.Fatalf("pong got=%x err=%v want=%x", gotPong, err, ts)
		}
	})
}

func TestFrameValidationAndLargePayload(t *testing.T) {
	// Clean EOF at frame boundary.
	if _, err := ReadFrame(bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Fatalf("empty reader err = %v, want io.EOF", err)
	}

	// Truncated header.
	if _, err := ReadFrame(bytes.NewReader([]byte("MYC1\x01"))); !errors.Is(err, ErrTruncated) {
		t.Fatalf("truncated header err = %v, want ErrTruncated", err)
	}

	// Invalid magic.
	if _, err := ReadFrame(bytes.NewReader([]byte("NOPE\x01\x00\x00\x00\x00\x00\x00\x00"))); !errors.Is(err, ErrInvalidMagic) {
		t.Fatalf("bad magic err = %v, want ErrInvalidMagic", err)
	}

	// Oversized frame header rejected without reading payload.
	var hdr [FrameHeaderSize]byte
	copy(hdr[0:4], "MYC1")
	binary.BigEndian.PutUint32(hdr[8:12], MaxPayloadSize+1)
	if _, err := ReadFrame(bytes.NewReader(hdr[:])); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized read err = %v, want ErrFrameTooLarge", err)
	}

	// Oversized write rejected.
	if err := WriteFrame(io.Discard, MsgVideoFrame, 0, make([]byte, MaxPayloadSize+1)); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized write err = %v, want ErrFrameTooLarge", err)
	}

	// Truncated payload.
	binary.BigEndian.PutUint32(hdr[8:12], 10)
	if _, err := ReadFrame(bytes.NewReader(append(hdr[:], 1, 2, 3))); !errors.Is(err, ErrTruncated) {
		t.Fatalf("truncated payload err = %v, want ErrTruncated", err)
	}

	// Large payload (> 64 KiB) hits split write path.
	big := bytes.Repeat([]byte{0xab}, 128<<10)
	var buf bytes.Buffer
	if err := WriteFrame(&buf, MsgVideoFrame, 0x05, big); err != nil {
		t.Fatalf("WriteFrame(big): %v", err)
	}
	fr, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame(big): %v", err)
	}
	if fr.Type != MsgVideoFrame || fr.Flags != 0x05 || !bytes.Equal(fr.Payload, big) {
		t.Fatalf("big frame mismatch: type=%d flags=%d len=%d", fr.Type, fr.Flags, len(fr.Payload))
	}
}

func TestMalformedPayloads(t *testing.T) {
	if _, err := UnmarshalHello([]byte{0, 1}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short hello: %v", err)
	}
	if _, err := UnmarshalHello(append(make([]byte, 16), 0xff)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("trailing hello: %v", err)
	}
	if _, err := MarshalHello(Hello{ClientName: string([]byte{0xff})}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid utf8 hello: %v", err)
	}
	if _, err := UnmarshalWelcome(make([]byte, 10)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short welcome: %v", err)
	}
	if _, err := UnmarshalAuth(make([]byte, 63)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short auth: %v", err)
	}
	badAuthRes := make([]byte, 36)
	badAuthRes[0] = 2
	if _, err := UnmarshalAuthResult(badAuthRes); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid auth result OK: %v", err)
	}
	badVideo := make([]byte, 16)
	badVideo[8] = 99
	if _, err := UnmarshalVideoFrame(badVideo); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid video codec: %v", err)
	}
	badVideo[8] = CodecH264
	badVideo[9] = 99
	if _, err := UnmarshalVideoFrame(badVideo); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid video chroma: %v", err)
	}
	badAudio := make([]byte, 16)
	badAudio[13] = 2
	if _, err := UnmarshalAudioFrame(badAudio); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid audio format: %v", err)
	}
	if _, err := UnmarshalConfigureDisplay(make([]byte, 9)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short configure display: %v", err)
	}
	badDisp := make([]byte, 10)
	badDisp[8] = 2
	if _, err := UnmarshalDisplayChanged(badDisp); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid display virtual: %v", err)
	}
	if _, err := UnmarshalGatherWindows([]byte{2, 0}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid gather restore: %v", err)
	}
	if _, err := UnmarshalGatherResult([]byte{0, 0, 0, 0, 3, 0}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid gather status: %v", err)
	}
	if _, err := MarshalGatherResult(GatherResult{Status: 9}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("marshal invalid gather status: %v", err)
	}
	badPtr := make([]byte, 12)
	badPtr[9] = 9
	if _, err := UnmarshalPointerEvent(badPtr); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid pointer kind: %v", err)
	}
	if _, err := MarshalPointerEvent(PointerEvent{Kind: 9}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("marshal invalid pointer kind: %v", err)
	}
	if _, err := UnmarshalScrollEvent(make([]byte, 4)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short scroll: %v", err)
	}
	badKey := make([]byte, 12)
	badKey[8] = 2
	if _, err := UnmarshalKeyEvent(badKey); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid key down: %v", err)
	}
	if _, err := UnmarshalTouchEvent([]byte{1, 0, 0, 0}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("truncated touch: %v", err)
	}
	if _, err := MarshalTouchEvent(make([]TouchContact, 256)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("too many touch contacts: %v", err)
	}
	if _, err := MarshalTouchEvent([]TouchContact{{Phase: 9}}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid touch phase: %v", err)
	}
	if _, err := MarshalClipboard(string([]byte{0xff, 0xfe})); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid utf8 clipboard marshal: %v", err)
	}
	if _, err := UnmarshalClipboard([]byte{0xff, 0xfe}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid utf8 clipboard unmarshal: %v", err)
	}
	if _, err := MarshalClipboard(string(make([]byte, MaxClipboardSize+1))); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized clipboard marshal: %v", err)
	}
	if _, err := UnmarshalClipboard(make([]byte, MaxClipboardSize+1)); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized clipboard unmarshal: %v", err)
	}
	if err := UnmarshalRequestKeyframe([]byte{1}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("non-empty request keyframe: %v", err)
	}
	if _, err := UnmarshalFeedback(make([]byte, 11)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short feedback: %v", err)
	}
	if _, err := UnmarshalPing(make([]byte, 7)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("short ping: %v", err)
	}
	if _, err := UnmarshalPong(make([]byte, 9)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("bad pong: %v", err)
	}
}

type testClientHandler struct {
	mu       sync.Mutex
	videos   []VideoFrame
	audios   []AudioFrame
	displays []DisplayChanged
	gathers  []GatherResult
	clips    []string
	done     chan struct{}
	wantClip int
}

func (h *testClientHandler) OnVideoFrame(f VideoFrame) {
	cp := f
	cp.Data = slices.Clone(f.Data)
	h.mu.Lock()
	h.videos = append(h.videos, cp)
	h.mu.Unlock()
}

func (h *testClientHandler) OnAudioFrame(f AudioFrame) {
	cp := f
	cp.Data = slices.Clone(f.Data)
	h.mu.Lock()
	h.audios = append(h.audios, cp)
	h.mu.Unlock()
}

func (h *testClientHandler) OnDisplayChanged(d DisplayChanged) {
	h.mu.Lock()
	h.displays = append(h.displays, d)
	h.mu.Unlock()
}

func (h *testClientHandler) OnGatherResult(r GatherResult) {
	h.mu.Lock()
	h.gathers = append(h.gathers, r)
	h.mu.Unlock()
}

func (h *testClientHandler) OnClipboard(text string) {
	h.mu.Lock()
	h.clips = append(h.clips, text)
	var done chan struct{}
	if h.wantClip > 0 && len(h.clips) >= h.wantClip && h.done != nil {
		done = h.done
		h.done = nil
	}
	h.mu.Unlock()
	if done != nil {
		close(done)
	}
}

func (h *testClientHandler) OnCursorShape(CursorShape) {}

type testServerHandler struct {
	mu         sync.Mutex
	configs    []ConfigureDisplay
	gathers    []GatherWindows
	pointers   []PointerEvent
	scrolls    []ScrollEvent
	keys       []KeyEvent
	touches    [][]TouchContact
	clips      []string
	keyframes  int
	feedbacks  []Feedback
	audios     []AudioFrame
	allChecked chan struct{}
}

func (h *testServerHandler) checkDoneLocked() {
	if h.allChecked != nil &&
		len(h.configs) == 1 &&
		len(h.gathers) == 2 &&
		len(h.pointers) == 1 &&
		len(h.scrolls) == 1 &&
		len(h.keys) == 1 &&
		len(h.touches) == 1 &&
		len(h.clips) == 1 &&
		h.keyframes == 1 &&
		len(h.feedbacks) == 1 &&
		len(h.audios) == 1 {
		close(h.allChecked)
		h.allChecked = nil
	}
}

func (h *testServerHandler) OnConfigureDisplay(sc *ServerConn, cfg ConfigureDisplay) {
	h.mu.Lock()
	h.configs = append(h.configs, cfg)
	h.checkDoneLocked()
	h.mu.Unlock()
	_ = sc.SendDisplayChanged(DisplayChanged{
		PixelW:     cfg.LogicalW * 2,
		PixelH:     cfg.LogicalH * 2,
		ScaleMilli: cfg.ScaleMilli,
		RefreshHz:  cfg.RefreshHz,
		Virtual:    true,
	})
}

func (h *testServerHandler) OnGatherWindows(sc *ServerConn, req GatherWindows) {
	h.mu.Lock()
	h.gathers = append(h.gathers, req)
	h.checkDoneLocked()
	h.mu.Unlock()
	res := GatherResult{Moved: 4, Status: GatherOK}
	if req.Restore {
		res = GatherResult{Restored: 4, Status: GatherOK}
	}
	_ = sc.SendGatherResult(res)
}

func (h *testServerHandler) OnPointer(_ *ServerConn, ev PointerEvent) {
	h.mu.Lock()
	h.pointers = append(h.pointers, ev)
	h.checkDoneLocked()
	h.mu.Unlock()
}

func (h *testServerHandler) OnScroll(_ *ServerConn, ev ScrollEvent) {
	h.mu.Lock()
	h.scrolls = append(h.scrolls, ev)
	h.checkDoneLocked()
	h.mu.Unlock()
}

func (h *testServerHandler) OnKey(_ *ServerConn, ev KeyEvent) {
	h.mu.Lock()
	h.keys = append(h.keys, ev)
	h.checkDoneLocked()
	h.mu.Unlock()
}

func (h *testServerHandler) OnTouch(_ *ServerConn, contacts []TouchContact) {
	h.mu.Lock()
	h.touches = append(h.touches, slices.Clone(contacts))
	h.checkDoneLocked()
	h.mu.Unlock()
}

func (h *testServerHandler) OnClipboard(sc *ServerConn, text string) {
	h.mu.Lock()
	h.clips = append(h.clips, text)
	h.checkDoneLocked()
	h.mu.Unlock()
	_ = sc.SendClipboard("echo:" + text)
}

func (h *testServerHandler) OnRequestKeyframe(_ *ServerConn) {
	h.mu.Lock()
	h.keyframes++
	h.checkDoneLocked()
	h.mu.Unlock()
}

func (h *testServerHandler) OnFeedback(_ *ServerConn, fb Feedback) {
	h.mu.Lock()
	h.feedbacks = append(h.feedbacks, fb)
	h.checkDoneLocked()
	h.mu.Unlock()
}

func (h *testServerHandler) OnAudio(_ *ServerConn, frame AudioFrame) {
	cp := frame
	cp.Data = slices.Clone(frame.Data)
	h.mu.Lock()
	h.audios = append(h.audios, cp)
	h.checkDoneLocked()
	h.mu.Unlock()
}

func startTestServer(t *testing.T, token string, sh ServerHandler, onConnect func(*ServerConn, Hello)) (string, string, *Server) {
	t.Helper()
	cert, fp, err := GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatalf("GenerateSelfSignedCert: %v", err)
	}
	srv, err := NewServer(ServerConfig{
		TLSConfig: ServerTLSConfig(cert),
		Token:     token,
		Welcome: Welcome{
			Caps:       CapH264 | CapHEVC | CapChroma444 | Cap120Hz | CapVirtualDisplay | CapAudioPCM | CapWindowGather | CapCoreHIDTouch | CapClipboard,
			PixelW:     3024,
			PixelH:     1964,
			ScaleMilli: 2000,
			RefreshHz:  120,
			HostName:   "TestMac",
			OSVersion:  "macOS 15.2",
		},
		Handler:   sh,
		OnConnect: onConnect,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; err != nil {
			t.Errorf("srv.Serve: %v", err)
		}
	})
	return ln.Addr().String(), fp, srv
}

func TestProbeAndAuthFlows(t *testing.T) {
	const token = "secret-pairing-token"
	addr, fp, _ := startTestServer(t, token, nil, nil)

	// Probe succeeds with nil VerifyCertificate and returns matching fingerprint.
	info, err := Probe(context.Background(), addr, Options{ClientName: "ProbeClient"})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info.Fingerprint != fp {
		t.Fatalf("Probe fingerprint = %s, want %s", info.Fingerprint, fp)
	}
	if info.Welcome.HostName != "TestMac" || info.Welcome.RefreshHz != 120 {
		t.Fatalf("unexpected welcome: %+v", info.Welcome)
	}
	if CertFingerprint(info.Cert) != fp {
		t.Fatalf("CertFingerprint mismatch")
	}

	tofu := func(certs []*x509.Certificate, verr error) error {
		if verr == nil {
			t.Error("expected self-signed verification error")
		}
		if CertFingerprint(certs[0]) != fp {
			return errors.New("fingerprint mismatch")
		}
		return nil
	}

	// Nil VerifyCertificate on Dial fails closed for self-signed cert.
	if _, err := Dial(context.Background(), addr, Options{Token: token}, nil); !errors.Is(err, ErrCertificateRejected) {
		t.Fatalf("Dial without VerifyCertificate err = %v, want ErrCertificateRejected", err)
	}

	// Rejected certificate fails cleanly.
	sentinel := errors.New("user denied cert")
	if _, err := Dial(context.Background(), addr, Options{
		Token: token,
		VerifyCertificate: func([]*x509.Certificate, error) error {
			return sentinel
		},
	}, nil); !errors.Is(err, ErrCertificateRejected) || !errors.Is(err, sentinel) {
		t.Fatalf("rejected cert err = %v, want ErrCertificateRejected wrapping sentinel", err)
	}

	// Wrong token returns typed ErrAuthFailed.
	if _, err := Dial(context.Background(), addr, Options{
		Token:             "wrong-token",
		VerifyCertificate: tofu,
	}, nil); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("wrong token err = %v, want ErrAuthFailed", err)
	} else {
		var ae *AuthError
		if !errors.As(err, &ae) || ae.Reason == "" {
			t.Fatalf("expected *AuthError with reason, got %T %v", err, err)
		}
	}

	// Missing token returns ErrAuthFailed.
	if _, err := Dial(context.Background(), addr, Options{
		VerifyCertificate: tofu,
	}, nil); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("missing token err = %v, want ErrAuthFailed", err)
	}

	// TokenFunc + OnPhase succeed.
	var phases []string
	cli, err := Dial(context.Background(), addr, Options{
		ClientName:        "Win11",
		VerifyCertificate: tofu,
		TokenFunc: func(w Welcome) (string, error) {
			if w.HostName != "TestMac" {
				return "", errors.New("unexpected host")
			}
			return token, nil
		},
		OnPhase: func(p string) { phases = append(phases, p) },
	}, nil)
	if err != nil {
		t.Fatalf("Dial with TokenFunc: %v", err)
	}
	defer func() { _ = cli.Close() }()
	if !cli.Encrypted() {
		t.Fatal("expected Encrypted() == true")
	}
	wantPhases := []string{"connecting", "securing", "authenticating"}
	if !slices.Equal(phases, wantPhases) {
		t.Fatalf("phases = %v, want %v", phases, wantPhases)
	}
}

func TestTamperedServerProofRejected(t *testing.T) {
	const token = "shared-token"
	cert, fp, err := GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLSConfig(cert))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := ReadFrame(conn); err != nil {
			return
		}
		w := Welcome{Version: ProtocolVersion, ServerNonce: fixedNonce(0x55), HostName: "Fake"}
		wb, _ := MarshalWelcome(w)
		_ = WriteFrame(conn, MsgWelcome, 0, wb)
		af, err := ReadFrame(conn)
		if err != nil {
			return
		}
		authMsg, err := UnmarshalAuth(af.Payload)
		if err != nil {
			return
		}
		proof := ComputeServerProof(token, authMsg.ClientNonce, w.ServerNonce)
		proof[0] ^= 0xff // tamper server proof
		rb, _ := MarshalAuthResult(AuthResult{OK: true, ServerProof: proof})
		_ = WriteFrame(conn, MsgAuthResult, 0, rb)
	}()

	_, err = Dial(context.Background(), ln.Addr().String(), Options{
		Token: token,
		VerifyCertificate: func(certs []*x509.Certificate, _ error) error {
			if CertFingerprint(certs[0]) != fp {
				return errors.New("fp mismatch")
			}
			return nil
		},
	}, nil)
	if !errors.Is(err, ErrServerAuthFailed) {
		t.Fatalf("tampered server proof err = %v, want ErrServerAuthFailed", err)
	}
	<-srvDone
}

func TestProbeDefaultTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	// Accept and stall without completing TLS handshake.
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	start := time.Now()
	_, err = Probe(context.Background(), ln.Addr().String(), Options{})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected Probe timeout error")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Probe timeout took %v, expected ~250ms", elapsed)
	}
	select {
	case c := <-accepted:
		_ = c.Close()
	default:
	}
}

func TestFullSessionStreamingInputAndRaceClose(t *testing.T) {
	const (
		token       = "stream-token"
		videoFrames = 120
	)
	allChecked := make(chan struct{})
	sh := &testServerHandler{allChecked: allChecked}
	streamDone := make(chan error, 1)
	var activeConnMu sync.Mutex
	var activeConn *ServerConn

	addr, fp, _ := startTestServer(t, token, sh, func(sc *ServerConn, _ Hello) {
		activeConnMu.Lock()
		activeConn = sc
		activeConnMu.Unlock()
		go func() {
			for i := range videoFrames {
				flags := uint8(0)
				if i%60 == 0 {
					flags = VideoFlagKeyframe
				}
				err := sc.SendVideoFrame(VideoFrame{
					PTSUs:  uint64(i) * 8333,
					Codec:  CodecHEVC,
					Chroma: Chroma444,
					Flags:  flags,
					Width:  3024,
					Height: 1964,
					Data:   []byte{0, 0, 0, 1, byte(i)},
				})
				if err != nil {
					streamDone <- err
					return
				}
				if i%10 == 0 {
					if err := sc.SendAudioFrame(AudioFrame{
						PTSUs:      uint64(i) * 8333,
						SampleRate: 48000,
						Channels:   2,
						Format:     AudioPCM16LE,
						Data:       []byte{byte(i), 0, byte(i), 0},
					}); err != nil {
						streamDone <- err
						return
					}
				}
			}
			streamDone <- nil
		}()
	})

	clipDone := make(chan struct{})
	ch := &testClientHandler{done: clipDone, wantClip: 1}
	cli, err := Dial(context.Background(), addr, Options{
		ClientName: "Win11",
		Token:      token,
		MaxFPS:     120,
		VerifyCertificate: func(certs []*x509.Certificate, _ error) error {
			if CertFingerprint(certs[0]) != fp {
				return errors.New("fp mismatch")
			}
			return nil
		},
	}, ch)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	cli.pingInterval = 15 * time.Millisecond

	runDone := make(chan error, 1)
	go func() {
		runDone <- cli.Run()
	}()

	// Exercise all client -> server messages.
	if err := cli.ConfigureDisplay(ConfigureDisplay{LogicalW: 1512, LogicalH: 982, ScaleMilli: 2000, RefreshHz: 120, Flags: 1}); err != nil {
		t.Fatal(err)
	}
	if err := cli.GatherWindows(false); err != nil {
		t.Fatal(err)
	}
	if err := cli.GatherWindows(true); err != nil {
		t.Fatal(err)
	}
	if err := cli.PointerEvent(PointerEvent{X: 100.5, Y: 200.5, Buttons: 1, Kind: PointerDown}); err != nil {
		t.Fatal(err)
	}
	if err := cli.ScrollEvent(ScrollEvent{DX: 1.5, DY: -3.5, Phase: 2}); err != nil {
		t.Fatal(err)
	}
	if err := cli.KeyEvent(KeyEvent{KeySym: 'a', ScanCode: 0x1e, Down: true, Mods: 1}); err != nil {
		t.Fatal(err)
	}
	if err := cli.TouchEvent([]TouchContact{{ContactID: 9, Phase: TouchMoved, X: 0.3, Y: 0.6, Pressure: 0.8}}); err != nil {
		t.Fatal(err)
	}
	if err := cli.RequestKeyframe(); err != nil {
		t.Fatal(err)
	}
	if err := cli.SendFeedback(Feedback{RTTMs: 5, TargetBitrateKbps: 30000, MaxFPS: 120, QueueDepth: 1, LossPermille: 0}); err != nil {
		t.Fatal(err)
	}
	if err := cli.SendAudio(AudioFrame{PTSUs: 42, SampleRate: 48000, Channels: 1, Format: AudioPCM16LE, Data: []byte{1, 2, 3, 4}}); err != nil {
		t.Fatal(err)
	}
	if err := cli.SendClipboard("hello macOS"); err != nil {
		t.Fatal(err)
	}

	// Wait for 120 Hz stream, server handlers, clipboard echo, and ping/pong RTT.
	if err := <-streamDone; err != nil {
		t.Fatalf("server stream: %v", err)
	}
	select {
	case <-clipDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for clipboard echo")
	}
	select {
	case <-allChecked:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for all server callbacks")
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ch.mu.Lock()
		nv := len(ch.videos)
		na := len(ch.audios)
		nd := len(ch.displays)
		ng := len(ch.gathers)
		ch.mu.Unlock()
		if nv == videoFrames && na == 12 && nd == 1 && ng == 2 && cli.RTT() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	ch.mu.Lock()
	if len(ch.videos) != videoFrames {
		t.Fatalf("received %d video frames, want %d", len(ch.videos), videoFrames)
	}
	if !ch.videos[0].Keyframe() || ch.videos[1].Keyframe() || !ch.videos[60].Keyframe() {
		t.Fatalf("unexpected keyframe pattern")
	}
	if len(ch.audios) != 12 {
		t.Fatalf("received %d audio frames, want 12", len(ch.audios))
	}
	if len(ch.displays) != 1 || ch.displays[0].PixelW != 3024 || !ch.displays[0].Virtual {
		t.Fatalf("unexpected displays: %+v", ch.displays)
	}
	if len(ch.gathers) != 2 || ch.gathers[0].Moved != 4 || ch.gathers[1].Restored != 4 {
		t.Fatalf("unexpected gathers: %+v", ch.gathers)
	}
	if len(ch.clips) != 1 || ch.clips[0] != "echo:hello macOS" {
		t.Fatalf("unexpected clips: %+v", ch.clips)
	}
	ch.mu.Unlock()

	if cli.RTT() <= 0 {
		t.Fatalf("expected positive RTT from keepalive ping/pong, got %v", cli.RTT())
	}

	// Concurrent Close() and sends under -race.
	var closeWG sync.WaitGroup
	for range 8 {
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			_ = cli.Close()
		}()
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			_ = cli.RequestKeyframe()
		}()
		activeConnMu.Lock()
		sc := activeConn
		activeConnMu.Unlock()
		if sc != nil {
			closeWG.Add(1)
			go func() {
				defer closeWG.Done()
				_ = sc.SendClipboard("concurrent")
			}()
		}
	}
	closeWG.Wait()

	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("cli.Run returned unexpected error after Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cli.Run did not exit after Close")
	}
}

func TestServerClosePreAuthAndConcurrentRace(t *testing.T) {
	cert, _, err := GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(ServerConfig{
		TLSConfig:        ServerTLSConfig(cert),
		Token:            "tok",
		HandshakeTimeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ln)
	}()

	// Client 1: raw TCP stuck before TLS ClientHello.
	c1, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()

	// Client 2: TLS handshake completed, stuck before MsgHello.
	c2, err := tls.Dial("tcp", addr, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	// Concurrent accept/close churn under -race.
	var dialWG sync.WaitGroup
	stopDial := make(chan struct{})
	for range 4 {
		dialWG.Add(1)
		go func() {
			defer dialWG.Done()
			for {
				select {
				case <-stopDial:
					return
				default:
				}
				c, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
				if err == nil {
					_ = c.Close()
				}
			}
		}()
	}

	time.Sleep(25 * time.Millisecond)
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- srv.Close()
	}()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(stopDial)
		dialWG.Wait()
		t.Fatal("Server.Close blocked waiting on pre-auth client")
	}
	close(stopDial)
	dialWG.Wait()

	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve returned error after Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not exit after Close")
	}
}

func TestPreAuthFrameLimitAndNoUpfrontAlloc(t *testing.T) {
	// Frame exceeding MaxHandshakePayloadSize is rejected immediately.
	var hdr [FrameHeaderSize]byte
	copy(hdr[0:4], "MYC1")
	hdr[4] = MsgHello
	binary.BigEndian.PutUint32(hdr[8:12], MaxHandshakePayloadSize+1)
	if _, err := readFrameLimit(bytes.NewReader(hdr[:]), MaxHandshakePayloadSize); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("readFrameLimit oversized err = %v, want ErrFrameTooLarge", err)
	}

	// Truncated 16 MiB header must not allocate 16 MiB upfront.
	binary.BigEndian.PutUint32(hdr[8:12], MaxPayloadSize)
	trunc := append(hdr[:], 0x01, 0x02, 0x03)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := ReadFrame(bytes.NewReader(trunc)); !errors.Is(err, ErrTruncated) {
		t.Fatalf("truncated 16MiB err = %v, want ErrTruncated", err)
	}
	runtime.ReadMemStats(&after)
	if delta := after.TotalAlloc - before.TotalAlloc; delta >= 1<<20 {
		t.Fatalf("truncated 16MiB frame allocated %d bytes, want < 1 MiB", delta)
	}

	// Live server rejects pre-auth MsgHello > MaxHandshakePayloadSize.
	cert, _, err := GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(ServerConfig{
		TLSConfig:        ServerTLSConfig(cert),
		Token:            "tok",
		HandshakeTimeout: 5 * time.Second,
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

	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	binary.BigEndian.PutUint32(hdr[8:12], MaxHandshakePayloadSize+1)
	if _, err := conn.Write(hdr[:]); err != nil {
		t.Fatal(err)
	}
	var buf [1]byte
	if _, err := conn.Read(buf[:]); err == nil {
		t.Fatal("expected server to close connection after oversized pre-auth frame")
	}
}

func TestCapsBitsAndSessionTakenOverWire(t *testing.T) {
	if CapCurtain != 1<<10 || CapSessionTakeover != 1<<11 || CapDirectUnlock != 1<<12 || CapARDConflict != 1<<13 {
		t.Fatalf("unexpected new cap bit positions: curtain=%#x takeover=%#x unlock=%#x ard=%#x",
			CapCurtain, CapSessionTakeover, CapDirectUnlock, CapARDConflict)
	}
	if MsgSessionTakenOver != 0x14 {
		t.Fatalf("MsgSessionTakenOver = %#x, want 0x14", MsgSessionTakenOver)
	}

	// Verify new Caps survive Welcome round-trip cleanly alongside legacy Caps.
	caps := CapHEVC | Cap120Hz | CapCurtain | CapSessionTakeover | CapDirectUnlock | CapARDConflict
	wb, err := MarshalWelcome(Welcome{
		Version:     ProtocolVersion,
		Caps:        caps,
		PixelW:      2560,
		PixelH:      1600,
		ScaleMilli:  2000,
		RefreshHz:   120,
		ServerNonce: fixedNonce(0x09),
		HostName:    "StudioMac",
		OSVersion:   "macOS 15.4",
	})
	if err != nil {
		t.Fatalf("MarshalWelcome: %v", err)
	}
	gotW, err := UnmarshalWelcome(wb)
	if err != nil {
		t.Fatalf("UnmarshalWelcome: %v", err)
	}
	if gotW.Caps != caps {
		t.Fatalf("Welcome.Caps = %#x, want %#x", gotW.Caps, caps)
	}

	// Round-trip SessionTakenOver payloads (empty, ASCII, UTF-8).
	for _, by := range []string{"", "iPad Pro", "工作台 MacBook"} {
		raw, err := EncodeSessionTakenOver(SessionTakenOver{By: by})
		if err != nil {
			t.Fatalf("EncodeSessionTakenOver(%q): %v", by, err)
		}
		if len(raw) != 2+len(by) {
			t.Fatalf("encoded len(%q) = %d, want %d", by, len(raw), 2+len(by))
		}
		if gotLen := int(binary.BigEndian.Uint16(raw[0:2])); gotLen != len(by) {
			t.Fatalf("big-endian len prefix = %d, want %d", gotLen, len(by))
		}
		got, err := DecodeSessionTakenOver(raw)
		if err != nil || got.By != by {
			t.Fatalf("DecodeSessionTakenOver(%q) = (%+v, %v)", by, got, err)
		}
	}

	// Malformed SessionTakenOver payloads.
	if _, err := EncodeSessionTakenOver(SessionTakenOver{By: string([]byte{0xff, 0xfe})}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid utf8 encode err = %v, want ErrMalformed", err)
	}
	if _, err := DecodeSessionTakenOver([]byte{0x00}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("truncated length err = %v, want ErrMalformed", err)
	}
	if _, err := DecodeSessionTakenOver([]byte{0x00, 0x04, 'a', 'b'}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("truncated body err = %v, want ErrMalformed", err)
	}
	if _, err := DecodeSessionTakenOver([]byte{0x00, 0x01, 'a', 'x'}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("trailing byte err = %v, want ErrMalformed", err)
	}
	if _, err := DecodeSessionTakenOver([]byte{0x00, 0x02, 0xff, 0xfe}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("invalid utf8 decode err = %v, want ErrMalformed", err)
	}
}

func TestClientRunSessionTakenOver(t *testing.T) {
	const token = "takeover-token"
	cert, fp, err := GenerateSelfSignedCert("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(ServerConfig{
		TLSConfig:     ServerTLSConfig(cert),
		Token:         token,
		SingleSession: true,
		Welcome: Welcome{
			Caps:      CapHEVC | CapSessionTakeover,
			HostName:  "TakeoverMac",
			OSVersion: "macOS 15.4",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		<-serveDone
	})

	tofu := func(certs []*x509.Certificate, _ error) error {
		if CertFingerprint(certs[0]) != fp {
			return errors.New("fingerprint mismatch")
		}
		return nil
	}

	c1, err := Dial(context.Background(), ln.Addr().String(), Options{
		ClientName:        "MacBook-Air",
		Token:             token,
		VerifyCertificate: tofu,
	}, nil)
	if err != nil {
		t.Fatalf("Dial c1: %v", err)
	}
	defer func() { _ = c1.Close() }()

	c1ErrCh := make(chan error, 1)
	go func() {
		c1ErrCh <- c1.Run()
	}()

	// Second authenticated client triggers seamless session takeover.
	c2, err := Dial(context.Background(), ln.Addr().String(), Options{
		ClientName:        "iPad Pro",
		Token:             token,
		VerifyCertificate: tofu,
	}, nil)
	if err != nil {
		t.Fatalf("Dial c2: %v", err)
	}
	defer func() { _ = c2.Close() }()

	select {
	case err := <-c1ErrCh:
		if !errors.Is(err, ErrTakenOver) {
			t.Fatalf("c1.Run() err = %v, want ErrTakenOver", err)
		}
		var toe *TakenOverError
		if !errors.As(err, &toe) {
			t.Fatalf("expected *TakenOverError, got %T", err)
		}
		if toe.By != "iPad Pro" {
			t.Fatalf("TakenOverError.By = %q, want %q", toe.By, "iPad Pro")
		}
		if got := toe.Error(); got != "companion: session taken over by iPad Pro" {
			t.Fatalf("TakenOverError.Error() = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for c1.Run() to exit with TakenOverError")
	}

	if got := (&TakenOverError{}).Error(); got != ErrTakenOver.Error() {
		t.Fatalf("empty TakenOverError.Error() = %q, want %q", got, ErrTakenOver.Error())
	}
}

func TestPairingCooldownAndLockedAuthErrors(t *testing.T) {
	cases := []struct {
		name     string
		reason   string
		wantSent error
		wantMsg  string
	}{
		{
			name:     "cooldown_with_message",
			reason:   "pairing_cooldown: Too many attempts, retry in 30s",
			wantSent: ErrPairingCooldown,
			wantMsg:  "Too many attempts, retry in 30s",
		},
		{
			name:     "cooldown_empty_message",
			reason:   "pairing_cooldown:",
			wantSent: ErrPairingCooldown,
			wantMsg:  "",
		},
		{
			name:     "locked_with_message",
			reason:   "pairing_locked: Pairing locked after 10 failed attempts; reset on Mac",
			wantSent: ErrPairingLocked,
			wantMsg:  "Pairing locked after 10 failed attempts; reset on Mac",
		},
		{
			name:     "locked_empty_message",
			reason:   "pairing_locked:",
			wantSent: ErrPairingLocked,
			wantMsg:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cert, fp, err := GenerateSelfSignedCert("127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLSConfig(cert))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()

			srvDone := make(chan struct{})
			go func() {
				defer close(srvDone)
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				if _, err := ReadFrame(conn); err != nil {
					return
				}
				wb, _ := MarshalWelcome(Welcome{
					Version:     ProtocolVersion,
					ServerNonce: fixedNonce(0x33),
					HostName:    "LockedMac",
				})
				_ = WriteFrame(conn, MsgWelcome, 0, wb)
				if _, err := ReadFrame(conn); err != nil {
					return
				}
				rb, _ := MarshalAuthResult(AuthResult{OK: false, Reason: tc.reason})
				_ = WriteFrame(conn, MsgAuthResult, 0, rb)
			}()

			_, err = Dial(context.Background(), ln.Addr().String(), Options{
				Token: "123456",
				VerifyCertificate: func(certs []*x509.Certificate, _ error) error {
					if CertFingerprint(certs[0]) != fp {
						return errors.New("fp mismatch")
					}
					return nil
				},
			}, nil)
			<-srvDone

			if !errors.Is(err, tc.wantSent) {
				t.Fatalf("Dial err = %v, want errors.Is(_, %v)", err, tc.wantSent)
			}
			if !errors.Is(err, ErrAuthFailed) {
				t.Fatalf("Dial err = %v, want backwards-compatible errors.Is(_, ErrAuthFailed)", err)
			}
			var pe *PairingError
			if !errors.As(err, &pe) {
				t.Fatalf("expected *PairingError, got %T", err)
			}
			if pe.Message != tc.wantMsg {
				t.Fatalf("PairingError.Message = %q, want %q", pe.Message, tc.wantMsg)
			}
			var ae *AuthError
			if !errors.As(err, &ae) || ae.Reason != tc.reason {
				t.Fatalf("expected wrapped *AuthError with Reason=%q, got %+v", tc.reason, ae)
			}
		})
	}
}
