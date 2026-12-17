// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rdp"
)

// mfH264 is an rdp.H264Decoder over an mf.Decoder, for the RDP graphics
// pipeline's H.264 surfaces. Only VideoToolbox gives the 4:2:0 pictures it
// needs (mf.Decoder.DecodeYUV), so only macOS registers it.
type mfH264 struct{ d *mf.Decoder }

func openMFH264() (rdp.H264Decoder, error) {
	d, err := mf.NewDecoder(mf.H264, mf.Auto)
	if err != nil {
		return nil, err
	}
	return mfH264{d}, nil
}

// Decode hands pic to the decoder as is: rdp.YUV420 and mf.YUV420 have the
// same fields, so no plane is copied.
func (m mfH264) Decode(au []byte, pic *rdp.YUV420) (bool, error) {
	return m.d.DecodeYUV(au, (*mf.YUV420)(pic))
}

func (m mfH264) Close() { m.d.Close() }
