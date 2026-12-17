// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"image"
	"sync"
	"sync/atomic"
)

// Decoded H.264 pictures of the graphics pipeline and who holds them: a
// surface its last main and auxiliary pictures, the frame's updates for a
// VideoFrameHandler theirs, and the handler what it retains. Each holder
// counts one reference; the last release gives a pixel buffer back to its
// decoder and the planes to the surface's pool.

// PixelBufferOps are the operations on the buffers an H264BufferDecoder
// leaves its pictures in, as CoreVideo's CFRetain, CFRelease and
// CVPixelBufferLockBaseAddress are on macOS. They may be called from any
// goroutine.
type PixelBufferOps interface {
	Retain(handle uintptr)
	Release(handle uintptr)
	// ReadPlanes copies the width x height picture in the buffer into dst
	// as 4:2:0 planes, Y, Cb and Cr, reusing dst's when large enough.
	ReadPlanes(handle uintptr, width, height int, dst *YUV420) error
}

// A PixelBuffer is one reference to a decoded 4:2:0 picture in a buffer of
// its decoder: on macOS a CVPixelBufferRef in NV12 backed by an IOSurface,
// which the GPU reads where it is. Width and Height are the picture's,
// which can exceed the surface's, as decoders pad to whole macroblocks.
type PixelBuffer struct {
	Handle        uintptr
	Width, Height int
	Ops           PixelBufferOps
}

// H264BufferDecoder is an H264Decoder that can leave its pictures in
// buffers of its own rather than copy their planes. The graphics pipeline
// then reads the planes back only when it converts a picture on the CPU.
type H264BufferDecoder interface {
	H264Decoder
	// DecodeBuffer decodes au as Decode does and returns its picture:
	// one reference to its buffer, which the caller owns and releases
	// with Ops.Release. It reports false, with a nil error, when no
	// picture came out.
	DecodeBuffer(au []byte) (PixelBuffer, bool, error)
}

// picture is one decoded picture: a pixel buffer (buf.Handle != 0), whose
// planes yuv holds once read back, or planes in yuv. refs counts its
// holders; the picture does not change while it has any.
type picture struct {
	refs atomic.Int32
	pool *picturePool // nil: not reused
	buf  PixelBuffer
	yuv  YUV420

	mu      sync.Mutex // guards the read-back of buf
	read    bool
	readErr error
}

// retain adds a reference to p and returns it.
func (p *picture) retain() *picture {
	if p.refs.Add(1) <= 1 {
		panic("rdp: a released picture retained")
	}
	return p
}

// release drops a reference to p; the last one releases its buffer and
// gives p back to its pool.
func (p *picture) release() {
	switch n := p.refs.Add(-1); {
	case n > 0:
		return
	case n < 0:
		panic("rdp: a picture released once too often")
	}
	if p.buf.Handle != 0 {
		p.buf.Ops.Release(p.buf.Handle)
		p.buf = PixelBuffer{}
	}
	p.read, p.readErr = false, nil
	if p.pool != nil {
		p.pool.put(p)
	}
}

// planes returns the picture's planes in memory, read back from its pixel
// buffer the first time. Safe on any goroutine while p is referenced.
func (p *picture) planes() (*YUV420, error) {
	if p.buf.Handle == 0 {
		return &p.yuv, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.read {
		p.read = true
		p.readErr = p.buf.Ops.ReadPlanes(p.buf.Handle, p.buf.Width, p.buf.Height, &p.yuv)
	}
	return &p.yuv, p.readErr
}

// picturePool keeps a few unreferenced pictures of a surface, whose planes
// the next decodes reuse. Pictures come back from any goroutine.
type picturePool struct {
	mu   sync.Mutex
	free []*picture
}

// get returns a picture with one reference and no content.
func (pl *picturePool) get() *picture {
	pl.mu.Lock()
	var p *picture
	if n := len(pl.free); n > 0 {
		p, pl.free = pl.free[n-1], pl.free[:n-1]
	}
	pl.mu.Unlock()
	if p == nil {
		p = &picture{pool: pl}
	}
	p.refs.Store(1)
	return p
}

func (pl *picturePool) put(p *picture) {
	pl.mu.Lock()
	if len(pl.free) < 4 {
		pl.free = append(pl.free, p)
	}
	pl.mu.Unlock()
}

// A VideoPicture is a decoded 4:2:0 picture of the graphics pipeline, as a
// VideoFrameHandler gets it: in its decoder's buffer (PixelBuffer), or in
// memory (Planes). Its samples are full-range BT.709 ([MS-RDPEGFX]
// 3.3.8.3.1), and it can be larger than the surface. One passed to the
// handler is valid during the call; Retain keeps it, unchanged, until
// Release.
type VideoPicture struct{ p *picture }

// NewPlanesPicture returns a picture of planes, which it does not copy:
// they must not change while the picture is referenced. The one reference
// is the caller's. For handlers' tests, and decoders of their own.
func NewPlanesPicture(planes *YUV420) VideoPicture {
	p := &picture{yuv: *planes}
	p.refs.Store(1)
	return VideoPicture{p}
}

// NewBufferPicture returns a picture of b, taking over the caller's
// reference to it.
func NewBufferPicture(b PixelBuffer) VideoPicture {
	p := &picture{buf: b}
	p.refs.Store(1)
	return VideoPicture{p}
}

// IsZero tells that v is no picture.
func (v VideoPicture) IsZero() bool { return v.p == nil }

// PixelBuffer returns the buffer the picture is in, the zero PixelBuffer
// when it is in memory. The reference stays the picture's.
func (v VideoPicture) PixelBuffer() PixelBuffer { return v.p.buf }

// Planes returns the picture's planes when it is in memory, nil when it is
// in a pixel buffer: see ReadPlanes. They must not be changed.
func (v VideoPicture) Planes() *YUV420 {
	if v.p.buf.Handle != 0 {
		return nil
	}
	return &v.p.yuv
}

// ReadPlanes returns the picture's planes, read back from its pixel buffer
// the first time, as converting it on the CPU needs.
func (v VideoPicture) ReadPlanes() (*YUV420, error) { return v.p.planes() }

// Retain adds a reference to the picture and returns it.
func (v VideoPicture) Retain() VideoPicture {
	v.p.retain()
	return v
}

// Release drops a reference to the picture.
func (v VideoPicture) Release() { v.p.release() }

func pictureOf(p *picture) VideoPicture {
	if p == nil {
		return VideoPicture{}
	}
	return VideoPicture{p.retain()}
}

// VideoMode is how a VideoUpdate's chroma rects combine its pictures.
type VideoMode uint8

const (
	// VideoAVC420 has no chroma rects: AVC420 ([MS-RDPEGFX] 3.3.8.3.1).
	VideoAVC420 VideoMode = iota
	// VideoAVC444v1 and VideoAVC444v2 combine the main and auxiliary
	// pictures into 4:4:4 as AVC444 ([MS-RDPEGFX] 3.3.8.3.2) and AVC444v2
	// (3.3.8.3.3) pack them.
	VideoAVC444v1
	VideoAVC444v2
)

// A VideoUpdate is what one H.264 surface command draws: its luma rects
// show Main as 4:2:0, then its chroma rects show Main and Aux combined
// into 4:4:4 as Mode says. Rects are in desktop pixels; Aux is zero
// without chroma rects. An AVC444 command with chroma alone gives the last
// main picture again.
type VideoUpdate struct {
	Mode         VideoMode
	Main, Aux    VideoPicture
	Luma, Chroma []image.Rectangle
}

// A VideoImage is the desktop the VideoUpdates handed to a
// VideoFrameHandler add up to after a frame, as the client converts it
// when it goes back to RGBA: Main as 4:2:0 everywhere, then Main and Aux
// combined as Mode says in Chroma, the regions whose last update was
// chroma. It counts references as a VideoPicture does, for itself and its
// pictures.
type VideoImage struct {
	refs      atomic.Int32
	Size      image.Point
	Mode      VideoMode
	Main, Aux VideoPicture
	Chroma    []image.Rectangle
}

// NewVideoImage returns a VideoImage of new references to main and aux,
// with one reference, the caller's.
func NewVideoImage(size image.Point, mode VideoMode, main, aux VideoPicture, chroma []image.Rectangle) *VideoImage {
	m := &VideoImage{Size: size, Mode: mode, Main: main.Retain(), Chroma: chroma}
	if !aux.IsZero() {
		m.Aux = aux.Retain()
	}
	m.refs.Store(1)
	return m
}

// Retain adds a reference to m and returns it.
func (m *VideoImage) Retain() *VideoImage {
	if m.refs.Add(1) <= 1 {
		panic("rdp: a released VideoImage retained")
	}
	return m
}

// Release drops a reference to m; the last releases its pictures.
func (m *VideoImage) Release() {
	switch n := m.refs.Add(-1); {
	case n > 0:
		return
	case n < 0:
		panic("rdp: a VideoImage released once too often")
	}
	m.Main.Release()
	if !m.Aux.IsZero() {
		m.Aux.Release()
	}
}

// Updates returns the update that draws all of m, valid while m is
// referenced: for a handler that shows something else since, and starts
// over.
func (m *VideoImage) Updates() []VideoUpdate {
	return []VideoUpdate{{Mode: m.Mode, Main: m.Main, Aux: m.Aux,
		Luma: []image.Rectangle{{Max: m.Size}}, Chroma: m.Chroma}}
}

// RGBA converts m on the CPU into dst, or into a new image unless dst is
// of m's size, and returns it; it reads the pictures' planes back from
// their pixel buffers. Safe on any goroutine while m is referenced.
func (m *VideoImage) RGBA(dst *image.RGBA) (*image.RGBA, error) {
	if dst == nil || dst.Rect != (image.Rectangle{Max: m.Size}) {
		dst = image.NewRGBA(image.Rectangle{Max: m.Size})
	}
	return dst, m.draw(dst)
}

// draw converts m into dst.
func (m *VideoImage) draw(dst *image.RGBA) error {
	return drawVideo(dst, m.Mode, m.Main.p, m.Aux.p, []image.Rectangle{{Max: m.Size}}, m.Chroma)
}

// drawVideo converts luma rects of main as 4:2:0 into dst, then chroma
// rects of main and aux combined into 4:4:4, all cropped to dst and the
// pictures.
func drawVideo(dst *image.RGBA, mode VideoMode, main, aux *picture, luma, chroma []image.Rectangle) error {
	if main == nil {
		return errNoPicture
	}
	mp, err := main.planes()
	if err != nil {
		return err
	}
	for _, r := range luma {
		yuv420ToRGBA(dst, mp, r)
	}
	if len(chroma) == 0 {
		return nil
	}
	if aux == nil || mode == VideoAVC420 {
		return errNoPicture
	}
	ap, err := aux.planes()
	if err != nil {
		return err
	}
	for _, r := range chroma {
		yuv444ToRGBA(dst, mp, ap, r, mode == VideoAVC444v2)
	}
	return nil
}
