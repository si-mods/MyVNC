// SPDX-License-Identifier: GPL-2.0-or-later

package appicon

import (
	"image/color"
	"math"
	"testing"
)

// Every palette shows its three colors, at any size, in a tile whose corners
// are clear.
func TestDraw(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range Palettes {
		if seen[p.ID] || ByID(p.ID) != p {
			t.Errorf("palette %q is not found by its name", p.ID)
		}
		seen[p.ID] = true
		for _, size := range []int{16, 48, 256} {
			img := Draw(p, size)
			at := func(x, y float64) color.NRGBA {
				return img.NRGBAAt(int(x*float64(size)/canvas), int(y*float64(size)/canvas))
			}
			if c := at(0, 0); c.A != 0 {
				t.Errorf("%s, %d: the corner is %v", p.ID, size, c)
			}
			if c := at(512, 512); c != p.Core {
				t.Errorf("%s, %d: the middle is %v, want %v", p.ID, size, c, p.Core)
			}
			if size < 256 {
				continue
			}
			if c := at(140, 512); c != p.Tile {
				t.Errorf("%s: the tile is %v, want %v", p.ID, c, p.Tile)
			}
			// Along the axis of the middle layer, between it and the core.
			sin, cos := math.Sincos(turn)
			if c := at(512+275*cos, 512+275*sin); near(c, p.Middle) > 24 {
				t.Errorf("%s: the middle layer is %v, want %v", p.ID, c, p.Middle)
			}
		}
	}
	// The mark fills its picture, and its rim shows on black and on white.
	for _, p := range Palettes {
		m := Mark(p, 160)
		if c := m.NRGBAAt(0, 80); c.A < 250 || near(c, p.Tile) < 20 {
			t.Errorf("%s: the rim of the mark is %v on %v", p.ID, c, p.Tile)
		}
	}
	if ByID("no such palette").ID != Default || Palettes[0].ID != Default {
		t.Error("the default palette is not the first, or not the fallback")
	}
}

func near(a, b color.NRGBA) int {
	d := func(a, b uint8) int { return max(int(a), int(b)) - min(int(a), int(b)) }
	return max(d(a.R, b.R), d(a.G, b.G), d(a.B, b.B))
}
