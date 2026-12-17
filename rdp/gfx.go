// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"image"
	"slices"
	"sync/atomic"
	"time"
)

// Graphics Pipeline Extension ([MS-RDPEGFX]) client.

const graphicsChannelName = "Microsoft::Windows::RDS::Graphics"

// RDPGFX_CMDID_* ([MS-RDPEGFX] 2.2.1.5).
const (
	gfxCmdWireToSurface1        uint16 = 0x0001
	gfxCmdWireToSurface2        uint16 = 0x0002
	gfxCmdDeleteEncodingContext uint16 = 0x0003
	gfxCmdSolidFill             uint16 = 0x0004
	gfxCmdSurfaceToSurface      uint16 = 0x0005
	gfxCmdSurfaceToCache        uint16 = 0x0006
	gfxCmdCacheToSurface        uint16 = 0x0007
	gfxCmdEvictCacheEntry       uint16 = 0x0008
	gfxCmdCreateSurface         uint16 = 0x0009
	gfxCmdDeleteSurface         uint16 = 0x000A
	gfxCmdStartFrame            uint16 = 0x000B
	gfxCmdEndFrame              uint16 = 0x000C
	gfxCmdFrameAcknowledge      uint16 = 0x000D
	gfxCmdResetGraphics         uint16 = 0x000E
	gfxCmdMapSurfaceToOutput    uint16 = 0x000F
	gfxCmdCacheImportReply      uint16 = 0x0011
	gfxCmdCapsAdvertise         uint16 = 0x0012
	gfxCmdCapsConfirm           uint16 = 0x0013
	gfxCmdMapSurfaceToWindow    uint16 = 0x0015
	gfxCmdMapSurfaceToScaledOut uint16 = 0x0017
	gfxCmdMapSurfaceToScaledWin uint16 = 0x0018
)

// RDPGFX_CAPVERSION_* ([MS-RDPEGFX] 2.2.1.6).
const (
	gfxCapVersion8   uint32 = 0x00080004
	gfxCapVersion81  uint32 = 0x00080105
	gfxCapVersion10  uint32 = 0x000A0002
	gfxCapVersion101 uint32 = 0x000A0100
	gfxCapVersion102 uint32 = 0x000A0200
	gfxCapVersion103 uint32 = 0x000A0301
	gfxCapVersion104 uint32 = 0x000A0400
	gfxCapVersion105 uint32 = 0x000A0502
	gfxCapVersion106 uint32 = 0x000A0600
	gfxCapVersion107 uint32 = 0x000A0701

	gfxCapsFlagAVC420Enabled uint32 = 0x00000010
)

// RDPGFX_CODECID_* ([MS-RDPEGFX] 2.2.1.1).
const (
	// CAVIDEO (0x0003) and Alpha (0x000C) are not decoded yet; they count as
	// skipped. ClearCodec is in codec_clear.go, RemoteFX Progressive in
	// codec_progressive.go.
	gfxCodecUncompressed uint16 = 0x0000
	gfxCodecPlanar       uint16 = 0x000A
	gfxCodecAVC420       uint16 = 0x000B
	gfxCodecAVC444       uint16 = 0x000E
	gfxCodecAVC444v2     uint16 = 0x000F
)

const (
	gfxPixelFormatARGB uint8 = 0x21 // XRGB_8888 (0x20) surfaces are kept opaque

	// Slot count and byte budget of the 100 MB bitmap cache ([MS-RDPEGFX] 3.3.1.4).
	gfxMaxCacheSlots = 25600
	gfxMaxCacheBytes = 100 << 20

	gfxMaxSurfaceSide = 8192
	gfxMaxOutputSide  = 8192
)

// gfxDecompressor unwraps RDP_SEGMENTED_DATA ([MS-RDPEGFX] 2.2.5.1) into the
// RDPGFX PDU stream it carries.
type gfxDecompressor interface {
	Decompress(segmented []byte) ([]byte, error)
}

// newGFXDecompressor creates the per-channel bulk decompressor. When nil, the
// client refuses the graphics channel and keeps the legacy bitmap path.
var newGFXDecompressor = func() gfxDecompressor { return newZGFX() }

type gfxSurface struct {
	width, height int
	format        uint8
	pix           []byte // top-down RGBA, stride width*4
	mapped        bool
	origin        image.Point
	scaledTo      image.Point // target size of a scaled output mapping; zero when unscaled
	dirty         []image.Rectangle
	prog          *progSurface // RemoteFX Progressive tiles; nil until the first update

	// For H.264 pictures shown without RGBA (VideoFrameHandler): video
	// marks the gfxVideoBlock-sided blocks whose pixels came last from an
	// AVC420 picture, and mixed counts the others. lagging says pix lacks
	// the surface's last AVC420 picture, which only the handler showed;
	// gfxSyncVideo converts it before anything uses pix. newPicture says
	// the current frame decoded that picture.
	video      []bool
	mixed      int
	lagging    bool
	newPicture bool
}

// gfxVideoBlock is the side of the blocks a surface tracks the origin of its
// pixels in: a block counts as video only once one AVC420 rect covers it.
const gfxVideoBlock = 16

func newGFXSurface(w, h int, format uint8) *gfxSurface {
	n := ((w + gfxVideoBlock - 1) / gfxVideoBlock) * ((h + gfxVideoBlock - 1) / gfxVideoBlock)
	return &gfxSurface{
		width:  w,
		height: h,
		format: format,
		pix:    make([]byte, w*h*4),
		video:  make([]bool, n),
		mixed:  n,
	}
}

func (s *gfxSurface) bounds() image.Rectangle { return image.Rect(0, 0, s.width, s.height) }

// setVideo marks the blocks r touches as not video (on false), or the blocks
// r covers whole as video (on true).
func (s *gfxSurface) setVideo(r image.Rectangle, on bool) {
	r = r.Intersect(s.bounds())
	if r.Empty() {
		return
	}
	cols := (s.width + gfxVideoBlock - 1) / gfxVideoBlock
	for by := r.Min.Y / gfxVideoBlock; by*gfxVideoBlock < r.Max.Y; by++ {
		for bx := r.Min.X / gfxVideoBlock; bx*gfxVideoBlock < r.Max.X; bx++ {
			i := by*cols + bx
			if s.video[i] == on {
				continue
			}
			if on {
				b := image.Rect(bx*gfxVideoBlock, by*gfxVideoBlock, (bx+1)*gfxVideoBlock, (by+1)*gfxVideoBlock)
				if !b.Intersect(s.bounds()).In(r) {
					continue
				}
				s.mixed--
			} else {
				s.mixed++
			}
			s.video[i] = on
		}
	}
}

// markDirty records a change of pix in r; what wrote it is not an AVC420
// picture, unless the caller marks r as video again after.
func (s *gfxSurface) markDirty(r image.Rectangle) {
	if r.Empty() {
		return
	}
	s.setVideo(r, false)
	if len(s.dirty) >= 64 {
		// Bound per-frame bookkeeping: fold the list into one covering rect.
		u := r
		for _, d := range s.dirty {
			u = u.Union(d)
		}
		s.dirty = append(s.dirty[:0], u)
		return
	}
	s.dirty = append(s.dirty, r)
}

type gfxCacheEntry struct {
	width, height int
	pix           []byte
}

// gfxPipeline holds the client state of one graphics channel instance.
type gfxPipeline struct {
	decomp        gfxDecompressor
	video         gfxVideoDecoder
	capsVersion   uint32
	capsFlags     uint32
	surfaces      map[uint16]*gfxSurface
	cache         map[uint16]*gfxCacheEntry
	cacheBytes    int
	framesDecoded uint32
	clearCodec    *clearCodec // created on the first ClearCodec update
	progressive   *progCodec  // created on the first RemoteFX Progressive update
	videoRefused  bool        // the handler's VideoFrame returned false
}

func newGFXPipeline() *gfxPipeline {
	g := &gfxPipeline{
		surfaces: map[uint16]*gfxSurface{},
		cache:    map[uint16]*gfxCacheEntry{},
	}
	if newGFXDecompressor != nil {
		g.decomp = newGFXDecompressor()
	}
	if newGFXVideoDecoder != nil {
		g.video = newGFXVideoDecoder()
	}
	return g
}

func (g *gfxPipeline) deleteSurface(id uint16) {
	if _, ok := g.surfaces[id]; !ok {
		return
	}
	delete(g.surfaces, id)
	if g.progressive != nil {
		g.progressive.dropSurface(id)
	}
	if g.video != nil {
		g.video.DeleteSurface(id)
	}
}

// GFXStats counts graphics pipeline activity. Version is the RDPGFX capability
// version the server confirmed, or zero while the pipeline is not in use.
type GFXStats struct {
	Version      uint32
	Frames       int64
	Uncompressed int64
	Planar       int64
	AVC420       int64
	AVC444       int64
	Progressive  int64 // RemoteFX Progressive updates decoded
	Skipped      int64 // surface updates not shown: unsupported codec or no video decoder
	// DecodeErrors counts AVC updates the video decoder failed on; they are
	// skipped, and their areas stay stale until the server's next keyframe.
	DecodeErrors int64
}

type gfxCounters struct {
	version      atomic.Uint32
	frames       atomic.Int64
	uncompressed atomic.Int64
	planar       atomic.Int64
	avc420       atomic.Int64
	avc444       atomic.Int64
	progressive  atomic.Int64
	skipped      atomic.Int64
	decodeErrors atomic.Int64
}

// GFXStats returns graphics pipeline counters; safe to call from any goroutine.
func (c *Client) GFXStats() GFXStats {
	n := &c.gfxStats
	return GFXStats{
		Version:      n.version.Load(),
		Frames:       n.frames.Load(),
		Uncompressed: n.uncompressed.Load(),
		Planar:       n.planar.Load(),
		AVC420:       n.avc420.Load(),
		AVC444:       n.avc444.Load(),
		Progressive:  n.progressive.Load(),
		Skipped:      n.skipped.Load(),
		DecodeErrors: n.decodeErrors.Load(),
	}
}

func (c *Client) resetGFX() {
	c.releaseGFX()
	c.gfx = newGFXPipeline()
	c.gfxStats.version.Store(0)
}

// releaseGFX frees the video decoders of the pipeline's surfaces.
func (c *Client) releaseGFX() {
	if c.gfx != nil && c.gfx.video != nil {
		for id := range c.gfx.surfaces {
			c.gfx.video.DeleteSurface(id)
		}
	}
}

// gfxDecodeFailed skips an AVC update the video decoder failed on. The
// session goes on: [MS-RDPEGFX] has no message that asks for a keyframe, so
// the area stays stale until the server sends the next one. The log thins
// out as failures repeat (the 1st, 2nd, 4th, 8th, ...).
func (c *Client) gfxDecodeFailed(err error, surface uint16) {
	n := c.gfxStats.decodeErrors.Add(1)
	if c.log != nil && n&(n-1) == 0 {
		c.log.Warn("rdp gfx: H.264 decode failed; update skipped", "surface", surface, "failures", n, "err", err)
	}
}

func (c *Client) gfxSkip(what string, args ...any) {
	c.gfxStats.skipped.Add(1)
	if c.log != nil {
		c.log.Debug("rdp gfx: skipped "+what, args...)
	}
}

// gfxCapsAdvertisePDU builds RDPGFX_CAPS_ADVERTISE_PDU ([MS-RDPEGFX] 2.2.2.18)
// offering versions 10.7 down to 8.0 with AVC allowed and the full-size cache.
func gfxCapsAdvertisePDU() []byte {
	type capSet struct {
		version uint32
		data    []byte
	}
	flags := func(v uint32) []byte {
		w := newWireWriter(4)
		w.u32le(v)
		return w.data
	}
	sets := []capSet{
		{gfxCapVersion107, flags(0)},
		{gfxCapVersion106, flags(0)},
		{gfxCapVersion105, flags(0)},
		{gfxCapVersion104, flags(0)},
		{gfxCapVersion103, flags(0)},
		{gfxCapVersion102, flags(0)},
		{gfxCapVersion101, make([]byte, 16)},
		{gfxCapVersion10, flags(0)},
		{gfxCapVersion81, flags(gfxCapsFlagAVC420Enabled)},
		{gfxCapVersion8, flags(0)},
	}
	body := newWireWriter(2 + len(sets)*16)
	body.u16le(uint16(len(sets)))
	for _, s := range sets {
		body.u32le(s.version)
		body.u32le(uint32(len(s.data)))
		body.bytes(s.data)
	}
	return gfxPDU(gfxCmdCapsAdvertise, body.data)
}

// gfxPDU wraps body in an RDPGFX_HEADER ([MS-RDPEGFX] 2.2.1.5).
func gfxPDU(cmd uint16, body []byte) []byte {
	w := newWireWriter(8 + len(body))
	w.u16le(cmd)
	w.u16le(0)
	w.u32le(uint32(8 + len(body)))
	w.bytes(body)
	return w.data
}

func gfxFrameAcknowledgePDU(frameID, totalDecoded uint32) []byte {
	w := newWireWriter(12)
	w.u32le(0) // QUEUE_DEPTH_UNAVAILABLE: never asks the server to suspend acks
	w.u32le(frameID)
	w.u32le(totalDecoded)
	return gfxPDU(gfxCmdFrameAcknowledge, w.data)
}

// handleGFXMessage processes one complete graphics channel message (an
// RDP_SEGMENTED_DATA structure) and returns the RDPGFX PDUs to send back.
func (c *Client) handleGFXMessage(msg []byte) ([][]byte, error) {
	if c.gfx == nil {
		c.resetGFX()
	}
	if c.gfx.decomp == nil {
		return nil, errUnsupported("graphics pipeline bulk decompression")
	}
	stream, err := c.gfx.decomp.Decompress(msg)
	if err != nil {
		return nil, err
	}
	var out [][]byte
	r := newWireReader(stream)
	for !r.isAtEnd() {
		cmd, err := r.u16le("gfx cmdId")
		if err != nil {
			return out, err
		}
		if _, err := r.u16le("gfx flags"); err != nil {
			return out, err
		}
		pduLen, err := r.u32le("gfx pduLength")
		if err != nil {
			return out, err
		}
		if pduLen < 8 {
			return out, errMalformed("gfx pduLength below header size")
		}
		body, err := r.sub(int(pduLen-8), "gfx PDU body")
		if err != nil {
			return out, err
		}
		reply, err := c.handleGFXPDU(cmd, &body)
		if err != nil {
			return out, err
		}
		if reply != nil {
			out = append(out, reply)
		}
	}
	return out, nil
}

func (c *Client) handleGFXPDU(cmd uint16, r *wireReader) ([]byte, error) {
	g := c.gfx
	switch cmd {
	case gfxCmdCapsConfirm:
		version, err := r.u32le("gfx caps version")
		if err != nil {
			return nil, err
		}
		n, err := r.u32le("gfx capsDataLength")
		if err != nil {
			return nil, err
		}
		data, err := r.bytes(int(n), "gfx capsData")
		if err != nil {
			return nil, err
		}
		g.capsVersion = version
		fr := newWireReader(data)
		g.capsFlags, _ = fr.u32le("gfx caps flags") // 10.1 carries no flags
		c.gfxStats.version.Store(version)
		if c.log != nil {
			c.log.Debug("rdp gfx: caps confirmed", "version", version, "flags", g.capsFlags)
		}

	case gfxCmdResetGraphics:
		return nil, c.gfxResetGraphics(r)

	case gfxCmdCreateSurface:
		id, err := r.u16le("gfx surfaceId")
		if err != nil {
			return nil, err
		}
		w, err := r.u16le("gfx surface width")
		if err != nil {
			return nil, err
		}
		h, err := r.u16le("gfx surface height")
		if err != nil {
			return nil, err
		}
		format, err := r.u8("gfx surface pixelFormat")
		if err != nil {
			return nil, err
		}
		if w > gfxMaxSurfaceSide || h > gfxMaxSurfaceSide {
			return nil, errUnsupported("graphics surface larger than 8192x8192")
		}
		g.deleteSurface(id)
		g.surfaces[id] = newGFXSurface(int(w), int(h), format)

	case gfxCmdDeleteSurface:
		id, err := r.u16le("gfx surfaceId")
		if err != nil {
			return nil, err
		}
		g.deleteSurface(id)

	case gfxCmdMapSurfaceToOutput, gfxCmdMapSurfaceToScaledOut:
		id, err := r.u16le("gfx surfaceId")
		if err != nil {
			return nil, err
		}
		if err := r.skip(2, "gfx map reserved"); err != nil {
			return nil, err
		}
		x, err := r.u32le("gfx outputOriginX")
		if err != nil {
			return nil, err
		}
		y, err := r.u32le("gfx outputOriginY")
		if err != nil {
			return nil, err
		}
		var target image.Point
		if cmd == gfxCmdMapSurfaceToScaledOut {
			tw, err := r.u32le("gfx targetWidth")
			if err != nil {
				return nil, err
			}
			th, err := r.u32le("gfx targetHeight")
			if err != nil {
				return nil, err
			}
			if tw > gfxMaxOutputSide || th > gfxMaxOutputSide {
				return nil, errMalformed("gfx scaled output target too large")
			}
			target = image.Pt(int(tw), int(th))
		}
		if x > gfxMaxOutputSide || y > gfxMaxOutputSide {
			return nil, errMalformed("gfx output origin out of range")
		}
		s := c.gfxSurface(id, "output mapping")
		if s == nil {
			return nil, nil
		}
		s.mapped = true
		s.origin = image.Pt(int(x), int(y))
		s.scaledTo = target
		if target == s.bounds().Size() {
			s.scaledTo = image.Point{}
		}
		s.dirty = append(s.dirty[:0], s.bounds())

	case gfxCmdMapSurfaceToWindow, gfxCmdMapSurfaceToScaledWin:
		// RAIL window mappings only occur in RemoteApp sessions, which this
		// client never requests; the surface is not shown on the desktop.
		id, err := r.u16le("gfx surfaceId")
		if err != nil {
			return nil, err
		}
		if s, ok := g.surfaces[id]; ok {
			s.mapped = false
			s.dirty = s.dirty[:0]
		}
		c.gfxSkip("surface-to-window mapping", "surface", id)

	case gfxCmdStartFrame:
		if err := r.skip(8, "gfx StartFrame"); err != nil {
			return nil, err
		}

	case gfxCmdEndFrame:
		frameID, err := r.u32le("gfx EndFrame frameId")
		if err != nil {
			return nil, err
		}
		c.gfxPresent()
		g.framesDecoded++
		c.gfxStats.frames.Add(1)
		return gfxFrameAcknowledgePDU(frameID, g.framesDecoded), nil

	case gfxCmdSolidFill:
		return nil, c.gfxSolidFill(r)
	case gfxCmdSurfaceToSurface:
		return nil, c.gfxSurfaceToSurface(r)
	case gfxCmdSurfaceToCache:
		return nil, c.gfxSurfaceToCache(r)
	case gfxCmdCacheToSurface:
		return nil, c.gfxCacheToSurface(r)

	case gfxCmdEvictCacheEntry:
		slot, err := r.u16le("gfx cacheSlot")
		if err != nil {
			return nil, err
		}
		if e, ok := g.cache[slot]; ok {
			g.cacheBytes -= len(e.pix)
			delete(g.cache, slot)
		}

	case gfxCmdCacheImportReply:
		n, err := r.u16le("gfx importedEntriesCount")
		if err != nil {
			return nil, err
		}
		// No RDPGFX_CACHE_IMPORT_OFFER_PDU is ever sent, so there is nothing to import.
		if err := r.skip(int(n)*2, "gfx import cacheSlots"); err != nil {
			return nil, err
		}

	case gfxCmdWireToSurface1:
		return nil, c.gfxWireToSurface1(r)

	case gfxCmdWireToSurface2:
		return nil, c.gfxWireToSurface2(r)

	case gfxCmdDeleteEncodingContext:
		if err := r.skip(2, "gfx surfaceId"); err != nil {
			return nil, err
		}
		ctx, err := r.u32le("gfx codecContextId")
		if err != nil {
			return nil, err
		}
		g.deleteEncodingContext(ctx)
	}
	return nil, nil
}

func (c *Client) gfxResetGraphics(r *wireReader) error {
	w, err := r.u32le("gfx reset width")
	if err != nil {
		return err
	}
	h, err := r.u32le("gfx reset height")
	if err != nil {
		return err
	}
	monitors, err := r.u32le("gfx reset monitorCount")
	if err != nil {
		return err
	}
	if monitors > 16 {
		return errMalformed("gfx reset monitorCount above 16")
	}
	if err := r.skip(int(monitors)*20, "gfx reset monitorDefArray"); err != nil {
		return err
	}
	if w == 0 || h == 0 || w > gfxMaxOutputSide || h > gfxMaxOutputSide {
		return errUnsupported("graphics output size outside 1..8192")
	}
	g := c.gfx
	for id := range g.surfaces {
		g.deleteSurface(id)
	}
	clear(g.cache)
	g.cacheBytes = 0
	g.clearCodec = nil
	g.progressive = nil
	if c.fb == nil || c.fb.Rect.Dx() != int(w) || c.fb.Rect.Dy() != int(h) {
		c.fb = image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
		if c.handler != nil {
			c.handler.Resize(int(w), int(h))
		}
	}
	return nil
}

func readGFXRect(r *wireReader, what string) (image.Rectangle, error) {
	var v [4]uint16
	for i := range v {
		x, err := r.u16le(what)
		if err != nil {
			return image.Rectangle{}, err
		}
		v[i] = x
	}
	if v[0] > v[2] || v[1] > v[3] {
		return image.Rectangle{}, errMalformed(what + " is inverted")
	}
	return image.Rect(int(v[0]), int(v[1]), int(v[2]), int(v[3])), nil
}

func readGFXPoints(r *wireReader, what string) ([]image.Point, error) {
	n, err := r.u16le(what + " count")
	if err != nil {
		return nil, err
	}
	if err := r.need(int(n)*4, what); err != nil {
		return nil, err
	}
	pts := make([]image.Point, n)
	for i := range pts {
		x, _ := r.u16le(what)
		y, _ := r.u16le(what)
		pts[i] = image.Pt(int(x), int(y))
	}
	return pts, nil
}

// gfxSurface returns surface id with its pixels up to date, for a command to
// read or write them.
func (c *Client) gfxSurface(id uint16, what string) *gfxSurface {
	s, ok := c.gfx.surfaces[id]
	if !ok {
		c.gfxSkip(what+" on unknown surface", "surface", id)
		return nil
	}
	c.gfxSyncVideo(id, s)
	return s
}

func (c *Client) gfxSolidFill(r *wireReader) error {
	id, err := r.u16le("gfx surfaceId")
	if err != nil {
		return err
	}
	bgra, err := r.bytes(4, "gfx fillPixel")
	if err != nil {
		return err
	}
	n, err := r.u16le("gfx fillRectCount")
	if err != nil {
		return err
	}
	rects := make([]image.Rectangle, 0, n)
	for range n {
		rect, err := readGFXRect(r, "gfx fillRect")
		if err != nil {
			return err
		}
		rects = append(rects, rect)
	}
	s := c.gfxSurface(id, "SolidFill")
	if s == nil {
		return nil
	}
	px := [4]byte{bgra[2], bgra[1], bgra[0], 0xFF}
	if s.format == gfxPixelFormatARGB {
		px[3] = bgra[3]
	}
	for _, rect := range rects {
		rect = rect.Intersect(s.bounds())
		if rect.Empty() {
			continue
		}
		row := make([]byte, 0, rect.Dx()*4)
		for range rect.Dx() {
			row = append(row, px[:]...)
		}
		for y := rect.Min.Y; y < rect.Max.Y; y++ {
			copy(s.pix[(y*s.width+rect.Min.X)*4:], row)
		}
		s.markDirty(rect)
	}
	return nil
}

// copyPixels copies the rect-sized block at src (stride srcW) into dst at dstRect.Min.
func copyPixels(dst []byte, dstW int, dstRect image.Rectangle, src []byte, srcW int, srcOrigin image.Point) {
	rowBytes := dstRect.Dx() * 4
	for y := 0; y < dstRect.Dy(); y++ {
		d := ((dstRect.Min.Y+y)*dstW + dstRect.Min.X) * 4
		s := ((srcOrigin.Y+y)*srcW + srcOrigin.X) * 4
		copy(dst[d:d+rowBytes], src[s:s+rowBytes])
	}
}

func (c *Client) gfxSurfaceToSurface(r *wireReader) error {
	srcID, err := r.u16le("gfx surfaceIdSrc")
	if err != nil {
		return err
	}
	dstID, err := r.u16le("gfx surfaceIdDest")
	if err != nil {
		return err
	}
	rect, err := readGFXRect(r, "gfx rectSrc")
	if err != nil {
		return err
	}
	pts, err := readGFXPoints(r, "gfx destPts")
	if err != nil {
		return err
	}
	src := c.gfxSurface(srcID, "SurfaceToSurface")
	dst := c.gfxSurface(dstID, "SurfaceToSurface")
	if src == nil || dst == nil {
		return nil
	}
	rect = rect.Intersect(src.bounds())
	if rect.Empty() {
		return nil
	}
	// Snapshot the source so overlapping copies within one surface stay correct.
	block := make([]byte, rect.Dx()*rect.Dy()*4)
	copyPixels(block, rect.Dx(), image.Rect(0, 0, rect.Dx(), rect.Dy()), src.pix, src.width, rect.Min)
	for _, pt := range pts {
		target := image.Rectangle{Min: pt, Max: pt.Add(rect.Size())}.Intersect(dst.bounds())
		if target.Empty() {
			continue
		}
		copyPixels(dst.pix, dst.width, target, block, rect.Dx(), target.Min.Sub(pt))
		dst.markDirty(target)
	}
	return nil
}

func (c *Client) gfxSurfaceToCache(r *wireReader) error {
	id, err := r.u16le("gfx surfaceId")
	if err != nil {
		return err
	}
	if err := r.skip(8, "gfx cacheKey"); err != nil {
		return err
	}
	slot, err := r.u16le("gfx cacheSlot")
	if err != nil {
		return err
	}
	rect, err := readGFXRect(r, "gfx rectSrc")
	if err != nil {
		return err
	}
	if slot == 0 || slot > gfxMaxCacheSlots {
		return errMalformed("gfx cacheSlot out of range")
	}
	s := c.gfxSurface(id, "SurfaceToCache")
	if s == nil {
		return nil
	}
	rect = rect.Intersect(s.bounds())
	g := c.gfx
	if old, ok := g.cache[slot]; ok {
		g.cacheBytes -= len(old.pix)
		delete(g.cache, slot)
	}
	e := &gfxCacheEntry{width: rect.Dx(), height: rect.Dy(), pix: make([]byte, rect.Dx()*rect.Dy()*4)}
	if g.cacheBytes+len(e.pix) > gfxMaxCacheBytes {
		return errMalformed("gfx bitmap cache exceeds 100 MB")
	}
	copyPixels(e.pix, e.width, image.Rect(0, 0, e.width, e.height), s.pix, s.width, rect.Min)
	g.cache[slot] = e
	g.cacheBytes += len(e.pix)
	return nil
}

func (c *Client) gfxCacheToSurface(r *wireReader) error {
	slot, err := r.u16le("gfx cacheSlot")
	if err != nil {
		return err
	}
	id, err := r.u16le("gfx surfaceId")
	if err != nil {
		return err
	}
	pts, err := readGFXPoints(r, "gfx destPts")
	if err != nil {
		return err
	}
	e, ok := c.gfx.cache[slot]
	if !ok {
		c.gfxSkip("CacheToSurface from empty slot", "slot", slot)
		return nil
	}
	s := c.gfxSurface(id, "CacheToSurface")
	if s == nil {
		return nil
	}
	for _, pt := range pts {
		target := image.Rect(pt.X, pt.Y, pt.X+e.width, pt.Y+e.height).Intersect(s.bounds())
		if target.Empty() {
			continue
		}
		copyPixels(s.pix, s.width, target, e.pix, e.width, target.Min.Sub(pt))
		s.markDirty(target)
	}
	return nil
}

func (c *Client) gfxWireToSurface1(r *wireReader) error {
	id, err := r.u16le("gfx surfaceId")
	if err != nil {
		return err
	}
	codec, err := r.u16le("gfx codecId")
	if err != nil {
		return err
	}
	if _, err := r.u8("gfx pixelFormat"); err != nil {
		return err
	}
	dest, err := readGFXRect(r, "gfx destRect")
	if err != nil {
		return err
	}
	n, err := r.u32le("gfx bitmapDataLength")
	if err != nil {
		return err
	}
	data, err := r.bytes(int(n), "gfx bitmapData")
	if err != nil {
		return err
	}
	s, ok := c.gfx.surfaces[id]
	if !ok {
		c.gfxSkip("WireToSurface1 on unknown surface", "surface", id)
		return nil
	}
	if codec != gfxCodecAVC420 {
		c.gfxSyncVideo(id, s)
	}
	start := time.Now()
	defer func() { c.decodeNs.Add(int64(time.Since(start))) }()

	w, h := dest.Dx(), dest.Dy()
	switch codec {
	case gfxCodecUncompressed:
		c.gfxStats.uncompressed.Add(1)
		if len(data) < w*h*4 {
			return errTruncated("gfx uncompressed bitmap")
		}
		c.gfxBlit(s, dest, bgraToRGBA(data, w, h))
	case gfxCodecPlanar:
		c.gfxStats.planar.Add(1)
		if w == 0 || h == 0 {
			return nil
		}
		rgba, err := decodePlanarRGBA(data, w, h, false)
		if err != nil {
			return err
		}
		c.gfxBlit(s, dest, rgba)
	case gfxCodecClearCodec:
		c.gfxClearCodec(id, s, dest, data)
	case gfxCodecAVC420:
		c.gfxStats.avc420.Add(1)
		stream, err := parseAVC420Stream(data)
		if err != nil {
			return err
		}
		if c.gfx.video == nil {
			c.gfxSkip("AVC420 without video decoder", "surface", id)
			return nil
		}
		c.gfxAVC420(id, s, stream)
	case gfxCodecAVC444, gfxCodecAVC444v2:
		c.gfxStats.avc444.Add(1)
		f, err := parseAVC444Stream(data, codec == gfxCodecAVC444v2)
		if err != nil {
			return err
		}
		if c.gfx.video == nil {
			c.gfxSkip("AVC444 without video decoder", "surface", id)
			return nil
		}
		frame, err := c.gfx.video.DecodeAVC444(id, s.bounds().Size(), f)
		if err != nil {
			c.gfxDecodeFailed(err, id)
			return nil
		}
		c.gfxApplyVideo(s, frame, slices.Concat(f.luma.rects, f.chroma.rects))
	default:
		c.gfxSkip("unsupported codec", "surface", id, "codec", codec)
	}
	return nil
}

func (c *Client) gfxWireToSurface2(r *wireReader) error {
	id, err := r.u16le("gfx surfaceId")
	if err != nil {
		return err
	}
	codec, err := r.u16le("gfx codecId")
	if err != nil {
		return err
	}
	ctx, err := r.u32le("gfx codecContextId")
	if err != nil {
		return err
	}
	if _, err := r.u8("gfx pixelFormat"); err != nil {
		return err
	}
	n, err := r.u32le("gfx bitmapDataLength")
	if err != nil {
		return err
	}
	data, err := r.bytes(int(n), "gfx bitmapData")
	if err != nil {
		return err
	}
	s := c.gfxSurface(id, "WireToSurface2")
	if s == nil {
		return nil
	}
	if codec != gfxCodecCAProgressive {
		c.gfxSkip("unsupported WireToSurface2 codec", "surface", id, "codec", codec)
		return nil
	}
	start := time.Now()
	c.gfxProgressive(id, ctx, s, data)
	c.decodeNs.Add(int64(time.Since(start)))
	return nil
}

// gfxAVC420 decodes an AVC420 update of surface s. When the picture can go
// to the VideoFrameHandler (gfxVideoTarget) and every block of s then holds
// video, it is only decoded, and gfxPresent hands it over; otherwise its
// rects are converted into s.
func (c *Client) gfxAVC420(id uint16, s *gfxSurface, stream gfxAVC420Stream) {
	for _, r := range stream.rects {
		s.setVideo(r, true)
	}
	failed := func(err error) {
		for _, r := range stream.rects {
			s.setVideo(r, false)
		}
		if err != nil {
			c.gfxDecodeFailed(err, id)
		}
	}
	if s.mixed == 0 && c.gfxVideoTarget(id, s) {
		pic, err := c.gfx.video.DecodeAVC420YUV(id, s.bounds().Size(), stream.bitstream)
		if err != nil || pic == nil {
			failed(err)
			return
		}
		s.lagging, s.newPicture = true, true
		return
	}
	c.gfxSyncVideo(id, s)
	frame, err := c.gfx.video.DecodeAVC420(id, s.bounds().Size(), stream.bitstream, stream.rects)
	if err != nil || frame == nil {
		failed(err)
		return
	}
	c.gfxApplyVideo(s, frame, stream.rects)
	for _, r := range stream.rects {
		s.setVideo(r, true)
	}
}

// gfxVideoTarget says whether surface id is all the output shows, unscaled,
// for a VideoFrameHandler to show its pictures.
func (c *Client) gfxVideoTarget(id uint16, s *gfxSurface) bool {
	if _, ok := c.handler.(VideoFrameHandler); !ok || c.gfx.videoRefused || c.gfx.video == nil || c.fb == nil {
		return false
	}
	if !s.mapped || s.origin != (image.Point{}) || s.scaledTo != (image.Point{}) || s.bounds() != c.fb.Rect {
		return false
	}
	for other, o := range c.gfx.surfaces {
		if other != id && o.mapped {
			return false
		}
	}
	return true
}

// gfxSyncVideo converts the last AVC420 picture of a lagging surface into its
// pixels, all of them: the handler showed the whole picture. The whole
// surface is then to present again, as the framebuffer lags too.
func (c *Client) gfxSyncVideo(id uint16, s *gfxSurface) {
	if !s.lagging {
		return
	}
	s.lagging = false
	if pic := c.gfx.video.Picture(id); pic != nil {
		dst := &image.RGBA{Pix: s.pix, Stride: 4 * s.width, Rect: s.bounds()}
		yuv420ToRGBA(dst, pic, dst.Rect)
	}
	s.dirty = append(s.dirty[:0], s.bounds())
}

// gfxPresentVideo hands the picture the frame decoded to the
// VideoFrameHandler when it is still all the output shows, and otherwise
// converts the pictures of lagging surfaces for the RGBA path.
func (c *Client) gfxPresentVideo() {
	for id, s := range c.gfx.surfaces {
		fresh := s.newPicture
		s.newPicture = false
		if !s.lagging {
			continue
		}
		if s.mixed == 0 && c.gfxVideoTarget(id, s) {
			if !fresh && len(s.dirty) == 0 {
				continue // the handler still shows the last picture
			}
			if pic := c.gfx.video.Picture(id); fresh && pic != nil {
				if c.handler.(VideoFrameHandler).VideoFrame(pic, s.bounds().Size()) {
					s.dirty = s.dirty[:0]
					continue
				}
				c.gfx.videoRefused = true
			}
		}
		c.gfxSyncVideo(id, s)
	}
}

// gfxBlit stores top-down RGBA pixels covering dest into surface s.
func (c *Client) gfxBlit(s *gfxSurface, dest image.Rectangle, rgba []byte) {
	target := dest.Intersect(s.bounds())
	if target.Empty() {
		return
	}
	copyPixels(s.pix, s.width, target, rgba, dest.Dx(), target.Min.Sub(dest.Min))
	if s.format != gfxPixelFormatARGB {
		forceOpaque(s.pix, s.width, target)
	}
	s.markDirty(target)
}

func forceOpaque(pix []byte, stride int, r image.Rectangle) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := pix[(y*stride+r.Min.X)*4 : (y*stride+r.Max.X)*4]
		for i := 3; i < len(row); i += 4 {
			row[i] = 0xFF
		}
	}
}

// gfxApplyVideo copies the changed rects of a decoded video frame into s.
func (c *Client) gfxApplyVideo(s *gfxSurface, frame *image.RGBA, rects []image.Rectangle) {
	if frame == nil {
		return
	}
	for _, rect := range rects {
		rect = rect.Intersect(frame.Rect).Intersect(s.bounds())
		if rect.Empty() {
			continue
		}
		for y := rect.Min.Y; y < rect.Max.Y; y++ {
			src := frame.Pix[frame.PixOffset(rect.Min.X, y):frame.PixOffset(rect.Max.X, y)]
			copy(s.pix[(y*s.width+rect.Min.X)*4:], src)
		}
		forceOpaque(s.pix, s.width, rect)
		s.markDirty(rect)
	}
}

// gfxPresent composes the changed areas of mapped surfaces into the client
// framebuffer and reports them as one update, so frames appear atomically.
func (c *Client) gfxPresent() {
	g := c.gfx
	c.gfxPresentVideo()
	ids := make([]uint16, 0, len(g.surfaces))
	for id, s := range g.surfaces {
		if s.mapped && len(s.dirty) > 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		if c.fb == nil {
			break
		}
		for _, rect := range g.surfaces[id].dirty {
			out := c.composeSurfaceRect(g.surfaces[id], rect)
			if out.Empty() {
				continue
			}
			c.dirtyCount++
			if c.handler != nil {
				c.handler.Updated(out)
			}
		}
	}
	for _, s := range g.surfaces {
		s.dirty = s.dirty[:0]
	}
	c.flushUpdates()
}

// composeSurfaceRect draws rect of surface s onto the framebuffer and returns
// the framebuffer area it changed.
func (c *Client) composeSurfaceRect(s *gfxSurface, rect image.Rectangle) image.Rectangle {
	rect = rect.Intersect(s.bounds())
	if rect.Empty() {
		return image.Rectangle{}
	}
	if s.scaledTo == (image.Point{}) {
		out := rect.Add(s.origin).Intersect(c.fb.Rect)
		if out.Empty() {
			return out
		}
		for y := out.Min.Y; y < out.Max.Y; y++ {
			sy := y - s.origin.Y
			src := s.pix[(sy*s.width+out.Min.X-s.origin.X)*4 : (sy*s.width+out.Max.X-s.origin.X)*4]
			dst := c.fb.Pix[c.fb.PixOffset(out.Min.X, y):c.fb.PixOffset(out.Max.X, y)]
			copy(dst, src)
			for i := 3; i < len(dst); i += 4 {
				dst[i] = 0xFF
			}
		}
		return out
	}
	// Scaled output mapping: nearest-neighbour resample into the target size.
	tw, th := s.scaledTo.X, s.scaledTo.Y
	if tw == 0 || th == 0 || s.width == 0 || s.height == 0 {
		return image.Rectangle{}
	}
	scaled := image.Rect(
		rect.Min.X*tw/s.width, rect.Min.Y*th/s.height,
		(rect.Max.X*tw+s.width-1)/s.width, (rect.Max.Y*th+s.height-1)/s.height,
	)
	out := scaled.Add(s.origin).Intersect(c.fb.Rect)
	for y := out.Min.Y; y < out.Max.Y; y++ {
		sy := min(s.height-1, (y-s.origin.Y)*s.height/th)
		d := c.fb.PixOffset(out.Min.X, y)
		for x := out.Min.X; x < out.Max.X; x++ {
			sx := min(s.width-1, (x-s.origin.X)*s.width/tw)
			o := (sy*s.width + sx) * 4
			copy(c.fb.Pix[d:d+3], s.pix[o:o+3])
			c.fb.Pix[d+3] = 0xFF
			d += 4
		}
	}
	return out
}
