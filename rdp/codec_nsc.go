// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"fmt"
)

// NSCodec ([MS-RDPNSC]) bitmap decoding. The graphics pipeline only meets it
// as a ClearCodec subcodec ([MS-RDPEGFX] 2.2.4.1.1.3.1).

const nscHeaderSize = 20

// decodeNSCodec decodes an NSCODEC_BITMAP_STREAM ([MS-RDPNSC] 2.2.2) of a
// width x height bitmap into top-down RGBA pixels. Every failure wraps
// ErrMalformed.
func decodeNSCodec(data []byte, width, height int) ([]byte, error) {
	out, err := decodeNSCodecStream(data, width, height)
	if err != nil && !errors.Is(err, ErrMalformed) {
		err = fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	return out, err
}

func decodeNSCodecStream(data []byte, width, height int) ([]byte, error) {
	if width <= 0 || height <= 0 {
		return nil, errMalformed("nscodec empty bitmap")
	}
	r := newWireReader(data)
	var counts [4]uint32
	for i := range counts {
		n, err := r.u32le("nscodec plane byte count")
		if err != nil {
			return nil, err
		}
		counts[i] = n
	}
	colorLoss, err := r.u8("nscodec ColorLossLevel")
	if err != nil {
		return nil, err
	}
	subsampling, err := r.u8("nscodec ChromaSubsamplingLevel")
	if err != nil {
		return nil, err
	}
	if err := r.skip(2, "nscodec reserved"); err != nil {
		return nil, err
	}
	if colorLoss < 1 || colorLoss > 7 {
		return nil, errMalformed("nscodec ColorLossLevel outside 1..7")
	}
	if uint64(counts[0])+uint64(counts[1])+uint64(counts[2])+uint64(counts[3]) > uint64(r.remaining()) {
		return nil, errMalformed("nscodec planes exceed the stream")
	}

	// Plane geometry ([MS-RDPNSC] 2.2.2): with chroma subsampling the luma
	// plane is padded to a multiple of 8 columns and the chroma planes hold
	// one sample per 2x2 block of the padded image.
	lumaW, lumaH := width, height
	chromaW, chromaH := width, height
	if subsampling != 0 {
		lumaW = (width + 7) &^ 7
		chromaW = lumaW / 2
		chromaH = (height + 1) / 2
	}
	sizes := [4]int{lumaW * lumaH, chromaW * chromaH, chromaW * chromaH, width * height}
	planes := make([]byte, sizes[0]+sizes[1]+sizes[2]+sizes[3])
	var plane [4][]byte
	off := 0
	for i, n := range sizes {
		plane[i] = planes[off : off+n]
		off += n
		if i == 3 && counts[3] == 0 {
			plane[3] = nil // no alpha plane: the bitmap is opaque
			continue
		}
		src, _ := r.bytes(int(counts[i]), "nscodec plane")
		if err := nscDecodePlane(plane[i], src); err != nil {
			return nil, err
		}
	}

	out := make([]byte, width*height*4)
	shift := colorLoss - 1
	luma, co, cg, alpha := plane[0], plane[1], plane[2], plane[3]
	o := 0
	for y := range height {
		lRow := luma[y*lumaW:]
		cRow := y * chromaW
		if subsampling != 0 {
			cRow = (y >> 1) * chromaW
		}
		for x := range width {
			ci := cRow + x
			if subsampling != 0 {
				ci = cRow + x>>1
			}
			// Chroma recovery ([MS-RDPEGDI] 3.1.9.1.4) restores the 9-bit
			// two's complement Co and Cg; the inverse transform
			// ([MS-RDPEGDI] 3.1.9.1.2) only needs their halves.
			l := int(lRow[x])
			coHalf := int(int8(co[ci] << shift))
			cgHalf := int(int8(cg[ci] << shift))
			out[o] = clampByte(l + coHalf - cgHalf)
			out[o+1] = clampByte(l + cgHalf)
			out[o+2] = clampByte(l - coHalf - cgHalf)
			out[o+3] = 0xFF
			if alpha != nil {
				out[o+3] = alpha[y*width+x]
			}
			o += 4
		}
	}
	return out, nil
}

// nscDecodePlane fills dst from one color plane field: raw bytes when the
// field has the full plane size, else NSCODEC_RLE_SEGMENTS ([MS-RDPNSC] 2.2.2.1).
func nscDecodePlane(dst, src []byte) error {
	if len(src) == len(dst) {
		copy(dst, src)
		return nil
	}
	if len(src) > len(dst) {
		return errMalformed("nscodec plane larger than its raw size")
	}
	if len(src) < 4 || len(dst) < 4 {
		return errMalformed("nscodec RLE plane without EndData")
	}
	// The last four plane bytes are always stored raw (EndData).
	body := src[:len(src)-4]
	n := len(dst) - 4
	o, i := 0, 0
	for o < n {
		if i >= len(body) {
			return errMalformed("nscodec RLE plane ends early")
		}
		v := body[i]
		i++
		if i >= len(body) || body[i] != v {
			dst[o] = v // literal segment
			o++
			continue
		}
		// Run segment: RunValue, RunConfirm, RunLengthFactor1[, RunLengthFactor2].
		i++
		if i >= len(body) {
			return errMalformed("nscodec RLE run without length")
		}
		run := uint64(body[i]) + 2
		i++
		if body[i-1] == 0xFF {
			if len(body)-i < 4 {
				return errMalformed("nscodec RLE run without RunLengthFactor2")
			}
			run = uint64(body[i]) | uint64(body[i+1])<<8 | uint64(body[i+2])<<16 | uint64(body[i+3])<<24
			i += 4
		}
		if run > uint64(n-o) {
			return errMalformed("nscodec RLE run overflows the plane")
		}
		fill := dst[o : o+int(run)]
		for k := range fill {
			fill[k] = v
		}
		o += int(run)
	}
	copy(dst[n:], src[len(src)-4:])
	return nil
}
