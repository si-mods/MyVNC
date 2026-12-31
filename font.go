// The app's font, Noob Sans: the Latin of Allo with the Chinese of LXGW 975
// Yuan. The files in fonts are those of https://github.com/LVtomatoJ/noob
// (app/fonts, commit 2eeb5e2), converted from WOFF2 to TrueType, which is what
// MyGo reads, and otherwise unchanged. LICENSES/NoobSans-OFL.txt is their
// license.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	_ "embed"
	"log"
	"sync"

	"github.com/egoist/mygo/ui"
)

const fontFamily = "Noob Sans"

var (
	//go:embed fonts/NoobSans-Regular.ttf
	fontRegular []byte
	//go:embed fonts/NoobSans-Medium.ttf
	fontMedium []byte
	//go:embed fonts/NoobSans-Bold.ttf
	fontBold []byte
)

// appFont registers the app's font as the first window needs it, and returns
// its family: "", the system's font, if it cannot. Characters it does not
// have come from the system's fonts.
var appFont = sync.OnceValue(func() string {
	for _, data := range [][]byte{fontRegular, fontMedium, fontBold} {
		if err := ui.RegisterFont(data, fontFamily); err != nil {
			log.Print("font: ", err)
			return ""
		}
	}
	return fontFamily
})
