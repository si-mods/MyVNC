// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"image"
	"testing"
)

func TestPlanarRoundTrip(t *testing.T) {
	const w, h = 64, 32
	src := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			o := (y*w + x) * 4
			if y < 10 {
				// Solid run to exercise RLE runs.
				src[o], src[o+1], src[o+2], src[o+3] = 0x12, 0x34, 0x56, 0xFF
			} else {
				src[o] = byte((x * 7) & 0xFF)
				src[o+1] = byte((y * 11) & 0xFF)
				src[o+2] = byte((x + y) & 0xFF)
				src[o+3] = 0xFF
			}
		}
	}
	encoded := encodePlanarRGBA(src, w, h, true)
	decoded, err := decodePlanarRGBA(encoded, w, h, true)
	if err != nil {
		t.Fatalf("decodePlanarRGBA: %v", err)
	}
	if !bytes.Equal(decoded, src) {
		t.Fatalf("planar round-trip mismatch")
	}
}

func TestInterleavedColorRun24(t *testing.T) {
	// Regular color run (code 0x03, len 4): header = (0x03<<5)|4 = 0x64, BGR pixel = 0x33, 0x22, 0x11.
	// 2x2 bitmap: all 4 pixels = R=0x11, G=0x22, B=0x33, A=0xFF.
	data := []byte{0x64, 0x33, 0x22, 0x11}
	got, err := decodeInterleavedRGBA(data, 2, 2, 24, nil)
	if err != nil {
		t.Fatalf("decodeInterleavedRGBA: %v", err)
	}
	want := bytes.Repeat([]byte{0x11, 0x22, 0x33, 0xFF}, 4)
	if !bytes.Equal(got, want) {
		t.Fatalf("got %x, want %x", got, want)
	}
}

func TestPointerDecodeAndMask(t *testing.T) {
	// 2x1 24bpp pointer: pixel (0,0) = transparent (AND=1, RGB=0), pixel (1,0) = red (AND=0, BGR=0,0,255).
	xorMask := []byte{0, 0, 0, 0, 0, 255} // stride = ((2*24+15)/16)*2 = 6
	andMask := []byte{0x80, 0x00}         // bit 7 = 1 (x=0), bit 6 = 0 (x=1); stride = 2
	ptr, err := decodePointerImage(2, 1, 1, 0, 24, xorMask, andMask)
	if err != nil {
		t.Fatalf("decodePointerImage: %v", err)
	}
	if ptr.Hotspot != image.Pt(1, 0) {
		t.Fatalf("hotspot = %v, want (1,0)", ptr.Hotspot)
	}
	if a0 := ptr.Image.RGBAAt(0, 0).A; a0 != 0 {
		t.Fatalf("pixel 0 alpha = %d, want 0", a0)
	}
	c1 := ptr.Image.RGBAAt(1, 0)
	if c1.R != 255 || c1.G != 0 || c1.B != 0 || c1.A != 255 {
		t.Fatalf("pixel 1 = %+v, want opaque red", c1)
	}
}

func TestKeyboardAndMouseTranslation(t *testing.T) {
	kb := newRDPKeyboard()
	// Shift is held back for character typing; 'A' goes as Unicode.
	if evs := kb.key(0x2A, 0xFFE1, true); len(evs) != 0 {
		t.Fatalf("Shift down should be held back, got %+v", evs)
	}
	evs := kb.key(0x1E, 'A', true)
	if len(evs) != 1 || evs[0].kind != inputUnicode || evs[0].unit != 'A' {
		t.Fatalf("'A' down = %+v, want unicode 'A'", evs)
	}
	// Arrow key flushes held-back Shift before sending extended scancode.
	evs = kb.key(0xCB, 0xFF51, true)
	if len(evs) != 2 || evs[0].kind != inputScancode || evs[0].code != 0x2A || !evs[1].extended || evs[1].code != 0x4B {
		t.Fatalf("Shift+Left = %+v", evs)
	}

	// Fast-path input encoding round-trip sanity check.
	fp := encodeFastPathInput(evs)
	if len(fp) < 4 || fp[0]&0x03 != 0 {
		t.Fatalf("invalid fast-path input PDU: %x", fp)
	}

	var m rdpMouse
	mevs := m.pointer(0x01, 100, 200)
	if len(mevs) != 1 || mevs[0].flags != (ptrFlagButton1|ptrFlagDown) || mevs[0].x != 100 || mevs[0].y != 200 {
		t.Fatalf("mouse press = %+v", mevs)
	}
	wevs := m.wheel(120, 0, 100, 200)
	if len(wevs) != 1 || wevs[0].flags != (ptrFlagWheel|120) {
		t.Fatalf("wheel = %+v", wevs)
	}
}

func TestClipboardChannelFlow(t *testing.T) {
	ch := newClipboardChannel(1004)
	// Server sends MonitorReady.
	replies, _, _, err := ch.receive(clipPDU(clipMsgMonitorReady, 0, nil))
	if err != nil {
		t.Fatalf("MonitorReady: %v", err)
	}
	if len(replies) != 2 {
		t.Fatalf("MonitorReady replies = %d, want 2 (caps + formatList)", len(replies))
	}

	// Server announces CF_UNICODETEXT (short format names: 4-byte ID + 32-byte name).
	fl := newWireWriter(36)
	fl.u32le(clipFormatUnicodeText)
	fl.zeros(32)
	replies, _, _, err = ch.receive(clipPDU(clipMsgFormatList, 0, fl.data))
	if err != nil {
		t.Fatalf("FormatList: %v", err)
	}
	if len(replies) != 2 {
		t.Fatalf("FormatList replies = %d, want 2 (resp + dataReq)", len(replies))
	}

	// Server delivers UTF-16LE text with CRLF.
	_, text, hasText, err := ch.receive(clipPDU(clipMsgFormatDataResp, 0x0001, encodeUTF16LEWithNull("hi\r\nthere")))
	if err != nil || !hasText || text != "hi\nthere" {
		t.Fatalf("FormatDataResponse = (%q, %v, %v), want (%q, true, nil)", text, hasText, err, "hi\nthere")
	}

	// Client offers text, then server requests it.
	offerMsgs := ch.offer("a\nb")
	if len(offerMsgs) != 1 {
		t.Fatalf("offer messages = %d, want 1", len(offerMsgs))
	}
	req := newWireWriter(4)
	req.u32le(clipFormatUnicodeText)
	replies, _, _, err = ch.receive(clipPDU(clipMsgFormatDataReq, 0, req.data))
	if err != nil || len(replies) != 1 {
		t.Fatalf("FormatDataReq: len=%d err=%v", len(replies), err)
	}
	if !bytes.Contains(replies[0], encodeUTF16LE("a\r\nb")) {
		t.Fatalf("FormatDataResp missing CRLF UTF-16LE payload")
	}
}

func TestDynamicChannelDisplayControl(t *testing.T) {
	dc := newDynamicChannels(1005)
	// Capabilities request (v2).
	capsReq := []byte{0x50, 0x00, 0x02, 0x00}
	reps, err := dc.receive(capsReq)
	if err != nil || len(reps) != 1 {
		t.Fatalf("caps: len=%d err=%v", len(reps), err)
	}
	// Create DisplayControl channel (id=7).
	create := append([]byte{0x10, 7}, append([]byte(displayControlChannelName), 0)...)
	reps, err = dc.receive(create)
	if err != nil || len(reps) != 1 {
		t.Fatalf("create: len=%d err=%v", len(reps), err)
	}
	// Server sends DISPLAYCONTROL_PDU_TYPE_CAPS.
	dispCaps := newWireWriter(24)
	dispCaps.u8(0x30)
	dispCaps.u8(7)
	dispCaps.u32le(0x00000005)
	dispCaps.u32le(20)
	dispCaps.u32le(1)
	dispCaps.u32le(3840)
	dispCaps.u32le(2160)
	if _, err := dc.receive(dispCaps.data); err != nil {
		t.Fatalf("dispCaps: %v", err)
	}
	if !dc.displayControlOpen() {
		t.Fatalf("displayControlOpen = false, want true")
	}
	dc.wantLayout(1920, 1080, 150, 140)
	msgs := dc.takeLayoutMessages()
	if len(msgs) != 1 {
		t.Fatalf("takeLayoutMessages = %d, want 1", len(msgs))
	}
	// Calling again with same layout produces nothing.
	if again := dc.takeLayoutMessages(); len(again) != 0 {
		t.Fatalf("duplicate layout sent %d messages", len(again))
	}
}
