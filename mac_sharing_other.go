//go:build !darwin

// SPDX-License-Identifier: GPL-2.0-or-later

package main

func macSharingSupported() bool { return false }
