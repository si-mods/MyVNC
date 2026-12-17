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

// mfH264Buffers is an mfH264 that leaves its pictures in VideoToolbox's
// pixel buffers (rdp.H264BufferDecoder), which the GPU reads without a
// copy.
type mfH264Buffers struct{ mfH264 }

// OpenMFH264 opens an rdp.H264Decoder on the platform's decoder, on the GPU
// when one decodes the stream; for rdp.SetH264Decoder. Where the decoder
// gives pixel buffers (mf.PixelBuffers) it is an rdp.H264BufferDecoder.
func OpenMFH264() (rdp.H264Decoder, error) {
	d, err := mf.NewDecoder(mf.H264, mf.Auto)
	if err != nil {
		return nil, err
	}
	if mf.PixelBuffers {
		return mfH264Buffers{mfH264{d}}, nil
	}
	return mfH264{d}, nil
}

// Decode hands pic to the decoder as is: rdp.YUV420 and mf.YUV420 have the
// same fields, so no plane is copied.
func (m mfH264) Decode(au []byte, pic *rdp.YUV420) (bool, error) {
	return m.d.DecodeYUV(au, (*mf.YUV420)(pic))
}

func (m mfH264) Close() { m.d.Close() }

// DecodeBuffer is rdp.H264BufferDecoder's.
func (m mfH264Buffers) DecodeBuffer(au []byte) (rdp.PixelBuffer, bool, error) {
	b, ok, err := m.d.DecodeBuffer(au)
	if err != nil || !ok {
		return rdp.PixelBuffer{}, false, err
	}
	return rdp.PixelBuffer{Handle: b.Ref, Width: b.Width, Height: b.Height, Ops: mfPixelBuffers{}}, true, nil
}

// mfPixelBuffers are rdp.PixelBufferOps over package mf's.
type mfPixelBuffers struct{}

func (mfPixelBuffers) Retain(h uintptr)  { mf.RetainPixelBuffer(h) }
func (mfPixelBuffers) Release(h uintptr) { mf.ReleasePixelBuffer(h) }

func (mfPixelBuffers) ReadPlanes(h uintptr, w, hh int, dst *rdp.YUV420) error {
	return mf.ReadPixelBuffer(mf.PixelBuffer{Ref: h, Width: w, Height: hh}, (*mf.YUV420)(dst))
}
