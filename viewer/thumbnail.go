// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
)

// ThumbnailPath is where the last frame of server is kept, in dir.
func ThumbnailPath(dir, server string) string {
	return filepath.Join(dir, "thumbnails", keyHash([]byte(server))[:16]+".png")
}

// Thumbnail scales img down to at most 320 pixels wide, nearest pixel.
func Thumbnail(img *image.RGBA) *image.RGBA {
	b := img.Rect
	if b.Empty() {
		return nil
	}
	w := min(b.Dx(), 320)
	h := max(b.Dy()*w/b.Dx(), 1)
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			o := img.PixOffset(b.Min.X+x*b.Dx()/w, b.Min.Y+y*b.Dy()/h)
			copy(out.Pix[out.PixOffset(x, y):][:4], img.Pix[o:o+4])
		}
	}
	return out
}

// SaveThumbnail writes img as a PNG at path.
func SaveThumbnail(path string, img *image.RGBA) error {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadThumbnail reads the PNG at path; nil if there is none.
func LoadThumbnail(path string) image.Image {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return nil
	}
	return img
}
