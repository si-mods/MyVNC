// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import "image"

// gfxVideoDecoder decodes MPEG-4 AVC/H.264 surface updates of the graphics
// pipeline ([MS-RDPEGFX] 2.2.4.4 to 2.2.4.6). Implementations keep decoder state
// per surface, sized to the surface; a new size starts it over. A returned frame
// holds the decoded surface picture with bounds in surface coordinates, valid
// until the next call; the pipeline copies only the changed rects out of it. A
// nil frame with a nil error means the decoder produced no picture yet.
type gfxVideoDecoder interface {
	DecodeAVC420(surfaceID uint16, size image.Point, bitstream []byte, rects []image.Rectangle) (*image.RGBA, error)
	DecodeAVC444(surfaceID uint16, size image.Point, frame gfxAVC444Frame) (*image.RGBA, error)
	// DecodeAVC420YUV decodes as DecodeAVC420 does but converts nothing: it
	// returns the picture, as Picture does, or nil when none came out.
	DecodeAVC420YUV(surfaceID uint16, size image.Point, bitstream []byte) (*YUV420, error)
	// Picture returns the last YUV420 picture of the surface, the main view
	// for AVC444, or nil before one. It is valid until the surface's next
	// decode; a failed or empty decode leaves it as it was.
	Picture(surfaceID uint16) *YUV420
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
