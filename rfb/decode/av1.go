// AV1 rectangle decoding for a future screen-content transport.
// SPDX-License-Identifier: GPL-2.0-or-later

package decode

import (
	"image"
	"io"
	"sync"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/pixel"
)

// EncAV1 is a private encoding number for AV1 rectangles: u32 length,
// u32 flags and that many bytes of an AV1 sample. No stock RFB server
// sends it; it exists for a future native transport.
const EncAV1 = 51

const (
	av1ResetContext     = mfResetContext
	av1ResetAllContexts = mfResetAllContexts
	maxAV1Contexts      = 16
)

// AV1Available reports whether Media Foundation has an AV1 decoder here.
var AV1Available = sync.OnceValue(func() bool { return mfCodecAvailable(mf.AV1) })

// AV1 decodes the same rectangle framing as H264, one decoder per
// rectangle, up to maxAV1Contexts.
type AV1 struct {
	Mode mf.Mode
	mfRectDecoder
}

func (a *AV1) Decode(r io.Reader, rect image.Rectangle, _ *pixel.Format, fb *image.RGBA) error {
	a.codec = mf.AV1
	a.maxContexts = maxAV1Contexts
	a.name = "AV1"
	return a.decode(a.Mode, r, rect, fb)
}
