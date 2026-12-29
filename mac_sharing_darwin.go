// SPDX-License-Identifier: GPL-2.0-or-later

package main

import "syscall"

// macSharingSupported reports whether this Mac can run the bundled host. The
// app itself runs on macOS 13 and must go on declaring that: the updater of
// the released versions does not check the system, so a higher minimum in
// mygo.json would replace the app on macOS 13 with one that cannot start.
func macSharingSupported() bool {
	v, err := syscall.Sysctl("kern.osproductversion")
	return err != nil || macOSCanShare(v)
}
