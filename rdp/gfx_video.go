// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"errors"
	"image"
)

// H.264 surface decoding for the graphics pipeline ([MS-RDPEGFX] 3.3.8.3):
// one H.264 decoder per surface, its 4:2:0 pictures converted to RGBA here.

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
// pipeline H.264 pictures without converting them to RGBA. While the output
// is one unscaled surface the size of the desktop whose every block came
// from AVC420 pictures, a frame that decodes a picture hands it to
// VideoFrame, on Run's goroutine, in place of Updated and UpdateDone, and
// Framebuffer falls behind. Once a frame is not such, the client converts
// the last picture into the framebuffer and reports the whole desktop as
// Updated.
//
// pic is valid only during the call, as the decoder reuses its planes: the
// handler copies what it keeps. Its samples are full-range BT.709, and it
// can be larger than size, the desktop's, which it is cropped to. A false
// return says the handler cannot show pictures so; the client then stops
// calling VideoFrame.
type VideoFrameHandler interface {
	VideoFrame(pic *YUV420, size image.Point) bool
}

// SetH264Decoder makes the graphics pipeline decode H.264 surface updates
// with decoders from open, one per surface, and so offers the pipeline to
// servers. Call it before Dial; nil turns H.264, and the pipeline, off.
func SetH264Decoder(open func() (H264Decoder, error)) {
	if open == nil {
		newGFXVideoDecoder = nil
		return
	}
	newGFXVideoDecoder = func() gfxVideoDecoder { return newAVCDecoder(open) }
}

var errNoPicture = errors.New("rdp gfx: the H.264 decoder gave no picture")

// avcSurface is the video state of one surface. Memory: the RGBA output
// plus three YUV pictures, about 17 MB for a 1920x1080 surface; all are
// reused from frame to frame.
type avcSurface struct {
	size      image.Point
	dec       H264Decoder
	main, aux YUV420 // the last luma (YUV420) and chroma (Chroma420) pictures
	spare     YUV420 // decodes the next main, so a failure leaves main whole
	hasMain   bool
	out       *image.RGBA // surface-sized; only region rects are written
}

// decodeMain decodes a YUV420 subframe into the spare picture and makes it
// main when a picture came out.
func (s *avcSurface) decodeMain(au []byte) (bool, error) {
	ok, err := s.dec.Decode(au, &s.spare)
	if err != nil || !ok {
		return false, err
	}
	s.main, s.spare = s.spare, s.main
	s.hasMain = true
	return true, nil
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
	s = &avcSurface{size: size, dec: dec, out: image.NewRGBA(image.Rectangle{Max: size})}
	d.surfaces[id] = s
	return s, nil
}

func (d *avcDecoder) DeleteSurface(id uint16) {
	if s := d.surfaces[id]; s != nil {
		s.dec.Close()
		delete(d.surfaces, id)
	}
}

func (d *avcDecoder) DecodeAVC420(id uint16, size image.Point, bitstream []byte, rects []image.Rectangle) (*image.RGBA, error) {
	s, err := d.surface(id, size)
	if err != nil {
		return nil, err
	}
	ok, err := s.decodeMain(bitstream)
	if err != nil || !ok {
		return nil, err
	}
	for _, r := range rects {
		yuv420ToRGBA(s.out, &s.main, r)
	}
	return s.out, nil
}

func (d *avcDecoder) DecodeAVC420YUV(id uint16, size image.Point, bitstream []byte) (*YUV420, error) {
	s, err := d.surface(id, size)
	if err != nil {
		return nil, err
	}
	ok, err := s.decodeMain(bitstream)
	if err != nil || !ok {
		return nil, err
	}
	return &s.main, nil
}

func (d *avcDecoder) Picture(id uint16) *YUV420 {
	if s := d.surfaces[id]; s != nil && s.hasMain {
		return &s.main
	}
	return nil
}

// DecodeAVC444 decodes both subframes with the surface's one decoder, as
// they are one H.264 stream ([MS-RDPEGFX] 2.2.4.5). Luma rects convert as
// YUV420p from the main view; chroma rects combine the last main view with
// the new auxiliary view into 4:4:4 ([MS-RDPEGFX] 3.3.8.3.2, 3.3.8.3.3).
func (d *avcDecoder) DecodeAVC444(id uint16, size image.Point, f gfxAVC444Frame) (*image.RGBA, error) {
	s, err := d.surface(id, size)
	if err != nil {
		return nil, err
	}
	if f.lc != 2 {
		ok, err := s.decodeMain(f.luma.bitstream)
		if err != nil {
			return nil, err
		}
		if !ok {
			// Before the first keyframe nothing decodes; the server
			// sends one, so this is no failure.
			return nil, nil
		}
	}
	if f.lc != 1 {
		ok, err := s.dec.Decode(f.chroma.bitstream, &s.aux)
		if err != nil {
			return nil, err
		}
		if !ok && f.lc == 2 {
			return nil, nil
		}
		if !ok || !s.hasMain {
			// Chroma rects need both views: skip the update.
			return nil, errNoPicture
		}
	}
	for _, r := range f.luma.rects {
		yuv420ToRGBA(s.out, &s.main, r)
	}
	for _, r := range f.chroma.rects {
		yuv444ToRGBA(s.out, &s.main, &s.aux, r, f.v2)
	}
	return s.out, nil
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
	if uint32(v) > 255 {
		if v < 0 {
			return 0
		}
		return 255
	}
	return byte(v)
}

// yuv420ToRGBA converts rect of pic into dst, cropped to both; the
// picture may be larger than dst when the decoder pads it to 16. Scalar,
// about 2-3 ns a pixel: 5 ms for a whole 1920x1080 frame.
func yuv420ToRGBA(dst *image.RGBA, pic *YUV420, r image.Rectangle) {
	r = r.Intersect(dst.Rect).Intersect(image.Rect(0, 0, pic.Width, pic.Height))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		yr := pic.Y[y*pic.YStride:]
		cb := pic.Cb[y/2*pic.CStride:]
		cr := pic.Cr[y/2*pic.CStride:]
		o := dst.Pix[dst.PixOffset(r.Min.X, y):]
		for x := r.Min.X; x < r.Max.X; x++ {
			yuvPixel(o[:4:4], int32(yr[x]), int32(cb[x/2]), int32(cr[x/2]))
			o = o[4:]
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
//
// Work goes by 2x2 block, about twice the cost of yuv420ToRGBA.
func yuv444ToRGBA(dst *image.RGBA, main, aux *YUV420, r image.Rectangle, v2 bool) {
	r = r.Intersect(dst.Rect).
		Intersect(image.Rect(0, 0, main.Width, main.Height)).
		Intersect(image.Rect(0, 0, aux.Width, aux.Height))
	if r.Empty() {
		return
	}
	halfW, quarterW := aux.Width/2, aux.Width/4
	for by := r.Min.Y / 2; by*2 < r.Max.Y; by++ {
		for bx := r.Min.X / 2; bx*2 < r.Max.X; bx++ {
			// u[i], v[i] for (2bx, 2by), (2bx+1, 2by), (2bx, 2by+1), (2bx+1, 2by+1).
			var u, v [4]int32
			mu := int32(main.Cb[by*main.CStride+bx])
			mv := int32(main.Cr[by*main.CStride+bx])
			ok := true
			if !v2 {
				ok = bx < (aux.Width+1)/2 && by < (aux.Height+1)/2
				ur := (by>>3)*16 + by&7 // aux Y row of U444 row 2by+1
				vr := ur + 8
				if ok && vr < aux.Height && 2*bx+1 < aux.Width {
					u[1] = int32(aux.Cb[by*aux.CStride+bx])
					v[1] = int32(aux.Cr[by*aux.CStride+bx])
					u[2] = int32(aux.Y[ur*aux.YStride+2*bx])
					u[3] = int32(aux.Y[ur*aux.YStride+2*bx+1])
					v[2] = int32(aux.Y[vr*aux.YStride+2*bx])
					v[3] = int32(aux.Y[vr*aux.YStride+2*bx+1])
				} else {
					ok = false
				}
			} else {
				ok = 2*by+1 < aux.Height && bx < quarterW*2
				if ok {
					y0 := aux.Y[2*by*aux.YStride:]
					y1 := aux.Y[(2*by+1)*aux.YStride:]
					u[1], v[1] = int32(y0[bx]), int32(y0[halfW+bx])
					u[3], v[3] = int32(y1[bx]), int32(y1[halfW+bx])
					plane := aux.Cb // x = 4k: B6, B7
					if bx&1 == 1 {
						plane = aux.Cr // x = 4k+2: B8, B9
					}
					c := plane[by*aux.CStride:]
					u[2], v[2] = int32(c[bx/2]), int32(c[quarterW+bx/2])
				}
			}
			if ok {
				u[0] = unfilterChroma(mu, u[1], u[2], u[3])
				v[0] = unfilterChroma(mv, v[1], v[2], v[3])
			} else {
				// The aux view lacks this block: keep the 4:2:0 chroma.
				u = [4]int32{mu, mu, mu, mu}
				v = [4]int32{mv, mv, mv, mv}
			}
			for i := range 4 {
				x, y := 2*bx+(i&1), 2*by+(i>>1)
				if !(image.Point{x, y}).In(r) {
					continue
				}
				yuvPixel(dst.Pix[dst.PixOffset(x, y):][:4:4], int32(main.Y[y*main.YStride+x]), u[i], v[i])
			}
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
