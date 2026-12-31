// SPDX-License-Identifier: GPL-2.0-or-later

// Package appicon draws MyVNC's icon: a screen in a screen in a screen, as a
// remote desktop shows one that looks back at itself. The two inner ones are
// as soft as pebbles, each turned by 30° more and smaller than the one around
// it. Every icon the app has comes from here, in any size and palette.
package appicon

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"slices"
)

// Palette is the colors of the three layers, from the outside in.
type Palette struct {
	ID                 string
	Tile, Middle, Core color.NRGBA
}

// Default is the palette of the packaged app.
const Default = "candy"

// Palettes are the palettes to choose from, the default first.
var Palettes = []Palette{
	{Default, rgb(0xffd2e4), rgb(0xff6fa3), rgb(0x6a3df0)},
	{"berry", rgb(0x5b3df0), rgb(0xf0559f), rgb(0xffd36b)},
	{"brand", rgb(0x4a6cf7), rgb(0xa78bfa), rgb(0xffffff)},
	{"sunset", rgb(0xe8384f), rgb(0xff8f4a), rgb(0xffe9b8)},
	{"ocean", rgb(0x0b3a75), rgb(0x18a8c4), rgb(0xc8f7e4)},
	{"forest", rgb(0x0f5c4a), rgb(0x5cc26b), rgb(0xf7f0a6)},
	{"night", rgb(0x17152e), rgb(0x7a5cff), rgb(0xffb3d9)},
	{"ink", rgb(0x17171a), rgb(0x8d8d96), rgb(0xffffff)},
}

func rgb(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}
}

// ByID is the palette called id, or the default.
func ByID(id string) Palette {
	if i := slices.IndexFunc(Palettes, func(p Palette) bool { return p.ID == id }); i >= 0 {
		return Palettes[i]
	}
	return Palettes[0]
}

// The geometry, on a canvas of 1024. The tile leaves the margin that macOS
// icons have.
const (
	canvas     = 1024
	half       = 412 // half a side of the tile
	tileRadius = 243
	softRadius = 410 // of the inner layers, nearly half a side
	turn       = math.Pi / 6
	shrink     = 0.7

	// Corners are superellipses, which bend into the sides without a break.
	power = 2.667

	shadowReach   = 34
	shadowOpacity = 0.26
)

var (
	shadowColor = rgb(0x1b0a4a)
	rimColor    = rgb(0x808080)
)

// layer is the distance of a point, from the middle of the canvas, to the
// edge of the nth layer: negative inside.
func layer(x, y float64, n int, radius float64) float64 {
	k := math.Pow(shrink, float64(n))
	sin, cos := math.Sincos(turn * float64(n))
	u := math.Abs(x*cos+y*sin)/k - (half - radius)
	v := math.Abs(y*cos-x*sin)/k - (half - radius)
	d := min(max(u, v), 0)
	if u, v = max(u, 0), max(v, 0); u > 0 && v > 0 {
		d += math.Pow(math.Pow(u, power)+math.Pow(v, power), 1/power)
	} else {
		d += u + v
	}
	return (d - radius) * k
}

// each calls at for every pixel of an icon of size, with its place from the
// middle of the canvas and how much of the canvas it is wide.
func each(size int, at func(x, y, px float64) color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	px := canvas / float64(size)
	for j := range size {
		for i := range size {
			img.SetNRGBA(i, j, at((float64(i)+0.5)*px-canvas/2, (float64(j)+0.5)*px-canvas/2, px))
		}
	}
	return img
}

// cover is how much of a pixel px wide is inside an edge d away.
func cover(d, px float64) float64 { return min(max(0.5-d/px, 0), 1) }

func mix(a, b color.NRGBA, t float64) color.NRGBA {
	f := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + (float64(b)-float64(a))*t)) }
	return color.NRGBA{R: f(a.R, b.R), G: f(a.G, b.G), B: f(a.B, b.B), A: 255}
}

// Draw draws the icon in the colors of p, size pixels wide and high.
func Draw(p Palette, size int) *image.NRGBA { return draw(p, size, 1, 0) }

// Mark draws the icon for the app's own views: without the margin, and with a
// faint rim that keeps a tile apart from a background of about its color.
func Mark(p Palette, size int) *image.NRGBA { return draw(p, size, 2.0*half/canvas, 24) }

// draw draws the part of the canvas that zoom leaves, with a rim as wide.
func draw(p Palette, size int, zoom, rim float64) *image.NRGBA {
	return each(size, func(x, y, px float64) color.NRGBA {
		x, y, px = x*zoom, y*zoom, px*zoom
		edge := layer(x, y, 0, tileRadius)
		tile := cover(edge, px)
		if tile == 0 {
			return color.NRGBA{}
		}
		c := p.Tile
		for n, fill := range []color.NRGBA{p.Middle, p.Core} {
			d := layer(x, y, n+1, softRadius)
			// The shadow fades out as a blur does.
			shade := 0.5 * math.Erfc(d/(shadowReach/2*math.Sqrt2))
			c = mix(c, shadowColor, shadowOpacity*shade)
			c = mix(c, fill, cover(d, px))
		}
		if rim > 0 {
			c = mix(c, rimColor, 0.4*(1-cover(edge+rim, px)))
		}
		c.A = uint8(math.Round(255 * tile))
		return c
	})
}

// Tray draws the icon of the macOS menu bar, black for the system to tint:
// the outline of the tile, and the core.
func Tray(size int) *image.NRGBA {
	// It fills the canvas, and its line is as thick as the bar's other icons'.
	const zoom, line = 0.86, 84
	return each(size, func(x, y, px float64) color.NRGBA {
		x, y, px = x*zoom, y*zoom, px*zoom
		outer := layer(x, y, 0, tileRadius)
		a := cover(outer, px) - cover(outer+line, px)
		a = max(a, cover(layer(x, y, 2, softRadius)-18, px))
		return color.NRGBA{A: uint8(math.Round(255 * a))}
	})
}

// PNG encodes img.
func PNG(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err) // only for a size that is no image's
	}
	return b.Bytes()
}
