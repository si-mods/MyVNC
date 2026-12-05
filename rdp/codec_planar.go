// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

// decodePlanarRGBA decodes an RDP 6.0 planar bitmap ([MS-RDPEGDI] 2.2.2.5.1)
// into top-down RGBA pixels.
func decodePlanarRGBA(data []byte, width, height int, bottomUp bool) ([]byte, error) {
	if width <= 0 || height <= 0 || len(data) == 0 {
		return nil, errMalformed("empty planar bitmap")
	}
	header := data[0]
	colorLoss := int(header & 0x07)
	subsampled := header&0x08 != 0
	rle := header&0x10 != 0
	hasAlpha := header&0x20 == 0
	if subsampled && colorLoss == 0 {
		return nil, errMalformed("planar bitmap subsamples RGB")
	}

	subW := (width + 1) / 2
	subH := (height + 1) / 2
	chromaW, chromaH := width, height
	if subsampled {
		chromaW, chromaH = subW, subH
	}

	offset := 1
	readPlane := func(w, h int) ([]byte, error) {
		if rle {
			plane, used, err := decodePlanarRLEPlane(data, offset, w, h)
			if err != nil {
				return nil, err
			}
			offset += used
			return plane, nil
		}
		need := w * h
		if len(data)-offset < need {
			return nil, errTruncated("planar raw plane")
		}
		plane := data[offset : offset+need]
		offset += need
		return plane, nil
	}

	var alpha []byte
	var err error
	if hasAlpha {
		alpha, err = readPlane(width, height)
		if err != nil {
			return nil, err
		}
	}
	first, err := readPlane(width, height)
	if err != nil {
		return nil, err
	}
	second, err := readPlane(chromaW, chromaH)
	if err != nil {
		return nil, err
	}
	third, err := readPlane(chromaW, chromaH)
	if err != nil {
		return nil, err
	}

	out := make([]byte, width*height*4)
	for storedRow := range height {
		row := storedRow
		if bottomUp {
			row = height - 1 - storedRow
		}
		o := row * width * 4
		rowStart := storedRow * width
		cRow := storedRow
		if subsampled {
			cRow = storedRow / 2
		}
		cRowStart := cRow * chromaW

		for x := range width {
			cx := x
			if subsampled {
				cx = x / 2
			}
			cIdx := cRowStart + cx
			var r, g, b int
			if colorLoss == 0 {
				r = int(first[rowStart+x])
				g = int(second[cIdx])
				b = int(third[cIdx])
			} else {
				shift := uint(colorLoss - 1)
				y := int(first[rowStart+x])
				co := int(int8(second[cIdx] << shift))
				cg := int(int8(third[cIdx] << shift))
				r = y + co - cg
				g = y + cg
				b = y - co - cg
			}
			out[o] = clampByte(r)
			out[o+1] = clampByte(g)
			out[o+2] = clampByte(b)
			if alpha != nil {
				out[o+3] = alpha[rowStart+x]
			} else {
				out[o+3] = 0xFF
			}
			o += 4
		}
	}
	return out, nil
}

func clampByte(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

func decodePlanarRLEPlane(src []byte, start, width, height int) ([]byte, int, error) {
	plane := make([]byte, width*height)
	p := start
	for row := range height {
		base := row * width
		prev := base - width
		x := 0
		val := 0
		for x < width {
			if p >= len(src) {
				return nil, 0, errTruncated("planar RLE plane")
			}
			ctrl := src[p]
			p++
			run := int(ctrl & 0x0F)
			raw := int(ctrl >> 4)
			if run == 1 {
				run = raw + 16
				raw = 0
			} else if run == 2 {
				run = raw + 32
				raw = 0
			}
			if x+raw+run > width {
				return nil, 0, errMalformed("planar RLE run exceeds row width")
			}
			if len(src)-p < raw {
				return nil, 0, errTruncated("planar RLE literals")
			}
			if row == 0 {
				for range raw {
					val = int(src[p])
					p++
					plane[base+x] = byte(val)
					x++
				}
				for range run {
					plane[base+x] = byte(val)
					x++
				}
			} else {
				for range raw {
					delta := int(src[p])
					p++
					if delta&1 != 0 {
						val = -((delta >> 1) + 1)
					} else {
						val = delta >> 1
					}
					plane[base+x] = byte(int(plane[prev+x]) + val)
					x++
				}
				for range run {
					plane[base+x] = byte(int(plane[prev+x]) + val)
					x++
				}
			}
		}
	}
	return plane, p - start, nil
}

// encodePlanarRGBA encodes top-down RGBA as lossless RLE planar without alpha (for tests).
func encodePlanarRGBA(rgba []byte, width, height int, bottomUp bool) []byte {
	out := []byte{0x10 | 0x20}          // RLE | NO_ALPHA
	for _, ch := range []int{0, 1, 2} { // R, G, B
		plane := make([]byte, width*height)
		for storedRow := range height {
			row := storedRow
			if bottomUp {
				row = height - 1 - storedRow
			}
			for x := range width {
				plane[storedRow*width+x] = rgba[(row*width+x)*4+ch]
			}
		}
		out = append(out, encodePlanarRLEPlane(plane, width, height)...)
	}
	return out
}

func encodePlanarRLEPlane(plane []byte, width, height int) []byte {
	var out []byte
	symbols := make([]byte, width)
	for row := range height {
		for x := range width {
			val := plane[row*width+x]
			if row == 0 {
				symbols[x] = val
			} else {
				delta := int(val) - int(plane[(row-1)*width+x])
				if delta > 127 {
					delta -= 256
				} else if delta < -128 {
					delta += 256
				}
				if delta >= 0 {
					symbols[x] = byte(delta << 1)
				} else {
					symbols[x] = byte(((-delta - 1) << 1) | 1)
				}
			}
		}
		x := 0
		for x < width {
			raw := min(15, width-x)
			runAfter := 0
			for i := range raw {
				length := 0
				for x+i+1+length < width && length < 15 && symbols[x+i+1+length] == symbols[x+i] {
					length++
				}
				if length >= 3 {
					raw = i + 1
					runAfter = length
					break
				}
			}
			ctrlRun := 0
			if runAfter >= 3 {
				ctrlRun = runAfter
			} else {
				runAfter = 0
			}
			out = append(out, byte((raw<<4)|ctrlRun))
			out = append(out, symbols[x:x+raw]...)
			x += raw + runAfter
		}
	}
	return out
}
