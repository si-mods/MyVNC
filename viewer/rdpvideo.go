// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rdp"
)

// mfH264 is an rdp.H264Decoder over an mf.Decoder, for the RDP graphics
// pipeline's H.264 surfaces. VideoToolbox and Media Foundation give the
// 4:2:0 pictures it needs (mf.Decoder.DecodeYUV). Only macOS registers it
// in the app: on Windows the app uses the native RDP control, and only
// cmd/rdpprobe uses it.
type mfH264 struct{ d *mf.Decoder }

// OpenMFH264 opens an rdp.H264Decoder on the platform's decoder, on the GPU
// when one decodes the stream; for rdp.SetH264Decoder.
func OpenMFH264() (rdp.H264Decoder, error) {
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
