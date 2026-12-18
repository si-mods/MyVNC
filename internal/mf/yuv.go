// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import (
	"errors"
	"image"
	"runtime"
	"sync"
)

// yuv holds 16.16 fixed-point Y'CbCr to R'G'B' coefficients.
type yuv struct {
	yOff, yMul               int32
	crR, cbG, crG, cbB, cMul int32
}

func newYUV(bt709, full bool) yuv {
	m := yuv{yMul: 1 << 16, cMul: 1 << 16}
	if !full {
		m.yOff, m.yMul, m.cMul = 16, 255<<16/219, 255<<16/224
	}
	k := [4]float64{1.402, 0.344136, 0.714136, 1.772} // BT.601
	if bt709 {
		k = [4]float64{1.5748, 0.187324, 0.468124, 1.8556}
	}
	m.crR, m.cbG, m.crG, m.cbB = int32(k[0]*65536), int32(k[1]*65536), int32(k[2]*65536), int32(k[3]*65536)
	return m
}

func clamp8(v int32) uint8 {
	v = (v + 1<<15) >> 16
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func (m *yuv) rgb(y, cb, cr uint8) (uint8, uint8, uint8) {
	Y := (int32(y) - m.yOff) * m.yMul
	b := (int32(cb) - 128) * m.cMul >> 16
	r := (int32(cr) - 128) * m.cMul >> 16
	return clamp8(Y + m.crR*r), clamp8(Y - m.cbG*b - m.crG*r), clamp8(Y + m.cbB*b)
}

// nv12ToRGBA converts the dst-sized area at off of an NV12 picture: a Y
// plane and an interleaved CbCr plane, both of pitch bytes per row,
// in parallel rows.
func nv12ToRGBA(dst *image.RGBA, yp, uv []byte, pitch int, off image.Point, m yuv) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	yOff, yMul, cMul := m.yOff, m.yMul, m.cMul
	crR, cbG, crG, cbB := m.crR, m.cbG, m.crG, m.cbB
	xOff := off.X & 1
	cStart := off.X &^ 1
	cEnd := (off.X + w + 1) &^ 1
	parallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			sy := y + off.Y
			row := yp[sy*pitch+off.X : sy*pitch+off.X+w]
			crow := uv[(sy/2)*pitch+cStart : (sy/2)*pitch+cEnd]
			out := dst.Pix[y*dst.Stride : y*dst.Stride+4*w]
			if xOff != 0 {
				Y := (int32(row[0]) - yOff) * yMul
				b := (int32(crow[0]) - 128) * cMul >> 16
				r := (int32(crow[1]) - 128) * cMul >> 16
				writeRGBA(out[:4:4], Y+crR*r, Y-cbG*b-crG*r, Y+cbB*b)
				row = row[1:]
				crow = crow[2:]
				out = out[4:]
			}
			pairs := len(row) >> 1
			for i := range pairs {
				c := crow[2*i : 2*i+2 : 2*i+2]
				b := (int32(c[0]) - 128) * cMul >> 16
				r := (int32(c[1]) - 128) * cMul >> 16
				dR := crR * r
				dG := cbG*b + crG*r
				dB := cbB * b
				luma := row[2*i : 2*i+2 : 2*i+2]
				Y0 := (int32(luma[0]) - yOff) * yMul
				Y1 := (int32(luma[1]) - yOff) * yMul
				o := out[8*i : 8*i+8 : 8*i+8]
				writeRGBA(o[:4:4], Y0+dR, Y0-dG, Y0+dB)
				writeRGBA(o[4:8:8], Y1+dR, Y1-dG, Y1+dB)
			}
			if len(row)&1 != 0 {
				last := len(row) - 1
				Y := (int32(row[last]) - yOff) * yMul
				b := (int32(crow[last]) - 128) * cMul >> 16
				r := (int32(crow[last+1]) - 128) * cMul >> 16
				writeRGBA(out[4*last:4*last+4:4*last+4], Y+crR*r, Y-cbG*b-crG*r, Y+cbB*b)
			}
		}
	})
}

func writeRGBA(o []byte, r, g, b int32) {
	rr := (r + 1<<15) >> 16
	if uint32(rr) > 255 {
		if rr < 0 {
			rr = 0
		} else {
			rr = 255
		}
	}
	gg := (g + 1<<15) >> 16
	if uint32(gg) > 255 {
		if gg < 0 {
			gg = 0
		} else {
			gg = 255
		}
	}
	bb := (b + 1<<15) >> 16
	if uint32(bb) > 255 {
		if bb < 0 {
			bb = 0
		} else {
			bb = 255
		}
	}
	o[3], o[2], o[1], o[0] = 0xff, uint8(bb), uint8(gg), uint8(rr)
}

// ayuvToRGBA converts packed 4:4:4 AYUV, bytes V, U, Y, A, in bands of
// rows on several goroutines: a 1920x1080 picture takes about 10 ms on
// one, half the time a 60 Hz stream leaves.
func ayuvToRGBA(dst *image.RGBA, src []byte, pitch int, off image.Point, m yuv) {
	h := dst.Rect.Dy()
	bands := min(runtime.GOMAXPROCS(0), 8, max(h/64, 1))
	var wg sync.WaitGroup
	for i := range bands {
		wg.Go(func() { ayuvRows(dst, src, pitch, off, m, h*i/bands, h*(i+1)/bands) })
	}
	wg.Wait()
}

func ayuvRows(dst *image.RGBA, src []byte, pitch int, off image.Point, m yuv, y0, y1 int) {
	w := dst.Rect.Dx()
	for y := y0; y < y1; y++ {
		row := src[(y+off.Y)*pitch+4*off.X:]
		out := dst.Pix[y*dst.Stride:]
		for x := range w {
			p := row[4*x : 4*x+4 : 4*x+4]
			r, g, b := m.rgb(p[2], p[1], p[0])
			o := out[4*x : 4*x+4 : 4*x+4]
			o[0], o[1], o[2], o[3] = r, g, b, 0xff
		}
	}
}

// parallelRows runs fn over horizontal bands covering [0, h).
func parallelRows(h int, fn func(y0, y1 int)) {
	bands := min(runtime.GOMAXPROCS(0), 8, max(h/64, 1))
	if bands <= 1 {
		fn(0, h)
		return
	}
	var wg sync.WaitGroup
	for i := range bands {
		y0, y1 := h*i/bands, h*(i+1)/bands
		wg.Go(func() { fn(y0, y1) })
	}
	wg.Wait()
}

// nv12PlanesToRGBA converts a bi-planar 4:2:0 YCbCr picture with separate
// plane pitches (CoreVideo '420v'/'420f') into dst.
func nv12PlanesToRGBA(dst *image.RGBA, yp []byte, yPitch int, uv []byte, uvPitch int, m yuv) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	yOff, yMul, cMul := m.yOff, m.yMul, m.cMul
	crR, cbG, crG, cbB := m.crR, m.cbG, m.crG, m.cbB
	cw := (w + 1) &^ 1
	parallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := yp[y*yPitch : y*yPitch+w]
			crow := uv[(y/2)*uvPitch : (y/2)*uvPitch+cw]
			out := dst.Pix[y*dst.Stride : y*dst.Stride+4*w]
			for x := range w {
				c := x &^ 1
				Y := (int32(row[x]) - yOff) * yMul
				b := (int32(crow[c]) - 128) * cMul >> 16
				r := (int32(crow[c+1]) - 128) * cMul >> 16
				rr := (Y + crR*r + 1<<15) >> 16
				if uint32(rr) > 255 {
					if rr < 0 {
						rr = 0
					} else {
						rr = 255
					}
				}
				gg := (Y - cbG*b - crG*r + 1<<15) >> 16
				if uint32(gg) > 255 {
					if gg < 0 {
						gg = 0
					} else {
						gg = 255
					}
				}
				bb := (Y + cbB*b + 1<<15) >> 16
				if uint32(bb) > 255 {
					if bb < 0 {
						bb = 0
					} else {
						bb = 255
					}
				}
				o := out[4*x : 4*x+4 : 4*x+4]
				o[0], o[1], o[2], o[3] = uint8(rr), uint8(gg), uint8(bb), 0xff
			}
		}
	})
}

// ycbcr444BiPlanarToRGBA converts a bi-planar 4:4:4 YCbCr picture
// (CoreVideo '444v'/'444f': Y plane + interleaved CbCr plane at full
// resolution) into dst.
func ycbcr444BiPlanarToRGBA(dst *image.RGBA, yp []byte, yPitch int, uv []byte, uvPitch int, m yuv) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	yOff, yMul, cMul := m.yOff, m.yMul, m.cMul
	crR, cbG, crG, cbB := m.crR, m.cbG, m.crG, m.cbB
	parallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := yp[y*yPitch : y*yPitch+w]
			crow := uv[y*uvPitch : y*uvPitch+2*w]
			out := dst.Pix[y*dst.Stride : y*dst.Stride+4*w]
			for x := range w {
				Y := (int32(row[x]) - yOff) * yMul
				b := (int32(crow[2*x]) - 128) * cMul >> 16
				r := (int32(crow[2*x+1]) - 128) * cMul >> 16
				rr := (Y + crR*r + 1<<15) >> 16
				if uint32(rr) > 255 {
					if rr < 0 {
						rr = 0
					} else {
						rr = 255
					}
				}
				gg := (Y - cbG*b - crG*r + 1<<15) >> 16
				if uint32(gg) > 255 {
					if gg < 0 {
						gg = 0
					} else {
						gg = 255
					}
				}
				bb := (Y + cbB*b + 1<<15) >> 16
				if uint32(bb) > 255 {
					if bb < 0 {
						bb = 0
					} else {
						bb = 255
					}
				}
				o := out[4*x : 4*x+4 : 4*x+4]
				o[0], o[1], o[2], o[3] = uint8(rr), uint8(gg), uint8(bb), 0xff
			}
		}
	})
}

// copyNV12 copies the w x h bi-planar 4:2:0 picture yp, uv (CoreVideo
// '420v'/'420f') into dst's three planes, splitting the interleaved CbCr.
// It reuses dst's planes when they are large enough; it moves 1.5 bytes a
// pixel, about 3 MB and well under a millisecond for 1920x1080.
func copyNV12(dst *YUV420, yp []byte, yPitch int, uv []byte, uvPitch int, w, h int) {
	cw, ch := (w+1)/2, (h+1)/2
	dst.Width, dst.Height, dst.YStride, dst.CStride = w, h, w, cw
	dst.Y = growBytes(dst.Y, w*h)
	dst.Cb = growBytes(dst.Cb, cw*ch)
	dst.Cr = growBytes(dst.Cr, cw*ch)
	for y := range h {
		copy(dst.Y[y*w:(y+1)*w], yp[y*yPitch:])
	}
	for y := range ch {
		row := uv[y*uvPitch : y*uvPitch+2*cw]
		cb := dst.Cb[y*cw : (y+1)*cw]
		cr := dst.Cr[y*cw : (y+1)*cw]
		for x := range cw {
			cb[x], cr[x] = row[2*x], row[2*x+1]
		}
	}
}

// nv12Planes splits a contiguous NV12 buffer, rows pitch bytes apart, into
// its Y and CbCr planes. The Y plane has frameH rows, or more when the
// buffer's length shows the decoder aligned it; vis must lie in the planes.
func nv12Planes(data []byte, pitch, frameH int, vis image.Rectangle) (yp, uv []byte, err error) {
	if pitch <= 0 {
		return nil, nil, errors.New("mf: NV12 buffer has no rows")
	}
	planeH := frameH
	if h := len(data) * 2 / (3 * pitch); h >= vis.Max.Y && h < frameH+64 {
		planeH = h
	}
	if pitch*planeH+pitch*((vis.Max.Y+1)/2) > len(data) {
		return nil, nil, errors.New("mf: NV12 buffer is too small")
	}
	return data[:pitch*planeH], data[pitch*planeH:], nil
}

// copyNV12Area copies the area vis of the NV12 planes yp and uv, rows
// pitch bytes apart, into dst. vis starts on even coordinates, as H.264
// crops 4:2:0 pictures.
func copyNV12Area(dst *YUV420, yp, uv []byte, pitch int, vis image.Rectangle) {
	copyNV12(dst, yp[vis.Min.Y*pitch+vis.Min.X:], pitch, uv[vis.Min.Y/2*pitch+vis.Min.X&^1:], pitch, vis.Dx(), vis.Dy())
}

// copyNV12Direct copies the w x h bi-planar 4:2:0 picture yp, uv into dst's
// Y and UV planes without splitting interleaved CbCr, reusing dst's slices
// when they are large enough.
func copyNV12Direct(dst *NV12, yp []byte, yPitch int, uv []byte, uvPitch int, w, h int, bt709, fullRange bool) {
	dst.Width, dst.Height = w, h
	dst.BT709, dst.FullRange = bt709, fullRange
	if w <= 0 || h <= 0 {
		dst.YStride, dst.UVStride = 0, 0
		dst.Y = dst.Y[:0]
		dst.UV = dst.UV[:0]
		return
	}
	uvW := (w + 1) &^ 1
	ch := (h + 1) / 2
	dst.YStride, dst.UVStride = w, uvW
	dst.Y = growBytes(dst.Y, w*h)
	dst.UV = growBytes(dst.UV, uvW*ch)
	if yPitch == w {
		copy(dst.Y, yp[:w*h])
	} else {
		for y := range h {
			copy(dst.Y[y*w:(y+1)*w], yp[y*yPitch:y*yPitch+w])
		}
	}
	if uvPitch == uvW {
		copy(dst.UV, uv[:uvW*ch])
	} else {
		for y := range ch {
			copy(dst.UV[y*uvW:(y+1)*uvW], uv[y*uvPitch:y*uvPitch+uvW])
		}
	}
}

// copyNV12AreaDirect copies the area vis of the NV12 planes yp and uv, rows
// pitch bytes apart, directly into dst without splitting CbCr.
func copyNV12AreaDirect(dst *NV12, yp, uv []byte, pitch int, vis image.Rectangle, bt709, fullRange bool) {
	if vis.Empty() {
		copyNV12Direct(dst, nil, 0, nil, 0, 0, 0, bt709, fullRange)
		return
	}
	copyNV12Direct(dst, yp[vis.Min.Y*pitch+vis.Min.X:], pitch, uv[vis.Min.Y/2*pitch+vis.Min.X&^1:], pitch, vis.Dx(), vis.Dy(), bt709, fullRange)
}

// copyAYUVAreaDirect copies the area vis of packed 4:4:4 AYUV src, rows pitch
// bytes apart, directly into dst without converting to RGBA, reusing dst.Pix
// when it is large enough.
func copyAYUVAreaDirect(dst *AYUV, src []byte, pitch int, vis image.Rectangle, bt709, fullRange bool) {
	w, h := vis.Dx(), vis.Dy()
	dst.Width, dst.Height = w, h
	dst.BT709, dst.FullRange = bt709, fullRange
	if w <= 0 || h <= 0 {
		dst.Stride = 0
		dst.Pix = dst.Pix[:0]
		return
	}
	rowBytes := 4 * w
	dst.Stride = rowBytes
	dst.Pix = growBytes(dst.Pix, rowBytes*h)
	srcOff := vis.Min.Y*pitch + 4*vis.Min.X
	if pitch == rowBytes && srcOff == 0 {
		copy(dst.Pix, src[:rowBytes*h])
		return
	}
	for y := range h {
		s := srcOff + y*pitch
		copy(dst.Pix[y*rowBytes:(y+1)*rowBytes], src[s:s+rowBytes])
	}
}

func growBytes(b []byte, n int) []byte {
	if cap(b) < n {
		return make([]byte, n)
	}
	return b[:n]
}

// bgraToRGBA converts packed 32-bit BGRA (CoreVideo 'BGRA') into dst.
func bgraToRGBA(dst *image.RGBA, src []byte, pitch int) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	parallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := src[y*pitch : y*pitch+4*w]
			out := dst.Pix[y*dst.Stride : y*dst.Stride+4*w]
			for x := range w {
				p := row[4*x : 4*x+4 : 4*x+4]
				o := out[4*x : 4*x+4 : 4*x+4]
				o[0], o[1], o[2], o[3] = p[2], p[1], p[0], 0xff
			}
		}
	})
}

// rgbaToRGBA copies packed 32-bit RGBA (CoreVideo 'RGBA') into dst.
func rgbaToRGBA(dst *image.RGBA, src []byte, pitch int) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	rowBytes := w * 4
	for y := range h {
		copy(dst.Pix[y*dst.Stride:y*dst.Stride+rowBytes], src[y*pitch:y*pitch+rowBytes])
	}
}

// ToRGBA converts n to RGBA, reusing dst when its bounds match
// (0,0)-(Width,Height) or allocating a new *image.RGBA otherwise. It
// returns nil if n is nil or has non-positive dimensions or invalid
// plane buffers.
func (n *NV12) ToRGBA(dst *image.RGBA) *image.RGBA {
	if n == nil || n.Width <= 0 || n.Height <= 0 {
		return nil
	}
	cw := (n.Width + 1) &^ 1
	if n.YStride < n.Width || n.UVStride < cw ||
		len(n.Y) < (n.Height-1)*n.YStride+n.Width ||
		len(n.UV) < ((n.Height-1)/2)*n.UVStride+cw {
		return nil
	}
	wantRect := image.Rect(0, 0, n.Width, n.Height)
	if dst == nil || dst.Rect != wantRect {
		dst = image.NewRGBA(wantRect)
	}
	nv12PlanesToRGBA(dst, n.Y, n.YStride, n.UV, n.UVStride, newYUV(n.BT709, n.FullRange))
	return dst
}

// ToRGBA converts packed 4:4:4 AYUV a to RGBA, reusing dst when its bounds
// match (0,0)-(Width,Height) or allocating a new *image.RGBA otherwise. It
// returns nil if a is nil or has non-positive dimensions or invalid Pix buffer.
func (a *AYUV) ToRGBA(dst *image.RGBA) *image.RGBA {
	if a == nil || a.Width <= 0 || a.Height <= 0 {
		return nil
	}
	rowBytes := 4 * a.Width
	if a.Stride < rowBytes || len(a.Pix) < (a.Height-1)*a.Stride+rowBytes {
		return nil
	}
	wantRect := image.Rect(0, 0, a.Width, a.Height)
	if dst == nil || dst.Rect != wantRect {
		dst = image.NewRGBA(wantRect)
	}
	ayuvToRGBA(dst, a.Pix, a.Stride, image.Point{}, newYUV(a.BT709, a.FullRange))
	return dst
}
