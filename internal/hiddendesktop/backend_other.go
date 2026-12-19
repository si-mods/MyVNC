// SPDX-License-Identifier: GPL-2.0-or-later

//go:build !windows

package hiddendesktop

// NewPlatformBackend returns ErrUnsupportedPlatform on non-Windows systems.
func NewPlatformBackend(Options) (Backend, error) {
	return nil, ErrUnsupportedPlatform
}
