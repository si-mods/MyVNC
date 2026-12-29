// RFB clipboard: standard ServerCutText, Extended Clipboard, and ARD pasteboard.
//
// Derived from TigerVNC common/rfb/CMsgReader.cxx and CConnection.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2002-2005 RealVNC Ltd.  All Rights Reserved.
// Copyright 2009-2019 Pierre Ossman for Cendio AB
// Copyright 2011-2019 Pierre Ossman for Cendio AB
// Ported to Go by the MyVNC authors, 2026.

package rfb

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"

	"github.com/si-mods/MyVNC/internal/text"
)

const (
	maxCutText    = 256 * 1024
	ardTextFlavor = "public.utf8-plain-text"
)

// readARDPasteboard reads the Mac's pasteboard, the reply to
// ardFetchPasteboard: 1f, 0, promises, pad, u32 id, u32 sizes
// uncompressed and compressed, then zlib (ending in a sync flush) of
// the archive described at ardPasteboard. Only the UTF-8 text flavor is
// kept; the rest, often far larger, is inflated and dropped.
func (c *Client) readARDPasteboard() error {
	c.rd.skip(7)
	size, zsize := c.rd.u32(), c.rd.u32()
	if c.rd.err != nil {
		return c.rd.err
	}
	if size > 100<<20 || zsize > 100<<20 {
		return errors.New("rfb: ARD pasteboard is too large")
	}
	in := io.LimitReader(c.rd.r, int64(zsize))
	data, found, err := ardPasteboardText(in, size, c.maxCutText())
	if _, derr := io.Copy(io.Discard, in); derr != nil {
		return derr
	}
	if err != nil {
		c.log.Info("rfb: invalid ARD pasteboard", "err", err)
		return nil
	}
	c.mu.Lock()
	c.remoteClip = false
	c.mu.Unlock()
	if !found {
		return nil
	}
	if !text.IsValidUTF8(string(data)) {
		c.log.Info("rfb: invalid UTF-8 sequence in clipboard")
		return nil
	}
	s := text.ConvertLF(string(data))
	if cb := c.opt.OnAppleClipboard; cb != nil {
		cb(s)
		return nil
	}
	c.h.Clipboard(s)
	return nil
}

// ardPasteboardText finds the first text flavor in a compressed archive
// of size bytes. Text over limit is dropped (found is false).
func ardPasteboardText(z io.Reader, size uint32, limit int) (data []byte, found bool, err error) {
	if size == 0 {
		return nil, true, nil // an empty pasteboard
	}
	zr, err := zlib.NewReader(z)
	if err != nil {
		return nil, false, err
	}
	rd := reader{r: io.LimitReader(zr, int64(size))}
	for {
		var n [4]byte
		if _, err := io.ReadFull(rd.r, n[:]); err != nil {
			if err == io.EOF {
				err = nil // past the last item
			}
			return nil, false, err
		}
		for flavors := be.Uint32(n[:]); flavors > 0 && rd.err == nil; flavors-- {
			nameLen := rd.u32()
			if nameLen > 1024 {
				return nil, false, errors.New("flavor name is too long")
			}
			name := string(rd.bytes(int(nameLen)))
			rd.skip(4)
			for tags := rd.u32(); tags > 0 && rd.err == nil; tags-- {
				rd.skip(int64(rd.u32()))
				rd.skip(int64(rd.u32()))
			}
			size := rd.u32()
			if name == ardTextFlavor && rd.err == nil && int64(size) <= int64(limit) {
				data = rd.bytes(int(size))
				return data, rd.err == nil, rd.err
			}
			rd.skip(int64(size))
		}
		if rd.err != nil {
			return nil, false, rd.err
		}
	}
}

func (c *Client) maxCutText() int {
	if c.opt.MaxClipboard > 0 {
		return c.opt.MaxClipboard
	}
	return maxCutText
}

func (c *Client) readServerCutText() error {
	c.rd.skip(3)
	n := c.rd.u32()
	if c.rd.err != nil {
		return c.rd.err
	}
	if n&0x80000000 != 0 {
		return c.readExtendedClipboard(int(-int32(n)))
	}
	if int64(n) > int64(c.maxCutText()) {
		c.rd.skip(int64(n))
		return c.rd.err
	}
	data := c.rd.bytes(int(n))
	if c.rd.err != nil {
		return c.rd.err
	}
	c.h.Clipboard(text.ConvertLF(text.Latin1ToUTF8(string(data))))
	return nil
}

func (c *Client) readExtendedClipboard(n int) error {
	if n < 4 {
		return errors.New("rfb: invalid extended clipboard message")
	}
	if n > c.maxCutText() {
		c.rd.skip(int64(n))
		return c.rd.err
	}
	flags := c.rd.u32()
	if c.rd.err != nil {
		return c.rd.err
	}
	action := flags & clipboardActionMask

	if action&clipboardCaps != 0 {
		var lengths []uint32
		for i := 0; i < 16; i++ {
			if flags&(1<<i) != 0 {
				lengths = append(lengths, 0)
			}
		}
		if n < 4+4*len(lengths) {
			return errors.New("rfb: invalid extended clipboard message")
		}
		for i := range lengths {
			lengths[i] = c.rd.u32()
		}
		c.rd.skip(int64(n - 4 - 4*len(lengths)))
		if c.rd.err != nil {
			return c.rd.err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.clipFlags = flags
		c.clipSize = 0
		if flags&clipboardUTF8 != 0 {
			c.clipSize = lengths[0]
		}
		reply := clipboardMsg(clipboardCaps|clipboardUTF8|clipboardRequest|
			clipboardPeek|clipboardNotify|clipboardProvide, be32(0))
		return c.writeLocked(reply)
	}

	if action == clipboardProvide {
		payload := c.rd.bytes(n - 4)
		if c.rd.err != nil {
			return c.rd.err
		}
		zr, err := zlib.NewReader(bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("rfb: invalid extended clipboard message: %w", err)
		}
		zrd := reader{r: zr}
		var data []byte
		for i := 0; i < 16; i++ {
			if flags&(1<<i) == 0 {
				continue
			}
			size := zrd.u32()
			if i == 0 && size <= uint32(c.maxCutText()) {
				data = zrd.bytes(int(size))
			} else {
				zrd.skip(int64(size))
			}
		}
		if zrd.err != nil {
			return fmt.Errorf("rfb: invalid extended clipboard message: %w", zrd.err)
		}
		if flags&clipboardUTF8 == 0 || data == nil {
			return nil
		}
		// As TigerVNC's handleClipboardProvide: dropped unless UTF-8.
		if !text.IsValidUTF8(string(data)) {
			c.log.Info("rfb: invalid UTF-8 sequence in clipboard")
			return nil
		}
		c.mu.Lock()
		c.remoteClip = false
		c.mu.Unlock()
		c.h.Clipboard(text.ConvertLF(string(data)))
		return nil
	}

	c.rd.skip(int64(n - 4))
	if c.rd.err != nil {
		return c.rd.err
	}
	if action == clipboardNotify {
		return c.clipboardNotify(flags)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch action {
	case clipboardRequest:
		if flags&clipboardUTF8 != 0 && c.localClip != nil {
			return c.sendClipboardLocked(*c.localClip)
		}
	case clipboardPeek:
		if c.clipFlags&clipboardNotify != 0 {
			f := uint32(clipboardNotify)
			if c.localClip != nil {
				f |= clipboardUTF8
			}
			return c.writeLocked(clipboardMsg(f, nil))
		}
	default:
		return errors.New("rfb: invalid extended clipboard message")
	}
	return nil
}

// clipboardNotify is TigerVNC's handleClipboardNotify: new text on the
// server replaces the local clipboard there, and the handler decides
// when to pull it (RequestClipboard), or it is pulled at once.
func (c *Client) clipboardNotify(flags uint32) error {
	available := flags&clipboardUTF8 != 0
	c.mu.Lock()
	c.remoteClip = available
	if available {
		c.localClip = nil
	}
	c.mu.Unlock()
	if ca, ok := c.h.(ClipboardAnnouncer); ok {
		ca.ClipboardAnnounced(available)
		return nil
	}
	return c.RequestClipboard()
}
