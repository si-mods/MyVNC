// Local picture rotation, so a viewer can show a landscape desktop on a
// portrait display (PiKVM's Orientation).
// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"image"
	"unsafe"
)

// rotateImage copies src into dst rotated clockwise by deg (0, 90, 180
// or 270), allocating dst when its size does not match. It returns dst.
// Uses direct uint32 pixel views and 32x32 cache-blocked transposes for
// 90° and 270° to avoid bounds-check and TLB-thrashing overhead.
func rotateImage(dst, src *image.RGBA, deg int) *image.RGBA {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := sw, sh
	if deg%180 != 0 {
		dw, dh = sh, sw
	}
	if dst == nil || dst.Rect.Dx() != dw || dst.Rect.Dy() != dh {
		dst = image.NewRGBA(image.Rect(0, 0, dw, dh))
	}
	if sw == 0 || sh == 0 {
		return dst
	}
	if deg == 0 {
		if src.Stride == dst.Stride && len(src.Pix) == len(dst.Pix) {
			copy(dst.Pix, src.Pix)
		} else {
			n := sw * 4
			for y := 0; y < sh; y++ {
				copy(dst.Pix[y*dst.Stride:y*dst.Stride+n], src.Pix[y*src.Stride:y*src.Stride+n])
			}
		}
		return dst
	}
	sp32 := unsafe.Slice((*uint32)(unsafe.Pointer(&src.Pix[0])), len(src.Pix)/4)
	dp32 := unsafe.Slice((*uint32)(unsafe.Pointer(&dst.Pix[0])), len(dst.Pix)/4)
	ss, ds := src.Stride/4, dst.Stride/4
	const tile = 32
	switch deg {
	case 180:
		for y := 0; y < sh; y++ {
			sRow := sp32[y*ss : y*ss+sw]
			dRow := dp32[(sh-1-y)*ds : (sh-1-y)*ds+sw]
			for i, j := 0, sw-1; i < sw; i, j = i+1, j-1 {
				dRow[j] = sRow[i]
			}
		}
	case 90:
		// Write contiguously along dst rows (varying y in inner loop) so stores
		// hit sequential cache lines instead of striding by ds per pixel.
		for tx := 0; tx < sw; tx += tile {
			xe := min(tx+tile, sw)
			for ty := 0; ty < sh; ty += tile {
				ye := min(ty+tile, sh)
				for x := tx; x < xe; x++ {
					dRow := dp32[x*ds : x*ds+sh]
					for y := ty; y < ye; y++ {
						dRow[sh-1-y] = sp32[y*ss+x]
					}
				}
			}
		}
	case 270:
		// Write contiguously along dst rows (varying y in inner loop).
		for tx := 0; tx < sw; tx += tile {
			xe := min(tx+tile, sw)
			for ty := 0; ty < sh; ty += tile {
				ye := min(ty+tile, sh)
				for x := tx; x < xe; x++ {
					dRow := dp32[(sw-1-x)*ds : (sw-1-x)*ds+sh]
					for y := ty; y < ye; y++ {
						dRow[y] = sp32[y*ss+x]
					}
				}
			}
		}
	}
	return dst
}

// unrotatePoint maps a point of the rotated picture (dw×dh) back to the
// source picture that rotateImage turned clockwise by deg.
func unrotatePoint(x, y, dw, dh, deg int) (int, int) {
	switch deg {
	case 90:
		// Display is dh×dw; dst(x,y) = src(y, dw-1-x).
		return y, dw - 1 - x
	case 180:
		return dw - 1 - x, dh - 1 - y
	case 270:
		// Display is dh×dw; dst(x,y) = src(dh-1-y, x).
		return dh - 1 - y, x
	}
	return x, y
}
