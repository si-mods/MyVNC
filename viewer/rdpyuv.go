// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"image"
	"runtime"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rdp"
)

// VideoFrame is rdp.VideoFrameHandler, on the client's graphics goroutine,
// never at the same time as Resize, Updated or UpdateDone. It retains the
// frame's pictures as the decoder left them, on macOS VideoToolbox's pixel
// buffers, and has the UI draw them with Bitmap.UpdateVideo (on macOS Metal
// and Windows D3D11 GPU shaders) or UpdateYUV for unpadded full-frame AVC420
// on Linux: the GPU converts them, and keeps the desktop they add up to,
// without the CPU touching a pixel. The videoFree tokens pipeline up to two
// frames in flight without stalling FrameAcknowledge on every UI tick (falling
// back to free when nil).
func (s *Session) VideoFrame(updates []rdp.VideoUpdate, img *rdp.VideoImage) bool {
	if s.OnFrame != nil {
		return false // headless: OnFrame reads the framebuffer
	}
	s.n.updates.Add(1)
	if rc := s.rdpClient.Load(); rc != nil {
		s.n.bytes.Store(rc.BytesReceived())
		s.n.decodeNs.Store(rc.DecodeNs())
	}
	freeCh := s.videoFree
	if freeCh == nil {
		freeCh = s.free
	}
	select {
	case <-freeCh:
	case <-s.done:
		return true
	}
	// The UI holds the token, and with it videoUps[slot], until it drew them.
	slot := s.videoSlot
	s.videoSlot ^= 1
	ups := s.videoUps[slot][:0]
	for _, u := range updates {
		u.Main = u.Main.Retain()
		if !u.Aux.IsZero() {
			u.Aux = u.Aux.Retain()
		}
		ups = append(ups, u)
	}
	s.videoUps[slot] = ups
	img = img.Retain()
	// The RGBA images miss this frame; the client reports the whole
	// desktop again before it goes back to them.
	full := image.Rectangle{Max: img.Size}
	for i := range s.pending {
		s.pending[i] = append(s.pending[i][:0], full)
	}
	s.dirty, s.resized = s.dirty[:0], false
	s.cover.on = false // the video covers the desktop
	s.framePoster()(func() {
		prevW, prevH, prevMedia, prevDec := s.w, s.h, s.Media, s.MediaDecoder
		s.presentVideo(ups, img)
		releaseUpdates(ups)
		s.notifyUIStateChange(prevW, prevH, prevMedia, prevDec)
		freeCh <- struct{}{}
	})
	return true
}

// releaseUpdates drops the references VideoFrame took to the pictures of
// ups.
func releaseUpdates(ups []rdp.VideoUpdate) {
	for i, u := range ups {
		u.Main.Release()
		if !u.Aux.IsZero() {
			u.Aux.Release()
		}
		ups[i] = rdp.VideoUpdate{}
	}
}

// presentVideo draws a frame of H.264, ups over what Screen shows of the
// stream, or all of img where Screen shows something else; UI thread. It
// keeps img, a reference the caller gave it, for Snapshot and rotation. A
// rotated display shows img converted to RGBA, as rotating needs pixels.
func (s *Session) presentVideo(ups []rdp.VideoUpdate, img *rdp.VideoImage) {
	if s.videoGone {
		img.Release() // the session ended (ReleaseVideo)
		return
	}
	if s.rotation.Load() != 0 {
		if rgba, err := img.RGBA(s.videoRGBA); err == nil {
			s.videoRGBA = rgba
			s.present(rgba)
			s.lastSrc = nil
			s.keepVideo(img)
		} else {
			img.Release()
		}
		return
	}
	size := img.Size
	if s.Screen == nil {
		s.Screen = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	}
	if !s.videoOn || s.w != size.X || s.h != size.Y {
		ups = img.Updates() // the bitmap starts over
	}
	yuvShown := false
	updated := false
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" && len(ups) == 1 && ups[0].Mode == rdp.VideoAVC420 && len(ups[0].Chroma) == 0 && len(ups[0].Luma) == 1 && ups[0].Luma[0] == (image.Rectangle{Max: size}) {
		if y, err := ups[0].Main.ReadPlanes(); err == nil && y.Width == size.X && y.Height == size.Y {
			s.Screen.UpdateYUV(&ui.YUVImage{
				Format:    ui.I420,
				Width:     y.Width,
				Height:    y.Height,
				Planes:    [3][]byte{y.Y, y.Cb, y.Cr},
				Strides:   [3]int{y.YStride, y.CStride, y.CStride},
				Matrix:    ui.BT709,
				FullRange: true,
			})
			yuvShown = true
			updated = true
		}
	}
	if !yuvShown {
		for _, u := range ups {
			if s.drawVideo(u, size) {
				updated = true
			}
		}
	}
	if !updated {
		img.Release()
		return
	}
	s.keepVideo(img)
	s.keepMediaBuf(mf.PixelBuffer{})
	s.lastSrc, s.videoOn, s.fbShown = nil, !yuvShown, false
	s.lastMediaNV12 = nil
	s.lastMediaAYUV = nil
	s.lastMediaShared = mf.SharedFrame{}
	s.Shown, s.w, s.h = nil, size.X, size.Y
	s.Presented++
}

// drawVideo draws one update into Screen: its luma rects as 4:2:0, then
// its chroma rects in 4:4:4. [MS-RDPEGFX] 3.3.8.3.1: the samples are
// full-range BT.709. It reports whether Screen was updated.
func (s *Session) drawVideo(u rdp.VideoUpdate, size image.Point) bool {
	main, ok := videoPicture(u.Main)
	if !ok {
		return false
	}
	updated := false
	f := ui.VideoUpdate{Mode: ui.VideoYUV420, Width: size.X, Height: size.Y, Main: main, Matrix: ui.BT709, FullRange: true}
	if len(u.Luma) > 0 {
		f.Rects = u.Luma
		s.Screen.UpdateVideo(&f)
		updated = true
	}
	if len(u.Chroma) == 0 || u.Aux.IsZero() || u.Mode == rdp.VideoAVC420 {
		return updated
	}
	if f.Aux, ok = videoPicture(u.Aux); !ok {
		return updated
	}
	f.Mode, f.Rects = ui.VideoAVC444v1, u.Chroma
	if u.Mode == rdp.VideoAVC444v2 {
		f.Mode = ui.VideoAVC444v2
	}
	s.Screen.UpdateVideo(&f)
	return true
}

// videoPicture returns p for Bitmap.UpdateVideo: its pixel buffer on
// macOS, else its planes, read back from a pixel buffer elsewhere; false
// when they cannot be read.
func videoPicture(p rdp.VideoPicture) (ui.VideoPicture, bool) {
	if b := p.PixelBuffer(); b.Handle != 0 && runtime.GOOS == "darwin" {
		return ui.VideoPicture{PixelBuffer: b.Handle, Width: b.Width, Height: b.Height}, true
	}
	y, err := p.ReadPlanes()
	if err != nil {
		return ui.VideoPicture{}, false
	}
	return ui.VideoPicture{Planes: &ui.YUVImage{
		Format: ui.I420, Width: y.Width, Height: y.Height,
		Planes:  [3][]byte{y.Y, y.Cb, y.Cr},
		Strides: [3]int{y.YStride, y.CStride, y.CStride},
	}}, true
}

// keepVideo makes img, whose reference it takes, the H.264 desktop shown
// last; UI thread.
func (s *Session) keepVideo(img *rdp.VideoImage) {
	if s.lastVideo != nil {
		s.lastVideo.Release()
	}
	s.lastVideo = img
}

// ReleaseVideo lets go of the H.264 and media pixel buffer pictures the
// session keeps to show and snapshot its desktop, once the session ended;
// UI thread.
func (s *Session) ReleaseVideo() {
	s.videoGone = true
	s.keepVideo(nil)
	s.keepMediaBuf(mf.PixelBuffer{})
	s.lastMediaShared = mf.SharedFrame{}
}

// Snapshot returns the picture Screen shows as RGBA: Shown, or the
// client's conversion of the H.264 / NV12 / pixel buffer frame that the GPU
// keeps in its place, as the bitmap has no copy on the CPU; UI thread.
func (s *Session) Snapshot() *image.RGBA {
	if s.Shown == nil {
		if s.lastVideo != nil {
			img, err := s.lastVideo.RGBA(nil)
			if err != nil {
				return nil
			}
			return img
		}
		if s.lastMediaNV12 != nil {
			return s.lastMediaNV12.ToRGBA(nil)
		}
		if s.lastMediaAYUV != nil {
			return s.lastMediaAYUV.ToRGBA(nil)
		}
		if s.lastMediaBuf.Ref != 0 {
			return pixelBufferToRGBA(s.lastMediaBuf)
		}
	}
	return s.Shown
}

// pixelBufferToRGBA reads the 4:2:0 planes from buf and converts them to RGBA
// honoring buf's BT709 and FullRange flags for Snapshot or rotation fallback.
func pixelBufferToRGBA(buf mf.PixelBuffer) *image.RGBA {
	if buf.Ref == 0 {
		return nil
	}
	var y mf.YUV420
	if err := readPixelBuffer(buf, &y); err != nil {
		return nil
	}
	if y.Width <= 0 || y.Height <= 0 {
		return nil
	}
	cw, ch := (y.Width+1)/2, (y.Height+1)/2
	if y.CStride < cw || len(y.Cb) < (ch-1)*y.CStride+cw || len(y.Cr) < (ch-1)*y.CStride+cw {
		return nil
	}
	uv := make([]byte, 2*cw*ch)
	for row := range ch {
		cb := y.Cb[row*y.CStride : row*y.CStride+cw]
		cr := y.Cr[row*y.CStride : row*y.CStride+cw]
		dst := uv[row*2*cw : (row+1)*2*cw]
		for col := range cw {
			dst[2*col], dst[2*col+1] = cb[col], cr[col]
		}
	}
	return (&mf.NV12{
		Width:     y.Width,
		Height:    y.Height,
		YStride:   y.YStride,
		UVStride:  2 * cw,
		Y:         y.Y,
		UV:        uv,
		BT709:     buf.BT709,
		FullRange: buf.FullRange,
	}).ToRGBA(nil)
}
