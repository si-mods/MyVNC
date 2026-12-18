// SPDX-License-Identifier: GPL-2.0-or-later

//go:build !darwin

package mf

// PixelBuffers tells that decoders here give pixel buffers (DecodeBuffer):
// VideoToolbox's, on macOS, alone do.
const PixelBuffers = false

// RetainPixelBuffer adds a reference to a pixel buffer; none exist here.
func RetainPixelBuffer(uintptr) {}

// ReleasePixelBuffer drops a reference to a pixel buffer; none exist here.
func ReleasePixelBuffer(uintptr) {}

// ReadPixelBuffer copies a pixel buffer's planes; none exist here.
func ReadPixelBuffer(PixelBuffer, *YUV420) error { return ErrNoPixelBuffer }
