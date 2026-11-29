// Plays QEMU audio, as TigerVNC's vncviewer/AudioOutputWin32.cxx does,
// through mygo's audio output (WASAPI) instead of waveOut.
// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"encoding/binary"
	"io"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/audio"
	"github.com/si-mods/MyVNC/rfb"
)

const (
	audioRate     = 44100
	audioChannels = 2
)

// pcmPlayer is an endless audio.Decoder fed with interleaved S16LE PCM.
// Read blocks until at least one frame is available or the stream closes.
// Samples past a quarter-second of backlog (rate/4 frames) are dropped
// from the front so a fast producer cannot build up delay.
type pcmPlayer struct {
	rate     int
	channels int
	maxLag   int // frames (rate / 4)

	mu     sync.Mutex
	cond   sync.Cond
	buf    []float32
	closed bool
	muted  *atomic.Bool // the session's: silence, still reading; nil for never
	p      *audio.Player
	once   sync.Once
}

func newPCMPlayer(rate, channels int, muted *atomic.Bool) *pcmPlayer {
	p := newPCMBuffer(rate, channels, muted)
	p.p = audio.NewPlayer(p)
	p.p.Play()
	return p
}

// newPCMBuffer initializes the pcmPlayer buffer without opening an OS
// audio device; used by newPCMPlayer and deterministic unit tests.
func newPCMBuffer(rate, channels int, muted *atomic.Bool) *pcmPlayer {
	p := &pcmPlayer{
		rate:     rate,
		channels: channels,
		maxLag:   rate / 4,
		muted:    muted,
	}
	p.cond.L = &p.mu
	return p
}

func (p *pcmPlayer) SampleRate() int           { return p.rate }
func (p *pcmPlayer) Channels() int             { return p.channels }
func (p *pcmPlayer) Len() int64                { return -1 }
func (p *pcmPlayer) SetPosition(f int64) error { return nil }

func (p *pcmPlayer) write(samples []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	for i := 0; i+1 < len(samples); i += 2 {
		p.buf = append(p.buf, float32(int16(binary.LittleEndian.Uint16(samples[i:])))/(1<<15))
	}
	maxSamples := p.maxLag * p.channels
	if over := len(p.buf) - maxSamples; over > 0 {
		if rem := over % p.channels; rem != 0 {
			over += p.channels - rem
		}
		if over >= len(p.buf) {
			p.buf = p.buf[:0]
		} else {
			n := copy(p.buf, p.buf[over:])
			p.buf = p.buf[:n]
		}
	}
	p.cond.Signal()
}

func (p *pcmPlayer) Read(buf []float32) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.buf) < p.channels && !p.closed {
		p.cond.Wait()
	}
	if p.closed {
		return 0, io.EOF
	}
	n := copy(buf, p.buf)
	n -= n % p.channels
	if n == len(p.buf) {
		p.buf = p.buf[:0]
	} else if n > 0 {
		rem := copy(p.buf, p.buf[n:])
		p.buf = p.buf[:rem]
	}
	silence(buf[:n], p.muted)
	return n, nil
}

// silence zeroes buf while muted is set: the samples are taken all the
// same, so the stream keeps its pace and unmuting has no backlog.
func silence(buf []float32, muted *atomic.Bool) {
	if muted != nil && muted.Load() {
		clear(buf)
	}
}

func (p *pcmPlayer) close() {
	p.once.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.cond.Broadcast()
		p.mu.Unlock()
		if p.p != nil {
			p.p.Close()
		}
	})
}

// audioOut plays the Standard mode's QEMU audio through pcmPlayer.
type audioOut struct {
	*pcmPlayer
}

func newAudioOut(muted *atomic.Bool) *audioOut {
	return &audioOut{pcmPlayer: newPCMPlayer(audioRate, audioChannels, muted)}
}

// rfb.AudioHandler, on Run's goroutine.

func (s *Session) AudioFormat() (format, channels uint8, frequency uint32) {
	return rfb.AudioS16, audioChannels, audioRate
}

func (s *Session) AudioBegin() {
	if s.audio == nil {
		s.audio = newAudioOut(&s.muted)
	}
}

func (s *Session) AudioData(samples []byte) {
	if s.audio != nil {
		s.audio.write(samples)
	}
}

func (s *Session) AudioEnd() {
	if s.audio != nil {
		s.audio.close()
		s.audio = nil
	}
}
