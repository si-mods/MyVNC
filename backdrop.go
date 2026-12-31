// The windows' background: a gradient in the colors of the app's icon.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/appicon"
)

// backdrop is the gradient of a window's background from top to bottom, with
// a tint of its end toward the right. The colors are "#rrggbb".
type backdrop [4]string

// backdrops are the backgrounds of a light and a dark window by the icon's
// palette.
var backdrops = map[string][2]backdrop{
	"candy":  {{"#ffe4ef", "#fbe1f1", "#eee3fc", "#e2ddfe"}, {"#381a2c", "#2d1a35", "#221b3a", "#1c193e"}},
	"berry":  {{"#ebe4ff", "#fbe2f0", "#ffe6e6", "#fff0d2"}, {"#251a45", "#311a33", "#331e28", "#2c2417"}},
	"brand":  {{"#e2e9ff", "#e6e6ff", "#ebe5ff", "#f0e8ff"}, {"#182348", "#1e1f42", "#241f40", "#271f3a"}},
	"sunset": {{"#ffe4e6", "#ffe4da", "#ffead2", "#fff3d8"}, {"#3a1a21", "#341e1a", "#2e2018", "#2b2517"}},
	"ocean":  {{"#dcebfa", "#d9f1f7", "#dcf5f2", "#e2f8ec"}, {"#10233f", "#112a3a", "#112d33", "#142c29"}},
	"forest": {{"#dff2e6", "#e3f4dd", "#ecf6d8", "#f6f6d6"}, {"#12291f", "#19291a", "#212917", "#292817"}},
}

// backdropOf is the background that goes with the icon's palette called id.
func backdropOf(id string, dark bool) backdrop {
	b := backdrops[appicon.ByID(id).ID]
	if dark {
		return b[1]
	}
	return b[0]
}

// firstBackground is what a window shows until it draws its first frame.
func (a *app) firstBackground() string {
	return fmt.Sprintf("light-dark(%s, %s)", backdropOf(a.cfg.AppIcon, false)[1], backdropOf(a.cfg.AppIcon, true)[1])
}

// rootBackground is the color under everything in a window.
func (a *app) rootBackground() func() s.Color {
	return func() s.Color {
		a.rev.Get()
		return pair(s.Hex(backdropOf(a.cfg.AppIcon, false)[3]), s.Hex(backdropOf(a.cfg.AppIcon, true)[3]))
	}
}

// paintBackground paints a window's background, for the appearance the
// painter's theme is.
func (a *app) paintBackground(p *ui.Painter, r ui.Rect) {
	a.rev.Get()
	b := backdropOf(a.cfg.AppIcon, p.Theme().Dark)
	y := r.Y
	for i, part := range []float32{0.38, 0.32, 0.3} {
		h := r.H * part
		p.FillGradient(ui.Rect{X: r.X, Y: y, W: r.W, H: min(h+1, r.Y+r.H-y)}, ui.LinearGradient{From: s.Hex(b[i]), To: s.Hex(b[i+1]), Angle: 180, Oklab: true}, 0)
		y += h
	}
	end := s.Hex(b[3])
	p.FillGradient(r, ui.LinearGradient{From: end.Alpha(0), To: end.Alpha(0.35), Angle: 90, Start: 0.35, End: 1, Oklab: true}, 0)
}
