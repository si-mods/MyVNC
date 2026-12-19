// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"image"
	"runtime"
	"sync"
)

// H.264 surface decoding for the graphics pipeline ([MS-RDPEGFX] 3.3.8.3):
// one H.264 decoder per surface, its 4:2:0 pictures converted to RGBA here
// or handed to a VideoFrameHandler as they are.

// H264Decoder decodes one H.264 stream given as Annex B access units.
type H264Decoder interface {
	// Decode decodes au and stores its picture in pic, reusing pic's
	// planes when they are large enough. It reports false, with a nil
	// error, when no picture came out, as before the first keyframe.
	Decode(au []byte, pic *YUV420) (bool, error)
	Close()
}

// YUV420 is a decoded 4:2:0 picture in three planes: Y has Width x Height
// samples, Cb and Cr have (Width+1)/2 x (Height+1)/2. The size is the
// decoder's output and can exceed the surface (H.264 codes whole 16x16
// macroblocks).
type YUV420 struct {
	Width, Height    int
	Y, Cb, Cr        []byte
	YStride, CStride int
}

// ToRGBA converts the part of the picture under dst's bounds into dst with
// the full-range BT.709 matrix of [MS-RDPEGFX] 3.3.8.3.1.
func (p *YUV420) ToRGBA(dst *image.RGBA) { yuv420ToRGBA(dst, p, dst.Rect) }

// VideoFrameHandler is an optional Handler extension that shows graphics
// pipeline H.264 without converting it to RGBA. While the output is one
// unscaled surface the size of the desktop whose every block came from
// H.264 (AVC420 or AVC444), a frame of H.264 alone goes to VideoFrame, on
// the graphics goroutine (see Handler), in place of Updated and UpdateDone, and Framebuffer
// falls behind. Once a frame is not such, the client converts what the
// handler showed into the framebuffer and reports the whole desktop as
// Updated.
//
// updates are the frame's surface commands in decode order, to draw over
// the desktop the last VideoFrame left; the first frame after the client
// reported Updated redraws all of it (img.Updates). img is the desktop
// after the frame as the client would convert it (VideoImage.RGBA), for a
// handler that cannot keep what it drew, as for a snapshot. Both are valid
// only during the call: the handler retains the pictures and the image it
// keeps. A false return says the handler cannot show H.264 so; the client
// then stops calling VideoFrame.
type VideoFrameHandler interface {
	VideoFrame(updates []VideoUpdate, img *VideoImage) bool
}

// SetH264Decoder makes the graphics pipeline decode H.264 surface updates
// with decoders from open, one per surface, and so offers the pipeline to
// servers. Call it before Dial; nil turns H.264, and the pipeline, off. A
// decoder that is an H264BufferDecoder leaves its pictures in its buffers.
func SetH264Decoder(open func() (H264Decoder, error)) {
	if open == nil {
		newGFXVideoDecoder = nil
		return
	}
	newGFXVideoDecoder = func() gfxVideoDecoder { return newAVCDecoder(open) }
}

var errNoPicture = errors.New("rdp gfx: the H.264 decoder gave no picture")

// avcSurface is the video state of one surface: its decoder and its last
// main (YUV420 subframe) and auxiliary (Chroma420 subframe) pictures.
// Memory for 1920x1080 in planes: about 3 MB a picture, which a pool
// reuses from frame to frame.
type avcSurface struct {
	size      image.Point
	dec       H264Decoder
	buf       H264BufferDecoder // dec, when it leaves pictures in buffers
	pool      picturePool
	main, aux *picture
}

// decode decodes au into a new picture, one reference the caller's; nil
// when none came out. A failure leaves the surface's pictures whole.
func (s *avcSurface) decode(au []byte) (*picture, error) {
	if s.buf != nil {
		b, ok, err := s.buf.DecodeBuffer(au)
		if err != nil || !ok {
			return nil, err
		}
		p := s.pool.get()
		p.buf = b
		return p, nil
	}
	p := s.pool.get()
	ok, err := s.dec.Decode(au, &p.yuv)
	if err != nil || !ok {
		p.release()
		return nil, err
	}
	return p, nil
}

func replacePicture(dst **picture, p *picture) {
	if *dst != nil {
		(*dst).release()
	}
	*dst = p
}

func (s *avcSurface) close() {
	replacePicture(&s.main, nil)
	replacePicture(&s.aux, nil)
	s.dec.Close()
}

// avcDecoder is the gfxVideoDecoder over per-surface H264Decoders.
type avcDecoder struct {
	open     func() (H264Decoder, error)
	surfaces map[uint16]*avcSurface
}

func newAVCDecoder(open func() (H264Decoder, error)) *avcDecoder {
	return &avcDecoder{open: open, surfaces: map[uint16]*avcSurface{}}
}

// surface returns the state of surface id, opening a decoder for it on its
// first H.264 update and again when its size changed.
func (d *avcDecoder) surface(id uint16, size image.Point) (*avcSurface, error) {
	s := d.surfaces[id]
	if s != nil && s.size == size {
		return s, nil
	}
	d.DeleteSurface(id)
	dec, err := d.open()
	if err != nil {
		return nil, err
	}
	s = &avcSurface{size: size, dec: dec}
	s.buf, _ = dec.(H264BufferDecoder)
	d.surfaces[id] = s
	return s, nil
}

func (d *avcDecoder) DeleteSurface(id uint16) {
	if s := d.surfaces[id]; s != nil {
		s.close()
		delete(d.surfaces, id)
	}
}

// Decode decodes both subframes with the surface's one decoder, as they
// are one H.264 stream ([MS-RDPEGFX] 2.2.4.5); AVC420 has the luma one
// alone (lc 1). Luma rects draw from the main picture; chroma rects
// combine the last main picture with the new auxiliary one.
func (d *avcDecoder) Decode(id uint16, size image.Point, f gfxAVC444Frame) (bool, error) {
	s, err := d.surface(id, size)
	if err != nil {
		return false, err
	}
	var mainPic, auxPic *picture
	if f.lc != 2 {
		p, err := s.decode(f.luma.bitstream)
		if err != nil {
			return false, err
		}
		if p == nil {
			// Before the first keyframe nothing decodes; the server
			// sends one, so this is no failure.
			return false, nil
		}
		mainPic = p
	}
	if f.lc != 1 {
		p, err := s.decode(f.chroma.bitstream)
		if err != nil {
			if mainPic != nil {
				mainPic.release()
			}
			return false, err
		}
		if p == nil && f.lc == 2 {
			return false, nil
		}
		if p == nil || (mainPic == nil && s.main == nil) {
			// Chroma rects need both pictures: skip the update.
			if p != nil {
				p.release()
			}
			if mainPic != nil {
				mainPic.release()
			}
			return false, errNoPicture
		}
		auxPic = p
	}
	if mainPic != nil {
		replacePicture(&s.main, mainPic)
	}
	if auxPic != nil {
		replacePicture(&s.aux, auxPic)
	}
	return true, nil
}

func (d *avcDecoder) Pictures(id uint16) (main, aux *picture) {
	if s := d.surfaces[id]; s != nil {
		return s.main, s.aux
	}
	return nil, nil
}

// Full-range BT.709 YUV to RGB with the integer coefficients of
// [MS-RDPEGFX] 3.3.8.3.1:
//
//	R = (256Y + 403(V-128)) >> 8
//	G = (256Y - 48(U-128) - 120(V-128)) >> 8
//	B = (256Y + 475(U-128)) >> 8
func yuvPixel(o []byte, y, u, v int32) {
	u -= 128
	v -= 128
	y <<= 8
	o[0] = clamp8((y + 403*v) >> 8)
	o[1] = clamp8((y - 48*u - 120*v) >> 8)
	o[2] = clamp8((y + 475*u) >> 8)
	o[3] = 0xFF
}

func clamp8(v int32) byte {
	v &^= v >> 31
	v |= (255 - v) >> 31
	return byte(v)
}

const (
	yuvParallelMinPixels = 65536
	yuvParallelMinHeight = 64
	yuvMaxWorkers        = 8
)

func yuvWorkerCount(r image.Rectangle) int {
	if r.Dx()*r.Dy() < yuvParallelMinPixels || r.Dy() < yuvParallelMinHeight {
		return 1
	}
	return max(1, min(runtime.GOMAXPROCS(0), yuvMaxWorkers))
}

// yuv420ToRGBA converts rect of pic into dst, cropped to both; the
// picture may be larger than dst when the decoder pads it to 16.
func yuv420ToRGBA(dst *image.RGBA, pic *YUV420, r image.Rectangle) {
	r = r.Intersect(dst.Rect).Intersect(image.Rect(0, 0, pic.Width, pic.Height))
	if r.Empty() {
		return
	}
	workers := min(yuvWorkerCount(r), r.Dy())
	if workers <= 1 {
		yuv420Rows(dst, pic, r.Min.X, r.Max.X, r.Min.Y, r.Max.Y)
		return
	}
	h := r.Dy()
	var wg sync.WaitGroup
	for i := 1; i < workers; i++ {
		y0 := r.Min.Y + i*h/workers
		y1 := r.Min.Y + (i+1)*h/workers
		wg.Go(func() {
			yuv420Rows(dst, pic, r.Min.X, r.Max.X, y0, y1)
		})
	}
	yuv420Rows(dst, pic, r.Min.X, r.Max.X, r.Min.Y, r.Min.Y+h/workers)
	wg.Wait()
}

func yuv420Rows(dst *image.RGBA, pic *YUV420, minX, maxX, minY, maxY int) {
	rowBytes := (maxX - minX) * 4
	cMax := (maxX + 1) / 2
	for y := minY; y < maxY; y++ {
		yr := pic.Y[y*pic.YStride : y*pic.YStride+maxX]
		cOff := (y >> 1) * pic.CStride
		cb := pic.Cb[cOff : cOff+cMax]
		cr := pic.Cr[cOff : cOff+cMax]
		o := dst.Pix[dst.PixOffset(minX, y):]
		o = o[:rowBytes:rowBytes]
		x := minX
		if x&1 != 0 {
			yuvPixel(o[:4:4], int32(yr[x]), int32(cb[x>>1]), int32(cr[x>>1]))
			o = o[4:]
			x++
		}
		for ; x+1 < maxX; x += 2 {
			u := int32(cb[x>>1]) - 128
			v := int32(cr[x>>1]) - 128
			rOff := 403 * v
			gOff := -48*u - 120*v
			bOff := 475 * u
			y0 := int32(yr[x]) << 8
			y1 := int32(yr[x+1]) << 8
			_ = o[7]
			o[0] = clamp8((y0 + rOff) >> 8)
			o[1] = clamp8((y0 + gOff) >> 8)
			o[2] = clamp8((y0 + bOff) >> 8)
			o[3] = 0xFF
			o[4] = clamp8((y1 + rOff) >> 8)
			o[5] = clamp8((y1 + gOff) >> 8)
			o[6] = clamp8((y1 + bOff) >> 8)
			o[7] = 0xFF
			o = o[8:]
		}
		if x < maxX {
			yuvPixel(o[:4:4], int32(yr[x]), int32(cb[x>>1]), int32(cr[x>>1]))
		}
	}
}

// yuv444ToRGBA rebuilds the 4:4:4 chroma of rect from the main view (Y and
// the 2x2-averaged chroma at even positions) and the auxiliary view (the
// other three chroma samples of each 2x2 block), and converts it into dst.
// The aux layouts:
//
//	v1, per 16-row macroblock: Y rows 0-7 hold U444 odd rows, rows 8-15
//	V444 odd rows (B4, B5); U and V hold U444, V444 at (2x+1, 2y) (B6, B7).
//	v2: Y holds U444 odd columns in its left half, V444 in its right (B4,
//	B5); U and V hold U444 | V444 at (4x, 2y+1) and (4x+2, 2y+1) (B6-B9).
func yuv444ToRGBA(dst *image.RGBA, main, aux *YUV420, r image.Rectangle, v2 bool) {
	r = r.Intersect(dst.Rect).
		Intersect(image.Rect(0, 0, main.Width, main.Height)).
		Intersect(image.Rect(0, 0, aux.Width, aux.Height))
	if r.Empty() {
		return
	}
	by0, by1 := r.Min.Y/2, (r.Max.Y+1)/2
	nb := by1 - by0
	workers := min(yuvWorkerCount(r), nb)
	if workers <= 1 {
		yuv444BlockRows(dst, main, aux, r, v2, by0, by1)
		return
	}
	var wg sync.WaitGroup
	for i := 1; i < workers; i++ {
		s0 := by0 + i*nb/workers
		s1 := by0 + (i+1)*nb/workers
		wg.Go(func() {
			yuv444BlockRows(dst, main, aux, r, v2, s0, s1)
		})
	}
	yuv444BlockRows(dst, main, aux, r, v2, by0, by0+nb/workers)
	wg.Wait()
}

func yuv444BlockRows(dst *image.RGBA, main, aux *YUV420, r image.Rectangle, v2 bool, byStart, byEnd int) {
	bxStart, bxEnd := r.Min.X/2, (r.Max.X+1)/2
	bxFullStart, bxFullEnd := (r.Min.X+1)/2, r.Max.X/2
	halfW, quarterW := aux.Width/2, aux.Width/4
	v1BxLimit := aux.Width / 2
	v2BxLimit := quarterW * 2

	for by := byStart; by < byEnd; by++ {
		y0, y1 := 2*by, 2*by+1
		fullY := y0 >= r.Min.Y && y1 < r.Max.Y
		mCbRow := main.Cb[by*main.CStride:]
		mCrRow := main.Cr[by*main.CStride:]

		var rowOK bool
		var auxY0, auxY1, auxCb, auxCr []byte
		if !v2 {
			ur := (by>>3)*16 + by&7 // aux Y row of U444 row 2by+1
			vr := ur + 8
			rowOK = by < (aux.Height+1)/2 && vr < aux.Height
			if rowOK {
				auxY0 = aux.Y[ur*aux.YStride:]
				auxY1 = aux.Y[vr*aux.YStride:]
				auxCb = aux.Cb[by*aux.CStride:]
				auxCr = aux.Cr[by*aux.CStride:]
			}
		} else {
			rowOK = y1 < aux.Height
			if rowOK {
				auxY0 = aux.Y[y0*aux.YStride:]
				auxY1 = aux.Y[y1*aux.YStride:]
				auxCb = aux.Cb[by*aux.CStride:]
				auxCr = aux.Cr[by*aux.CStride:]
			}
		}

		blockChroma := func(bx int) (u, v [4]int32) {
			mu := int32(mCbRow[bx])
			mv := int32(mCrRow[bx])
			if !rowOK {
				return [4]int32{mu, mu, mu, mu}, [4]int32{mv, mv, mv, mv}
			}
			if !v2 {
				if bx >= v1BxLimit {
					return [4]int32{mu, mu, mu, mu}, [4]int32{mv, mv, mv, mv}
				}
				u[1] = int32(auxCb[bx])
				v[1] = int32(auxCr[bx])
				u[2] = int32(auxY0[2*bx])
				u[3] = int32(auxY0[2*bx+1])
				v[2] = int32(auxY1[2*bx])
				v[3] = int32(auxY1[2*bx+1])
			} else {
				if bx >= v2BxLimit {
					return [4]int32{mu, mu, mu, mu}, [4]int32{mv, mv, mv, mv}
				}
				u[1], v[1] = int32(auxY0[bx]), int32(auxY0[halfW+bx])
				u[3], v[3] = int32(auxY1[bx]), int32(auxY1[halfW+bx])
				c := auxCb // x = 4k: B6, B7
				if bx&1 == 1 {
					c = auxCr // x = 4k+2: B8, B9
				}
				u[2], v[2] = int32(c[bx>>1]), int32(c[quarterW+(bx>>1)])
			}
			u[0] = unfilterChroma(mu, u[1], u[2], u[3])
			v[0] = unfilterChroma(mv, v[1], v[2], v[3])
			return u, v
		}

		writeEdge := func(bx int, u, v [4]int32) {
			for i := range 4 {
				x, y := 2*bx+(i&1), 2*by+(i>>1)
				if !(image.Point{x, y}).In(r) {
					continue
				}
				yuvPixel(dst.Pix[dst.PixOffset(x, y):][:4:4], int32(main.Y[y*main.YStride+x]), u[i], v[i])
			}
		}

		if !fullY {
			for bx := bxStart; bx < bxEnd; bx++ {
				u, v := blockChroma(bx)
				writeEdge(bx, u, v)
			}
			continue
		}
		if bxStart < bxFullStart {
			u, v := blockChroma(bxStart)
			writeEdge(bxStart, u, v)
		}
		if bxFullStart < bxFullEnd {
			my0 := main.Y[y0*main.YStride:]
			my1 := main.Y[y1*main.YStride:]
			rowLen := (bxFullEnd - bxFullStart) * 8
			o0 := dst.Pix[dst.PixOffset(2*bxFullStart, y0):][:rowLen:rowLen]
			o1 := dst.Pix[dst.PixOffset(2*bxFullStart, y1):][:rowLen:rowLen]
			for bx := bxFullStart; bx < bxFullEnd; bx++ {
				u, v := blockChroma(bx)
				x0 := 2 * bx
				_ = o0[7]
				_ = o1[7]
				u0, v0 := u[0]-128, v[0]-128
				p0 := int32(my0[x0]) << 8
				o0[0] = clamp8((p0 + 403*v0) >> 8)
				o0[1] = clamp8((p0 - 48*u0 - 120*v0) >> 8)
				o0[2] = clamp8((p0 + 475*u0) >> 8)
				o0[3] = 0xFF
				u1, v1 := u[1]-128, v[1]-128
				p1 := int32(my0[x0+1]) << 8
				o0[4] = clamp8((p1 + 403*v1) >> 8)
				o0[5] = clamp8((p1 - 48*u1 - 120*v1) >> 8)
				o0[6] = clamp8((p1 + 475*u1) >> 8)
				o0[7] = 0xFF
				u2, v2 := u[2]-128, v[2]-128
				p2 := int32(my1[x0]) << 8
				o1[0] = clamp8((p2 + 403*v2) >> 8)
				o1[1] = clamp8((p2 - 48*u2 - 120*v2) >> 8)
				o1[2] = clamp8((p2 + 475*u2) >> 8)
				o1[3] = 0xFF
				u3, v3 := u[3]-128, v[3]-128
				p3 := int32(my1[x0+1]) << 8
				o1[4] = clamp8((p3 + 403*v3) >> 8)
				o1[5] = clamp8((p3 - 48*u3 - 120*v3) >> 8)
				o1[6] = clamp8((p3 + 475*u3) >> 8)
				o1[7] = 0xFF
				o0 = o0[8:]
				o1 = o1[8:]
			}
		}
		if bxFullEnd < bxEnd {
			u, v := blockChroma(bxFullEnd)
			writeEdge(bxFullEnd, u, v)
		}
	}
}

// unfilterChroma recovers the even-position chroma sample from the 2x2
// average the main view carries and the block's three other samples. A
// change of 30 or less keeps the average, which hides AVC quantization
// noise ([MS-RDPEGFX] 3.3.8.3.2).
func unfilterChroma(avg, a, b, c int32) int32 {
	v := int32(clamp8(4*avg - a - b - c))
	if d := avg - v; d > 30 || d < -30 {
		return v
	}
	return avg
}
