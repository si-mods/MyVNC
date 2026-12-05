// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"fmt"
	"image"
)

// PointerImage is a decoded remote mouse cursor (top-down RGBA + hotspot).
type PointerImage struct {
	Image   *image.RGBA
	Hotspot image.Point
}

type bitmapUpdateItem struct {
	dest       image.Rectangle
	width      int
	height     int
	bpp        int
	compressed bool
	data       []byte
}

type updateKind uint8

const (
	updIgnored updateKind = iota
	updBitmaps
	updPalette
	updSurfaceBits
	updFrameMarker
	updPointerHidden
	updPointerDefault
	updPointerPosition
	updPointerShape
	updCachedPointer
)

type outputUpdate struct {
	kind       updateKind
	bitmaps    []bitmapUpdateItem
	palette    []uint32
	dest       image.Rectangle
	codec      byte
	bpp        int
	width      int
	height     int
	data       []byte
	frameBegin bool
	frameID    uint32
	pointer    PointerImage
	cacheIndex int
	posX, posY int
}

type fastPathReader struct {
	fragments map[byte][]byte
}

func (f *fastPathReader) read(body []byte) ([]outputUpdate, error) {
	var updates []outputUpdate
	r := newWireReader(body)
	for r.remaining() >= 3 {
		header, err := r.u8("fast-path update header")
		if err != nil {
			return nil, err
		}
		code := header & 0x0F
		frag := (header >> 4) & 0x03
		if (header>>6)&0x03 == 0x02 {
			comp, err := r.u8("fast-path compression flags")
			if err != nil {
				return nil, err
			}
			if comp&0x20 != 0 {
				return nil, errUnsupported("compressed fast-path update")
			}
		}
		size, err := r.u16le("fast-path update size")
		if err != nil {
			return nil, err
		}
		chunk, err := r.bytes(int(size), "fast-path update payload")
		if err != nil {
			return nil, err
		}
		switch frag {
		case 0: // single
			u, err := parseFastPathUpdate(code, chunk)
			if err != nil {
				return nil, err
			}
			updates = append(updates, u...)
		case 2: // first
			if f.fragments == nil {
				f.fragments = map[byte][]byte{}
			}
			f.fragments[code] = bytes.Clone(chunk)
		case 3: // next
			if _, ok := f.fragments[code]; !ok {
				return nil, errMalformed("fast-path next fragment without first")
			}
			f.fragments[code] = append(f.fragments[code], chunk...)
		default: // 1: last
			whole, ok := f.fragments[code]
			if !ok {
				return nil, errMalformed("fast-path last fragment without first")
			}
			delete(f.fragments, code)
			whole = append(whole, chunk...)
			u, err := parseFastPathUpdate(code, whole)
			if err != nil {
				return nil, err
			}
			updates = append(updates, u...)
		}
	}
	return updates, nil
}

func parseFastPathUpdate(code byte, data []byte) ([]outputUpdate, error) {
	r := newWireReader(data)
	switch code {
	case 0x1:
		u, err := parseBitmapUpdate(&r)
		return []outputUpdate{u}, err
	case 0x2:
		u, err := parsePaletteUpdate(&r)
		return []outputUpdate{u}, err
	case 0x4:
		return parseSurfaceCommands(&r)
	case 0x5:
		return []outputUpdate{{kind: updPointerHidden}}, nil
	case 0x6:
		return []outputUpdate{{kind: updPointerDefault}}, nil
	case 0x8:
		x, err := r.u16le("pointer X")
		if err != nil {
			return nil, err
		}
		y, err := r.u16le("pointer Y")
		if err != nil {
			return nil, err
		}
		return []outputUpdate{{kind: updPointerPosition, posX: int(x), posY: int(y)}}, nil
	case 0x9:
		u, err := parseColorPointer(&r, 24)
		return []outputUpdate{u}, err
	case 0xA:
		idx, err := r.u16le("cached pointer index")
		if err != nil {
			return nil, err
		}
		return []outputUpdate{{kind: updCachedPointer, cacheIndex: int(idx)}}, nil
	case 0xB:
		bpp, err := r.u16le("new pointer bpp")
		if err != nil {
			return nil, err
		}
		u, err := parseColorPointer(&r, int(bpp))
		return []outputUpdate{u}, err
	case 0xC:
		u, err := parseLargePointer(&r)
		return []outputUpdate{u}, err
	default:
		return nil, nil
	}
}

func parseSlowPathUpdate(data []byte) (outputUpdate, error) {
	r := newWireReader(data)
	if r.remaining() < 2 {
		return outputUpdate{}, errTruncated("slow-path update type")
	}
	peek := newWireReader(data)
	typ, err := peek.u16le("slow-path update type")
	if err != nil {
		return outputUpdate{}, err
	}
	switch typ {
	case 0x0001:
		return parseBitmapUpdate(&r)
	case 0x0002:
		return parsePaletteUpdate(&r)
	default:
		return outputUpdate{kind: updIgnored}, nil
	}
}

func parseSlowPathPointer(data []byte) (outputUpdate, error) {
	r := newWireReader(data)
	msgType, err := r.u16le("pointer message type")
	if err != nil {
		return outputUpdate{}, err
	}
	if _, err := r.u16le("pointer pad"); err != nil {
		return outputUpdate{}, err
	}
	switch msgType {
	case 0x0001:
		v, err := r.u32le("system pointer type")
		if err != nil {
			return outputUpdate{}, err
		}
		if v == 0 {
			return outputUpdate{kind: updPointerHidden}, nil
		}
		return outputUpdate{kind: updPointerDefault}, nil
	case 0x0003:
		x, err := r.u16le("pointer X")
		if err != nil {
			return outputUpdate{}, err
		}
		y, err := r.u16le("pointer Y")
		if err != nil {
			return outputUpdate{}, err
		}
		return outputUpdate{kind: updPointerPosition, posX: int(x), posY: int(y)}, nil
	case 0x0006:
		return parseColorPointer(&r, 24)
	case 0x0007:
		idx, err := r.u16le("cached pointer index")
		if err != nil {
			return outputUpdate{}, err
		}
		return outputUpdate{kind: updCachedPointer, cacheIndex: int(idx)}, nil
	case 0x0008:
		bpp, err := r.u16le("pointer depth")
		if err != nil {
			return outputUpdate{}, err
		}
		return parseColorPointer(&r, int(bpp))
	case 0x0009:
		return parseLargePointer(&r)
	default:
		return outputUpdate{kind: updIgnored}, nil
	}
}

func parseBitmapUpdate(r *wireReader) (outputUpdate, error) {
	if _, err := r.u16le("bitmap updateType"); err != nil {
		return outputUpdate{}, err
	}
	cnt, err := r.u16le("bitmap count")
	if err != nil {
		return outputUpdate{}, err
	}
	items := make([]bitmapUpdateItem, 0, cnt)
	for range cnt {
		left, err := r.u16le("bitmap left")
		if err != nil {
			return outputUpdate{}, err
		}
		top, err := r.u16le("bitmap top")
		if err != nil {
			return outputUpdate{}, err
		}
		right, err := r.u16le("bitmap right")
		if err != nil {
			return outputUpdate{}, err
		}
		bottom, err := r.u16le("bitmap bottom")
		if err != nil {
			return outputUpdate{}, err
		}
		width, err := r.u16le("bitmap width")
		if err != nil {
			return outputUpdate{}, err
		}
		height, err := r.u16le("bitmap height")
		if err != nil {
			return outputUpdate{}, err
		}
		bpp, err := r.u16le("bitmap bpp")
		if err != nil {
			return outputUpdate{}, err
		}
		flags, err := r.u16le("bitmap flags")
		if err != nil {
			return outputUpdate{}, err
		}
		length, err := r.u16le("bitmap data length")
		if err != nil {
			return outputUpdate{}, err
		}
		compressed := flags&0x0001 != 0
		var payload []byte
		if compressed && flags&0x0400 == 0 {
			if length < 8 {
				return outputUpdate{}, errMalformed("compressed bitmap header too short")
			}
			_, _ = r.u16le("cbCompFirstRowSize")
			bodySize, err := r.u16le("cbCompMainBodySize")
			if err != nil {
				return outputUpdate{}, err
			}
			_, _ = r.u16le("cbScanWidth")
			_, _ = r.u16le("cbUncompressedSize")
			payload, err = r.bytes(int(length)-8, "compressed bitmap body")
			if err != nil {
				return outputUpdate{}, err
			}
			if int(bodySize) < len(payload) {
				payload = payload[:bodySize]
			}
		} else {
			payload, err = r.bytes(int(length), "bitmap data")
			if err != nil {
				return outputUpdate{}, err
			}
		}
		items = append(items, bitmapUpdateItem{
			dest:       image.Rect(int(left), int(top), int(right)+1, int(bottom)+1),
			width:      int(width),
			height:     int(height),
			bpp:        int(bpp),
			compressed: compressed,
			data:       bytes.Clone(payload),
		})
	}
	return outputUpdate{kind: updBitmaps, bitmaps: items}, nil
}

func parsePaletteUpdate(r *wireReader) (outputUpdate, error) {
	if err := r.skip(4, "palette header"); err != nil {
		return outputUpdate{}, err
	}
	cnt, err := r.u32le("palette count")
	if err != nil {
		return outputUpdate{}, err
	}
	if cnt > 256 {
		return outputUpdate{}, errMalformed(fmt.Sprintf("palette of %d colors", cnt))
	}
	colors := make([]uint32, cnt)
	for i := range cnt {
		rv, err := r.u8("palette R")
		if err != nil {
			return outputUpdate{}, err
		}
		gv, err := r.u8("palette G")
		if err != nil {
			return outputUpdate{}, err
		}
		bv, err := r.u8("palette B")
		if err != nil {
			return outputUpdate{}, err
		}
		colors[i] = uint32(rv)<<16 | uint32(gv)<<8 | uint32(bv)
	}
	return outputUpdate{kind: updPalette, palette: colors}, nil
}

func parseSurfaceCommands(r *wireReader) ([]outputUpdate, error) {
	var out []outputUpdate
	for r.remaining() >= 2 {
		cmdType, err := r.u16le("surface command type")
		if err != nil {
			return nil, err
		}
		switch cmdType {
		case 0x0001, 0x0006: // CMDTYPE_SET_SURFACE_BITS / STREAM_SURFACE_BITS
			left, err := r.u16le("surf left")
			if err != nil {
				return nil, err
			}
			top, err := r.u16le("surf top")
			if err != nil {
				return nil, err
			}
			right, err := r.u16le("surf right")
			if err != nil {
				return nil, err
			}
			bottom, err := r.u16le("surf bottom")
			if err != nil {
				return nil, err
			}
			bpp, err := r.u8("surf bpp")
			if err != nil {
				return nil, err
			}
			flags, err := r.u8("surf flags")
			if err != nil {
				return nil, err
			}
			if _, err := r.u8("surf reserved"); err != nil {
				return nil, err
			}
			codec, err := r.u8("surf codecID")
			if err != nil {
				return nil, err
			}
			w, err := r.u16le("surf width")
			if err != nil {
				return nil, err
			}
			h, err := r.u16le("surf height")
			if err != nil {
				return nil, err
			}
			length, err := r.u32le("surf bitmapDataLength")
			if err != nil {
				return nil, err
			}
			if flags&0x01 != 0 {
				if err := r.skip(24, "surf exBitmapDataHeader"); err != nil {
					return nil, err
				}
			}
			payload, err := r.bytes(int(length), "surface bits")
			if err != nil {
				return nil, err
			}
			out = append(out, outputUpdate{
				kind:   updSurfaceBits,
				dest:   image.Rect(int(left), int(top), int(right), int(bottom)),
				codec:  codec,
				bpp:    int(bpp),
				width:  int(w),
				height: int(h),
				data:   bytes.Clone(payload),
			})
		case 0x0004: // CMDTYPE_FRAME_MARKER
			action, err := r.u16le("frame marker action")
			if err != nil {
				return nil, err
			}
			frameID, err := r.u32le("frame marker id")
			if err != nil {
				return nil, err
			}
			out = append(out, outputUpdate{
				kind:       updFrameMarker,
				frameBegin: action == 0,
				frameID:    frameID,
			})
		default:
			return nil, errUnsupported(fmt.Sprintf("surface command 0x%04x", cmdType))
		}
	}
	return out, nil
}

func parseColorPointer(r *wireReader, bpp int) (outputUpdate, error) {
	cacheIdx, err := r.u16le("pointer cacheIndex")
	if err != nil {
		return outputUpdate{}, err
	}
	hotX, err := r.u16le("pointer hotX")
	if err != nil {
		return outputUpdate{}, err
	}
	hotY, err := r.u16le("pointer hotY")
	if err != nil {
		return outputUpdate{}, err
	}
	w, err := r.u16le("pointer width")
	if err != nil {
		return outputUpdate{}, err
	}
	h, err := r.u16le("pointer height")
	if err != nil {
		return outputUpdate{}, err
	}
	andLen, err := r.u16le("pointer lengthAndMask")
	if err != nil {
		return outputUpdate{}, err
	}
	xorLen, err := r.u16le("pointer lengthXorMask")
	if err != nil {
		return outputUpdate{}, err
	}
	xorMask, err := r.bytes(int(xorLen), "pointer xorMask")
	if err != nil {
		return outputUpdate{}, err
	}
	andMask, err := r.bytes(int(andLen), "pointer andMask")
	if err != nil {
		return outputUpdate{}, err
	}
	ptr, err := decodePointerImage(int(w), int(h), int(hotX), int(hotY), bpp, xorMask, andMask)
	if err != nil {
		return outputUpdate{}, err
	}
	return outputUpdate{kind: updPointerShape, pointer: ptr, cacheIndex: int(cacheIdx)}, nil
}

func parseLargePointer(r *wireReader) (outputUpdate, error) {
	bpp, err := r.u16le("large pointer bpp")
	if err != nil {
		return outputUpdate{}, err
	}
	cacheIdx, err := r.u16le("large pointer cacheIndex")
	if err != nil {
		return outputUpdate{}, err
	}
	hotX, err := r.u16le("large pointer hotX")
	if err != nil {
		return outputUpdate{}, err
	}
	hotY, err := r.u16le("large pointer hotY")
	if err != nil {
		return outputUpdate{}, err
	}
	w, err := r.u16le("large pointer width")
	if err != nil {
		return outputUpdate{}, err
	}
	h, err := r.u16le("large pointer height")
	if err != nil {
		return outputUpdate{}, err
	}
	andLen, err := r.u32le("large pointer lengthAndMask")
	if err != nil {
		return outputUpdate{}, err
	}
	xorLen, err := r.u32le("large pointer lengthXorMask")
	if err != nil {
		return outputUpdate{}, err
	}
	xorMask, err := r.bytes(int(xorLen), "large pointer xorMask")
	if err != nil {
		return outputUpdate{}, err
	}
	andMask, err := r.bytes(int(andLen), "large pointer andMask")
	if err != nil {
		return outputUpdate{}, err
	}
	ptr, err := decodePointerImage(int(w), int(h), int(hotX), int(hotY), int(bpp), xorMask, andMask)
	if err != nil {
		return outputUpdate{}, err
	}
	return outputUpdate{kind: updPointerShape, pointer: ptr, cacheIndex: int(cacheIdx)}, nil
}

func decodePointerImage(width, height, hotX, hotY, bpp int, xorMask, andMask []byte) (PointerImage, error) {
	if width <= 0 || height <= 0 || width > 384 || height > 384 {
		return PointerImage{}, nil
	}
	xorStride := ((width*bpp + 15) / 16) * 2
	andStride := ((width + 15) / 16) * 2
	if len(xorMask) < xorStride*height {
		return PointerImage{}, errTruncated("pointer xorMask")
	}
	hasAnd := len(andMask) >= andStride*height

	usesAlpha := false
	if bpp == 32 {
		for row := range height {
			for x := range width {
				if xorMask[row*xorStride+x*4+3] != 0 {
					usesAlpha = true
					break
				}
			}
			if usesAlpha {
				break
			}
		}
	}

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		stored := height - 1 - y
		rowOff := stored * xorStride
		for x := range width {
			andBit := hasAnd && andMask[stored*andStride+x/8]&(0x80>>uint(x%8)) != 0
			var r, g, b byte
			var a byte = 0xFF
			switch bpp {
			case 32:
				b = xorMask[rowOff+x*4]
				g = xorMask[rowOff+x*4+1]
				r = xorMask[rowOff+x*4+2]
				if usesAlpha {
					a = xorMask[rowOff+x*4+3]
				}
			case 24:
				b = xorMask[rowOff+x*3]
				g = xorMask[rowOff+x*3+1]
				r = xorMask[rowOff+x*3+2]
			case 16:
				p := uint32(xorMask[rowOff+x*2]) | uint32(xorMask[rowOff+x*2+1])<<8
				r, g, b = pixelRGB(p, 16, nil)
			case 8:
				v := xorMask[rowOff+x]
				r, g, b = v, v, v
			case 1:
				if xorMask[rowOff+x/8]&(0x80>>uint(x%8)) != 0 {
					r, g, b = 255, 255, 255
				}
			default:
				return PointerImage{}, errUnsupported(fmt.Sprintf("pointer depth %d bpp", bpp))
			}
			if andBit && !(usesAlpha && a != 0) {
				if r == 0 && g == 0 && b == 0 {
					a = 0
				} else {
					r, g, b, a = 0, 0, 0, 0xFF
				}
			}
			o := img.PixOffset(x, y)
			img.Pix[o] = r
			img.Pix[o+1] = g
			img.Pix[o+2] = b
			img.Pix[o+3] = a
		}
	}
	return PointerImage{Image: img, Hotspot: image.Pt(hotX, hotY)}, nil
}
