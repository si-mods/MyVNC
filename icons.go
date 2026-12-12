// The app's icons: Lucide's, embedded as SVG files (ISC, see
// assets/icons/LICENSE).
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"embed"
	"sync"

	"github.com/egoist/mygo/ui"
)

//go:embed assets/icons/*.svg
var iconFiles embed.FS

var (
	svgMu sync.RWMutex
	svgs  = map[string]*ui.SVG{}
)

// icon returns the embedded icon name, as "settings" for settings.svg.
func icon(name string) *ui.SVG {
	svgMu.RLock()
	if s, ok := svgs[name]; ok {
		svgMu.RUnlock()
		return s
	}
	svgMu.RUnlock()

	data, err := iconFiles.ReadFile("assets/icons/" + name + ".svg")
	if err != nil {
		panic(err)
	}
	s := ui.MustParseSVG(data)

	svgMu.Lock()
	svgs[name] = s
	svgMu.Unlock()
	return s
}
