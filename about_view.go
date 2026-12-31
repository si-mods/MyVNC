// The About page of the settings: the version, the source code and the
// license texts, which are in the executable as the portable app is one file.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	_ "embed"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
)

const sourceURL = "https://github.com/si-mods/MyVNC"

var (
	//go:embed LICENSE
	gpl2Text string
	//go:embed LICENSES/GPL-3.0.txt
	gpl3Text string
	//go:embed LICENSES/Apache-2.0.txt
	apache2Text string
	//go:embed THIRD_PARTY_NOTICES.txt
	noticesText string
)

// licenseTexts are the texts the About page shows, the first at first.
var licenseTexts = []struct {
	name func() string
	text string
}{
	{locales.ThirdPartyNotices, noticesText},
	{func() string { return "GNU GPL 2.0" }, gpl2Text},
	{func() string { return "GNU GPL 3.0" }, gpl3Text},
	{func() string { return "Apache License 2.0" }, apache2Text},
}

// aboutView is the About page. It shows one license text at a time, in a
// text area of a set height, which lays out only the lines in view.
func (a *app) aboutView(k *colors) {
	settingNote(k, locales.LicenseSummary())
	settingGroup(k, "", func() {
		settingRow(k, appName, locales.AppVersion(a.version), func() {
			ui.Link(locales.SourceCode(), sourceURL).Style(s.FontSize(scaled(12.5)))
		})
		settingStackState(k, locales.Licenses(), "", nil, func() {
			var shown int
			var choices []int
			for i := range licenseTexts {
				choices = append(choices, i)
			}
			selectOf(a, &shown, choices, func(i int) string { return licenseTexts[i].name() }, nil).Label(locales.Licenses())
			keyed(a, func() int { return shown }, func(i int) {
				ui.TextArea(ui.NewSignal(licenseTexts[i].text)).ReadOnly(true).
					Label(licenseTexts[i].name()).
					Style(s.Height(scaled(360)), s.FontSize(scaled(12)))
			})
		})
	})
}
