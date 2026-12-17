// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"image"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/rdp"
)

// VideoFrame is rdp.VideoFrameHandler, on Run's goroutine. It copies the
// picture into the back one of two buffers (1.5 bytes a pixel, where the
// RGBA path converts and copies 4), which the UI shows with
// Bitmap.UpdateYUV: the GPU converts it as it samples it. The free token
// orders the buffers as it does the RGBA images: one is written only once
// the UI has shown the other, so the planes the bitmap holds never change.
func (s *Session) VideoFrame(pic *rdp.YUV420, size image.Point) bool {
	if s.OnFrame != nil {
		return false // headless: OnFrame reads the framebuffer
	}
	s.n.updates.Add(1)
	if rc := s.rdpClient.Load(); rc != nil {
		s.n.bytes.Store(rc.BytesReceived())
		s.n.decodeNs.Store(rc.DecodeNs())
	}
	select {
	case <-s.free:
	case <-s.done:
		return true
	}
	buf := &s.yuv[s.yuvBack]
	s.yuvBack ^= 1
	copyYUV420(buf, pic, size)
	// The RGBA images miss this picture; the client reports the whole
	// desktop again before it goes back to them.
	full := image.Rectangle{Max: size}
	for i := range s.pending {
		s.pending[i] = append(s.pending[i][:0], full)
	}
	s.dirty, s.resized = s.dirty[:0], false
	s.cover.on = false // the picture covers the desktop
	s.post(func() {
		s.presentYUV(buf)
		s.free <- struct{}{}
	})
	return true
}

// copyYUV420 copies the size part of src into dst's planes, tightly packed,
// reusing them when large enough.
func copyYUV420(dst, src *rdp.YUV420, size image.Point) {
	w, h := min(size.X, src.Width), min(size.Y, src.Height)
	cw, ch := (w+1)/2, (h+1)/2
	dst.Width, dst.Height, dst.YStride, dst.CStride = w, h, w, cw
	dst.Y = grow(dst.Y, w*h)
	dst.Cb = grow(dst.Cb, cw*ch)
	dst.Cr = grow(dst.Cr, cw*ch)
	for y := range h {
		copy(dst.Y[y*w:][:w], src.Y[y*src.YStride:])
	}
	for y := range ch {
		copy(dst.Cb[y*cw:][:cw], src.Cb[y*src.CStride:])
		copy(dst.Cr[y*cw:][:cw], src.Cr[y*src.CStride:])
	}
}

func grow(b []byte, n int) []byte {
	if cap(b) < n {
		return make([]byte, n)
	}
	return b[:n]
}

// presentYUV shows pic, a picture VideoFrame copied, on the UI thread. A
// rotated display converts it to RGBA, as rotating needs pixels.
func (s *Session) presentYUV(pic *rdp.YUV420) {
	if s.rotation.Load() != 0 {
		r := image.Rect(0, 0, pic.Width, pic.Height)
		if s.yuvRGBA == nil || s.yuvRGBA.Rect != r {
			s.yuvRGBA = image.NewRGBA(r)
		}
		pic.ToRGBA(s.yuvRGBA)
		s.present(s.yuvRGBA)
		return
	}
	if s.Screen == nil {
		s.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	}
	// [MS-RDPEGFX] 3.3.8.3.1: AVC samples are full-range BT.709.
	s.Screen.UpdateYUV(&ui.YUVImage{
		Format: ui.I420, Width: pic.Width, Height: pic.Height,
		Planes:  [3][]byte{pic.Y, pic.Cb, pic.Cr},
		Strides: [3]int{pic.YStride, pic.CStride, pic.CStride},
		Matrix:  ui.BT709, FullRange: true,
	})
	s.lastSrc, s.lastYUV = nil, pic
	s.Shown, s.w, s.h = nil, pic.Width, pic.Height
	s.Presented++
}

// Snapshot returns the picture Screen shows as RGBA: Shown, or a
// conversion of the YUV picture shown in its place; UI thread.
func (s *Session) Snapshot() *image.RGBA {
	if s.Shown == nil && s.lastYUV != nil {
		img := image.NewRGBA(image.Rect(0, 0, s.lastYUV.Width, s.lastYUV.Height))
		s.lastYUV.ToRGBA(img)
		return img
	}
	return s.Shown
}
