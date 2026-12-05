// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import "strings"

const (
	clipMsgMonitorReady       uint16 = 0x0001
	clipMsgFormatList         uint16 = 0x0002
	clipMsgFormatListResp     uint16 = 0x0003
	clipMsgFormatDataReq      uint16 = 0x0004
	clipMsgFormatDataResp     uint16 = 0x0005
	clipMsgCapabilities       uint16 = 0x0007

	clipFormatText        uint32 = 1
	clipFormatUnicodeText uint32 = 13
)

// clipboardChannel implements the text subset of [MS-RDPECLIP] on the cliprdr channel.
type clipboardChannel struct {
	channel         uint16
	longFormatNames bool
	localText       string
	hasLocalText    bool
	ready           bool
	requested       uint32
	hasRequested    bool
}

func newClipboardChannel(channel uint16) *clipboardChannel {
	return &clipboardChannel{channel: channel}
}

func clipPDU(msgType, flags uint16, body []byte) []byte {
	w := newWireWriter(len(body) + 8)
	w.u16le(msgType)
	w.u16le(flags)
	w.u32le(uint32(len(body)))
	w.bytes(body)
	return w.data
}

func (c *clipboardChannel) receive(msg []byte) (replies [][]byte, text string, hasText bool, err error) {
	r := newWireReader(msg)
	msgType, err := r.u16le("cliprdr msgType")
	if err != nil {
		return nil, "", false, err
	}
	flags, err := r.u16le("cliprdr msgFlags")
	if err != nil {
		return nil, "", false, err
	}
	length, err := r.u32le("cliprdr dataLen")
	if err != nil {
		return nil, "", false, err
	}
	body, err := r.bytes(min(int(length), r.remaining()), "cliprdr body")
	if err != nil {
		return nil, "", false, err
	}

	switch msgType {
	case clipMsgCapabilities:
		caps := newWireReader(body)
		cnt, err := caps.u16le("cliprdr cap count")
		if err != nil {
			return nil, "", false, err
		}
		_, _ = caps.u16le("cliprdr cap pad")
		for range cnt {
			if caps.remaining() < 4 {
				break
			}
			st, err := caps.u16le("cliprdr capSetType")
			if err != nil {
				return nil, "", false, err
			}
			sl, err := caps.u16le("cliprdr capSetLen")
			if err != nil {
				return nil, "", false, err
			}
			set, err := caps.sub(max(0, int(sl)-4), "cliprdr capSet")
			if err != nil {
				return nil, "", false, err
			}
			if st == 1 && set.remaining() >= 8 {
				_, _ = set.u32le("cliprdr version")
				gFlags, _ := set.u32le("cliprdr generalFlags")
				c.longFormatNames = gFlags&0x02 != 0
			}
		}
		return nil, "", false, nil

	case clipMsgMonitorReady:
		c.ready = true
		w := newWireWriter(16)
		w.u16le(1)
		w.u16le(0)
		w.u16le(1)  // CB_CAPSTYPE_GENERAL
		w.u16le(12) // length
		w.u32le(2)  // CB_CAPS_VERSION_2
		var gFlags uint32
		if c.longFormatNames {
			gFlags = 0x02
		}
		w.u32le(gFlags)
		return [][]byte{clipPDU(clipMsgCapabilities, 0, w.data), c.formatListPDU()}, "", false, nil

	case clipMsgFormatList:
		formats, err := c.parseFormats(body)
		if err != nil {
			return nil, "", false, err
		}
		out := [][]byte{clipPDU(clipMsgFormatListResp, 0x0001, nil)}
		if formats[clipFormatUnicodeText] {
			c.requested, c.hasRequested = clipFormatUnicodeText, true
			out = append(out, c.dataRequestPDU(clipFormatUnicodeText))
		} else if formats[clipFormatText] {
			c.requested, c.hasRequested = clipFormatText, true
			out = append(out, c.dataRequestPDU(clipFormatText))
		}
		return out, "", false, nil

	case clipMsgFormatDataReq:
		req := newWireReader(body)
		format, err := req.u32le("cliprdr requested format")
		if err != nil {
			return nil, "", false, err
		}
		if !c.hasLocalText || (format != clipFormatUnicodeText && format != clipFormatText) {
			return [][]byte{clipPDU(clipMsgFormatDataResp, 0x0002, nil)}, "", false, nil
		}
		var data []byte
		if format == clipFormatUnicodeText {
			data = encodeUTF16LEWithNull(c.localText)
		} else {
			data = append([]byte(c.localText), 0)
		}
		return [][]byte{clipPDU(clipMsgFormatDataResp, 0x0001, data)}, "", false, nil

	case clipMsgFormatDataResp:
		format, had := c.requested, c.hasRequested
		c.hasRequested = false
		if flags&0x0001 == 0 || !had {
			return nil, "", false, nil
		}
		var s string
		if format == clipFormatUnicodeText {
			s = decodeUTF16LE(body)
		} else {
			end := len(body)
			for i, b := range body {
				if b == 0 {
					end = i
					break
				}
			}
			s = string(body[:end])
		}
		return nil, strings.ReplaceAll(s, "\r\n", "\n"), true, nil

	default:
		return nil, "", false, nil
	}
}

func (c *clipboardChannel) offer(text string) [][]byte {
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	c.localText = norm
	c.hasLocalText = true
	if !c.ready {
		return nil
	}
	return [][]byte{c.formatListPDU()}
}

func (c *clipboardChannel) formatListPDU() []byte {
	if !c.hasLocalText {
		return clipPDU(clipMsgFormatList, 0, nil)
	}
	w := newWireWriter(40)
	w.u32le(clipFormatUnicodeText)
	if c.longFormatNames {
		w.u16le(0)
	} else {
		w.zeros(32)
	}
	return clipPDU(clipMsgFormatList, 0, w.data)
}

func (c *clipboardChannel) dataRequestPDU(format uint32) []byte {
	w := newWireWriter(4)
	w.u32le(format)
	return clipPDU(clipMsgFormatDataReq, 0, w.data)
}

func (c *clipboardChannel) parseFormats(body []byte) (map[uint32]bool, error) {
	formats := map[uint32]bool{}
	r := newWireReader(body)
	if c.longFormatNames {
		for r.remaining() >= 6 {
			id, err := r.u32le("cliprdr format id")
			if err != nil {
				return nil, err
			}
			formats[id] = true
			for r.remaining() >= 2 {
				u, err := r.u16le("cliprdr format name")
				if err != nil {
					return nil, err
				}
				if u == 0 {
					break
				}
			}
		}
	} else {
		for r.remaining() >= 36 {
			id, err := r.u32le("cliprdr format id")
			if err != nil {
				return nil, err
			}
			formats[id] = true
			if err := r.skip(32, "cliprdr short format name"); err != nil {
				return nil, err
			}
		}
	}
	return formats, nil
}
