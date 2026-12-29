// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"encoding/binary"
	"math"
	"os"
	"testing"

	"github.com/si-mods/MyVNC/companion"
)

// testdata/tone.aac is half a second of a 1000 Hz tone at half volume, from
// macOS's afconvert: AAC-LC, 48 kHz, stereo.
func TestCompanionAAC(t *testing.T) {
	if !decodesAAC() {
		t.Skip("no AAC decoder on this Windows")
	}
	b, err := os.ReadFile("testdata/tone.aac")
	if err != nil {
		t.Fatal(err)
	}
	var a aacDecoder
	defer a.close()
	var pcm []byte
	units := 0
	for len(b) > 7 {
		n := int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5])>>5
		out, err := a.decode(companion.AudioFrame{SampleRate: 48000, Channels: 2, Format: companion.AudioAAC, Data: b[7:n]})
		if err != nil {
			t.Fatalf("unit %d: %v", units, err)
		}
		pcm = append(pcm, out...)
		units++
		b = b[n:]
	}
	if got := len(pcm) / 4; got < (units-3)*1024 {
		t.Fatalf("%d samples from %d units", got, units)
	}
	crossings, sum, last := 0, 0.0, 0.0
	mid := pcm[4*8000 : 4*16000]
	for i := 0; i < len(mid); i += 4 {
		v := float64(int16(binary.LittleEndian.Uint16(mid[i:]))) / 32768
		if last < 0 && v >= 0 {
			crossings++
		}
		last = v
		sum += v * v
	}
	if rms := math.Sqrt(sum / 8000); crossings < 165 || crossings > 168 || rms < 0.3 || rms > 0.4 {
		t.Errorf("%d periods in 8000 samples, level %.2f", crossings, rms)
	}
}
