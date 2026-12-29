// Derived from TigerVNC common/rfb/CMsgReader.cxx and CConnection.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright 2009-2019 Pierre Ossman for Cendio AB
// Copyright 2011-2019 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package rfb

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"io"
	"log/slog"
	"strings"

	"github.com/si-mods/MyVNC/internal/text"
	"github.com/si-mods/MyVNC/rfb/ard"
	"github.com/si-mods/MyVNC/rfb/pixel"
)

const maxAudioData = 1 << 20

func (c *Client) readMsg() error {
	t := c.rd.u8()
	if c.rd.err != nil {
		return c.rd.err
	}
	c.log.Debug("rfb: message", "type", t)
	if c.appleARD {
		switch t {
		case 0x04, 0x07, 0x14, 0x1f, 0x20, 0x22, 0x23, 0x51:
			return c.readARDServerMessage(t)
		}
	}
	switch t {
	case msgFramebufferUpdate:
		return c.readFramebufferUpdate()
	case msgSetColourMapEntries:
		c.rd.skip(1)
		c.rd.u16()
		n := c.rd.u16()
		c.rd.skip(int64(n) * 6)
		return c.rd.err
	case msgBell:
		c.h.Bell()
		return nil
	case msgServerCutText:
		return c.readServerCutText()
	case msgEndOfCU:
		if !c.serverCU {
			c.log.Info("rfb: server supports continuous updates")
		}
		c.serverCU = true
		return c.endOfCU()
	case msgServerFence:
		return c.readFence()
	case msgQEMUServer:
		return c.readQEMUServerMessage()
	}
	return fmt.Errorf("rfb: unknown message type %d", t)
}

func (c *Client) readFramebufferUpdate() error {
	c.rd.skip(1)
	n := int(c.rd.u16())
	if c.rd.err != nil {
		return c.rd.err
	}

	// Request the next update before decoding this one, unless the
	// server sends them unasked (continuous updates).
	c.updateStart()
	c.mu.Lock()
	var err error
	ask := !c.cuEnabled
	w, h := c.requestSizeLocked() // see display.go
	if c.hpHoldingLocked() {
		// The picture is the media stream's; RFB only brings cursors and
		// layouts, which the armed one pixel still does.
		w, h, ask = 1, 1, ask && !c.hp.live
	}
	c.disp.inUpdate, c.disp.heldReq = true, w == 1 && h == 1
	if c.appleARD && w > 0 && h > 0 {
		err = c.writeLocked(ardAutoFBUpdate(true, w, h))
	}
	if err == nil {
		err = c.sendChangesLocked()
	}
	if err == nil && ask {
		err = c.writeLocked(framebufferUpdateRequest(true, w, h))
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}

	for ; n > 0; n-- {
		x, y := int(c.rd.u16()), int(c.rd.u16())
		w, h := int(c.rd.u16()), int(c.rd.u16())
		enc := c.rd.s32()
		if c.rd.err != nil {
			return c.rd.err
		}
		c.log.Debug("rfb: rect", "x", x, "y", y, "w", w, "h", h, "encoding", enc)
		rect := image.Rect(x, y, x+w, y+h)
		start := c.inPos()
		last, err := c.readRect(rect, enc)
		if enc >= 0 {
			c.countRect(enc, c.inPos()-start, rect)
		}
		if err != nil {
			return err
		}
		if last {
			break
		}
	}
	if err := c.flush(); err != nil {
		return err
	}
	return c.updateEnd()
}

// flush waits for the rectangles being decoded and passes them to
// Updated, as TigerVNC's DecodeManager::flush.
func (c *Client) flush() error {
	if err := c.dm.wait(); err != nil {
		return err
	}
	for _, r := range c.decoded {
		c.h.Updated(r)
	}
	c.decoded = c.decoded[:0]
	return nil
}

func (c *Client) updateEnd() error {
	c.mu.Lock()
	err := c.updateEndLocked()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	// The -259 rect says the server can send audio; ask once.
	if ah, ok := c.h.(AudioHandler); ok && c.serverAudio && !c.audioAsked {
		c.audioAsked = true
		f, ch, hz := ah.AudioFormat()
		c.log.Info("rfb: requesting audio", "format", f, "channels", ch, "frequency", hz)
		if err := c.write(qemuAudioSetFormat(f, ch, hz)); err != nil {
			return err
		}
		if err := c.write(qemuAudioEnable(true)); err != nil {
			return err
		}
	}
	c.h.UpdateDone()
	if err := c.displayStep(); err != nil {
		return err
	}
	return c.hpStep()
}

func (c *Client) updateEndLocked() error {
	// ponytail: the switch happens here, as in the C++, so the request
	// for the next update already went out in plain text (#6); the log
	// shows the order until it is checked against a Mac.
	if k := c.ardPending; k != nil && !c.ardEnabled {
		c.ardPending = nil
		if err := c.writeLocked(ardSetEncryption(true)); err != nil {
			return err
		}
		var ar io.Reader = ard.NewReader(c.rd.r, k[0], k[1])
		if c.rawTap != nil { // test-only capture of the decrypted stream (#43)
			ar = io.TeeReader(ar, c.rawTap)
		}
		c.rd.r = bufio.NewReader(ar)
		c.wrapOutLocked(func(w io.Writer) io.Writer { return ard.NewWriter(w, k[0], k[1]) })
		c.ardEnabled = true
		c.log.Info("rfb: ARD session encryption active", "afterUpdate", c.updates+1)
	}
	// Past the update in the old format, a pending one takes over.
	if c.pendingPF != nil && !c.cuEnabled {
		c.pf, c.pendingPF = *c.pendingPF, nil
	}
	c.updates++
	if c.updates == 1 && c.serverCU {
		c.cuEnabled = true
		c.log.Info("rfb: enabling continuous updates")
		if err := c.writeLocked(enableCU(true, c.width, c.height)); err != nil {
			return err
		}
	}
	return c.autoSelectLocked()
}

func (c *Client) readFence() error {
	c.rd.skip(3)
	flags := c.rd.u32()
	n := c.rd.u8()
	data := c.rd.bytes(int(n))
	if c.rd.err != nil {
		return c.rd.err
	}
	if !c.fenceSeen {
		c.fenceSeen = true
		c.log.Info("rfb: server supports fences")
	}
	c.log.Debug("rfb: fence", "flags", flags)
	if n > 64 {
		return nil // too large, ignored as TigerVNC does
	}
	if flags&fenceRequest == 0 {
		c.fenceReply(data)
		return nil
	}
	// Messages are handled synchronously, in order, so BlockBefore and
	// BlockAfter already hold; SyncNext is dropped, as TigerVNC does.
	return c.write(fenceMsg(flags&(fenceBlockBefore|fenceBlockAfter), data))
}

func (c *Client) readQEMUServerMessage() error {
	sub := c.rd.u8()
	op := c.rd.u16()
	if c.rd.err != nil {
		return c.rd.err
	}
	// No length field: anything unknown loses the message boundary.
	if sub != qemuAudio {
		return fmt.Errorf("rfb: unknown QEMU submessage %d", sub)
	}
	ah, ok := c.h.(AudioHandler)
	if !ok || !c.audioAsked {
		return errors.New("rfb: unexpected audio message")
	}
	switch op {
	case 0:
		ah.AudioEnd()
	case 1:
		ah.AudioBegin()
	case 2:
		n := c.rd.u32()
		if c.rd.err == nil && n > maxAudioData {
			return errors.New("rfb: audio data is too large")
		}
		data := c.rd.bytes(int(n))
		if c.rd.err != nil {
			return c.rd.err
		}
		ah.AudioData(data)
	default:
		return fmt.Errorf("rfb: unknown QEMU audio operation %d", op)
	}
	return nil
}

func (c *Client) readRect(r image.Rectangle, enc int32) (last bool, err error) {
	switch enc {
	case PseudoEncodingLastRect:
		return true, nil
	case PseudoEncodingCursor:
		return false, c.readSetCursor(r)
	case PseudoEncodingCursorWithAlpha:
		return false, c.readSetCursorWithAlpha(r)
	case PseudoEncodingXCursor:
		return false, c.readSetXCursor(r)
	case PseudoEncodingVMwareCursor:
		return false, c.readSetVMwareCursor(r)
	case PseudoEncodingVMwareCursorPosition:
		c.cursorPos(r.Min)
		return false, nil
	case PseudoEncodingLEDState:
		return false, c.ledState(uint32(c.rd.u8()))
	case PseudoEncodingVMwareLEDState:
		return false, c.ledState(c.rd.u32()) // same bits as -261
	case PseudoEncodingQEMUAudio:
		if !c.serverAudio {
			c.log.Info("rfb: server supports QEMU audio")
		}
		c.serverAudio = true
		return false, nil
	case PseudoEncodingDesktopName:
		n := c.rd.u32()
		if c.rd.err == nil && n > 1<<20 {
			return false, errors.New("rfb: desktop name is too long")
		}
		name := c.rd.bytes(int(n))
		if c.rd.err != nil {
			return false, c.rd.err
		}
		// As TigerVNC: up to the first NUL, and dropped unless UTF-8.
		s, _, _ := strings.Cut(string(name), "\x00")
		if r != (image.Rectangle{}) || !text.IsValidUTF8(s) {
			c.log.Info("rfb: invalid desktop name received")
			return false, nil
		}
		c.name = s
		c.h.Name(c.name)
		return false, nil
	case PseudoEncodingDesktopSize:
		return false, c.resize(r.Dx(), r.Dy())
	case PseudoEncodingExtendedDesktopSize:
		screens := c.rd.u8()
		c.rd.skip(3)
		var id, flags uint32
		for i := 0; i < int(screens); i++ {
			sid := c.rd.u32()
			c.rd.skip(8)
			sf := c.rd.u32()
			if i == 0 {
				id, flags = sid, sf
			}
		}
		if c.rd.err != nil {
			return false, c.rd.err
		}
		c.mu.Lock()
		c.setDesktop = true
		c.mu.Unlock()
		// x is the reason, y the result; a failed client request changes nothing.
		if r.Min.X == reasonClient && r.Min.Y != resultSuccess {
			c.log.Info("rfb: remote resize failed", "result", r.Min.Y)
			if dh, ok := c.h.(DesktopSizeHandler); ok {
				dh.DesktopSizeFailed(r.Min.Y)
			}
			return false, nil
		}
		c.mu.Lock()
		c.screenID, c.screenFlag = id, flags
		c.mu.Unlock()
		return false, c.resize(r.Dx(), r.Dy())
	case PseudoEncodingQEMUKeyEvent:
		c.mu.Lock()
		c.qemuKeys = true
		c.mu.Unlock()
		c.log.Info("rfb: server supports QEMU key events")
		return false, nil
	case PseudoEncodingExtendedMouseButtons:
		c.mu.Lock()
		c.extMouse = true
		c.mu.Unlock()
		return false, nil
	}
	if c.appleARD {
		switch enc {
		case PseudoEncodingARDCursorPos:
			c.cursorPos(r.Min)
			return false, nil
		case PseudoEncodingARDDisplayInfo:
			c.mu.Lock()
			c.ardLayout = true // read by the display timers
			c.mu.Unlock()
			w, h := c.rd.u16(), c.rd.u16()
			count := c.rd.u16()
			c.rd.skip(4 + int64(count)*28)
			c.log.Debug("rfb: ARD layout 1101", "width", w, "height", h, "displays", count)
			if c.rd.err == nil && w != 0 && h != 0 {
				c.displayLaid(int(w), int(h))
				return false, c.resize(int(w), int(h))
			}
			return false, c.rd.err
		case PseudoEncodingARDUserInfo:
			c.rd.skip(int64(c.rd.u16()))
			size := c.rd.u32()
			c.rd.skip(4)
			if c.rd.err == nil && size > 16<<20 {
				return false, errors.New("rfb: ARD user image is too large")
			}
			c.rd.skip(int64(size))
			return false, c.rd.err
		case PseudoEncodingARDCursorAlpha:
			return false, c.readARDCursorAlpha(r)
		case PseudoEncodingARDDisplayInfo2:
			c.mu.Lock()
			c.ardLayout = true // read by the display timers
			c.mu.Unlock()
			body := c.rd.bytes(int(c.rd.u16()))
			if c.rd.err != nil {
				return false, c.rd.err
			}
			c.log.Debug("rfb: ARD layout 1105", "body", fmt.Sprintf("%x", body))
			if w, h, ok := ardLayout2Size(body); ok {
				c.displayLaid(w, h)
				if w != c.width || h != c.height { // only this goroutine sets them
					return false, c.resize(w, h)
				}
			}
			return false, nil
		case PseudoEncodingARDSessionEncryption:
			return false, c.readARDSessionEncryption()
		case EncodingARDProMode, PseudoEncodingARDMediaStream:
			n := c.rd.u16()
			payload := append([]byte{byte(n >> 8), byte(n)}, c.rd.bytes(int(n))...)
			if c.rd.err != nil {
				return false, c.rd.err
			}
			if mh, ok := c.h.(ARDMediaHandler); ok {
				mh.ARDMedia(enc, payload)
			}
			if enc == EncodingARDProMode {
				return false, c.hpReply(payload)
			}
			return false, nil
		}
	}
	return false, c.dataRect(r, enc)
}

func (c *Client) syncFramebuffer() {
	if fh, ok := c.h.(FrameSyncHandler); ok {
		fh.SyncFramebuffer(c.fb)
	}
}

func (c *Client) dataRect(r image.Rectangle, enc int32) error {
	if r.Max.X > c.fb.Rect.Dx() || r.Max.Y > c.fb.Rect.Dy() {
		return fmt.Errorf("rfb: invalid rectangle received: %v exceeds %v", r, c.fb.Rect)
	}
	if enc == EncodingCopyRect {
		c.syncFramebuffer()
	}
	dec := c.opt.Decoders[enc]
	if dec == nil {
		return fmt.Errorf("rfb: unknown encoding %d", enc)
	}
	if pd, ok := dec.(pixel.ParallelDecoder); ok && c.dm.workers > 1 {
		if err := c.dm.submit(c, pd, enc, r); err != nil {
			return err
		}
		c.decoded = append(c.decoded, r)
		return nil
	}
	// Other decoders (ARD, MVS) run here, alone.
	if err := c.flush(); err != nil {
		return err
	}
	if err := dec.Decode(c.rd.r, r, &c.pf, c.fb); err != nil {
		return err
	}
	c.h.Updated(r)
	return nil
}

// resize reallocates the framebuffer, keeping the still valid area and
// filling new areas with opaque black.
func (c *Client) resize(w, h int) error {
	if err := c.flush(); err != nil {
		return err
	}
	c.syncFramebuffer()
	fb := newFramebuffer(w, h)
	draw.Draw(fb, fb.Rect, c.fb, image.Point{}, draw.Src)
	c.fb = fb
	c.mu.Lock()
	c.width, c.height = w, h
	var err error
	if c.cuEnabled {
		err = c.writeLocked(enableCU(true, w, h))
	}
	c.mu.Unlock()
	c.log.Info("rfb: desktop resized", "width", w, "height", h)
	c.h.Resize(w, h)
	return err
}

func (c *Client) ledState(state uint32) error {
	if c.rd.err != nil {
		return c.rd.err
	}
	c.log.Debug("rfb: LED state", "state", state)
	if lh, ok := c.h.(LEDHandler); ok {
		lh.LEDState(state)
	}
	return nil
}

func (c *Client) readARDSessionEncryption() error {
	version := c.rd.u32()
	var ek, eiv [16]byte
	c.rd.read(ek[:])
	c.rd.read(eiv[:])
	if c.rd.err != nil {
		return c.rd.err
	}
	if version != 1 {
		return errors.New("rfb: unsupported ARD session encryption version")
	}
	if c.ardKey == nil {
		// 1103 is advertised to every ARD server, as in the C++, which
		// fails here; without a DH key the session stays in plain text.
		c.log.Warn("rfb: ARD session encryption offered without a DH key; ignored")
		return nil
	}
	c.ardPending = &[2][16]byte{ard.DecryptBlock(*c.ardKey, ek), ard.DecryptBlock(*c.ardKey, eiv)}
	c.log.Info("rfb: ARD session encryption offered; switching at the end of this update", "update", c.updates+1)
	return nil
}

func (c *Client) readARDServerMessage(t byte) error {
	c.dumpARDBody(t)
	switch t {
	case 0x14:
		// MiscStatus: u16 version, u16 command; 2 says the Mac's
		// pasteboard changed.
		c.rd.skip(1)
		body := c.rd.bytes(int(c.rd.u16()))
		if c.rd.err != nil {
			return c.rd.err
		}
		if len(body) < 4 {
			return nil
		}
		cmd := be.Uint16(body[2:])
		c.log.Debug("rfb: ARD status", "command", cmd)
		if cmd == 2 {
			return c.clipboardNotify(clipboardUTF8)
		}
	case 0x1f:
		return c.readARDPasteboard()
	case 0x20:
		// ServerDragEvent: [u32 sessionID/type][u32 extraSize][extra].
		// A drag the Mac starts toward the viewer; the payload is a zlib
		// drag pasteboard (file promises, drag image). Skipped for now;
		// see docs/ard-drag.md. The body is dumped above at debug level.
		c.rd.skip(4)
		c.rd.skip(int64(c.rd.u32()))
	case 0x22:
		// FileCopy record from the Mac: same framing as our outbound 0x22
		// command, [pad u8][u32 bodyLen][body]. Carries file-copy status
		// and (for a download) file content. See docs/ard-drag.md.
		c.rd.skip(1)
		n := c.rd.u32()
		if c.rd.err != nil {
			return c.rd.err
		}
		if n > 64<<20 {
			return fmt.Errorf("rfb: ARD file-copy record too large (%d)", n)
		}
		body := c.rd.bytes(int(n))
		if c.rd.err != nil {
			return c.rd.err
		}
		c.log.Debug("rfb: ARD file-copy 0x22", "len", n, "body", hex.EncodeToString(body))
		if !c.deliverFileCopy(body) && c.fcServer != nil {
			c.fcServer(body)
		}
	case 0x23:
		// Server file-copy status (SSFileCopy ItemInfo/ProgressInfo/
		// ResultInfo). The viewer advertises accepting it in ViewerInfo,
		// so the Mac may send it during a transfer; without it the
		// session would hit the generic "unknown message type" and die.
		// ponytail: u16-length skip is the 0x51/metadata framing, not yet
		// confirmed for 0x23; the debug dump above captures the real
		// bytes. Replace with a real parser once the layout is verified.
		c.rd.skip(int64(c.rd.u16()))
	case 0x51:
		c.rd.skip(int64(c.rd.u16()))
	}
	return c.rd.err
}

// dumpARDBody logs, at debug level, the message type and a bounded hex
// of the already-buffered body that follows it, without consuming the
// stream. It is the diagnostic hook for the ARD drag/file-copy work
// (issue #43): it shows what every ARD server message carries, unknown
// types included. The peek never blocks — it reads only what the
// bufio.Reader already holds — so it cannot desync or stall a session.
func (c *Client) dumpARDBody(t byte) {
	if !c.log.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	br, ok := c.rd.r.(*bufio.Reader)
	if !ok {
		return
	}
	n := min(br.Buffered(), 64)
	if n <= 0 {
		return
	}
	b, err := br.Peek(n)
	if err != nil && len(b) == 0 {
		return
	}
	c.log.Debug("rfb: ARD server message", "type", t,
		"buffered", br.Buffered(), "head", hex.EncodeToString(b))
}

// countRect notes a real encoding's wire bytes and rectangles. The read
// loop is the only writer; LinkStats reads the map under encMu.
func (c *Client) countRect(enc int32, bytes int64, r image.Rectangle) {
	if bytes < 0 {
		bytes = 0
	}
	c.encMu.Lock()
	n := c.encStats[enc]
	if n == nil {
		n = new(encodingStat)
		c.encStats[enc] = n
	}
	n.bytes += bytes
	n.rects++
	c.encMu.Unlock()
	if enc == EncodingCopyRect {
		c.copyRects.Add(1)
		c.copyPixels.Add(int64(r.Dx() * r.Dy()))
	}
}
