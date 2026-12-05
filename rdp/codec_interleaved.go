// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import "fmt"

// decodeInterleavedRGBA decodes an interleaved RLE bitmap (8, 15, 16, or 24 bpp)
// into top-down RGBA pixels.
func decodeInterleavedRGBA(data []byte, width, height, bpp int, palette []uint32) ([]byte, error) {
	var bytesPerPixel int
	var white uint32
	switch bpp {
	case 8:
		bytesPerPixel, white = 1, 0xFF
	case 15:
		bytesPerPixel, white = 2, 0x7FFF
	case 16:
		bytesPerPixel, white = 2, 0xFFFF
	case 24:
		bytesPerPixel, white = 3, 0xFFFFFF
	default:
		return nil, errUnsupported(fmt.Sprintf("interleaved bitmap %d bpp", bpp))
	}
	if width <= 0 || height <= 0 {
		return nil, errMalformed("empty interleaved bitmap")
	}
	pixels := make([]uint32, width*height)
	if err := decompressInterleaved(data, pixels, width, bytesPerPixel, white); err != nil {
		return nil, err
	}
	return convertPixelsToRGBA(pixels, width, height, bpp, palette), nil
}

func decompressInterleaved(src []byte, dst []uint32, rowDelta, bytesPerPixel int, white uint32) error {
	s, d := 0, 0
	end := len(dst)
	fg := white
	insertFG := false
	firstLine := true

	readPixel := func() (uint32, error) {
		if len(src)-s < bytesPerPixel {
			return 0, errTruncated("interleaved pixel")
		}
		var v uint32
		for i := range bytesPerPixel {
			v |= uint32(src[s+i]) << (8 * uint32(i))
		}
		s += bytesPerPixel
		return v, nil
	}
	readByte := func() (byte, error) {
		if s >= len(src) {
			return 0, errTruncated("interleaved order")
		}
		v := src[s]
		s++
		return v, nil
	}
	room := func(n int) error {
		if n < 0 || end-d < n {
			return errMalformed("interleaved bitmap overruns destination")
		}
		return nil
	}
	above := func(idx int) uint32 {
		if firstLine {
			return 0
		}
		return dst[idx-rowDelta]
	}
	fgbg := func(mask byte, bits int) error {
		if err := room(bits); err != nil {
			return err
		}
		for bit := range bits {
			base := above(d)
			if mask&(1<<uint(bit)) != 0 {
				dst[d] = base ^ fg
			} else {
				dst[d] = base
			}
			d++
		}
		return nil
	}

	for s < len(src) {
		if firstLine && d >= rowDelta {
			firstLine = false
			insertFG = false
		}
		header := src[s]
		var code byte
		switch {
		case header&0xC0 != 0xC0:
			code = header >> 5
		case header&0xF0 == 0xF0:
			code = header
		default:
			code = header >> 4
		}

		runLength := func() (int, error) {
			switch code {
			case 0x02: // REGULAR_FGBG_IMAGE
				l := int(header & 0x1F)
				s++
				if l == 0 {
					b, err := readByte()
					return int(b) + 1, err
				}
				return l * 8, nil
			case 0x0D: // LITE_SET_FG_FGBG_IMAGE
				l := int(header & 0x0F)
				s++
				if l == 0 {
					b, err := readByte()
					return int(b) + 1, err
				}
				return l * 8, nil
			case 0x00, 0x01, 0x03, 0x04:
				l := int(header & 0x1F)
				s++
				if l == 0 {
					b, err := readByte()
					return int(b) + 32, err
				}
				return l, nil
			case 0x0C, 0x0E:
				l := int(header & 0x0F)
				s++
				if l == 0 {
					b, err := readByte()
					return int(b) + 16, err
				}
				return l, nil
			default: // MEGA_MEGA: 16-bit LE length
				s++
				lo, err := readByte()
				if err != nil {
					return 0, err
				}
				hi, err := readByte()
				if err != nil {
					return 0, err
				}
				return int(hi)<<8 | int(lo), nil
			}
		}

		switch code {
		case 0x00, 0xF0: // background run
			l, err := runLength()
			if err != nil {
				return err
			}
			if err := room(l); err != nil {
				return err
			}
			if insertFG && l > 0 {
				dst[d] = above(d) ^ fg
				d++
				l--
			}
			for range l {
				dst[d] = above(d)
				d++
			}
			insertFG = true
			continue

		case 0x01, 0xF1, 0x0C, 0xF6: // foreground run
			l, err := runLength()
			if err != nil {
				return err
			}
			if code == 0x0C || code == 0xF6 {
				fg, err = readPixel()
				if err != nil {
					return err
				}
			}
			if err := room(l); err != nil {
				return err
			}
			for range l {
				dst[d] = above(d) ^ fg
				d++
			}

		case 0x0E, 0xF8: // dithered run
			l, err := runLength()
			if err != nil {
				return err
			}
			a, err := readPixel()
			if err != nil {
				return err
			}
			b, err := readPixel()
			if err != nil {
				return err
			}
			if err := room(l * 2); err != nil {
				return err
			}
			for range l {
				dst[d] = a
				dst[d+1] = b
				d += 2
			}

		case 0x03, 0xF3: // color run
			l, err := runLength()
			if err != nil {
				return err
			}
			col, err := readPixel()
			if err != nil {
				return err
			}
			if err := room(l); err != nil {
				return err
			}
			for range l {
				dst[d] = col
				d++
			}

		case 0x02, 0xF2, 0x0D, 0xF7: // FGBG bitmask
			l, err := runLength()
			if err != nil {
				return err
			}
			if code == 0x0D || code == 0xF7 {
				fg, err = readPixel()
				if err != nil {
					return err
				}
			}
			for l > 8 {
				m, err := readByte()
				if err != nil {
					return err
				}
				if err := fgbg(m, 8); err != nil {
					return err
				}
				l -= 8
			}
			if l > 0 {
				m, err := readByte()
				if err != nil {
					return err
				}
				if err := fgbg(m, l); err != nil {
					return err
				}
			}

		case 0x04, 0xF4: // color image (literal pixels)
			l, err := runLength()
			if err != nil {
				return err
			}
			if err := room(l); err != nil {
				return err
			}
			for range l {
				p, err := readPixel()
				if err != nil {
					return err
				}
				dst[d] = p
				d++
			}

		case 0xF9:
			s++
			if err := fgbg(0x03, 8); err != nil {
				return err
			}
		case 0xFA:
			s++
			if err := fgbg(0x05, 8); err != nil {
				return err
			}
		case 0xFD:
			s++
			if err := room(1); err != nil {
				return err
			}
			dst[d] = white
			d++
		case 0xFE:
			s++
			if err := room(1); err != nil {
				return err
			}
			dst[d] = 0
			d++

		default:
			return errMalformed(fmt.Sprintf("unknown interleaved RLE order 0x%02x", header))
		}
		insertFG = false
	}
	return nil
}

func pixelRGB(p uint32, bpp int, palette []uint32) (r, g, b byte) {
	switch bpp {
	case 24, 32:
		return byte(p >> 16), byte(p >> 8), byte(p)
	case 16:
		rv := byte((p >> 11) & 0x1F)
		gv := byte((p >> 5) & 0x3F)
		bv := byte(p & 0x1F)
		return rv<<3 | rv>>2, gv<<2 | gv>>4, bv<<3 | bv>>2
	case 15:
		rv := byte((p >> 10) & 0x1F)
		gv := byte((p >> 5) & 0x1F)
		bv := byte(p & 0x1F)
		return rv<<3 | rv>>2, gv<<3 | gv>>2, bv<<3 | bv>>2
	default:
		var entry uint32
		if int(p) < len(palette) {
			entry = palette[p]
		} else {
			entry = p<<16 | p<<8 | p
		}
		return byte(entry >> 16), byte(entry >> 8), byte(entry)
	}
}

func convertPixelsToRGBA(pixels []uint32, width, height, bpp int, palette []uint32) []byte {
	out := make([]byte, width*height*4)
	for storedRow := range height {
		row := height - 1 - storedRow
		o := row * width * 4
		base := storedRow * width
		for x := range width {
			r, g, b := pixelRGB(pixels[base+x], bpp, palette)
			out[o] = r
			out[o+1] = g
			out[o+2] = b
			out[o+3] = 0xFF
			o += 4
		}
	}
	return out
}

// decodeUncompressedRGBA converts bottom-up uncompressed RDP bitmap bytes to top-down RGBA.
func decodeUncompressedRGBA(data []byte, width, height, bpp int, palette []uint32) ([]byte, error) {
	if width <= 0 || height <= 0 {
		return nil, errMalformed("empty uncompressed bitmap")
	}
	bytesPerPixel := (bpp + 7) / 8
	rowBytes := width * bytesPerPixel
	if len(data) < rowBytes*height {
		return nil, errTruncated("uncompressed bitmap")
	}
	out := make([]byte, width*height*4)
	for storedRow := range height {
		row := height - 1 - storedRow
		s := storedRow * rowBytes
		o := row * width * 4
		for range width {
			var p uint32
			for i := range bytesPerPixel {
				p |= uint32(data[s+i]) << (8 * uint32(i))
			}
			s += bytesPerPixel
			r, g, b := pixelRGB(p, bpp, palette)
			out[o] = r
			out[o+1] = g
			out[o+2] = b
			out[o+3] = 0xFF
			o += 4
		}
	}
	return out, nil
}
