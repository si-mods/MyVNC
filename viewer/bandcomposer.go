// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"image"
	"sync"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

// bandComposer decodes a compound picture's bands and stacks them into
// one RGBA. The Mac's multi-band stream (tilesPerFrame > 1) carries each
// horizontal band as its own HEVC bitstream on its own SSRC; media's
// compound Unit hands them over in SSRC order, top band first. Each band
// keeps a decoder of its own, as the bands' references are independent.
type bandComposer struct {
	codec    media.Codec
	mode     mf.Mode
	bands    []videoDecoder
	stacks   [3]*image.RGBA
	stackIdx int
}

// setCodec opens or reopens the band decoders when the picture's codec
// changed. n is the band count from the unit's BandSizes.
func (c *bandComposer) setCodec(codec media.Codec, n int, m mf.Mode) error {
	if c.codec == codec && len(c.bands) == n && c.mode == m {
		return nil
	}
	c.close()
	for range n {
		d, err := newVideoDecoder(codec, m)
		if err != nil {
			c.close()
			return err
		}
		c.bands = append(c.bands, d)
	}
	c.codec, c.mode = codec, m
	return nil
}

// close frees the band decoders.
func (c *bandComposer) close() {
	for _, d := range c.bands {
		if d != nil {
			d.Close()
		}
	}
	c.bands = nil
	c.codec = 0
	c.stacks = [3]*image.RGBA{}
	c.stackIdx = 0
}

// bandNALs splits the unit's NALs into one bitstream per band, from the
// BandSizes the compound recorded.
func bandNALs(u *media.Unit) [][][]byte {
	if len(u.BandSizes) == 0 {
		return nil
	}
	at, out := 0, make([][][]byte, 0, len(u.BandSizes))
	for _, n := range u.BandSizes {
		if at+n > len(u.BandNALs) {
			return nil
		}
		out = append(out, u.BandNALs[at:at+n])
		at += n
	}
	return out
}

// forEachBand validates and prepares the band decoders for u, runs fn
// concurrently across all bands, and returns the first error if any.
func (c *bandComposer) forEachBand(u *media.Unit, m mf.Mode, fn func(i int, d videoDecoder, au []byte) error) error {
	parts := bandNALs(u)
	if parts == nil {
		return errNotCompound
	}
	if err := c.setCodec(u.Codec, len(parts), m); err != nil {
		return err
	}
	errs := make([]error, len(parts))
	var wg sync.WaitGroup
	for i, nals := range parts {
		d := c.bands[i]
		wg.Go(func() {
			errs[i] = fn(i, d, annexB(nals))
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// decode decodes each band concurrently and stacks the last pictures top to
// bottom into a 3-slot RGBA ring. A band that decodes to nothing (still
// waiting for its IDR) makes the whole picture nil: showing half a desktop
// is worse than waiting. The returned info is the first band's. Callers must
// call advance once the returned image is accepted for display so dropped
// frames reuse the uncommitted slot instead of overwriting a live one.
func (c *bandComposer) decode(u *media.Unit, t int64, m mf.Mode) (*image.RGBA, mf.Info, error) {
	allFrames := make([][]mf.Frame, len(u.BandSizes))
	if err := c.forEachBand(u, m, func(i int, d videoDecoder, au []byte) error {
		fs, err := d.Decode(au, t)
		if err != nil {
			return err
		}
		allFrames[i] = fs
		return nil
	}); err != nil {
		return nil, mf.Info{}, err
	}
	var (
		width  int
		height int
		frames = make([]mf.Frame, len(allFrames))
	)
	for i, fs := range allFrames {
		if len(fs) == 0 {
			return nil, mf.Info{}, nil // the band's IDR has not come yet
		}
		f := fs[len(fs)-1]
		if f.RGBA == nil {
			return nil, mf.Info{}, nil
		}
		frames[i] = f
		w, h := f.Rect.Dx(), f.Rect.Dy()
		if w > width {
			width = w
		}
		height += h
	}
	if width == 0 || height == 0 {
		return nil, mf.Info{}, nil
	}
	want := image.Rect(0, 0, width, height)
	stack := c.stacks[c.stackIdx]
	if stack == nil || stack.Rect != want {
		stack = image.NewRGBA(want)
		c.stacks[c.stackIdx] = stack
	}
	y := 0
	for _, f := range frames {
		h := f.Rect.Dy()
		if f.Rect.Min == (image.Point{}) && f.Stride == stack.Stride && f.Rect.Dx() == width {
			copy(stack.Pix[y*stack.Stride:], f.Pix[:h*f.Stride])
		} else {
			rowBytes := f.Rect.Dx() * 4
			for row := 0; row < h; row++ {
				so := f.PixOffset(f.Rect.Min.X, f.Rect.Min.Y+row)
				copy(stack.Pix[(y+row)*stack.Stride:], f.Pix[so:so+rowBytes])
			}
		}
		y += h
	}
	return stack, c.bands[0].Info(), nil
}

// advance commits the current stack slot and moves to the next slot in the
// ring. Callers invoke it only after the decoded image is handed off for
// display so dropped frames reuse the uncommitted slot.
func (c *bandComposer) advance() {
	c.stackIdx = (c.stackIdx + 1) % len(c.stacks)
}

// decodeHidden feeds u through DecodeHidden concurrently across all bands
// without RGBA conversion or stitching, returning the minimum decoded frame
// count across bands (0 if any band has not produced a frame yet).
func (c *bandComposer) decodeHidden(u *media.Unit, t int64, m mf.Mode) (int, error) {
	counts := make([]int, len(u.BandSizes))
	if err := c.forEachBand(u, m, func(i int, d videoDecoder, au []byte) error {
		n, err := d.DecodeHidden(au, t)
		counts[i] = n
		return err
	}); err != nil {
		return 0, err
	}
	minCount := counts[0]
	for _, n := range counts[1:] {
		if n < minCount {
			minCount = n
		}
	}
	return minCount, nil
}

// annexB is NAL units with 00 00 00 01 start codes, as Unit.AnnexB does
// for the whole picture.
func annexB(nals [][]byte) []byte {
	total := 0
	for _, n := range nals {
		total += 4 + len(n)
	}
	if total == 0 {
		return nil
	}
	b := make([]byte, total)
	off := 0
	for _, n := range nals {
		b[off+3] = 1
		off += 4
		off += copy(b[off:], n)
	}
	return b
}

var errNotCompound = errNotCompoundImpl{}

type errNotCompoundImpl struct{}

func (errNotCompoundImpl) Error() string { return "not a compound picture" }
