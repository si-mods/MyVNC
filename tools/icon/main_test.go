// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"image"
	_ "image/png"
	"os"
	"path/filepath"
	"testing"
)

// The committed icons are the ones the code draws. Rounding may differ by a
// step between processors.
func TestIconsAreDrawn(t *testing.T) {
	for name, want := range icons() {
		got, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		a, _, err := image.Decode(bytes.NewReader(got))
		if err != nil {
			t.Fatal(err)
		}
		b, _, err := image.Decode(bytes.NewReader(want))
		if err != nil {
			t.Fatal(err)
		}
		if a.Bounds() != b.Bounds() {
			t.Fatalf("%s is %v, want %v; run: go run ./tools/icon", name, a.Bounds(), b.Bounds())
		}
		for y := range a.Bounds().Dy() {
			for x := range a.Bounds().Dx() {
				r1, g1, b1, a1 := a.At(x, y).RGBA()
				r2, g2, b2, a2 := b.At(x, y).RGBA()
				for _, d := range [][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}, {a1, a2}} {
					if max(d[0], d[1])-min(d[0], d[1]) > 2*0x101 {
						t.Fatalf("%s differs at %d, %d; run: go run ./tools/icon", name, x, y)
					}
				}
			}
		}
	}
}
