// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import "image"

// gfxVideoDecoder decodes MPEG-4 AVC/H.264 surface updates of the graphics
// pipeline ([MS-RDPEGFX] 2.2.4.4 to 2.2.4.6) into pictures, converting
// nothing. Implementations keep decoder state per surface, sized to the
// surface; a new size starts it over.
type gfxVideoDecoder interface {
	// Decode decodes an update's subframes: the YUV420 one (unless lc is
	// 2) becomes the surface's main picture, the Chroma420 one (unless lc
	// is 1) its auxiliary one; AVC420 has lc 1. False, with a nil error,
	// when there is nothing to draw yet, as before the first keyframe.
	Decode(surfaceID uint16, size image.Point, f gfxAVC444Frame) (bool, error)
	// Pictures returns the surface's last main and auxiliary pictures,
	// nil before one. The decoder holds them until the next Decode:
	// callers retain what they keep.
	Pictures(surfaceID uint16) (main, aux *picture)
	// DeleteSurface releases the decoder state of a deleted surface.
	DeleteSurface(surfaceID uint16)
}

// newGFXVideoDecoder creates the per-channel video decoder; nil means AVC
// updates are counted and skipped. SetH264Decoder sets it.
var newGFXVideoDecoder func() gfxVideoDecoder

// gfxQuantQuality is RDPGFX_AVC420_QUANT_QUALITY ([MS-RDPEGFX] 2.2.4.4.2).
type gfxQuantQuality struct {
	qp          uint8
	progressive bool
	quality     uint8
}

// gfxAVC420Stream is a parsed RFX_AVC420_BITMAP_STREAM ([MS-RDPEGFX] 2.2.4.4).
type gfxAVC420Stream struct {
	rects     []image.Rectangle // region rects in surface coordinates
	quality   []gfxQuantQuality
	bitstream []byte
}

// gfxAVC444Frame is a parsed RFX_AVC444_BITMAP_STREAM or
// RFX_AVC444V2_BITMAP_STREAM ([MS-RDPEGFX] 2.2.4.5, 2.2.4.6). Either stream may
// be empty, as the LC field allows.
type gfxAVC444Frame struct {
	v2     bool
	lc     uint8
	luma   gfxAVC420Stream // the YUV420 subframe
	chroma gfxAVC420Stream // the Chroma420 subframe
}

func parseAVC420Stream(data []byte) (gfxAVC420Stream, error) {
	r := newWireReader(data)
	n, err := r.u32le("avc420 numRegionRects")
	if err != nil {
		return gfxAVC420Stream{}, err
	}
	if uint64(n)*10 > uint64(r.remaining()) {
		return gfxAVC420Stream{}, errTruncated("avc420 metablock")
	}
	s := gfxAVC420Stream{
		rects:   make([]image.Rectangle, n),
		quality: make([]gfxQuantQuality, n),
	}
	for i := range s.rects {
		if s.rects[i], err = readGFXRect(&r, "avc420 regionRect"); err != nil {
			return gfxAVC420Stream{}, err
		}
	}
	for i := range s.quality {
		qp, _ := r.u8("avc420 qpVal")
		q, _ := r.u8("avc420 qualityVal")
		s.quality[i] = gfxQuantQuality{qp: qp & 0x3F, progressive: qp&0x80 != 0, quality: q}
	}
	s.bitstream = r.rest()
	return s, nil
}

func parseAVC444Stream(data []byte, v2 bool) (gfxAVC444Frame, error) {
	r := newWireReader(data)
	info, err := r.u32le("avc444 avc420EncodedBitstreamInfo")
	if err != nil {
		return gfxAVC444Frame{}, err
	}
	cb1 := int(info & 0x3FFFFFFF)
	f := gfxAVC444Frame{v2: v2, lc: uint8(info >> 30)}
	if cb1 > r.remaining() {
		return gfxAVC444Frame{}, errTruncated("avc444 avc420EncodedBitstream1")
	}
	first, rest := data[4:4+cb1], data[4+cb1:]
	switch f.lc {
	case 0:
		if f.luma, err = parseAVC420Stream(first); err != nil {
			return gfxAVC444Frame{}, err
		}
		f.chroma, err = parseAVC420Stream(rest)
	case 1:
		f.luma, err = parseAVC420Stream(first)
	case 2:
		// With no YUV420 subframe the size field is zero and the chroma
		// subframe fills the remainder.
		if cb1 == 0 {
			first = rest
		}
		f.chroma, err = parseAVC420Stream(first)
	default:
		return gfxAVC444Frame{}, errMalformed("avc444 LC value 3")
	}
	if err != nil {
		return gfxAVC444Frame{}, err
	}
	return f, nil
}
