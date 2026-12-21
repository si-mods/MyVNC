//go:build !windows

// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"os"
	"syscall"
)

func terminateMacHostProcess(p *os.Process) {
	_ = p.Signal(syscall.SIGTERM)
}
