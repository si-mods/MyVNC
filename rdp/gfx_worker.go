// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"encoding/binary"
	"math"
	"sync/atomic"
	"time"
)

// While Run reads, the graphics pipeline decodes on a goroutine of its own.
// H.264 decoding takes up to tens of milliseconds a frame; on the reading
// goroutine it would delay the auto-detect replies the server times, input
// and the TCP window. Reading stays in order with decoding: the reading
// goroutine unwraps each graphics message (the bulk decompressor keeps
// history across messages) and queues its RDPGFX PDUs; the graphics
// goroutine processes them in that order, presents each frame and then
// acknowledges it, reporting what is still queued as queueDepth.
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
	stream []byte        // RDPGFX PDUs of one message
	frames int64         // End Frame PDUs in stream
	gfxID  uint32        // the graphics channel replies go to
	dvc    uint16        // the drdynvc static channel
	reset  bool          // the channel was opened or closed: a new pipeline
	sync   chan struct{} // closed once the items before it are done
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
		c.resetGFXPipeline()
		return nil
	}
	if c.gfx == nil {
		c.resetGFXPipeline()
	}
	left, framesLeft := int64(len(it.stream)), it.frames
	defer func() {
		// A malformed stream ends early, and the session with it.
		w.bytes.Add(-left)
		w.frames.Add(-framesLeft)
	}()
	onPDU := func(cmd uint16, n int) {
		left -= int64(n)
		w.bytes.Add(-int64(n))
		if cmd == gfxCmdEndFrame && framesLeft > 0 {
			framesLeft--
			w.frames.Add(-1)
		}
	}
	return c.handleGFXStream(it.stream, onPDU, func(pdu []byte) error {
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

// queueGFX unwraps a graphics channel message and queues its PDUs for the
// graphics goroutine; reading goroutine.
func (c *Client) queueGFX(msg []byte, gfxID uint32, dvc uint16) error {
	stream, err := c.gfxDecompress(msg)
	if err != nil {
		return err
	}
	stream = bytes.Clone(stream) // the decompressor reuses its buffer
	frames := gfxCountEndFrames(stream)
	w := c.gfxW
	w.busy.Add(1)
	w.bytes.Add(int64(len(stream)))
	w.frames.Add(frames)
	return w.send(gfxWork{stream: stream, frames: frames, gfxID: gfxID, dvc: dvc})
}

// queueGFXReset starts the graphics channel over after the messages
// queued so far; reading goroutine.
func (c *Client) queueGFXReset() error {
	c.gfxDecomp = nil // a new one for the next message
	c.gfxW.busy.Add(1)
	return c.gfxW.send(gfxWork{reset: true})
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
