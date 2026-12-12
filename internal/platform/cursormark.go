package platform

// Marking the pointer on a screenshot.
//
// The picture a model receives does not contain the pointer unless the capture was
// forced through GDI with ShowCursor, and forcing GDI costs the duplication path —
// which is the one that works on a hardware-accelerated fullscreen game. So instead of
// asking the capture for the cursor, the cursor's position is read separately and a
// mark is drawn on top. Reading costs nothing and changes no behaviour.
//
// This is deliberately not "draw the pointer". A drawn arrow would be a picture of
// where the pointer was at some moment the model cannot verify, and the whole reason a
// model gets this picture is to check the pointer's position. A crosshair plus a
// magnified inset says "the system reports the pointer here", which is what is
// actually known.
//
// Everything here is pure image arithmetic, so it is tested on Linux like the grid is.

import (
	"image"
	"image/color"
	"image/draw"
	"strconv"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// CursorMark describes where to draw the pointer mark.
type CursorMark struct {
	// X, Y are in the coordinate space of the image being marked: model pixels, not
	// screen pixels. The caller converts; this function knows nothing about monitors.
	X, Y int
	// Visible is whether the system reports the cursor as showing. A pointer can be
	// present but hidden — a game that drew its own crosshair and hid the system one
	// looks identical to a capture that lost the cursor, unless this is said out loud.
	Visible bool
	// ZoomRadius is the half-size of the magnified inset, in source pixels. 0 disables
	// the inset.
	ZoomRadius int
	// ZoomScale multiplies the inset. 2 makes a 75px radius fill a 300px box.
	ZoomScale int
	// InsetCorner places the magnified inset: "br" (default), "bl", "tr", "tl" or
	// "none". The corner is a caller's choice because what the inset covers is
	// application-specific: a game's minimap sits top-left and its skill bar
	// bottom-centre, while a desktop window's scrollbar is on the right.
	InsetCorner string
}

// markColors are chosen to survive both a bright sky and a dark interior: a bright
// core with a dark halo is readable on anything, which a single colour is not.
var (
	markHalo   = color.NRGBA{0x00, 0x00, 0x00, 0xc0}
	markCore   = color.NRGBA{0xff, 0x3b, 0x30, 0xff}
	markHidden = color.NRGBA{0xff, 0xd6, 0x00, 0xff}
	labelBG    = color.NRGBA{0x00, 0x00, 0x00, 0xc8}
	insetEdge  = color.NRGBA{0xff, 0x3b, 0x30, 0xff}
)

// DrawCursorMark returns a copy of img with a crosshair at the pointer position, an
// optional magnified inset, and a one-line label.
//
// The inset is taken from the ORIGINAL image, before any downscale, so it shows detail
// the returned picture would otherwise have thrown away. That is the point of it: at
// 1280 wide the pointer and the thing it is on are a few pixels across, and no amount
// of staring at the downscaled picture recovers them.
func DrawCursorMark(img image.Image, m CursorMark) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 0, 0))
	}

	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)

	// Clamp into the image: a pointer can legitimately be just off the edge when the
	// monitor bounds and the cursor disagree, and drawing at a negative coordinate
	// would put the mark nowhere while still reporting success.
	cx, cy := m.X, m.Y
	if cx < 0 {
		cx = 0
	}
	if cx >= w {
		cx = w - 1
	}
	if cy < 0 {
		cy = 0
	}
	if cy >= h {
		cy = h - 1
	}

	col := markCore
	if !m.Visible {
		// A different colour, not a missing mark: "the system says the cursor is
		// hidden here" is information, and hiding the mark would lose it.
		col = markHidden
	}
	drawCrosshair(dst, cx, cy, col)

	label := "cursor " + strconv.Itoa(m.X) + "," + strconv.Itoa(m.Y)
	if !m.Visible {
		label += " (hidden)"
	}

	var insetBox image.Rectangle
	if m.ZoomRadius > 0 && m.ZoomScale > 0 && m.InsetCorner != "none" {
		insetBox = drawInset(dst, img, cx, cy, m.ZoomRadius, m.ZoomScale, m.InsetCorner)
	}

	// The label goes where the inset is not. Putting it at a fixed corner meant the
	// inset covered it whenever the inset was placed there — which is exactly what
	// happened the first time the corner became configurable.
	at := labelPos(dst.Bounds(), insetBox)
	drawMarkLabel(dst, at.X, at.Y, label)
	return dst
}

// drawCrosshair draws a gap-in-the-middle crosshair with a dark halo.
//
// The gap matters: a mark that covers the pixel it is pointing at makes it impossible
// to tell whether the pointer is on the thing the model wanted to click.
func drawCrosshair(dst *image.NRGBA, x, y int, col color.NRGBA) {
	const (
		arm   = 14
		gap   = 4
		haloW = 1
	)
	for _, d := range []struct{ dx, dy int }{
		{1, 0}, {-1, 0}, {0, 1}, {0, -1},
	} {
		for i := gap; i <= arm; i++ {
			px, py := x+d.dx*i, y+d.dy*i
			// Halo first, one pixel wider, so the core reads on any background.
			for o := -haloW; o <= haloW; o++ {
				if d.dx == 0 {
					setPixel(dst, px+o, py, markHalo)
				} else {
					setPixel(dst, px, py+o, markHalo)
				}
			}
			setPixel(dst, px, py, col)
		}
	}
	// A small square at the centre, one pixel wide, marks the exact point without
	// filling it.
	setPixel(dst, x-1, y, col)
	setPixel(dst, x+1, y, col)
	setPixel(dst, x, y-1, col)
	setPixel(dst, x, y+1, col)
}

// ZoomCrop returns the magnified view of the area around the pointer as its OWN
// image, instead of pasting it over the screenshot.
//
// The inset existed because one picture is easier to deliver than two. That trade turned
// out wrong: a 300px box in a corner hides whatever was in that corner, and the corner
// that is safest varies by application, so no default is safe. A separate image cannot
// cover anything, and a client that will not show a second image loses only the zoom,
// not the screenshot.
func ZoomCrop(src image.Image, cx, cy, radius, scale int) *image.NRGBA {
	if radius <= 0 || scale <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 0, 0))
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()

	x0 := cx - radius
	if x0 < 0 {
		x0 = 0
	}
	y0 := cy - radius
	if y0 < 0 {
		y0 = 0
	}
	x1 := cx + radius
	if x1 > sw {
		x1 = sw
	}
	y1 := cy + radius
	if y1 > sh {
		y1 = sh
	}
	cw, ch := x1-x0, y1-y0
	if cw <= 0 || ch <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 0, 0))
	}

	dst := image.NewNRGBA(image.Rect(0, 0, cw*scale, ch*scale))
	// NearestNeighbour, not CatmullRom: this is a magnifier, and the reader wants to see
	// the actual pixels under the pointer. Smoothing would invent detail that is not
	// there, which is the opposite of what the zoom is for.
	xdraw.NearestNeighbor.Scale(dst, dst.Bounds(), src, image.Rect(x0, y0, x1, y1), xdraw.Src, nil)

	// A crosshair marks the exact point inside the crop, so the centre of the zoom is
	// not something the reader has to infer from the box's edges.
	icx, icy := (cx-x0)*scale, (cy-y0)*scale
	drawCrosshair(dst, icx, icy, markCore)
	return dst
}

// drawInset pastes a magnified crop of src, centred on the pointer, into the
// bottom-right corner.
//
// Bottom-right rather than top-right: the top-right of most games is the minimap and
// the top-left is the health bar. The bottom-right is the least load-bearing corner in
// the widest range of applications, and it is where a person's own cursor tends to sit.
func drawInset(dst *image.NRGBA, src image.Image, cx, cy, radius, scale int, corner string) image.Rectangle {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()

	// The crop is clamped to the source, and the destination box is sized from the
	// clamped crop, so a pointer near an edge produces a smaller inset rather than a
	// box padded with black.
	x0 := cx - radius
	if x0 < 0 {
		x0 = 0
	}
	y0 := cy - radius
	if y0 < 0 {
		y0 = 0
	}
	x1 := cx + radius
	if x1 > sw {
		x1 = sw
	}
	y1 := cy + radius
	if y1 > sh {
		y1 = sh
	}
	cw, ch := x1-x0, y1-y0
	if cw <= 0 || ch <= 0 {
		return image.Rectangle{}
	}

	boxW, boxH := cw*scale, ch*scale
	margin := 8
	// Never let the inset take more than half the picture. A third was the first
	// guess and it rejected a perfectly reasonable 160px inset on a 400px-tall
	// screenshot — the limit exists to stop an inset swallowing the picture, not to
	// stop a useful one. Half is the point where it starts covering the centre.
	maxW, maxH := dst.Bounds().Dx()/2, dst.Bounds().Dy()/2
	if boxW > maxW || boxH > maxH {
		return image.Rectangle{}
	}
	// The corner is where the caller said. Default bottom-right, which is the least
	// load-bearing corner in the widest range of applications and where a person's own
	// pointer tends to sit.
	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	var ox, oy int
	switch corner {
	case "bl":
		ox, oy = margin, dh-boxH-margin
	case "tr":
		ox, oy = dw-boxW-margin, margin
	case "tl":
		ox, oy = margin, margin
	default: // "br" and anything unrecognised
		ox, oy = dw-boxW-margin, dh-boxH-margin
	}
	if ox < 0 || oy < 0 {
		return image.Rectangle{}
	}

	// NearestNeighbour, not CatmullRom: this is a magnifier, and the reader wants to
	// see the actual pixels of the thing under the pointer. Smoothing would invent
	// detail that is not there, which is the opposite of what the inset is for.
	xdraw.NearestNeighbor.Scale(
		dst,
		image.Rect(ox, oy, ox+boxW, oy+boxH),
		src,
		image.Rect(x0, y0, x1, y1),
		xdraw.Src,
		nil,
	)

	// Border, and a crosshair at the centre of the inset, so it is obvious what the
	// inset is centred on.
	for x := ox; x < ox+boxW; x++ {
		setPixel(dst, x, oy, insetEdge)
		setPixel(dst, x, oy+boxH-1, insetEdge)
	}
	for y := oy; y < oy+boxH; y++ {
		setPixel(dst, ox, y, insetEdge)
		setPixel(dst, ox+boxW-1, y, insetEdge)
	}
	icx, icy := ox+(cx-x0)*scale, oy+(cy-y0)*scale
	drawCrosshair(dst, icx, icy, markCore)
	return image.Rect(ox, oy, ox+boxW, oy+boxH)
}

// drawMarkLabel writes a one-line label with a dark plate behind it, so it is readable
// over any picture.
func drawMarkLabel(dst *image.NRGBA, x, y int, text string) {
	face := basicfont.Face7x13
	w := font.MeasureString(face, text).Ceil()
	h := face.Metrics().Height.Ceil()
	pad := 3

	plate := image.Rect(x, y, x+w+pad*2, y+h+pad*2)
	draw.Draw(dst, plate.Intersect(dst.Bounds()), &image.Uniform{labelBG}, image.Point{}, draw.Src)

	d := &font.Drawer{
		Dst:  dst,
		Src:  &image.Uniform{color.NRGBA{0xff, 0xff, 0xff, 0xff}},
		Face: face,
		Dot:  fixed.P(x+pad, y+pad+face.Metrics().Ascent.Ceil()),
	}
	d.DrawString(text)
}

// setPixel writes one pixel, ignoring out-of-range coordinates. Drawing helpers should
// never panic on a shape that runs off the edge; a partially visible mark is fine.
func setPixel(dst *image.NRGBA, x, y int, c color.NRGBA) {
	if x < 0 || y < 0 || x >= dst.Bounds().Dx() || y >= dst.Bounds().Dy() {
		return
	}
	dst.SetNRGBA(x, y, c)
}

// labelPos picks a corner for the label that does not overlap the inset.
//
// It tries the bottom-left first, then the bottom-right, then the top-left, then the
// top-right, and returns the first that does not intersect. Overlap is checked rather
// than avoided by convention because the inset's corner is the caller's choice and the
// two must not be coupled.
func labelPos(bounds image.Rectangle, inset image.Rectangle) image.Point {
	const margin = 6
	labelW, labelH := 130, 20
	candidates := []image.Point{
		{X: bounds.Min.X + margin, Y: bounds.Max.Y - labelH - margin},
		{X: bounds.Max.X - labelW - margin, Y: bounds.Max.Y - labelH - margin},
		{X: bounds.Min.X + margin, Y: bounds.Min.Y + margin},
		{X: bounds.Max.X - labelW - margin, Y: bounds.Min.Y + margin},
	}
	if inset.Empty() {
		return candidates[0]
	}
	for _, c := range candidates {
		box := image.Rect(c.X, c.Y, c.X+labelW, c.Y+labelH)
		if !box.Overlaps(inset) {
			return c
		}
	}
	// Everything overlaps: fall back to the first candidate rather than drawing
	// nothing, because the coordinates are the one thing worth reading off this mark.
	return candidates[0]
}
