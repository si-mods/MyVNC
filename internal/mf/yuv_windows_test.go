// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

// TestDecodeYUVMF decodes the red 128x72 clip with the Media Foundation
// MFT into 4:2:0 planes, one access unit at a time, as the RDP graphics
// pipeline does, and checks the samples of red.
func TestDecodeYUVMF(t *testing.T) {
	data, err := os.ReadFile("testdata/red420.h264")
	if err != nil {
		t.Fatal(err)
	}
	units := split(H264, data)
	// Red in BT.709, in the range the clip's SPS signals.
	want := [3]uint8{63, 102, 240}
	if h264FullRange(data[bytes.Index(data, []byte{0, 0, 1, 0x67})+3:]) {
		want = [3]uint8{54, 99, 255}
	}
	t.Logf("want Y, Cb, Cr %v", want)
	modes := []Mode{Software}
	if len(GPUs()) > 0 {
		modes = append(modes, Auto)
	}
	for _, m := range modes {
		d, err := NewDecoder(H264, m)
		if errors.Is(err, ErrNoDecoder) {
			t.Skip("no H.264 Media Foundation decoder here")
		}
		if err != nil {
			t.Fatal(err)
		}
		var pic YUV420
		n := 0
		for i, u := range units {
			ok, err := d.DecodeYUV(u, &pic)
			if err != nil {
				d.Close()
				t.Fatalf("%v: unit %d: %v", m, i, err)
			}
			if ok {
				n++
			}
		}
		info := d.Info()
		d.Close()
		t.Logf("%v: %s, %q, output %s, %d pictures", m, info.Decoding(), info.Name, info.Output, n)
		if n != len(units) {
			t.Errorf("%v: %d pictures of %d units", m, n, len(units))
		}
		if pic.Width != 128 || pic.Height != 72 || pic.YStride != 128 || pic.CStride != 64 {
			t.Fatalf("%v: picture %dx%d, strides %d, %d; want 128x72", m, pic.Width, pic.Height, pic.YStride, pic.CStride)
		}
		for i, y := range pic.Y {
			if !near(y, want[0]) {
				t.Fatalf("%v: Y(%d,%d) = %d, want %d", m, i%128, i/128, y, want[0])
			}
		}
		if c := 18*64 + 32; !near(pic.Cb[c], want[1]) || !near(pic.Cr[c], want[2]) {
			t.Errorf("%v: center Cb, Cr = %d, %d, want %d, %d", m, pic.Cb[c], pic.Cr[c], want[1], want[2])
		}
	}
}
