// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"net"
	"testing"
	"time"
)

// gateHandler reports the framebuffer's top-left pixel at each UpdateDone
// and then holds the graphics goroutine until the test lets it go.
type gateHandler struct {
	c    *Client
	seen chan color.RGBA
	gate chan struct{}
}

func newGateHandler() *gateHandler {
	return &gateHandler{seen: make(chan color.RGBA, 16), gate: make(chan struct{}, 16)}
}

func (h *gateHandler) Resize(int, int)                 {}
func (h *gateHandler) Updated(image.Rectangle)         {}
func (h *gateHandler) Cursor(*image.RGBA, image.Point) {}
func (h *gateHandler) Bell()                           {}
func (h *gateHandler) Clipboard(string)                {}
func (h *gateHandler) Name(string)                     {}
func (h *gateHandler) UpdateDone() {
	h.seen <- h.c.fb.RGBAAt(0, 0)
	<-h.gate
}

// collectClientOutput reads the client's MCS Send Data Requests at the
// server end of a pipe; other PDUs (fast-path input) are dropped.
func collectClientOutput(conn net.Conn) <-chan sentData {
	ch := make(chan sentData, 64)
	go func() {
		defer close(ch)
		var buf []byte
		tmp := make([]byte, 64<<10)
		for {
			for {
				f, ok, err := nextPDUFrame(&buf)
				if err != nil {
					return
				}
				if !ok {
					break
				}
				if f.kind != frameTPKT {
					continue
				}
				if d, err := parseSendDataRequest(f.body); err == nil {
					ch <- d
				}
			}
			n, err := conn.Read(tmp)
			if err != nil {
				return
			}
			buf = append(buf, tmp[:n]...)
		}
	}()
	return ch
}

func nextSent(t *testing.T, out <-chan sentData, what string) sentData {
	t.Helper()
	select {
	case d, ok := <-out:
		if !ok {
			t.Fatalf("%s: connection closed", what)
		}
		return d
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: timed out", what)
	}
	return sentData{}
}

func noSent(t *testing.T, out <-chan sentData, what string) {
	t.Helper()
	select {
	case d := <-out:
		t.Fatalf("%s: client sent %x on channel %d", what, d.payload, d.channel)
	case <-time.After(50 * time.Millisecond):
	}
}

type frameAck struct{ queueDepth, frameID, total uint32 }

// gfxAckOf parses the RDPGFX_FRAME_ACKNOWLEDGE_PDU the client sent on the
// graphics channel (DVC id 7) of drdynvc.
func gfxAckOf(t *testing.T, d sentData) frameAck {
	t.Helper()
	p := d.payload
	if d.channel != 1005 || len(p) != 8+2+8+12 || p[8] != 0x30 || p[9] != 7 ||
		binary.LittleEndian.Uint16(p[10:]) != gfxCmdFrameAcknowledge {
		t.Fatalf("not a Frame Acknowledge: %x on channel %d", p, d.channel)
	}
	b := p[18:]
	return frameAck{binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:]), binary.LittleEndian.Uint32(b[8:])}
}

// staticVC wraps a DVC PDU in a whole static virtual channel chunk.
func staticVC(dvc []byte) []byte {
	w := newWireWriter(len(dvc) + 8)
	w.u32le(uint32(len(dvc)))
	w.u32le(0x03)
	w.bytes(dvc)
	return w.data
}

func gfxCreatePDU() []byte {
	return append([]byte{0x10, 0x07}, []byte(graphicsChannelName+"\x00")...)
}

func gfxDataPDU(pdus ...[]byte) []byte {
	return append([]byte{0x30, 0x07}, gfxSegmented(pdus...)...)
}

func gfxFill(id uint32, c color.RGBA) [][]byte {
	return [][]byte{gfxStartFrame(id), gfxSolidFill(1, c, image.Rect(0, 0, 32, 16)), gfxEndFrame(id)}
}

func streamLen(pdus [][]byte) uint32 {
	n := 0
	for _, p := range pdus {
		n += len(p)
	}
	return uint32(n)
}

func newGFXWireClient(conn net.Conn, h Handler) *Client {
	c := newActiveTestClient(conn, h)
	c.fb = image.NewRGBA(image.Rect(0, 0, 32, 16))
	c.srvCaps.virtualChannelChunkSize = 1600
	c.dynvc = newDynamicChannels(1005)
	return c
}

// TestGFXWorkerOrderAndAck queues three frames while the graphics goroutine
// presents the first: they are presented in order, each acknowledged only
// once presented, with the bytes still queued behind it as queueDepth.
func TestGFXWorkerOrderAndAck(t *testing.T) {
	withVideoDecoder(t)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	h := newGateHandler()
	c := newGFXWireClient(clientPipe, h)
	h.c = c
	out := collectClientOutput(serverPipe)
	w := c.startGFXWorker()

	setup := [][]byte{gfxCapsConfirm(gfxCapVersion107, 0), gfxResetGraphics(32, 16), gfxCreateSurface(1, 32, 16, 0x20), gfxMapToOutput(1, 0, 0)}
	red, green, blue := color.RGBA{0xFF, 0, 0, 0xFF}, color.RGBA{0, 0xFF, 0, 0xFF}, color.RGBA{0, 0, 0xFF, 0xFF}
	f1 := append(setup, gfxFill(1, red)...)
	f2, f3 := gfxFill(2, green), gfxFill(3, blue)
	for _, dvc := range [][]byte{gfxCreatePDU(), gfxDataPDU(f1...), gfxDataPDU(f2...), gfxDataPDU(f3...)} {
		if err := c.handleVirtualChannel(1005, staticVC(dvc)); err != nil {
			t.Fatalf("handleVirtualChannel: %v", err)
		}
	}
	nextSent(t, out, "DVC create response")
	nextSent(t, out, "caps advertise")

	for i, want := range []struct {
		px    color.RGBA
		depth uint32
	}{{red, streamLen(f2) + streamLen(f3)}, {green, streamLen(f3)}, {blue, 0}} {
		if px := <-h.seen; px != want.px {
			t.Fatalf("frame %d presented %v, want %v", i+1, px, want.px)
		}
		noSent(t, out, "acknowledgement before the frame was presented")
		h.gate <- struct{}{}
		ack := gfxAckOf(t, nextSent(t, out, "Frame Acknowledge"))
		if want := (frameAck{want.depth, uint32(i + 1), uint32(i + 1)}); ack != want {
			t.Fatalf("frame %d: ack %+v, want %+v", i+1, ack, want)
		}
	}
	c.stopGFXWorker(w)
	st := c.GFXStats()
	if st.Acks != 3 || st.QueueDepthMax != int64(streamLen(f2)+streamLen(f3)) || st.QueuedFramesMax != 2 || st.QueuedFramesSum != 3 {
		t.Fatalf("stats %+v", st)
	}
	if w.busy.Load() != 0 || w.bytes.Load() != 0 || w.frames.Load() != 0 {
		t.Fatalf("worker counters busy=%d bytes=%d frames=%d", w.busy.Load(), w.bytes.Load(), w.frames.Load())
	}
}

// TestGFXIdleWaitsForPresent: the reading goroutine's own display calls
// wait while the graphics goroutine presents.
func TestGFXIdleWaitsForPresent(t *testing.T) {
	withVideoDecoder(t)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	h := newGateHandler()
	c := newGFXWireClient(clientPipe, h)
	h.c = c
	out := collectClientOutput(serverPipe)
	w := c.startGFXWorker()
	defer c.stopGFXWorker(w)
	c.gfxIdle() // nothing queued: returns at once

	f := append([][]byte{gfxCapsConfirm(gfxCapVersion107, 0), gfxResetGraphics(32, 16), gfxCreateSurface(1, 32, 16, 0x20), gfxMapToOutput(1, 0, 0)},
		gfxFill(1, color.RGBA{0xFF, 0, 0, 0xFF})...)
	for _, dvc := range [][]byte{gfxCreatePDU(), gfxDataPDU(f...)} {
		if err := c.handleVirtualChannel(1005, staticVC(dvc)); err != nil {
			t.Fatalf("handleVirtualChannel: %v", err)
		}
	}
	<-h.seen
	idle := make(chan struct{})
	go func() {
		c.gfxIdle()
		close(idle)
	}()
	select {
	case <-idle:
		t.Fatalf("gfxIdle returned while a frame was being presented")
	case <-time.After(50 * time.Millisecond):
	}
	h.gate <- struct{}{}
	select {
	case <-idle:
	case <-time.After(3 * time.Second):
		t.Fatalf("gfxIdle did not return")
	}
	for range 3 {
		nextSent(t, out, "reply")
	}
}

// gateDecoder is a video decoder that takes as long as the test says.
type gateDecoder struct {
	fakeVideoDecoder
	started chan struct{}
	gate    chan struct{}
}

func (d *gateDecoder) Decode(id uint16, size image.Point, f gfxAVC444Frame) (bool, error) {
	d.started <- struct{}{}
	<-d.gate
	return d.fakeVideoDecoder.Decode(id, size, f)
}

// startGFXSession runs c against the server end of a pipe with the
// graphics channel open; it returns the client's output and Run's result.
func startGFXSession(t *testing.T, c *Client, serverPipe net.Conn) (<-chan sentData, <-chan error) {
	t.Helper()
	out := collectClientOutput(serverPipe)
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()
	send(t, serverPipe, 1005, staticVC(gfxCreatePDU()))
	nextSent(t, out, "DVC create response")
	nextSent(t, out, "caps advertise")
	return out, runErr
}

func send(t *testing.T, conn net.Conn, ch uint16, payload []byte) {
	t.Helper()
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write(x224Data(mcsSendDataIndicationPDU(ch, payload))); err != nil {
		t.Fatalf("server write: %v", err)
	}
}

// TestGFXSlowDecodeKeepsReading: while the graphics goroutine decodes
// H.264, Run goes on reading and answers an RTT Measure Request at once.
func TestGFXSlowDecodeKeepsReading(t *testing.T) {
	dec := &gateDecoder{fakeVideoDecoder: fakeVideoDecoder{pic: packMain(randomYUV444(32, 16, 1))}, started: make(chan struct{}, 4), gate: make(chan struct{}, 4)}
	saved := newGFXVideoDecoder
	newGFXVideoDecoder = func() gfxVideoDecoder { return dec }
	t.Cleanup(func() { newGFXVideoDecoder = saved })

	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	h := newTestHandler()
	c := newGFXWireClient(clientPipe, h)
	c.msgChannel = testMsgChannel
	out, runErr := startGFXSession(t, c, serverPipe)

	data := avc420Meta([]image.Rectangle{image.Rect(0, 0, 32, 16)}, []byte{22}, []byte{0, 0, 0, 1})
	send(t, serverPipe, 1005, staticVC(gfxDataPDU(gfxCapsConfirm(gfxCapVersion107, 0), gfxResetGraphics(32, 16),
		gfxCreateSurface(1, 32, 16, 0x20), gfxMapToOutput(1, 0, 0),
		gfxStartFrame(1), gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 32, 16), data), gfxEndFrame(1))))
	<-dec.started
	f2 := [][]byte{gfxStartFrame(2), gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 32, 16), data), gfxEndFrame(2)}
	send(t, serverPipe, 1005, staticVC(gfxDataPDU(f2...)))
	send(t, serverPipe, testMsgChannel, adRequest(6, 9, adRTTContinuous))
	if d := nextSent(t, out, "RTT response"); d.channel != testMsgChannel {
		t.Fatalf("while decoding, client sent %x on channel %d before the RTT response", d.payload, d.channel)
	}
	dec.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 1")); ack != (frameAck{streamLen(f2), 1, 1}) {
		t.Fatalf("ack 1 = %+v", ack)
	}
	<-dec.started
	dec.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 2")); ack != (frameAck{0, 2, 2}) {
		t.Fatalf("ack 2 = %+v", ack)
	}
	if h.updateCount() != 2 {
		t.Fatalf("updates = %d", h.updateCount())
	}

	// Close while a frame decodes: Run ends once the decode is done.
	send(t, serverPipe, 1005, staticVC(gfxDataPDU(f2...)))
	<-dec.started
	_ = c.Close()
	select {
	case err := <-runErr:
		t.Fatalf("Run returned while a frame was decoding: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	dec.gate <- struct{}{}
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run after Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run did not return after Close")
	}
	if c.gfxW != nil {
		t.Fatalf("graphics goroutine still set after Run")
	}
}

// TestGFXSlowPresentHandlesAutoDetect verifies that while gfxWorker is blocked
// presenting a slow frame (UpdateDone), the read loop answers continuous RTT,
// Bandwidth Measure Start/Stop (including queued GFX PDU bytes), Heartbeat,
// and Network Characteristics Result PDUs before the presentation finishes.
func TestGFXSlowPresentHandlesAutoDetect(t *testing.T) {
	withVideoDecoder(t)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	h := newGateHandler()
	c := newGFXWireClient(clientPipe, h)
	h.c = c
	c.msgChannel = testMsgChannel
	out, runErr := startGFXSession(t, c, serverPipe)

	red := color.RGBA{0xFF, 0, 0, 0xFF}
	green := color.RGBA{0, 0xFF, 0, 0xFF}
	setup := [][]byte{gfxCapsConfirm(gfxCapVersion107, 0), gfxResetGraphics(32, 16), gfxCreateSurface(1, 32, 16, 0x20), gfxMapToOutput(1, 0, 0)}
	f1 := append(setup, gfxFill(1, red)...)
	f2 := gfxFill(2, green)

	send(t, serverPipe, 1005, staticVC(gfxDataPDU(f1...)))
	if px := <-h.seen; px != red {
		t.Fatalf("frame 1 = %v, want %v", px, red)
	}

	// gfxWorker is blocked in UpdateDone on frame 1; run continuous auto-detect
	// alongside a queued GFX frame 2.
	send(t, serverPipe, testMsgChannel, adRequest(6, 10, adRTTContinuous))
	if d := nextSent(t, out, "continuous RTT while presenting"); d.channel != testMsgChannel {
		t.Fatalf("sent %x on channel %d before RTT response", d.payload, d.channel)
	}

	gfxMsg2 := staticVC(gfxDataPDU(f2...))
	hb := heartbeatPDU(6)
	stop := adRequest(6, 12, adBWStopContinuous)
	frameLen := func(ch uint16, payload []byte) int {
		return len(x224Data(mcsSendDataIndicationPDU(ch, payload)))
	}
	send(t, serverPipe, testMsgChannel, adRequest(6, 11, adBWStartContinuous))
	send(t, serverPipe, 1005, gfxMsg2)
	send(t, serverPipe, testMsgChannel, hb)
	send(t, serverPipe, testMsgChannel, stop)

	bw := nextSent(t, out, "continuous BW results while presenting")
	wantBytes := uint32(frameLen(1005, gfxMsg2) + frameLen(testMsgChannel, hb) + frameLen(testMsgChannel, stop))
	if bw.channel != testMsgChannel || len(bw.payload) != 18 ||
		binary.LittleEndian.Uint32(bw.payload[14:]) != wantBytes {
		t.Fatalf("continuous BW reply = %x on ch %d, want byteCount %d", bw.payload, bw.channel, wantBytes)
	}

	send(t, serverPipe, testMsgChannel, adNetChar(13, adNetCharAll, 2, 125000, 3))
	deadline := time.Now().Add(3 * time.Second)
	for c.AutoDetectStats().NetCharResults < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	st := c.AutoDetectStats()
	if st.RTTResponses != 1 || st.BandwidthResults != 1 || st.LastByteCount != wantBytes ||
		st.NetCharResults != 1 || !st.HasBaseRTT || st.BaseRTTMs != 2 ||
		!st.HasBandwidth || st.BandwidthKbps != 125000 || st.AverageRTTMs != 3 ||
		st.Heartbeats != 1 || st.HeartbeatPeriodS != 6 {
		t.Fatalf("stats while blocked presenting = %+v", st)
	}

	// Unblock frame 1 and frame 2; both acks must arrive in order.
	h.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 1")); ack != (frameAck{streamLen(f2), 1, 1}) {
		t.Fatalf("ack 1 = %+v", ack)
	}
	if px := <-h.seen; px != green {
		t.Fatalf("frame 2 = %v, want %v", px, green)
	}
	h.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 2")); ack != (frameAck{0, 2, 2}) {
		t.Fatalf("ack 2 = %+v", ack)
	}

	_ = c.Close()
	if err := <-runErr; err != nil {
		t.Fatalf("Run after Close: %v", err)
	}
}

// TestGFXWorkerErrorEndsSession: a graphics error on the graphics
// goroutine ends Run with that error, though the server sends nothing more.
func TestGFXWorkerErrorEndsSession(t *testing.T) {
	withVideoDecoder(t)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	c := newGFXWireClient(clientPipe, newTestHandler())
	_, runErr := startGFXSession(t, c, serverPipe)
	bad := gfxDataPDU(gfxEndFrame(1))
	send(t, serverPipe, 1005, staticVC(bad[:len(bad)-1])) // pduLength runs past the stream
	select {
	case err := <-runErr:
		if !errors.Is(err, ErrTruncated) {
			t.Fatalf("Run = %v, want ErrTruncated", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run did not end on a graphics error")
	}
}

func TestGFXCountEndFrames(t *testing.T) {
	s := gfxSegmented(gfxStartFrame(1), gfxEndFrame(1), gfxStartFrame(2), gfxEndFrame(2))[2:]
	if n := gfxCountEndFrames(s); n != 2 {
		t.Fatalf("count = %d", n)
	}
	if n := gfxCountEndFrames(s[:len(s)-1]); n != 1 {
		t.Fatalf("count with a truncated last PDU = %d", n)
	}
	if n := gfxCountEndFrames([]byte{0x0C, 0, 0, 0, 4, 0, 0, 0}); n != 0 {
		t.Fatalf("count with pduLength 4 = %d", n)
	}
}

func joinPDUs(pdus ...[]byte) []byte {
	var out []byte
	for _, p := range pdus {
		out = append(out, p...)
	}
	return out
}

// TestGFXWorkerZGFXCompressedAndReset verifies that compressed single-segment,
// multipart, and history-referencing ZGFX frames decompress on the graphics
// goroutine and that DVC channel close/reopen resets c.gfxDecomp cleanly.
func TestGFXWorkerZGFXCompressedAndReset(t *testing.T) {
	withVideoDecoder(t)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	c := newGFXWireClient(clientPipe, newTestHandler())
	out, runErr := startGFXSession(t, c, serverPipe)

	enc := newZGFXTestEncoder()
	red := color.RGBA{0xFF, 0, 0, 0xFF}
	green := color.RGBA{0, 0xFF, 0, 0xFF}
	blue := color.RGBA{0, 0, 0xFF, 0xFF}

	f1 := joinPDUs(
		gfxCapsConfirm(gfxCapVersion107, 0),
		gfxResetGraphics(32, 16),
		gfxCreateSurface(1, 32, 16, 0x20),
		gfxMapToOutput(1, 0, 0),
		gfxStartFrame(1),
		gfxSolidFill(1, red, image.Rect(0, 0, 32, 16)),
		gfxEndFrame(1),
	)
	f2 := joinPDUs(gfxStartFrame(2), gfxSolidFill(1, green, image.Rect(0, 0, 32, 16)), gfxEndFrame(2))
	f3 := joinPDUs(gfxStartFrame(3), gfxSolidFill(1, blue, image.Rect(0, 0, 32, 16)), gfxEndFrame(3))

	// Frame 1: compressed single-segment; Frame 2: compressed single-segment
	// referencing Frame 1's ZGFX history; Frame 3: multipart (raw + compressed).
	send(t, serverPipe, 1005, staticVC(append([]byte{0x30, 0x07}, zgfxSingle(enc.compressed(f1))...)))
	if ack := gfxAckOf(t, nextSent(t, out, "ack 1")); ack.frameID != 1 || ack.queueDepth != 0 {
		t.Fatalf("ack 1 = %+v", ack)
	}
	send(t, serverPipe, 1005, staticVC(append([]byte{0x30, 0x07}, zgfxSingle(enc.compressed(f2))...)))
	if ack := gfxAckOf(t, nextSent(t, out, "ack 2")); ack.frameID != 2 || ack.queueDepth != 0 {
		t.Fatalf("ack 2 = %+v", ack)
	}
	split := len(f3) / 2
	mp := zgfxMultipart(len(f3), enc.raw(f3[:split]), enc.compressed(f3[split:]))
	send(t, serverPipe, 1005, staticVC(append([]byte{0x30, 0x07}, mp...)))
	if ack := gfxAckOf(t, nextSent(t, out, "ack 3")); ack.frameID != 3 || ack.queueDepth != 0 {
		t.Fatalf("ack 3 = %+v", ack)
	}

	// Close and reopen the graphics channel: c.gfxDecomp must reset on gfxWorker
	// so a brand new ZGFX encoder starts cleanly from empty history.
	send(t, serverPipe, 1005, staticVC([]byte{0x40, 0x07}))
	nextSent(t, out, "DVC close ack")
	send(t, serverPipe, 1005, staticVC(gfxCreatePDU()))
	nextSent(t, out, "DVC recreate response")
	nextSent(t, out, "caps readvertise")

	enc2 := newZGFXTestEncoder()
	f4 := joinPDUs(
		gfxCapsConfirm(gfxCapVersion107, 0),
		gfxResetGraphics(32, 16),
		gfxCreateSurface(1, 32, 16, 0x20),
		gfxMapToOutput(1, 0, 0),
		gfxStartFrame(1),
		gfxSolidFill(1, red, image.Rect(0, 0, 32, 16)),
		gfxEndFrame(1),
	)
	send(t, serverPipe, 1005, staticVC(append([]byte{0x30, 0x07}, zgfxSingle(enc2.compressed(f4))...)))
	if ack := gfxAckOf(t, nextSent(t, out, "ack after reset")); ack.frameID != 1 || ack.total != 1 {
		t.Fatalf("ack after reset = %+v", ack)
	}

	w := c.gfxW
	_ = c.Close()
	if err := <-runErr; err != nil {
		t.Fatalf("Run after Close: %v", err)
	}
	if px := c.Framebuffer().RGBAAt(5, 5); px != red {
		t.Fatalf("fb(5,5) after reset = %v, want %v", px, red)
	}
	if w.busy.Load() != 0 || w.bytes.Load() != 0 || w.frames.Load() != 0 {
		t.Fatalf("worker counters busy=%d bytes=%d frames=%d", w.busy.Load(), w.bytes.Load(), w.frames.Load())
	}
}

func TestGFXWorkerZGFXMalformedError(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
		wantErr error
	}{
		{"reserved token", []byte{0x30, 0x07, 0xE0, 0x24, 0xBE, 0x00}, ErrMalformed},
		{"multipart truncated", []byte{0x30, 0x07, 0xE1, 0x01, 0x00, 0x00, 0x00, 0x10, 0x00}, ErrTruncated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withVideoDecoder(t)
			clientPipe, serverPipe := net.Pipe()
			defer serverPipe.Close()
			c := newGFXWireClient(clientPipe, newTestHandler())
			_, runErr := startGFXSession(t, c, serverPipe)
			w := c.gfxW

			send(t, serverPipe, 1005, staticVC(tc.payload))
			select {
			case err := <-runErr:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Run = %v, want %v", err, tc.wantErr)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("Run did not end on malformed ZGFX")
			}
			if !errors.Is(w.err, tc.wantErr) {
				t.Fatalf("w.err = %v, want %v", w.err, tc.wantErr)
			}
			if w.busy.Load() != 0 || w.bytes.Load() != 0 || w.frames.Load() != 0 {
				t.Fatalf("worker counters after error: busy=%d bytes=%d frames=%d",
					w.busy.Load(), w.bytes.Load(), w.frames.Load())
			}
		})
	}
}

func TestGFXWorkerZGFXFramesCountDuringCompressedProcessing(t *testing.T) {
	withVideoDecoder(t)
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()
	h := newGateHandler()
	c := newGFXWireClient(clientPipe, h)
	h.c = c
	out := collectClientOutput(serverPipe)
	w := c.startGFXWorker()

	setup := [][]byte{gfxCapsConfirm(gfxCapVersion107, 0), gfxResetGraphics(32, 16), gfxCreateSurface(1, 32, 16, 0x20), gfxMapToOutput(1, 0, 0)}
	red := color.RGBA{0xFF, 0, 0, 0xFF}
	green := color.RGBA{0, 0xFF, 0, 0xFF}
	blue := color.RGBA{0, 0, 0xFF, 0xFF}
	white := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}

	// Single-segment compressed ZGFX message carrying 2 EndFrames, followed by
	// a multipart ZGFX message carrying 2 EndFrames.
	msg1 := joinPDUs(append(setup, append(gfxFill(1, red), gfxFill(2, green)...)...)...)
	msg2 := joinPDUs(append(gfxFill(3, blue), gfxFill(4, white)...)...)

	enc := newZGFXTestEncoder()
	sendMsg1 := append([]byte{0x30, 0x07}, zgfxSingle(enc.compressed(msg1))...)
	split := len(msg2) / 2
	sendMsg2 := append([]byte{0x30, 0x07}, zgfxMultipart(len(msg2), enc.raw(msg2[:split]), enc.compressed(msg2[split:]))...)

	for _, dvc := range [][]byte{gfxCreatePDU(), sendMsg1} {
		if err := c.handleVirtualChannel(1005, staticVC(dvc)); err != nil {
			t.Fatalf("handleVirtualChannel: %v", err)
		}
	}
	nextSent(t, out, "DVC create response")
	nextSent(t, out, "caps advertise")

	// Frame 1 is paused in UpdateDone: onPDU already consumed frame 1, so w.frames
	// must reflect the remaining queued frame (1) inside compressed msg1.
	if px := <-h.seen; px != red {
		t.Fatalf("frame 1 = %v, want %v", px, red)
	}
	if got := w.frames.Load(); got != 1 {
		t.Fatalf("w.frames during compressed frame 1 = %d, want 1", got)
	}

	// Queue multipart msg2 while frame 1 is paused, then step through frames 1..4.
	if err := c.handleVirtualChannel(1005, staticVC(sendMsg2)); err != nil {
		t.Fatalf("handleVirtualChannel msg2: %v", err)
	}
	h.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 1")); ack.frameID != 1 {
		t.Fatalf("ack 1 = %+v", ack)
	}

	if px := <-h.seen; px != green {
		t.Fatalf("frame 2 = %v, want %v", px, green)
	}
	if got := w.frames.Load(); got < 0 {
		t.Fatalf("w.frames went negative during frame 2: %d", got)
	}
	h.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 2")); ack.frameID != 2 {
		t.Fatalf("ack 2 = %+v", ack)
	}

	// Frame 3 is the first frame in multipart msg2: w.frames was reconciled to 2
	// after decompression and decremented to 1 for frame 3, leaving 1 queued.
	if px := <-h.seen; px != blue {
		t.Fatalf("frame 3 = %v, want %v", px, blue)
	}
	if got := w.frames.Load(); got != 1 {
		t.Fatalf("w.frames during multipart frame 3 = %d, want 1", got)
	}
	h.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 3")); ack.frameID != 3 {
		t.Fatalf("ack 3 = %+v", ack)
	}

	if px := <-h.seen; px != white {
		t.Fatalf("frame 4 = %v, want %v", px, white)
	}
	if got := w.frames.Load(); got != 0 {
		t.Fatalf("w.frames during multipart frame 4 = %d, want 0", got)
	}
	h.gate <- struct{}{}
	if ack := gfxAckOf(t, nextSent(t, out, "ack 4")); ack.frameID != 4 || ack.queueDepth != 0 {
		t.Fatalf("ack 4 = %+v", ack)
	}

	c.stopGFXWorker(w)
	st := c.GFXStats()
	if st.Acks != 4 || st.QueuedFramesMax != 1 || st.QueuedFramesSum != 2 {
		t.Fatalf("stats = %+v, want Acks=4 QueuedFramesMax=1 QueuedFramesSum=2", st)
	}
	if w.busy.Load() != 0 || w.bytes.Load() != 0 || w.frames.Load() != 0 {
		t.Fatalf("worker counters busy=%d bytes=%d frames=%d", w.busy.Load(), w.bytes.Load(), w.frames.Load())
	}
}

type sentData struct {
	channel uint16
	payload []byte
}

// parseSendDataRequest reads an MCS Send Data Request from the body of a
// TPKT (X.224 Data TPDU first).
func parseSendDataRequest(body []byte) (sentData, error) {
	x, err := parseX224Data(body)
	if err != nil {
		return sentData{}, err
	}
	r := newWireReader(x)
	if typ, err := r.u8("SDrq type"); err != nil || typ != 0x64 {
		return sentData{}, errMalformed("not a Send Data Request")
	}
	if _, err := r.u16be("SDrq initiator"); err != nil {
		return sentData{}, err
	}
	ch, err := r.u16be("SDrq channel")
	if err != nil {
		return sentData{}, err
	}
	if _, err := r.u8("SDrq priority"); err != nil {
		return sentData{}, err
	}
	n, err := r.u8("SDrq length")
	if err != nil {
		return sentData{}, err
	}
	length := int(n)
	if n&0x80 != 0 {
		lo, err := r.u8("SDrq length")
		if err != nil {
			return sentData{}, err
		}
		length = int(n&0x7F)<<8 | int(lo)
	}
	p, err := r.bytes(length, "SDrq payload")
	return sentData{channel: ch, payload: p}, err
}
