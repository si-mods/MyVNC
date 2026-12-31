// SPDX-License-Identifier: GPL-2.0-or-later

// Command icon writes the icons the app is packaged with, from
// internal/appicon. Run it from the root of the repository after a change of
// the drawing:
//
//	go run ./tools/icon
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/si-mods/MyVNC/internal/appicon"
)

// icons are the files, by name, in the root of the repository.
func icons() map[string][]byte {
	return map[string][]byte{
		"resources/icon.png": appicon.PNG(appicon.Draw(appicon.ByID(appicon.Default), 1024)),
		"resources/tray.png": appicon.PNG(appicon.Tray(36)),
	}
}

func main() {
	for name, b := range icons() {
		if err := os.WriteFile(filepath.FromSlash(name), b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "icon:", err)
			os.Exit(1)
		}
	}
}
