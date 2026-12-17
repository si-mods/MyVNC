// SPDX-License-Identifier: GPL-2.0-or-later

//go:build darwin

package mf

// PixelBuffers tells that decoders here give pixel buffers (DecodeBuffer):
// VideoToolbox's CVPixelBuffers.
const PixelBuffers = true

// RetainPixelBuffer adds a reference to a pixel buffer (CFRetain); any
// goroutine.
func RetainPixelBuffer(ref uintptr) {
	if api, err := loadVT(); err == nil {
		api.cfRetain(ref)
	}
}

// ReleasePixelBuffer drops a reference to a pixel buffer (CFRelease); any
// goroutine.
func ReleasePixelBuffer(ref uintptr) {
	if api, err := loadVT(); err == nil {
		api.cfRelease(ref)
	}
}

// ReadPixelBuffer copies the planes of b, a 4:2:0 picture, into dst,
// locking it for reading (CVPixelBufferLockBaseAddress) meanwhile; any
// goroutine.
func ReadPixelBuffer(b PixelBuffer, dst *YUV420) error {
	api, err := loadVT()
	if err != nil {
		return err
	}
	_, err = api.readYUV(b.Ref, dst)
	return err
}
