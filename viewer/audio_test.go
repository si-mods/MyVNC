// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"testing"

	"github.com/si-mods/MyVNC/rfb/ard/media"
)

// A muted session's Standard audio reads its samples as silence, and
// plays them again once unmuted, with nothing left behind.
func TestAudioMuted(t *testing.T) {
	s := &Session{}
	s.SetMuted(true)
	// Without a device, whose goroutine would take samples from the test's
	// reads and leave them waiting for ever.
	s.audio = &audioOut{newPCMBuffer(audioRate, audioChannels, &s.muted)}
	defer s.AudioEnd()
	if !s.Muted() {
		t.Fatal("not muted")
	}
	s.AudioData([]byte{0, 0x40, 0, 0xc0}) // +0.5, -0.5
	buf := make([]float32, 4)
	if n, err := s.audio.Read(buf); err != nil || n != 2 || buf[0] != 0 || buf[1] != 0 {
		t.Fatalf("muted: %d samples %v, err %v", n, buf[:n], err)
	}
	if len(s.audio.buf) != 0 {
		t.Errorf("muted audio kept %d samples", len(s.audio.buf))
	}
	s.SetMuted(false)
	s.AudioData([]byte{0, 0x40, 0, 0xc0})
	if n, err := s.audio.Read(buf); err != nil || n != 2 || buf[0] != 0.5 || buf[1] != -0.5 {
		t.Fatalf("unmuted: %d samples %v, err %v", n, buf[:n], err)
	}
}

// High Performance audio follows the session's mute the same way.
func TestHPAudioMuted(t *testing.T) {
	s := &Session{}
	a := &hpAudio{pcmPlayer: newPCMBuffer(media.AudioSampleRate, media.AudioChannels, &s.muted)}
	defer a.pcmPlayer.close()
	s.SetMuted(true)
	a.write([]byte{0, 0x40, 0, 0xc0})
	buf := make([]float32, 2)
	if n, err := a.Read(buf); err != nil || n != 2 || buf[0] != 0 || buf[1] != 0 {
		t.Fatalf("muted: %d samples %v, err %v", n, buf[:n], err)
	}
	s.SetMuted(false)
	a.write([]byte{0, 0x40, 0, 0xc0})
	if n, err := a.Read(buf); err != nil || n != 2 || buf[0] != 0.5 || buf[1] != -0.5 {
		t.Fatalf("unmuted: %d samples %v, err %v", n, buf[:n], err)
	}
}

// pcmPlayer resets/compacts its internal slice on read so repeated writes
// and reads never cause unbounded backing-array drift.
func TestPCMPlayerBufferCompaction(t *testing.T) {
	p := newPCMBuffer(audioRate, audioChannels, nil)
	defer p.close()

	// 100 stereo frames = 400 bytes = 200 float32 samples.
	chunk := make([]byte, 100*audioChannels*2)
	for i := 0; i < len(chunk); i += 2 {
		chunk[i], chunk[i+1] = 0, 0x20
	}
	readBuf := make([]float32, 200)
	// First write+read establishes initial capacity.
	p.write(chunk)
	if n, err := p.Read(readBuf); err != nil || n != 200 {
		t.Fatalf("initial read: n=%d err=%v", n, err)
	}
	if len(p.buf) != 0 {
		t.Fatalf("len after full drain = %d, want 0", len(p.buf))
	}
	initialCap := cap(p.buf)

	// Repeat many partial + full reads: capacity must not drift upward.
	half := make([]float32, 100)
	for range 200 {
		p.write(chunk)
		if n, err := p.Read(half); err != nil || n != 100 {
			t.Fatalf("partial read: n=%d err=%v", n, err)
		}
		if n, err := p.Read(half); err != nil || n != 100 {
			t.Fatalf("second read: n=%d err=%v", n, err)
		}
	}
	if len(p.buf) != 0 {
		t.Fatalf("len after loop = %d, want 0", len(p.buf))
	}
	if cap(p.buf) != initialCap {
		t.Fatalf("backing array drifted: cap=%d, want %d", cap(p.buf), initialCap)
	}
}

// SetBackground is remembered on a Standard session too, which has no
// video to limit.
func TestSetBackgroundStandard(t *testing.T) {
	s := &Session{}
	s.SetBackground(true)
	if !s.Background() {
		t.Fatal("not in the background")
	}
	s.SetBackground(false)
	if s.Background() {
		t.Fatal("still in the background")
	}
}
