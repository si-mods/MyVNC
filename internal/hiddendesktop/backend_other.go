// SPDX-License-Identifier: GPL-2.0-or-later

//go:build !windows

package hiddendesktop

import "strings"

// NewPlatformBackend returns ErrUnsupportedPlatform on non-Windows systems.
func NewPlatformBackend(Options) (Backend, error) {
	return nil, ErrUnsupportedPlatform
}

// SplitCommand splits a command line at its spaces.
func SplitCommand(line string) []string { return strings.Fields(line) }
