// SPDX-License-Identifier: GPL-2.0-or-later

package decode

import (
	"errors"
	"image"
	"io"
	"slices"
	"sync/atomic"

	"github.com/si-mods/MyVNC/internal/mf"
)

const (
	mfResetContext     = 1 << 0
	mfResetAllContexts = 1 << 1
)

func mfCodecAvailable(c mf.Codec) bool {
	d, err := mf.NewDecoder(c, mf.Software)
	if err != nil {
		return false
	}
	d.Close()
	return true
}

type mfRectContext struct {
	rect image.Rectangle
	dec  *mf.Decoder
}

// mfRectDecoder is the shared Media Foundation rectangle decoder used by
// H264 and AV1: u32 length, u32 flags, and that many bytes of codec payload,
// with one decoder context per rectangle up to maxContexts.
type mfRectDecoder struct {
	codec       mf.Codec
	maxContexts int
	name        string
	contexts    []*mfRectContext // oldest first
	t           int64
	info        atomic.Pointer[mf.Info]
}

// Info describes the decoder of the last rectangle decoded; zero before.
// Any goroutine.
func (d *mfRectDecoder) Info() mf.Info {
	if i := d.info.Load(); i != nil {
		return *i
	}
	return mf.Info{}
}

// Close releases all open decoder contexts.
func (d *mfRectDecoder) Close() error {
	for _, c := range d.contexts {
		c.dec.Close()
	}
	d.contexts = nil
	return nil
}

func (d *mfRectDecoder) decode(mode mf.Mode, r io.Reader, rect image.Rectangle, fb *image.RGBA) error {
	n, err := readU32(r)
	if err != nil {
		return err
	}
	flags, err := readU32(r)
	if err != nil {
		return err
	}
	if n > 64<<20 {
		return badFmt(d.name + " rectangle too large")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	if err := check(fb, rect); err != nil {
		return err
	}

	var ctx *mfRectContext
	if flags&mfResetAllContexts != 0 {
		d.Close()
		if n == 0 {
			return nil
		}
	} else if i := slices.IndexFunc(d.contexts, func(c *mfRectContext) bool { return c.rect == rect }); i >= 0 {
		ctx = d.contexts[i]
		if flags&mfResetContext != 0 {
			ctx.dec.Close()
			d.contexts = slices.Delete(d.contexts, i, i+1)
			ctx = nil
		}
	}
	if ctx == nil {
		if len(d.contexts) >= d.maxContexts {
			d.contexts[0].dec.Close()
			d.contexts = slices.Delete(d.contexts, 0, 1)
		}
		dec, err := mf.NewDecoder(d.codec, mode)
		if err != nil {
			return errors.Join(errors.New("decode: failed to create "+d.name+" context"), err)
		}
		ctx = &mfRectContext{rect, dec}
		d.contexts = append(d.contexts, ctx)
	}
	if n == 0 {
		return nil
	}

	d.t++
	frames, err := ctx.dec.Decode(data, d.t)
	info := ctx.dec.Info()
	d.info.Store(&info)
	if err != nil {
		return err
	}
	if len(frames) == 0 {
		return nil // parameter sets only, or the picture is still held
	}
	f := frames[len(frames)-1]
	if f.Rect.Dx() < rect.Dx() || f.Rect.Dy() < rect.Dy() {
		return badFmt(d.name + " frame is smaller than its rectangle")
	}
	w := rect.Dx() * 4
	for y := range rect.Dy() {
		o := fb.PixOffset(rect.Min.X, rect.Min.Y+y)
		copy(fb.Pix[o:o+w], f.Pix[y*f.Stride:])
	}
	return nil
}
