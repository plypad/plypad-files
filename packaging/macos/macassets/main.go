// Copyright (C) 2026 Plypad LLC
// SPDX-License-Identifier: AGPL-3.0-only
// Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

// macassets draws the images of the macOS build from the master icon.
//
//	macassets template <master.png> <out1x.png> <out2x.png>   menu bar template icon
//	macassets appicon  <master.png> <out.png>                  icon padded to Apple's grid
//	macassets dmgbg    <out1x.png> <out2x.png>                 disk image window background
//	macassets seticon  <file> <icon.icns>                      custom Finder icon for a file
//	macassets customicon <folder>                              show a volume's .VolumeIcon.icns
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	args := os.Args[2:]
	switch {
	case os.Args[1] == "template" && len(args) == 3:
		template(args[0], args[1], args[2])
	case os.Args[1] == "appicon" && len(args) == 2:
		appIcon(args[0], args[1])
	case os.Args[1] == "dmgbg" && len(args) == 2:
		writePNG(dmgBackground(1), args[0], png.DefaultCompression)
		writePNG(dmgBackground(2), args[1], png.DefaultCompression)
	case os.Args[1] == "seticon" && len(args) == 2:
		setFileIcon(args[0], args[1])
	case os.Args[1] == "customicon" && len(args) == 1:
		setCustomIconFlag(args[0])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: macassets template|appicon|dmgbg|seticon|customicon ...")
	os.Exit(2)
}

// Menu bar template icon.
//
// macOS keeps only the alpha channel of a template image and paints it in the menu
// bar's colour, so the image carries the white glyph of the master as alpha, without
// the blue plate, cropped to the glyph so it fills the icon like system items do.
const (
	plateMin     = 48           // min(r,g,b) of the plate colour (48,70,171)
	inkThreshold = 0.10         // drops the faint gradient of the plate
	menuIconPt   = 18           // 1x menu bar icon size
	inkMargin    = 1.0 / 18.0   // transparent border, relative to the icon size
	appIconFill  = 824.0 / 1024 // body of an app icon on Apple's grid
)

func template(master, out1x, out2x string) {
	src := decodePNG(master)
	b := src.Bounds()
	if b.Dx() != b.Dy() {
		fatal(fmt.Errorf("master must be square, got %dx%d", b.Dx(), b.Dy()))
	}
	n := b.Dx()
	alpha := make([]float64, n*n)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			r, g, bl, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			m := min(int(r>>8), int(g>>8), int(bl>>8))
			cov := math.Max(0, math.Min(1, float64(m-plateMin)/float64(255-plateMin)))
			v := cov * float64(a>>8) / 255
			if v < inkThreshold {
				v = 0
			}
			alpha[y*n+x] = v
		}
	}
	alpha, n = cropToInk(alpha, n)
	writePNG(scaleAlpha(alpha, n, menuIconPt), out1x, png.DefaultCompression)
	writePNG(scaleAlpha(alpha, n, menuIconPt*2), out2x, png.DefaultCompression)
}

// cropToInk trims transparent rows and columns and centres the rest in a square.
func cropToInk(a []float64, n int) ([]float64, int) {
	minX, minY, maxX, maxY := n, n, -1, -1
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if a[y*n+x] > 0 {
				minX, maxX = min(minX, x), max(maxX, x)
				minY, maxY = min(minY, y), max(maxY, y)
			}
		}
	}
	if maxX < 0 {
		return a, n
	}
	w, h := maxX-minX+1, maxY-minY+1
	side := max(w, h)
	out := make([]float64, side*side)
	offX, offY := (side-w)/2, (side-h)/2
	for y := 0; y < h; y++ {
		copy(out[(y+offY)*side+offX:(y+offY)*side+offX+w], a[(minY+y)*n+minX:(minY+y)*n+minX+w])
	}
	return out, side
}

// scaleAlpha area-averages the coverage map to size x size, as black with alpha.
func scaleAlpha(src []float64, n, size int) *image.NRGBA {
	inset := int(math.Round(float64(size) * inkMargin))
	inner := size - 2*inset
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	scale := float64(n) / float64(inner)
	for oy := 0; oy < inner; oy++ {
		y0, y1 := float64(oy)*scale, float64(oy+1)*scale
		for ox := 0; ox < inner; ox++ {
			x0, x1 := float64(ox)*scale, float64(ox+1)*scale
			sum, wsum := 0.0, 0.0
			for y := int(y0); y < int(math.Ceil(y1)) && y < n; y++ {
				wy := overlap(float64(y), float64(y+1), y0, y1)
				for x := int(x0); x < int(math.Ceil(x1)) && x < n; x++ {
					w := wy * overlap(float64(x), float64(x+1), x0, x1)
					sum += src[y*n+x] * w
					wsum += w
				}
			}
			v := 0.0
			if wsum > 0 {
				v = sum / wsum
			}
			dst.SetNRGBA(ox+inset, oy+inset, color.NRGBA{A: uint8(v*255 + 0.5)})
		}
	}
	return dst
}

func overlap(a0, a1, b0, b1 float64) float64 {
	return math.Max(0, math.Min(a1, b1)-math.Max(a0, b0))
}

// appIcon pads the master so its visible part fills Apple's 824/1024 icon body. The
// pixels are copied, not resampled: sips scales the result for each icon size.
func appIcon(master, out string) {
	src := decodePNG(master)
	b := src.Bounds()
	minX, minY, maxX, maxY := b.Dx(), b.Dy(), -1, -1
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			if _, _, _, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA(); a>>8 > 8 {
				minX, maxX = min(minX, x), max(maxX, x)
				minY, maxY = min(minY, y), max(maxY, y)
			}
		}
	}
	if maxX < 0 {
		fatal(fmt.Errorf("master is fully transparent"))
	}
	w, h := maxX-minX+1, maxY-minY+1
	side := int(math.Round(float64(max(w, h)) / appIconFill))
	dst := image.NewNRGBA(image.Rect(0, 0, side, side))
	offX, offY := (side-w)/2, (side-h)/2
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBAModel.Convert(src.At(b.Min.X+minX+x, b.Min.Y+minY+y)).(color.NRGBA)
			dst.SetNRGBA(offX+x, offY+y, c)
		}
	}
	writePNG(dst, out, png.BestCompression)
}

// Disk image background: a light gradient and an arrow from the app icon to the
// Applications folder. Positions match the Finder layout in build.sh: a 640x400
// window with the icons centred at (160, 205) and (480, 205).
const (
	bgW, bgH  = 640, 400
	arrowY    = 205.0
	arrowX0   = 258.0
	arrowX1   = 388.0
	shaftHalf = 5.0
	headLen   = 34.0
	headHalf  = 19.0
)

var brand = color.NRGBA{48, 70, 171, 255}

func dmgBackground(scale int) *image.NRGBA {
	w, h := bgW*scale, bgH*scale
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		t := float64(y) / float64(h-1)
		c := color.NRGBA{uint8(255 - 12*t), uint8(255 - 9*t), uint8(255 - 3*t), 255}
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	s := float64(scale)
	x0, x1, cy := arrowX0*s, arrowX1*s, arrowY*s
	sh, hh := shaftHalf*s, headHalf*s
	shaftEnd := x1 - headLen*s
	inArrow := func(px, py float64) bool {
		switch {
		case px >= x0 && px <= shaftEnd:
			if px < x0+sh {
				return math.Hypot(x0+sh-px, py-cy) <= sh
			}
			return math.Abs(py-cy) <= sh
		case px > shaftEnd && px <= x1:
			return math.Abs(py-cy) <= hh*(x1-px)/(x1-shaftEnd)
		}
		return false
	}
	for y := int(cy - hh - 2); y < int(cy+hh+2); y++ {
		for x := int(x0 - 2); x < int(x1+2); x++ {
			hits := 0
			for sy := 0; sy < 4; sy++ {
				for sx := 0; sx < 4; sx++ {
					if inArrow(float64(x)+(float64(sx)+0.5)/4, float64(y)+(float64(sy)+0.5)/4) {
						hits++
					}
				}
			}
			if hits == 0 {
				continue
			}
			a := float64(hits) / 16 * 0.46
			d := img.NRGBAAt(x, y)
			img.SetNRGBA(x, y, color.NRGBA{
				uint8(float64(d.R)*(1-a) + float64(brand.R)*a),
				uint8(float64(d.G)*(1-a) + float64(brand.G)*a),
				uint8(float64(d.B)*(1-a) + float64(brand.B)*a),
				255,
			})
		}
	}
	return img
}

func decodePNG(path string) image.Image {
	f, err := os.Open(path)
	if err != nil {
		fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		fatal(err)
	}
	return img
}

func writePNG(img image.Image, path string, level png.CompressionLevel) {
	f, err := os.Create(path)
	if err != nil {
		fatal(err)
	}
	enc := png.Encoder{CompressionLevel: level}
	if err := enc.Encode(f, img); err != nil {
		fatal(err)
	}
	if err := f.Close(); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "macassets:", err)
	os.Exit(1)
}
