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
