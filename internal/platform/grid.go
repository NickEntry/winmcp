package platform

import (
	"image"
	"image/color"
	"image/draw"
	"strconv"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// DrawGrid overlays a labelled coordinate grid on an image and returns a new image.
//
// It exists to remove the largest source of wrong clicks in a vision-driven tool:
// the model looks at a RENDERED picture, which the client may have scaled to fit a
// window, so coordinates estimated by eye belong to that rendered size rather than to
// the image's real pixels. A factor of 1.2 in the renderer turns every estimate into
// a click 20% off, and nothing about the picture says so.
//
// A labelled grid puts the answer in the picture itself: the line marked 800 is at
// x=800, whatever size the picture is being displayed at. The overlay is drawn in the
// image's own pixel space, so a feature sitting on the 800 line is at x=800 no matter
// how the renderer scales the result.
//
// step is the spacing in pixels; a value <= 0 selects a default that yields roughly
// eight to twelve divisions across the image.
// It returns *image.NRGBA rather than image.Image because that is always what it
// builds, and a caller inspecting the result should not have to assert.
func DrawGrid(img image.Image, step int) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 0, 0))
	}
	if step <= 0 {
		// About ten divisions on the long edge, rounded to a readable number.
		longest := w
		if h > longest {
			longest = h
		}
		step = roundStep(longest / 10)
	}

	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)

	line := color.NRGBA{0x2f, 0x6f, 0xeb, 0x80}  // blue, partly transparent
	major := color.NRGBA{0x2f, 0x6f, 0xeb, 0xd0} // every fifth line is stronger
	labelBG := color.NRGBA{0x00, 0x00, 0x00, 0xb0}

	// Dash pattern keeps the grid from hiding the very text it is drawn over.
	const on, off = 6, 6
	dash := func(i int) bool { return (i/(on+off))%2 == 0 || (i%(on+off)) < on }

	for x := 0; x < w; x += step {
		c := line
		if (x/step)%5 == 0 {
			c = major
		}
		for y := 0; y < h; y++ {
			if dash(y) {
				dst.SetNRGBA(x, y, c)
			}
		}
		drawLabel(dst, strconv.Itoa(x), x+2, 11, labelBG)
	}
	for y := 0; y < h; y += step {
		c := line
		if (y/step)%5 == 0 {
			c = major
		}
		for x := 0; x < w; x++ {
			if dash(x) {
				dst.SetNRGBA(x, y, c)
			}
		}
		drawLabel(dst, strconv.Itoa(y), 2, y-2, labelBG)
	}
	return dst
}

// drawLabel writes a small coordinate label with a dark backing plate so it stays
// readable over both light and dark content.
func drawLabel(dst *image.NRGBA, text string, x, y int, bg color.NRGBA) {
	face := basicfont.Face7x13
	adv := font.MeasureString(face, text).Ceil()
	if adv <= 0 {
		return
	}
	b := dst.Bounds()
	// The plate: two pixels of padding around the glyphs.
	for py := y - 10; py < y+2; py++ {
		for px := x - 2; px < x+adv+2; px++ {
			if px < b.Min.X || px >= b.Max.X || py < b.Min.Y || py >= b.Max.Y {
				continue
			}
			i := dst.PixOffset(px, py)
			dst.Pix[i+0] = bg.R
			dst.Pix[i+1] = bg.G
			dst.Pix[i+2] = bg.B
			dst.Pix[i+3] = bg.A
		}
	}
	d := font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(color.NRGBA{0xff, 0xff, 0xff, 0xff}),
		Face: face,
		Dot:  fixed.P(x, y),
	}
	d.DrawString(text)
}

// roundStep snaps a raw spacing to a readable 1/2/5 x power-of-ten value, so the
// labels read 100, 200, 500 rather than 137, 274, 411.
func roundStep(v int) int {
	if v < 10 {
		return 10
	}
	p := 1
	for p*10 <= v {
		p *= 10
	}
	switch {
	case v < 2*p:
		return p
	case v < 5*p:
		return 2 * p
	default:
		return 5 * p
	}
}
