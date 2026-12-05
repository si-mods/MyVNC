// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"fmt"
	"runtime"
)

type serverCapabilities struct {
	desktopWidth                int
	desktopHeight               int
	bitsPerPixel                int
	supportsFastPathOutput      bool
	inputFlags                  uint16
	multifragmentMaxRequestSize uint32
	virtualChannelChunkSize     uint32
	surfaceCommands             uint32
	supportsFrameAcknowledge    bool
	largePointer                uint16
	supportsRefreshRect         bool
	supportsSuppressOutput      bool
}

func (c serverCapabilities) takesFastPathInput() bool   { return c.inputFlags&(0x0008|0x0020) != 0 }
func (c serverCapabilities) takesUnicode() bool         { return c.inputFlags&0x0010 != 0 }
func (c serverCapabilities) takesHorizontalWheel() bool { return c.inputFlags&0x0100 != 0 }
func (c serverCapabilities) takesExtendedButtons() bool { return c.inputFlags&0x0004 != 0 }

func parseServerCapabilities(r *wireReader, count int) (serverCapabilities, error) {
	sc := serverCapabilities{
		bitsPerPixel:            32,
		virtualChannelChunkSize: 1600,
	}
	for range count {
		if r.remaining() < 4 {
			break
		}
		typ, err := r.u16le("capability set type")
		if err != nil {
			return sc, err
		}
		length, err := r.u16le("capability set length")
		if err != nil {
			return sc, err
		}
		if length < 4 {
			return sc, errMalformed(fmt.Sprintf("capability set length %d < 4", length))
		}
		set, err := r.sub(int(length)-4, "capability set body")
		if err != nil {
			return sc, err
		}
		switch typ {
		case 0x0001: // general
			if err := set.skip(10, "general capability"); err != nil {
				return sc, err
			}
			extra, err := set.u16le("general extraFlags")
			if err != nil {
				return sc, err
			}
			sc.supportsFastPathOutput = extra&0x0001 != 0
			if set.remaining() >= 8 {
				_ = set.skip(6, "general padding")
				rr, _ := set.u8("refreshRectSupport")
				so, _ := set.u8("suppressOutputSupport")
				sc.supportsRefreshRect = rr != 0
				sc.supportsSuppressOutput = so != 0
			}
		case 0x0002: // bitmap
			bpp, err := set.u16le("bitmap preferredBitsPerPixel")
			if err != nil {
				return sc, err
			}
			sc.bitsPerPixel = int(bpp)
			if err := set.skip(6, "bitmap flags"); err != nil {
				return sc, err
			}
			w, err := set.u16le("bitmap desktopWidth")
			if err != nil {
				return sc, err
			}
			h, err := set.u16le("bitmap desktopHeight")
			if err != nil {
				return sc, err
			}
			sc.desktopWidth = int(w)
			sc.desktopHeight = int(h)
		case 0x000D: // input
			sc.inputFlags, err = set.u16le("input flags")
			if err != nil {
				return sc, err
			}
		case 0x0014: // virtual channel
			_, _ = set.u32le("vc flags")
			if set.remaining() >= 4 {
				sc.virtualChannelChunkSize, _ = set.u32le("vc chunk size")
			}
		case 0x001A: // multifragment update
			sc.multifragmentMaxRequestSize, _ = set.u32le("multifragment max size")
		case 0x001B: // large pointer
			sc.largePointer, _ = set.u16le("large pointer flags")
		case 0x001C: // surface commands
			sc.surfaceCommands, _ = set.u32le("surface command flags")
		case 0x001E: // frame acknowledge
			sc.supportsFrameAcknowledge = true
		}
	}
	return sc, nil
}

func clientCapabilities(width, height int, keyboardLayout uint32) (count int, raw []byte) {
	var sets [][]byte
	add := func(typ uint16, fn func(w *wireWriter)) {
		w := newWireWriter(96)
		w.u16le(typ)
		w.u16le(0)
		fn(&w)
		w.patchU16le(2, uint16(w.len()))
		sets = append(sets, w.data)
	}

	var osMajor uint16 = 4 // OSMAJORTYPE_UNIX
	switch runtime.GOOS {
	case "darwin":
		osMajor = 6 // OSMAJORTYPE_OSX
	case "windows":
		osMajor = 1 // OSMAJORTYPE_WINDOWS
	}

	add(0x0001, func(w *wireWriter) { // general
		w.u16le(osMajor)
		w.u16le(0)
		w.u16le(0x0200) // TS_CAPS_PROTOCOLVERSION
		w.u16le(0)
		w.u16le(0)
		// FASTPATH_OUTPUT_SUPPORTED | LONG_CREDENTIALS_SUPPORTED |
		// AUTORECONNECT_SUPPORTED | ENC_SALTED_CHECKSUM | NO_BITMAP_COMPRESSION_HDR
		w.u16le(0x041D)
		w.u16le(0)
		w.u16le(0)
		w.u16le(0)
		w.u8(1) // refreshRectSupport
		w.u8(1) // suppressOutputSupport
	})
	add(0x0002, func(w *wireWriter) { // bitmap
		w.u16le(32)
		w.u16le(1)
		w.u16le(1)
		w.u16le(1)
		w.u16le(uint16(width))
		w.u16le(uint16(height))
		w.u16le(0)
		w.u16le(1)    // desktopResizeFlag
		w.u16le(1)    // bitmapCompressionFlag
		w.u8(0)       // highColorFlags
		w.u8(0x08)    // DRAW_ALLOW_SKIP_ALPHA
		w.u16le(1)    // multipleRectangleSupport
		w.u16le(0)    // pad
	})
	add(0x0003, func(w *wireWriter) { // order: none, so everything arrives as bitmaps
		w.zeros(16)
		w.u32le(0)
		w.u16le(1)
		w.u16le(20)
		w.u16le(0)
		w.u16le(1)
		w.u16le(0)
		w.u16le(0x002A)
		w.zeros(32)
		w.u16le(0x06A1)
		w.u16le(0)
		w.u32le(0)
		w.u32le(480 * 480)
		w.u16le(0)
		w.u16le(0)
		w.u16le(0)
		w.u16le(0)
	})
	add(0x0013, func(w *wireWriter) { // bitmap cache rev 2 (no caches)
		w.u16le(0)
		w.u8(0)
		w.u8(0)
		w.zeros(20)
		w.zeros(12)
	})
	add(0x000A, func(w *wireWriter) { // color table cache
		w.u16le(6)
		w.u16le(0)
	})
	add(0x0005, func(w *wireWriter) { // control
		w.u16le(0)
		w.u16le(0)
		w.u16le(2)
		w.u16le(2)
	})
	add(0x0007, func(w *wireWriter) { // window activation
		w.zeros(8)
	})
	add(0x0008, func(w *wireWriter) { // pointer
		w.u16le(1)  // colorPointerFlag
		w.u16le(25) // colorPointerCacheSize
		w.u16le(25) // pointerCacheSize
	})
	add(0x0009, func(w *wireWriter) { // share
		w.u16le(0)
		w.u16le(0)
	})
	add(0x000D, func(w *wireWriter) { // input
		// SCANCODES | MOUSEX | FASTPATH_INPUT | UNICODE | FASTPATH_INPUT2 | MOUSE_HWHEEL
		w.u16le(0x013D)
		w.u16le(0)
		w.u32le(keyboardLayout)
		w.u32le(4)
		w.u32le(0)
		w.u32le(12)
		w.zeros(64)
	})
	add(0x000C, func(w *wireWriter) { // sound
		w.u16le(1)
		w.u16le(0)
	})
	add(0x000E, func(w *wireWriter) { // font
		w.u16le(1)
		w.u16le(0)
	})
	add(0x000F, func(w *wireWriter) { // brush
		w.u32le(0)
	})
	add(0x0010, func(w *wireWriter) { // glyph cache: none
		w.zeros(40)
		w.u32le(0)
		w.u16le(0)
		w.u16le(0)
	})
	add(0x0011, func(w *wireWriter) { // offscreen bitmap cache: none
		w.u32le(0)
		w.u16le(0)
		w.u16le(0)
	})
	add(0x0014, func(w *wireWriter) { // virtual channel
		w.u32le(0)
		w.u32le(1600)
	})
	add(0x0019, func(w *wireWriter) { // desktop composition
		w.u16le(1)
	})
	add(0x001A, func(w *wireWriter) { // multifragment update
		w.u32le(uint32(max(0x10000, width*height*4+16384)))
	})
	add(0x001B, func(w *wireWriter) { // large pointer: 96 and 384 px
		w.u16le(0x0003)
	})
	add(0x001C, func(w *wireWriter) { // surface commands
		// SET_SURFACE_BITS | FRAME_MARKER | STREAM_SURFACE_BITS
		w.u32le(0x00000052)
		w.u32le(0)
	})
	add(0x001D, func(w *wireWriter) { // bitmap codecs: classic only
		w.u8(0)
	})
	add(0x001E, func(w *wireWriter) { // frame acknowledge
		w.u32le(2)
	})

	total := 0
	for _, s := range sets {
		total += len(s)
	}
	out := make([]byte, 0, total)
	for _, s := range sets {
		out = append(out, s...)
	}
	return len(sets), out
}
