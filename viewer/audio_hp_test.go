// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"encoding/binary"
	"testing"

	"github.com/si-mods/MyVNC/rfb/ard/media"
)

func TestHPAudioPushDropsWhenFull(t *testing.T) {
	// No decoder off Windows: the run goroutine ends at once, but push
	// must not block the media receiver and must drop past the queue.
	a := newHPAudio(nil, nil, nil)
	defer a.close()
	for i := range audioHPQueue * 3 {
		a.push(&media.AudioUnit{Sequence: uint16(i), Data: []byte{1, 2, 3, 4}})
	}
}

func TestHPAudioCloseEndsRead(t *testing.T) {
	a := newHPAudio(nil, nil, nil)
	go a.close()
	// Read returns EOF once the stream has closed, however it blocks
	// first: give it a moment to be in Read before closing.
	done := make(chan error, 1)
	go func() {
		buf := make([]float32, 960)
		_, err := a.Read(buf)
		done <- err
	}()
	if err := <-done; err == nil {
		t.Fatal("Read after close: no error")
	}
}

func TestHPAudioReadConvertsPCM(t *testing.T) {
	a := newHPAudio(nil, nil, nil)
	defer a.close()
	// One S16LE stereo frame: left 0x0001, right 0xffff.
	a.write([]byte{1, 0, 0xff, 0xff})
	buf := make([]float32, 2)
	n, err := a.Read(buf)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if n != 2 {
		t.Fatalf("Read: %d samples, want 2 (one stereo frame)", n)
	}
	if buf[0] <= 0 || buf[1] >= 0 {
		t.Fatalf("samples %v %v, want + and -", buf[0], buf[1])
	}
}

func TestHPAudio48kHzLagCap(t *testing.T) {
	// Verify hpAudio uses 48 kHz / 4 = 12000 frames (not 44.1 kHz / 4).
	a := newHPAudio(nil, nil, nil)
	defer a.close()
	wantLag := media.AudioSampleRate / 4
	if a.SampleRate() != media.AudioSampleRate || a.maxLag != wantLag {
		t.Fatalf("hpAudio rate=%d maxLag=%d, want %d and %d", a.SampleRate(), a.maxLag, media.AudioSampleRate, wantLag)
	}

	// Deterministic buffer test: write 15000 stereo frames at 48 kHz and
	// verify the oldest 3000 frames are dropped, leaving 12000 frames.
	p := newPCMBuffer(media.AudioSampleRate, media.AudioChannels, nil)
	defer p.close()
	const totalFrames = 15000
	raw := make([]byte, totalFrames*media.AudioChannels*2)
	for f := range totalFrames {
		v := uint16(int16(f + 1))
		off := f * 4
		binary.LittleEndian.PutUint16(raw[off:], v)
		binary.LittleEndian.PutUint16(raw[off+2:], v)
	}
	p.write(raw)
	wantSamples := wantLag * media.AudioChannels
	if len(p.buf) != wantSamples {
		t.Fatalf("buffered %d samples, want %d (48 kHz / 4 stereo)", len(p.buf), wantSamples)
	}
	// The first remaining frame should be frame index (totalFrames - wantLag) = 3000 (value 3001).
	wantFirst := float32(int16(totalFrames-wantLag+1)) / (1 << 15)
	if p.buf[0] != wantFirst {
		t.Fatalf("first sample = %v, want %v", p.buf[0], wantFirst)
	}
}
