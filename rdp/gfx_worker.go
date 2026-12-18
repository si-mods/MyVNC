// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"encoding/binary"
	"math"
	"sync/atomic"
	"time"
)

// While Run reads, the graphics pipeline decompresses and decodes on a
// goroutine of its own. Both ZGFX bulk decompression and H.264 decoding take
// substantial CPU time per frame; on the reading goroutine they would delay
// the auto-detect replies the server times, input and the TCP window. Reading
// stays in order with decoding: the reading goroutine queues each raw
// graphics message (the bulk decompressor keeps history across messages); the
// graphics goroutine decompresses and processes them in that order, presents
// each frame and then acknowledges it, reporting what is still queued as
// queueDepth.
//
// The graphics goroutine owns the pipeline, and while it has work, the
// framebuffer and the handler's display methods (Resize, Updated,
// UpdateDone, VideoFrame). The reading goroutine, the only one to queue
// work, calls gfxIdle before it uses them.

// gfxQueueLen is how many graphics messages can wait; reading waits too
// once they are queued.
const gfxQueueLen = 64

// gfxWork is one item for the graphics goroutine.
type gfxWork struct {
	raw         []byte        // RDP_SEGMENTED_DATA message to decompress and process
	queuedBytes int64         // byte estimate added to worker.bytes on enqueue
	frames      int64         // End Frame PDUs counted on enqueue
	gfxID       uint32        // the graphics channel replies go to
	dvc         uint16        // the drdynvc static channel
	reset       bool          // the channel was opened or closed: a new pipeline
	sync        chan struct{} // closed once the items before it are done
}

type gfxWorker struct {
	work chan gfxWork
	quit chan struct{} // closed to end the goroutine
	done chan struct{} // closed when it ended
	err  error         // why it ended on its own; read once done is closed

	busy   atomic.Int64 // stream and reset items queued or in hand
	bytes  atomic.Int64 // bytes of PDUs queued and not processed yet
	frames atomic.Int64 // End Frame PDUs queued and not processed yet
}

// startGFXWorker starts the graphics goroutine for Run.
func (c *Client) startGFXWorker() *gfxWorker {
	w := &gfxWorker{
		work: make(chan gfxWork, gfxQueueLen),
		quit: make(chan struct{}),
		done: make(chan struct{}),
	}
	c.gfxW = w
	go c.runGFXWorker(w)
	return w
}

// stopGFXWorker ends the graphics goroutine once it is done with the item
// in hand, drops what is queued and waits for it.
func (c *Client) stopGFXWorker(w *gfxWorker) {
	close(w.quit)
	<-w.done
	c.gfxW = nil
}

func (c *Client) runGFXWorker(w *gfxWorker) {
	defer func() {
		close(w.done)
		if w.err != nil {
			c.interruptRead()
		}
	}()
	for {
		select {
		case <-w.quit:
			return
		case it := <-w.work:
			select {
			case <-w.quit:
				return
			default:
			}
			if it.sync != nil {
				close(it.sync)
				continue
			}
			err := c.doGFXWork(w, it)
			w.busy.Add(-1)
			if err != nil {
				w.err = err
				return
			}
		}
	}
}

// doGFXWork processes one item on the graphics goroutine.
func (c *Client) doGFXWork(w *gfxWorker, it gfxWork) error {
	if it.reset {
		c.gfxDecomp = nil
		c.resetGFXPipeline()
		return nil
	}
	if c.gfx == nil {
		c.resetGFXPipeline()
	}
	left, framesLeft := it.queuedBytes, it.frames
	defer func() {
		// A malformed stream or ZGFX error ends early, and the session with it.
		w.bytes.Add(-left)
		w.frames.Add(-framesLeft)
	}()
	stream, err := c.gfxDecompress(it.raw)
	if err != nil {
		return err
	}
	streamLen := int64(len(stream))
	if diff := streamLen - left; diff != 0 {
		w.bytes.Add(diff)
		left = streamLen
	}
	actualFrames := gfxCountEndFrames(stream)
	if diff := actualFrames - framesLeft; diff != 0 {
		w.frames.Add(diff)
		framesLeft = actualFrames
	}
	onPDU := func(cmd uint16, n int) {
		left -= int64(n)
		w.bytes.Add(-int64(n))
		if cmd == gfxCmdEndFrame && framesLeft > 0 {
			framesLeft--
			w.frames.Add(-1)
		}
	}
	return c.handleGFXStream(stream, onPDU, func(pdu []byte) error {
		for _, dvc := range dynVCDataPDUs(it.gfxID, pdu) {
			if err := c.sendChannel(it.dvc, dvc, false); err != nil {
				return err
			}
		}
		return nil
	})
}

// send queues it, waiting while the queue is full; reading goroutine.
func (w *gfxWorker) send(it gfxWork) error {
	select {
	case w.work <- it:
		return nil
	case <-w.done:
		if w.err != nil {
			return w.err
		}
		return ErrConnectionClosed
	}
}

// queueGFX queues a raw graphics channel message for the graphics goroutine
// to decompress and process; reading goroutine.
func (c *Client) queueGFX(msg []byte, gfxID uint32, dvc uint16) error {
	queuedBytes, frames := gfxQueuedEstimate(msg)
	w := c.gfxW
	w.busy.Add(1)
	w.bytes.Add(queuedBytes)
	w.frames.Add(frames)
	if err := w.send(gfxWork{raw: msg, queuedBytes: queuedBytes, frames: frames, gfxID: gfxID, dvc: dvc}); err != nil {
		w.busy.Add(-1)
		w.bytes.Add(-queuedBytes)
		w.frames.Add(-frames)
		return err
	}
	return nil
}

// queueGFXReset starts the graphics channel over after the messages
// queued so far; reading goroutine.
func (c *Client) queueGFXReset() error {
	w := c.gfxW
	w.busy.Add(1)
	if err := w.send(gfxWork{reset: true}); err != nil {
		w.busy.Add(-1)
		return err
	}
	return nil
}

// gfxQueuedEstimate returns the uncompressed byte count (or raw length when
// compressed single-segment) and countable End Frame PDUs in msg.
func gfxQueuedEstimate(msg []byte) (queuedBytes, frames int64) {
	if len(msg) >= 2 && msg[0] == zgfxSegmentedSingle &&
		msg[1]&zgfxCompressionTypeMask == zgfxCompressionTypeRDP8 &&
		msg[1]&zgfxPacketCompressed == 0 {
		stream := msg[2:]
		return int64(len(stream)), gfxCountEndFrames(stream)
	}
	if len(msg) >= 7 && msg[0] == zgfxSegmentedMultipart {
		return int64(binary.LittleEndian.Uint32(msg[3:7])), 0
	}
	return int64(len(msg)), 0
}

// gfxCountEndFrames counts the End Frame PDUs of an RDPGFX PDU stream, up
// to the first malformed header, which the graphics goroutine reports.
func gfxCountEndFrames(stream []byte) int64 {
	var n int64
	for len(stream) >= 8 {
		size := binary.LittleEndian.Uint32(stream[4:])
		if size < 8 || uint64(size) > uint64(len(stream)) {
			break
		}
		if binary.LittleEndian.Uint16(stream) == gfxCmdEndFrame {
			n++
		}
		stream = stream[size:]
	}
	return n
}

// gfxIdle waits until the graphics goroutine has done every queued item:
// the caller can then use the framebuffer and the handler's display
// methods until it queues more. Reading goroutine only.
func (c *Client) gfxIdle() {
	w := c.gfxW
	if w == nil || w.busy.Load() == 0 {
		return
	}
	ch := make(chan struct{})
	select {
	case w.work <- gfxWork{sync: ch}:
	case <-w.done:
		return
	}
	select {
	case <-ch:
	case <-w.done:
	}
}

// gfxFailure returns the error that ended the graphics goroutine, if one did.
func (c *Client) gfxFailure() error {
	w := c.gfxW
	if w == nil {
		return nil
	}
	select {
	case <-w.done:
		return w.err
	default:
		return nil
	}
}

// interruptRead makes a pending read return, so that Run sees the graphics
// goroutine failed. A read timeout leaves the connection usable.
func (c *Client) interruptRead() {
	c.writeMu.Lock()
	conn := c.conn
	c.writeMu.Unlock()
	if conn != nil {
		_ = conn.SetReadDeadline(time.Unix(1, 0))
	}
}

// gfxQueueDepth returns queueDepth for a Frame Acknowledge PDU: the bytes
// of graphics PDUs queued and not yet processed ([MS-RDPEGFX] 2.2.2.13:
// "the size, in bytes, of the graphics messages that have been buffered at
// the client and not yet processed"). Zero, QUEUE_DEPTH_UNAVAILABLE, is
// also what an empty queue reports. It records the depth in GFXStats.
func (c *Client) gfxQueueDepth() uint32 {
	var depth, frames int64
	if w := c.gfxW; w != nil {
		depth, frames = max(0, w.bytes.Load()), max(0, w.frames.Load())
	}
	n := &c.gfxStats
	n.acks.Add(1)
	n.queueDepthSum.Add(depth)
	n.queuedFramesSum.Add(frames)
	if depth > n.queueDepthMax.Load() {
		n.queueDepthMax.Store(depth)
	}
	if frames > n.queuedFramesMax.Load() {
		n.queuedFramesMax.Store(frames)
	}
	return uint32(min(depth, math.MaxUint32-1))
}
