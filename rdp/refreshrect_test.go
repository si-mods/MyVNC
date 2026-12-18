// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"image"
	"testing"
)

func TestRefreshRectBody(t *testing.T) {
	got := refreshRectBody(image.Rect(0, 0, 1920, 1080))
	// numberOfAreas 1, 3 pad bytes, left 0, top 0, right 1919, bottom 1079.
	want := []byte{1, 0, 0, 0, 0, 0, 0, 0, 0x7F, 0x07, 0x37, 0x04}
	if !bytes.Equal(got, want) {
		t.Fatalf("body = % x, want % x", got, want)
	}
}

func TestRefreshRectPDU(t *testing.T) {
	pdu := shareDataPDU(shareDataRefreshRect, 0x1234, 1002, refreshRectBody(image.Rect(10, 20, 30, 40)))
	// shareData header: shareID(4) pad(1) stream(1) len(2) pduType2(1)...
	if pdu[6+4+1+1+2] != 0x21 {
		t.Fatalf("pduType2 = %#x, want 0x21", pdu[6+4+1+1+2])
	}
	if !bytes.HasSuffix(pdu, []byte{10, 0, 20, 0, 29, 0, 39, 0}) {
		t.Fatalf("rectangle not inclusive: % x", pdu)
	}
}
