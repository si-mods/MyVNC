// The High Performance stream's system audio: media.StreamConfig.OnAudio
// hands over AAC-ELD/SBR access units, which the Windows AAC decoder MFT
// turns into PCM and a pcmPlayer plays, as viewer/audio.go plays the
// Standard mode's QEMU audio. Off by default; the session turns it on
// when High Performance is negotiated.
// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

// audioHPQueue is how many access units may wait for the decoder;
// a unit is 10 ms (480 frames), so this is half a second.
const audioHPQueue = 50

// hpAudio plays the High Performance stream's audio. It queues access
// units, decodes them on a goroutine of its own — the media receiver
// must not block — and feeds a shared pcmPlayer like audioOut does.
type hpAudio struct {
	*pcmPlayer
	aus    chan *media.AudioUnit
	closed chan struct{}
	once   sync.Once
	log    *slog.Logger
}

// newHPAudio opens the audio path. The Mac's offer names 48 kHz stereo
// AAC-ELD+SBR; its AudioSpecificConfig is what the decoder MFT is
// opened with.
func newHPAudio(asc []byte, muted *atomic.Bool, log *slog.Logger) *hpAudio {
	a := &hpAudio{
		pcmPlayer: newPCMPlayer(media.AudioSampleRate, media.AudioChannels, muted),
		aus:       make(chan *media.AudioUnit, audioHPQueue),
		closed:    make(chan struct{}),
		log:       log,
	}
	go a.run(asc)
	return a
}

// push is media.StreamConfig.OnAudio, on the media receiver's goroutine.
// A full queue drops the unit: audio loss beats a growing delay.
func (a *hpAudio) push(u *media.AudioUnit) {
	select {
	case a.aus <- u:
	case <-a.closed:
	default:
	}
}

func (a *hpAudio) logError(what string, err error) {
	if a.log != nil {
		a.log.Error("viewer: "+what, "err", err)
	}
}

func (a *hpAudio) close() {
	a.once.Do(func() {
		close(a.closed)
		a.pcmPlayer.close()
	})
}

// run decodes access units until the stream closes.
func (a *hpAudio) run(asc []byte) {
	dec, err := mf.NewAudioDecoder(asc, media.AudioSampleRate, media.AudioChannels)
	if err != nil {
		if !errors.Is(err, mf.ErrNoAudioDecoder) {
			a.logError("opening the AAC decoder", err)
		}
		return
	}
	defer dec.Close()
	for {
		select {
		case <-a.closed:
			return
		case u := <-a.aus:
			pcm, err := dec.Decode(u.Data)
			if err != nil {
				a.logError("decoding an audio unit", err)
				continue
			}
			if len(pcm) > 0 {
				a.write(pcm)
			}
		}
	}
}
