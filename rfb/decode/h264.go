// Derived from TigerVNC common/rfb/H264Decoder.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2021 Vladimir Sukhonosov
// Copyright (C) 2021 Martins Mozeiko
// Ported to Go by the MyVNC authors, 2026.

package decode

import (
	"image"
	"io"
	"sync"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/pixel"
)

// EncH264 is TigerVNC's H.264 encoding.
const EncH264 = 50

const (
	h264ResetContext     = mfResetContext
	h264ResetAllContexts = mfResetAllContexts
	maxH264Contexts      = 64
)

// H264Available reports whether H.264 decodes here: on Windows (Media
// Foundation) and macOS (VideoToolbox), where a decoder is present. New lists
// H264 only then.
var H264Available = sync.OnceValue(func() bool { return mfCodecAvailable(mf.H264) })

// H264 is the H.264 encoding (50): each rectangle is a u32 length, u32
// flags and that many bytes of Annex B stream. Every distinct rectangle
// is a stream of its own, with its own decoder, up to 64; flag 1 resets
// the rectangle's stream, flag 2 all of them. Close releases them.
type H264 struct {
	Mode mf.Mode // where to decode
	mfRectDecoder
}

func (h *H264) Decode(r io.Reader, rect image.Rectangle, _ *pixel.Format, fb *image.RGBA) error {
	h.codec = mf.H264
	h.maxContexts = maxH264Contexts
	h.name = "H.264"
	return h.decode(h.Mode, r, rect, fb)
}
