package platform

// Image helpers used by the capture path.
//
// They live here, with no build tag, because they are pure image logic and the two
// things that decide whether a screenshot is usable at all — "is this frame
// uniform, i.e. did the capture silently produce nothing" and "what size is the
// model actually shown" — are worth testing on any machine rather than only on a
// Windows box someone has to sit at.

import (
	"image"
	"math"

	xdraw "golang.org/x/image/draw"
)

// downscale shrinks an image so its longest edge is at most maxEdge, preserving
// the aspect ratio. It never enlarges: an image already within the limit comes
// back unchanged.
//
// The filter is CatmullRom rather than nearest-neighbour because a screenshot is
// downscaled by a non-integer factor and thin UI text turns to mush under
// nearest-neighbour sampling — the model then cannot read the very labels it is
// being asked to click.
func downscale(img image.Image, maxEdge int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	longest := w
	if h > longest {
		longest = h
	}
	if maxEdge <= 0 || longest <= maxEdge {
		return img
	}
	f := float64(maxEdge) / float64(longest)
	nw := int(math.Round(float64(w) * f))
	nh := int(math.Round(float64(h) * f))
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	// Pre-multiply is not needed: NRGBAOpaque already forced alpha to 255, so a
	// straight resample cannot pull dark fringes out of transparent edges.
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
	return dst
}

// isUniform reports whether every pixel is identical. On a real desktop that
// means the capture produced nothing, and saying so beats handing the model a
// black rectangle and letting it guess.
func isUniform(img image.Image) bool {
	b := img.Bounds()
	if b.Empty() {
		return true
	}
	r0, g0, b0, a0 := img.At(b.Min.X, b.Min.Y).RGBA()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			if r != r0 || g != g0 || bl != b0 || a != a0 {
				return false
			}
		}
	}
	return true
}
