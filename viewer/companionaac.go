// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"errors"
	"slices"
	"sync"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
)

// aacDecoder decodes the sound that a Mac Companion host sends over a slow
// link. The zero value is ready. Sound changes goroutine with the path, TCP or
// UDP, hence the lock.
type aacDecoder struct {
	mu       sync.Mutex
	dec      *mf.AudioDecoder
	rate, ch int
	broken   bool // reported once
}

// decodesAAC reports whether this computer has a decoder.
var decodesAAC = sync.OnceValue(func() bool {
	d, err := mf.NewAudioDecoder(aacConfig(48000, 2), 48000, 2)
	if err != nil {
		return false
	}
	d.Close()
	return true
})

var aacRates = []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000}

// aacConfig is what Media Foundation wants of an AAC-LC stream: the end of a
// HEAACWAVEINFO, for raw access units of unknown profile, and the
// AudioSpecificConfig. nil for a rate that AAC does not have.
func aacConfig(rate, ch int) []byte {
	i := slices.Index(aacRates, rate)
	if i < 0 || ch < 1 || ch > 2 {
		return nil
	}
	asc := 2<<11 | i<<7 | ch<<3
	return []byte{0, 0, 0xfe, 0, 0, 0, 0, 0, 0, 0, 0, 0, byte(asc >> 8), byte(asc)}
}

// decode returns the samples that are ready, which can be none.
func (a *aacDecoder) decode(f companion.AudioFrame) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rate, ch := int(f.SampleRate), int(f.Channels)
	if a.dec != nil && (a.rate != rate || a.ch != ch) {
		a.dec.Close()
		a.dec = nil
	}
	if a.dec == nil {
		if a.broken {
			return nil, nil
		}
		cfg := aacConfig(rate, ch)
		if cfg == nil {
			a.broken = true
			return nil, errors.New("unknown AAC format")
		}
		d, err := mf.NewAudioDecoder(cfg, rate, ch)
		if err != nil {
			a.broken = true
			return nil, err
		}
		a.dec, a.rate, a.ch = d, rate, ch
	}
	return a.dec.Decode(f.Data)
}

func (a *aacDecoder) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dec != nil {
		a.dec.Close()
		a.dec = nil
	}
}
