// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"net"
	"testing"
	"time"
)

func gfxTestPDU(cmd uint16, build func(w *wireWriter)) []byte {
	w := newWireWriter(64)
	build(&w)
	return gfxPDU(cmd, w.data)
}

// gfxSegmented wraps PDUs in an uncompressed SEGMENTED_SINGLE structure.
func gfxSegmented(pdus ...[]byte) []byte {
	out := []byte{0xE0, 0x04} // descriptor, RDP8 bulk header without PACKET_COMPRESSED
	for _, p := range pdus {
		out = append(out, p...)
	}
	return out
}

func gfxRect(w *wireWriter, l, t, r, b int) {
	w.u16le(uint16(l))
	w.u16le(uint16(t))
	w.u16le(uint16(r))
	w.u16le(uint16(b))
}

func gfxCapsConfirm(version, flags uint32) []byte {
	return gfxTestPDU(gfxCmdCapsConfirm, func(w *wireWriter) {
		w.u32le(version)
		w.u32le(4)
		w.u32le(flags)
	})
}

func gfxResetGraphics(width, height int) []byte {
	return gfxTestPDU(gfxCmdResetGraphics, func(w *wireWriter) {
		w.u32le(uint32(width))
		w.u32le(uint32(height))
		w.u32le(1)
		w.i32le(0)
		w.i32le(0)
		w.i32le(int32(width - 1))
		w.i32le(int32(height - 1))
		w.u32le(1) // TS_MONITOR_PRIMARY
		w.zeros(340 - 8 - w.len())
	})
}

func gfxCreateSurface(id uint16, width, height int, format uint8) []byte {
	return gfxTestPDU(gfxCmdCreateSurface, func(w *wireWriter) {
		w.u16le(id)
		w.u16le(uint16(width))
		w.u16le(uint16(height))
		w.u8(format)
	})
}

func gfxMapToOutput(id uint16, x, y int) []byte {
	return gfxTestPDU(gfxCmdMapSurfaceToOutput, func(w *wireWriter) {
		w.u16le(id)
		w.u16le(0)
		w.u32le(uint32(x))
		w.u32le(uint32(y))
	})
}

func gfxStartFrame(id uint32) []byte {
	return gfxTestPDU(gfxCmdStartFrame, func(w *wireWriter) {
		w.u32le(0)
		w.u32le(id)
	})
}

func gfxEndFrame(id uint32) []byte {
	return gfxTestPDU(gfxCmdEndFrame, func(w *wireWriter) { w.u32le(id) })
}

func gfxSolidFill(id uint16, c color.RGBA, rects ...image.Rectangle) []byte {
	return gfxTestPDU(gfxCmdSolidFill, func(w *wireWriter) {
		w.u16le(id)
		w.bytes([]byte{c.B, c.G, c.R, 0})
		w.u16le(uint16(len(rects)))
		for _, r := range rects {
			gfxRect(w, r.Min.X, r.Min.Y, r.Max.X, r.Max.Y)
		}
	})
}

func gfxWireToSurface1(id, codec uint16, dest image.Rectangle, data []byte) []byte {
	return gfxTestPDU(gfxCmdWireToSurface1, func(w *wireWriter) {
		w.u16le(id)
		w.u16le(codec)
		w.u8(gfxPixelFormatARGB - 1) // XRGB_8888
		gfxRect(w, dest.Min.X, dest.Min.Y, dest.Max.X, dest.Max.Y)
		w.u32le(uint32(len(data)))
		w.bytes(data)
	})
}

func newGFXTestClient(width, height int) (*Client, *testHandler) {
	h := newTestHandler()
	c := &Client{handler: h, fb: image.NewRGBA(image.Rect(0, 0, width, height))}
	c.resetGFX()
	return c, h
}

func mustGFX(t *testing.T, c *Client, pdus ...[]byte) [][]byte {
	t.Helper()
	out, err := c.handleGFXMessage(gfxSegmented(pdus...))
	if err != nil {
		t.Fatalf("handleGFXMessage: %v", err)
	}
	return out
}

// gfxSetup confirms caps, resets the output and maps surface 1 (sw x sh) at (ox, oy).
func gfxSetup(t *testing.T, c *Client, ow, oh, sw, sh, ox, oy int) {
	t.Helper()
	mustGFX(t, c,
		gfxCapsConfirm(gfxCapVersion107, 0),
		gfxResetGraphics(ow, oh),
		gfxCreateSurface(1, sw, sh, gfxPixelFormatARGB-1),
		gfxMapToOutput(1, ox, oy),
	)
}

var (
	gfxRed   = color.RGBA{0xE0, 0x10, 0x20, 0xFF}
	gfxGreen = color.RGBA{0x10, 0xE0, 0x20, 0xFF}
	gfxBlue  = color.RGBA{0x10, 0x20, 0xE0, 0xFF}
)

func TestGFXCapsAdvertise(t *testing.T) {
	pdu := gfxCapsAdvertisePDU()
	r := newWireReader(pdu)
	cmd, _ := r.u16le("")
	_, _ = r.u16le("")
	n, _ := r.u32le("")
	if cmd != gfxCmdCapsAdvertise || int(n) != len(pdu) {
		t.Fatalf("header cmd=%#x len=%d, want %#x len=%d", cmd, n, gfxCmdCapsAdvertise, len(pdu))
	}
	count, _ := r.u16le("")
	want := []uint32{
		gfxCapVersion107, gfxCapVersion106, gfxCapVersion105, gfxCapVersion104, gfxCapVersion103,
		gfxCapVersion102, gfxCapVersion101, gfxCapVersion10, gfxCapVersion81, gfxCapVersion8,
	}
	if int(count) != len(want) {
		t.Fatalf("capsSetCount = %d, want %d", count, len(want))
	}
	for _, v := range want {
		ver, _ := r.u32le("")
		size, _ := r.u32le("")
		data, err := r.bytes(int(size), "capsData")
		if err != nil || ver != v {
			t.Fatalf("caps set = %#x (%v), want %#x", ver, err, v)
		}
		if v == gfxCapVersion101 {
			if !bytes.Equal(data, make([]byte, 16)) {
				t.Fatalf("10.1 caps data = %x, want 16 zero bytes", data)
			}
			continue
		}
		if size != 4 {
			t.Fatalf("caps %#x length = %d, want 4", v, size)
		}
		flags := binary.LittleEndian.Uint32(data)
		if flags&(0x01|0x02|0x20) != 0 {
			t.Fatalf("caps %#x flags %#x set THINCLIENT, SMALL_CACHE or AVC_DISABLED", v, flags)
		}
		if v == gfxCapVersion81 && flags&gfxCapsFlagAVC420Enabled == 0 {
			t.Fatalf("8.1 caps do not enable AVC420")
		}
	}
	if !r.isAtEnd() {
		t.Fatalf("%d trailing bytes", r.remaining())
	}
}

func TestGFXFrameIsAtomic(t *testing.T) {
	c, h := newGFXTestClient(8, 8)
	gfxSetup(t, c, 64, 32, 16, 8, 4, 2)
	select {
	case sz := <-h.resized:
		if sz != image.Pt(64, 32) {
			t.Fatalf("Resize(%v), want 64x32", sz)
		}
	default:
		t.Fatalf("ResetGraphics did not resize")
	}
	if c.fb.Rect.Size() != image.Pt(64, 32) {
		t.Fatalf("fb size %v, want 64x32", c.fb.Rect.Size())
	}

	out := mustGFX(t, c, gfxStartFrame(7), gfxSolidFill(1, gfxRed, image.Rect(0, 0, 16, 8)))
	if len(out) != 0 || h.updateCount() != 0 || c.fb.RGBAAt(4, 2) == gfxRed {
		t.Fatalf("frame shown before EndFrame: out=%d updates=%d", len(out), h.updateCount())
	}

	out = mustGFX(t, c, gfxEndFrame(7))
	if h.updateCount() != 1 {
		t.Fatalf("UpdateDone calls = %d, want 1", h.updateCount())
	}
	if len(out) != 1 {
		t.Fatalf("replies = %d, want one FrameAcknowledge", len(out))
	}
	want := gfxTestPDU(gfxCmdFrameAcknowledge, func(w *wireWriter) {
		w.u32le(0)
		w.u32le(7)
		w.u32le(1)
	})
	if !bytes.Equal(out[0], want) {
		t.Fatalf("FrameAcknowledge = %x, want %x", out[0], want)
	}
	for _, p := range []image.Point{{4, 2}, {19, 9}} {
		if got := c.fb.RGBAAt(p.X, p.Y); got != gfxRed {
			t.Fatalf("fb%v = %v, want red", p, got)
		}
	}
	for _, p := range []image.Point{{3, 2}, {20, 2}, {4, 10}} {
		if got := c.fb.RGBAAt(p.X, p.Y); got == gfxRed {
			t.Fatalf("fb%v painted outside the mapped surface", p)
		}
	}
	st := c.GFXStats()
	if st.Frames != 1 || st.Version != gfxCapVersion107 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestGFXSurfaceToSurface(t *testing.T) {
	c, _ := newGFXTestClient(16, 8)
	gfxSetup(t, c, 16, 8, 8, 4, 0, 0)
	s2s := gfxTestPDU(gfxCmdSurfaceToSurface, func(w *wireWriter) {
		w.u16le(1)
		w.u16le(1)
		gfxRect(w, 0, 0, 4, 4)
		w.u16le(2)
		w.u16le(4) // copy right of the source
		w.u16le(0)
		w.u16le(2) // overlapping copy within the same surface
		w.u16le(0)
	})
	mustGFX(t, c, gfxStartFrame(1),
		gfxSolidFill(1, gfxBlue, image.Rect(0, 0, 2, 4)),
		gfxSolidFill(1, gfxGreen, image.Rect(2, 0, 4, 4)),
		s2s, gfxEndFrame(1))
	wantRow := []color.RGBA{gfxBlue, gfxBlue, gfxBlue, gfxBlue, gfxGreen, gfxGreen, gfxGreen, gfxGreen}
	for x, want := range wantRow {
		if got := c.fb.RGBAAt(x, 3); got != want {
			t.Fatalf("fb(%d,3) = %v, want %v", x, got, want)
		}
	}
}

func TestGFXCacheRoundTrip(t *testing.T) {
	c, _ := newGFXTestClient(16, 8)
	gfxSetup(t, c, 16, 8, 16, 8, 0, 0)
	toCache := gfxTestPDU(gfxCmdSurfaceToCache, func(w *wireWriter) {
		w.u16le(1)
		w.u64le(0x1122334455667788)
		w.u16le(5)
		gfxRect(w, 0, 0, 2, 2)
	})
	fromCache := gfxTestPDU(gfxCmdCacheToSurface, func(w *wireWriter) {
		w.u16le(5)
		w.u16le(1)
		w.u16le(1)
		w.u16le(6)
		w.u16le(2)
	})
	mustGFX(t, c, gfxStartFrame(1),
		gfxSolidFill(1, gfxGreen, image.Rect(0, 0, 2, 2)),
		toCache,
		gfxSolidFill(1, gfxRed, image.Rect(0, 0, 16, 8)),
		fromCache,
		gfxEndFrame(1))
	if got := c.fb.RGBAAt(7, 3); got != gfxGreen {
		t.Fatalf("cached pixel = %v, want green", got)
	}
	if got := c.fb.RGBAAt(0, 0); got != gfxRed {
		t.Fatalf("source pixel = %v, want red", got)
	}
	if got := c.fb.RGBAAt(8, 2); got != gfxRed {
		t.Fatalf("pixel beside cached block = %v, want red", got)
	}

	evict := gfxTestPDU(gfxCmdEvictCacheEntry, func(w *wireWriter) { w.u16le(5) })
	skipped := c.GFXStats().Skipped
	mustGFX(t, c, gfxStartFrame(2), evict, fromCache, gfxEndFrame(2))
	if c.GFXStats().Skipped != skipped+1 {
		t.Fatalf("CacheToSurface from evicted slot was not skipped")
	}
	if len(c.gfx.cache) != 0 || c.gfx.cacheBytes != 0 {
		t.Fatalf("cache not empty after evict: %d entries, %d bytes", len(c.gfx.cache), c.gfx.cacheBytes)
	}
}

func TestGFXWireToSurfaceUncompressed(t *testing.T) {
	c, _ := newGFXTestClient(8, 8)
	gfxSetup(t, c, 8, 8, 8, 8, 0, 0)
	px := []color.RGBA{gfxRed, gfxGreen, gfxBlue, {1, 2, 3, 0xFF}}
	var data []byte
	for _, p := range px {
		data = append(data, p.B, p.G, p.R, 0) // XRGB little-endian, X ignored
	}
	mustGFX(t, c, gfxStartFrame(1), gfxWireToSurface1(1, gfxCodecUncompressed, image.Rect(1, 1, 3, 3), data), gfxEndFrame(1))
	for i, want := range px {
		x, y := 1+i%2, 1+i/2
		if got := c.fb.RGBAAt(x, y); got != want {
			t.Fatalf("fb(%d,%d) = %v, want %v", x, y, got, want)
		}
	}
	if c.GFXStats().Uncompressed != 1 {
		t.Fatalf("uncompressed counter = %d", c.GFXStats().Uncompressed)
	}
}

func TestGFXWireToSurfacePlanar(t *testing.T) {
	const w, h = 5, 3
	c, _ := newGFXTestClient(8, 8)
	gfxSetup(t, c, 8, 8, 8, 8, 0, 0)
	rgba := make([]byte, w*h*4)
	for i := 0; i < len(rgba); i += 4 {
		rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = byte(i*7), byte(i*3), byte(255-i), 0xFF
	}
	planar := encodePlanarRGBA(rgba, w, h, false)
	mustGFX(t, c, gfxStartFrame(1), gfxWireToSurface1(1, gfxCodecPlanar, image.Rect(2, 1, 2+w, 1+h), planar), gfxEndFrame(1))
	for y := range h {
		for x := range w {
			o := (y*w + x) * 4
			want := color.RGBA{rgba[o], rgba[o+1], rgba[o+2], 0xFF}
			if got := c.fb.RGBAAt(2+x, 1+y); got != want {
				t.Fatalf("fb(%d,%d) = %v, want %v", 2+x, 1+y, got, want)
			}
		}
	}
}

func TestGFXResetGraphicsClearsSurfaces(t *testing.T) {
	c, h := newGFXTestClient(8, 8)
	gfxSetup(t, c, 32, 16, 8, 8, 0, 0)
	<-h.resized
	mustGFX(t, c, gfxResetGraphics(48, 24))
	if sz := <-h.resized; sz != image.Pt(48, 24) {
		t.Fatalf("Resize(%v), want 48x24", sz)
	}
	if len(c.gfx.surfaces) != 0 {
		t.Fatalf("surfaces survive ResetGraphics")
	}
	skipped := c.GFXStats().Skipped
	mustGFX(t, c, gfxStartFrame(1), gfxSolidFill(1, gfxRed, image.Rect(0, 0, 8, 8)), gfxEndFrame(1))
	if c.GFXStats().Skipped != skipped+1 {
		t.Fatalf("fill of deleted surface was not skipped")
	}
}

func TestGFXScaledOutputMapping(t *testing.T) {
	c, _ := newGFXTestClient(16, 16)
	mustGFX(t, c,
		gfxResetGraphics(16, 16),
		gfxCreateSurface(1, 4, 4, 0x20),
		gfxTestPDU(gfxCmdMapSurfaceToScaledOut, func(w *wireWriter) {
			w.u16le(1)
			w.u16le(0)
			w.u32le(2)
			w.u32le(2)
			w.u32le(8)
			w.u32le(8)
		}),
		gfxStartFrame(1),
		gfxSolidFill(1, gfxBlue, image.Rect(0, 0, 4, 4)),
		gfxSolidFill(1, gfxRed, image.Rect(3, 3, 4, 4)),
		gfxEndFrame(1))
	checks := map[image.Point]color.RGBA{{2, 2}: gfxBlue, {7, 7}: gfxBlue, {8, 8}: gfxRed, {9, 9}: gfxRed}
	for p, want := range checks {
		if got := c.fb.RGBAAt(p.X, p.Y); got != want {
			t.Fatalf("fb%v = %v, want %v", p, got, want)
		}
	}
	if got := c.fb.RGBAAt(10, 10); got == gfxRed || got == gfxBlue {
		t.Fatalf("scaled surface drawn past its target size")
	}
}

func TestGFXMultipartSegments(t *testing.T) {
	c, h := newGFXTestClient(8, 8)
	gfxSetup(t, c, 8, 8, 8, 8, 0, 0)
	stream := append(append(gfxStartFrame(3), gfxSolidFill(1, gfxBlue, image.Rect(0, 0, 8, 8))...), gfxEndFrame(3)...)
	split := 13 // inside the SolidFill header
	w := newWireWriter(len(stream) + 32)
	w.u8(0xE1)
	w.u16le(2)
	w.u32le(uint32(len(stream)))
	for _, part := range [][]byte{stream[:split], stream[split:]} {
		w.u32le(uint32(len(part) + 1))
		w.u8(0x04)
		w.bytes(part)
	}
	out, err := c.handleGFXMessage(w.data)
	if err != nil {
		t.Fatalf("handleGFXMessage: %v", err)
	}
	if len(out) != 1 || h.updateCount() != 1 || c.fb.RGBAAt(7, 7) != gfxBlue {
		t.Fatalf("multipart frame: replies=%d updates=%d px=%v", len(out), h.updateCount(), c.fb.RGBAAt(7, 7))
	}
}

func TestGFXMalformedPDU(t *testing.T) {
	c, _ := newGFXTestClient(8, 8)
	bad := gfxSegmented(gfxEndFrame(1))
	bad = bad[:len(bad)-1] // pduLength now runs past the stream
	if _, err := c.handleGFXMessage(bad); err == nil {
		t.Fatalf("truncated PDU accepted")
	}
}

func avc420Meta(rects []image.Rectangle, qp []byte, bitstream []byte) []byte {
	w := newWireWriter(64)
	w.u32le(uint32(len(rects)))
	for _, r := range rects {
		gfxRect(&w, r.Min.X, r.Min.Y, r.Max.X, r.Max.Y)
	}
	for _, q := range qp {
		w.u8(q)
		w.u8(90)
	}
	w.bytes(bitstream)
	return w.data
}

func TestParseAVC420Stream(t *testing.T) {
	rects := []image.Rectangle{image.Rect(0, 0, 16, 16), image.Rect(16, 0, 64, 32)}
	data := avc420Meta(rects, []byte{0x96, 0x16}, []byte{0, 0, 0, 1, 0x67})
	s, err := parseAVC420Stream(data)
	if err != nil {
		t.Fatalf("parseAVC420Stream: %v", err)
	}
	if len(s.rects) != 2 || s.rects[0] != rects[0] || s.rects[1] != rects[1] {
		t.Fatalf("rects = %v", s.rects)
	}
	if s.quality[0] != (gfxQuantQuality{qp: 22, progressive: true, quality: 90}) ||
		s.quality[1] != (gfxQuantQuality{qp: 22, quality: 90}) {
		t.Fatalf("quality = %+v", s.quality)
	}
	if !bytes.Equal(s.bitstream, []byte{0, 0, 0, 1, 0x67}) {
		t.Fatalf("bitstream = %x", s.bitstream)
	}
	if _, err := parseAVC420Stream(data[:12]); err == nil {
		t.Fatalf("truncated metablock accepted")
	}
	huge := []byte{0xFF, 0xFF, 0xFF, 0x7F}
	if _, err := parseAVC420Stream(huge); err == nil {
		t.Fatalf("oversized numRegionRects accepted")
	}
}

func TestParseAVC444Stream(t *testing.T) {
	luma := avc420Meta([]image.Rectangle{image.Rect(0, 0, 8, 8)}, []byte{20}, []byte{0xAA})
	chroma := avc420Meta([]image.Rectangle{image.Rect(8, 0, 16, 8)}, []byte{20}, []byte{0xBB})
	build := func(lc uint32, cb1 int, parts ...[]byte) []byte {
		w := newWireWriter(64)
		w.u32le(uint32(cb1) | lc<<30)
		for _, p := range parts {
			w.bytes(p)
		}
		return w.data
	}
	f, err := parseAVC444Stream(build(0, len(luma), luma, chroma), true)
	if err != nil || !f.v2 || f.lc != 0 || !bytes.Equal(f.luma.bitstream, []byte{0xAA}) || !bytes.Equal(f.chroma.bitstream, []byte{0xBB}) {
		t.Fatalf("LC=0: %+v, %v", f, err)
	}
	f, err = parseAVC444Stream(build(1, len(luma), luma), false)
	if err != nil || f.lc != 1 || len(f.luma.rects) != 1 || f.chroma.rects != nil {
		t.Fatalf("LC=1: %+v, %v", f, err)
	}
	f, err = parseAVC444Stream(build(2, 0, chroma), false)
	if err != nil || f.lc != 2 || f.luma.rects != nil || f.chroma.rects[0] != image.Rect(8, 0, 16, 8) {
		t.Fatalf("LC=2: %+v, %v", f, err)
	}
	if _, err := parseAVC444Stream(build(3, 0, chroma), false); err == nil {
		t.Fatalf("LC=3 accepted")
	}
	if _, err := parseAVC444Stream(build(0, 999, luma), false); err == nil {
		t.Fatalf("oversized cbAvc420EncodedBitstream1 accepted")
	}
}

// withVideoDecoder gives the client a video decoder for the test, as a
// platform with H.264 decoding does: the graphics channel needs one.
func withVideoDecoder(t *testing.T) {
	t.Helper()
	saved := newGFXVideoDecoder
	newGFXVideoDecoder = func() gfxVideoDecoder { return &fakeVideoDecoder{} }
	t.Cleanup(func() { newGFXVideoDecoder = saved })
}

type fakeVideoDecoder struct {
	fill    color.RGBA
	calls   int
	deleted []uint16
}

func (f *fakeVideoDecoder) frame(rects []image.Rectangle) *image.RGBA {
	f.calls++
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = f.fill.R, f.fill.G, f.fill.B, 0x80
	}
	return img
}

func (f *fakeVideoDecoder) DecodeAVC420(_ uint16, _ image.Point, _ []byte, rects []image.Rectangle) (*image.RGBA, error) {
	return f.frame(rects), nil
}

func (f *fakeVideoDecoder) DecodeAVC444(_ uint16, _ image.Point, fr gfxAVC444Frame) (*image.RGBA, error) {
	return f.frame(nil), nil
}

func (f *fakeVideoDecoder) DecodeAVC420YUV(uint16, image.Point, []byte) (*YUV420, error) {
	return nil, nil
}

func (f *fakeVideoDecoder) Picture(uint16) *YUV420 { return nil }

func (f *fakeVideoDecoder) DeleteSurface(id uint16) { f.deleted = append(f.deleted, id) }

func TestGFXAVC420Decoder(t *testing.T) {
	c, _ := newGFXTestClient(16, 16)
	gfxSetup(t, c, 16, 16, 16, 16, 0, 0)
	data := avc420Meta([]image.Rectangle{image.Rect(4, 4, 8, 8)}, []byte{22}, []byte{0, 0, 0, 1})
	mustGFX(t, c, gfxStartFrame(1), gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 16, 16), data), gfxEndFrame(1))
	if st := c.GFXStats(); st.AVC420 != 1 || st.Skipped != 1 {
		t.Fatalf("without decoder: stats %+v", st)
	}
	if got := c.fb.RGBAAt(5, 5); got == gfxGreen {
		t.Fatalf("surface changed without a decoder")
	}

	dec := &fakeVideoDecoder{fill: gfxGreen}
	c.gfx.video = dec
	mustGFX(t, c, gfxStartFrame(2), gfxWireToSurface1(1, gfxCodecAVC420, image.Rect(0, 0, 16, 16), data), gfxEndFrame(2))
	if dec.calls != 1 {
		t.Fatalf("decoder calls = %d", dec.calls)
	}
	if got := c.fb.RGBAAt(5, 5); got != gfxGreen {
		t.Fatalf("fb(5,5) = %v, want opaque green", got)
	}
	if got := c.fb.RGBAAt(8, 8); got == gfxGreen {
		t.Fatalf("pixel outside region rects was copied")
	}
	mustGFX(t, c, gfxTestPDU(gfxCmdDeleteSurface, func(w *wireWriter) { w.u16le(1) }))
	if len(dec.deleted) != 1 || dec.deleted[0] != 1 {
		t.Fatalf("decoder DeleteSurface calls = %v", dec.deleted)
	}
}

func TestGFXUnsupportedCodecsSkipped(t *testing.T) {
	c, _ := newGFXTestClient(8, 8)
	gfxSetup(t, c, 8, 8, 8, 8, 0, 0)
	w2s2 := gfxTestPDU(gfxCmdWireToSurface2, func(w *wireWriter) {
		w.u16le(1)
		w.u16le(0x0003) // CAVIDEO
		w.u32le(1)
		w.u8(0x20)
		w.u32le(3)
		w.bytes([]byte{1, 2, 3})
	})
	clear := gfxWireToSurface1(1, 0x0008, image.Rect(0, 0, 4, 4), []byte{0})
	del := gfxTestPDU(gfxCmdDeleteEncodingContext, func(w *wireWriter) {
		w.u16le(1)
		w.u32le(1)
	})
	mustGFX(t, c, gfxStartFrame(1), w2s2, clear, del, gfxEndFrame(1))
	if st := c.GFXStats(); st.Skipped != 2 || st.Frames != 1 {
		t.Fatalf("stats = %+v, want 2 skipped, 1 frame", st)
	}
}

func TestDynVCGraphicsChannel(t *testing.T) {
	withVideoDecoder(t)
	d := newDynamicChannels(1005)
	create := append([]byte{0x10, 0x03}, []byte(graphicsChannelName+"\x00")...)
	replies, err := d.receive(create)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(replies) != 2 || !bytes.Equal(replies[0], []byte{0x10, 0x03, 0, 0, 0, 0}) {
		t.Fatalf("create replies = %x", replies)
	}
	if !bytes.Equal(replies[1], append([]byte{0x30, 0x03}, gfxCapsAdvertisePDU()...)) {
		t.Fatalf("caps advertise PDU = %x", replies[1])
	}
	if reset, msgs := d.takeGraphics(); !reset || msgs != nil {
		t.Fatalf("after create: reset=%v msgs=%d", reset, len(msgs))
	}

	// A message larger than one DVC PDU goes out fragmented and reassembles.
	payload := bytes.Repeat([]byte{0xE0, 1, 2, 3, 4}, 900)
	for _, pdu := range dynVCDataPDUs(3, payload) {
		if len(pdu) > 1600 {
			t.Fatalf("DVC PDU of %d bytes", len(pdu))
		}
		if _, err := d.receive(pdu); err != nil {
			t.Fatalf("data: %v", err)
		}
	}
	if reset, msgs := d.takeGraphics(); reset || len(msgs) != 1 || !bytes.Equal(msgs[0], payload) {
		t.Fatalf("data: reset=%v msgs=%d", reset, len(msgs))
	}

	if _, err := d.receive([]byte{0x40, 0x03}); err != nil {
		t.Fatalf("close: %v", err)
	}
	if reset, _ := d.takeGraphics(); !reset || d.hasGraphics {
		t.Fatalf("close did not reset the graphics channel")
	}

	saved := newGFXDecompressor
	newGFXDecompressor = nil
	defer func() { newGFXDecompressor = saved }()
	replies, _ = newDynamicChannels(1005).receive(create)
	if len(replies) != 1 || binary.LittleEndian.Uint32(replies[0][2:]) != 0xC0000001 {
		t.Fatalf("graphics channel accepted without a decompressor: %x", replies)
	}
}

func TestClientDataAdvertisesGFX(t *testing.T) {
	earlyFlags := func() uint16 {
		blocks := clientDataBlocks(clientConfig{desktopWidth: 800, desktopHeight: 600, clientName: "t"}, ProtoSSL, nil)
		const earlyCapsOffset = 144 // CS_CORE earlyCapabilityFlags
		return binary.LittleEndian.Uint16(blocks[earlyCapsOffset:])
	}
	// No video decoder: the graphics pipeline is not offered.
	saved := newGFXVideoDecoder
	newGFXVideoDecoder = nil
	if flags := earlyFlags(); flags&0x0100 != 0 || flags&earlyCapSupportSkipChannelJoin == 0 {
		t.Fatalf("without a video decoder earlyCapabilityFlags = %#x, want no RNS_UD_CS_SUPPORT_DYNVC_GFX_PROTOCOL", flags)
	}
	newGFXVideoDecoder = saved
	withVideoDecoder(t)
	if flags := earlyFlags(); flags&0x0100 == 0 || flags&earlyCapSupportSkipChannelJoin == 0 {
		t.Fatalf("earlyCapabilityFlags = %#x, want RNS_UD_CS_SUPPORT_DYNVC_GFX_PROTOCOL", flags)
	}
}

// readDVCFromClient reads one MCS Send Data Request off the wire and returns
// the channel and the DVC PDU it carries.
func readDVCFromClient(t *testing.T, conn net.Conn) (uint16, []byte) {
	t.Helper()
	body := readTPKTServer(t, conn)
	r := newWireReader(body[3:]) // X.224 data header
	if kind, _ := r.u8("mcs"); kind != 0x64 {
		t.Fatalf("not a Send Data Request: %x", body)
	}
	_ = r.skip(2, "initiator")
	ch, _ := r.u16be("channel")
	_ = r.skip(1, "priority")
	if n, _ := r.u8("length"); n&0x80 != 0 {
		_ = r.skip(1, "length")
	}
	_ = r.skip(8, "vc header")
	return ch, r.rest()
}

func TestClientGraphicsChannelOverWire(t *testing.T) {
	withVideoDecoder(t)
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	defer serverPipe.Close()
	const dynCh = 1005
	h := newTestHandler()
	c := &Client{
		handler:       h,
		conn:          clientPipe,
		userChannel:   1007,
		state:         stateActive,
		fb:            image.NewRGBA(image.Rect(0, 0, 8, 8)),
		srvCaps:       serverCapabilities{virtualChannelChunkSize: 1600},
		channelChunks: map[uint16][]byte{},
		dynvc:         newDynamicChannels(dynCh),
	}
	vc := func(dvc []byte) []byte {
		w := newWireWriter(len(dvc) + 8)
		w.u32le(uint32(len(dvc)))
		w.u32le(0x03)
		w.bytes(dvc)
		return w.data
	}
	errc := make(chan error, 1)
	go func() {
		create := append([]byte{0x10, 0x07}, []byte(graphicsChannelName+"\x00")...)
		if err := c.handleVirtualChannel(dynCh, vc(create)); err != nil {
			errc <- err
			return
		}
		frame := gfxSegmented(
			gfxCapsConfirm(gfxCapVersion107, 0),
			gfxResetGraphics(32, 16),
			gfxCreateSurface(1, 32, 16, 0x20),
			gfxMapToOutput(1, 0, 0),
			gfxStartFrame(42),
			gfxSolidFill(1, gfxGreen, image.Rect(0, 0, 32, 16)),
			gfxEndFrame(42),
		)
		errc <- c.handleVirtualChannel(dynCh, vc(append([]byte{0x30, 0x07}, frame...)))
	}()

	want := [][]byte{
		{0x10, 0x07, 0, 0, 0, 0},
		append([]byte{0x30, 0x07}, gfxCapsAdvertisePDU()...),
		append([]byte{0x30, 0x07}, gfxFrameAcknowledgePDU(42, 1)...),
	}
	for i, w := range want {
		_ = serverPipe.SetReadDeadline(time.Now().Add(3 * time.Second))
		ch, dvc := readDVCFromClient(t, serverPipe)
		if ch != dynCh || !bytes.Equal(dvc, w) {
			t.Fatalf("message %d on channel %d = %x, want %x", i, ch, dvc, w)
		}
	}
	if err := <-errc; err != nil {
		t.Fatalf("handleVirtualChannel: %v", err)
	}
	if h.updateCount() != 1 || c.Framebuffer().RGBAAt(31, 15) != gfxGreen {
		t.Fatalf("updates=%d px=%v", h.updateCount(), c.Framebuffer().RGBAAt(31, 15))
	}
	if c.GFXStats().Version != gfxCapVersion107 {
		t.Fatalf("confirmed version = %#x", c.GFXStats().Version)
	}
}
