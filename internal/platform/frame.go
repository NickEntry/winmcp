package platform

// Delivering a screenshot inside a frame, so nothing is drawn over the screen.
//
// A mark inside the picture is a gamble: it can cover the control the model is trying
// to inspect, and which pixel that will be is not knowable in advance. Moving the mark
// to a corner only changes which part of the screen gets covered.
//
// So the picture is placed inside a larger canvas with a margin, and everything that
// needs to be said is said in the margin: coordinate rulers along two edges, a status
// line under the picture, and the pointer's position as a pair of guide lines that stop
// at the picture's border instead of crossing it. The screen's own pixels are copied
// through untouched — not one of them is overwritten.
//
// The cost is honest: the delivered image is larger than the screen, so a client that
// caps images will shrink it further. That is why this is opt-in. For reading detail,
// tiling or native scale is the right answer; the frame is for when a person or a model
// needs the numbers and the pointer without losing sight of anything.

import (
	"image"
	"image/color"
	"image/draw"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// FrameWidth and FrameHeight are the total margin added to each axis. They are exported
// so the caller can shrink the picture to leave room: a frame added on top of a picture
// already scaled to the limit produces an image over the limit.
const (
	FrameWidth  = frameMargin + frameRight
	FrameHeight = frameMargin + frameBottom
)

// Frame geometry.
const (
	// frameMargin is the space on the left and top, which holds the rulers.
	frameMargin = 44
	// frameBottom is the status strip under the picture.
	frameBottom = 26
	// frameRight is a thin edge on the right so the picture has a border on all sides.
	frameRight = 10
	// rulerStep is the spacing between labelled ticks, in picture pixels.
	rulerStep = 100
)

var (
	frameBG     = color.NRGBA{0x14, 0x16, 0x1a, 0xff}
	frameLine   = color.NRGBA{0x4a, 0x50, 0x5c, 0xff}
	frameTick   = color.NRGBA{0x6a, 0x72, 0x80, 0xff}
	frameText   = color.NRGBA{0xd8, 0xdc, 0xe4, 0xff}
	frameAccent = color.NRGBA{0xff, 0x3b, 0x30, 0xff}
	frameBorder = color.NRGBA{0x30, 0x34, 0x3c, 0xff}
)

// FrameSpec is what goes in the margin.
//
// Status text must be ASCII: the font is basicfont, which has no CJK glyphs, and a
// Chinese string renders as a row of empty boxes. Embedding a CJK font would add
// several megabytes to a single-file executable for one line of text, so the line is
// written in English — which the model reading it already understands.
type FrameSpec struct {
	// HasCursor says whether CursorX/CursorY mean anything.
	//
	// It is a separate flag rather than a sentinel like -1 because 0 is a perfectly
	// good coordinate: the first version used -1 to mean "no cursor", the zero value of
	// the struct was therefore (0,0), and a caller that only wanted a status line got
	// guide lines drawn through the picture's top-left corner. A test caught it by
	// finding the cursor colour in the ruler column.
	HasCursor bool
	// CursorX, CursorY are the pointer's position in picture pixels.
	CursorX, CursorY int
	// CursorVisible is what the system reports about the cursor.
	CursorVisible bool
	// Lines are shown in the status strip, in order. Keep them short: the strip is one
	// line high and a long string is worse than two short ones.
	Lines []string
}

// Framed is a picture with its margins and the geometry needed to map back.
type Framed struct {
	Image image.Image
	// PadX, PadY is where the picture's own (0,0) sits inside Image.
	PadX, PadY int
}

// Frame places img inside a canvas with rulers and a status strip.
//
// The picture's pixels are copied, never altered. Everything drawn lives in the margin,
// which is why this can be on by default in a mode where correctness matters more than
// size: there is no pixel of the screen that a mark can hide.
func Frame(img image.Image, spec FrameSpec) Framed {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return Framed{Image: image.NewNRGBA(image.Rect(0, 0, 0, 0))}
	}

	outW := frameMargin + w + frameRight
	outH := frameMargin + h + frameBottom
	dst := image.NewNRGBA(image.Rect(0, 0, outW, outH))

	// Background first, so any margin pixel that is not drawn on is a known colour
	// rather than transparent — a transparent margin renders as black in most clients
	// and as white in some, which would make the rulers unreadable in one of them.
	draw.Draw(dst, dst.Bounds(), &image.Uniform{frameBG}, image.Point{}, draw.Src)

	// The picture itself, copied verbatim.
	picRect := image.Rect(frameMargin, frameMargin, frameMargin+w, frameMargin+h)
	draw.Draw(dst, picRect, img, b.Min, draw.Src)

	// A border around the picture, drawn in the margin so it touches no screen pixel.
	for x := picRect.Min.X - 1; x <= picRect.Max.X; x++ {
		setPixel(dst, x, picRect.Min.Y-1, frameBorder)
		setPixel(dst, x, picRect.Max.Y, frameBorder)
	}
	for y := picRect.Min.Y - 1; y <= picRect.Max.Y; y++ {
		setPixel(dst, picRect.Min.X-1, y, frameBorder)
		setPixel(dst, picRect.Max.X, y, frameBorder)
	}

	drawRulers(dst, w, h, picRect)

	if spec.HasCursor {
		drawCursorGuides(dst, spec, picRect, w, h)
	}

	drawStatus(dst, spec.Lines, picRect, outH)

	return Framed{Image: dst, PadX: frameMargin, PadY: frameMargin}
}

// drawRulers puts labelled ticks along the top and left margins.
//
// The labels are PICTURE coordinates, which is what a mouse tool wants. They are written
// in the margin so they never sit on top of the thing being measured — the failure of an
// in-picture grid is that the numbers themselves cover content near the edges.
func drawRulers(dst *image.NRGBA, w, h int, pic image.Rectangle) {
	// Vertical ticks along the top edge, labelling x.
	for x := 0; x < w; x += rulerStep {
		px := pic.Min.X + x
		// The tick sits immediately above the picture's edge, in the margin only.
		// Stops one pixel short of the border, which is drawn at Min.Y-1. The first
		// version ran into it and the tick at x=0 vanished under the border line —
		// caught by the test that asks whether the ruler starts at the picture's corner.
		for y := pic.Min.Y - 8; y <= pic.Min.Y-2; y++ {
			setPixel(dst, px, y, frameTick)
		}
		labelCentred(dst, px, pic.Min.Y-21, itoa(x))
	}
	// Horizontal ticks along the left edge, labelling y.
	for y := 0; y < h; y += rulerStep {
		py := pic.Min.Y + y
		for x := pic.Min.X - 8; x <= pic.Min.X-2; x++ {
			setPixel(dst, x, py, frameTick)
		}
		labelRight(dst, pic.Min.X-10, py-6, itoa(y))
	}
}

// drawCursorGuides marks the pointer with two guide lines that stop at the picture's
// border.
//
// The lines run through the margins only. Inside the picture there is nothing, because
// the whole point of the frame is that no screen pixel is covered — a crosshair at the
// pointer would cover exactly the thing a reader is looking at.
func drawCursorGuides(dst *image.NRGBA, spec FrameSpec, pic image.Rectangle, w, h int) {
	cx := pic.Min.X + spec.CursorX
	cy := pic.Min.Y + spec.CursorY
	if spec.CursorX < 0 || spec.CursorX >= w || spec.CursorY < 0 || spec.CursorY >= h {
		return
	}
	col := frameAccent
	if !spec.CursorVisible {
		col = markHidden
	}
	// Left margin: a horizontal tick pointing at the row.
	for x := 0; x < pic.Min.X-1; x++ {
		setPixel(dst, x, cy, col)
	}
	// Top margin: a vertical tick pointing at the column.
	for y := 0; y < pic.Min.Y-1; y++ {
		setPixel(dst, cx, y, col)
	}
	// A short stub pointing at the exact point, drawn strictly outside the picture.
	//
	// The first version drew a bracket starting at cx-1, which is one pixel INSIDE the
	// picture when cx is the picture's first column — and the test caught it. Every
	// coordinate here is relative to the picture's edge, so nothing can spill over.
	for i := 1; i <= 5; i++ {
		setPixel(dst, pic.Min.X-i, cy, col)
		setPixel(dst, cx, pic.Min.Y-i, col)
	}
	// The numbers, in the margin next to the ticks.
	labelRight(dst, pic.Min.X-12, cy-6, itoa(spec.CursorY))
	labelCentred(dst, cx, pic.Min.Y-20, itoa(spec.CursorX))
}

// drawStatus writes the status strip under the picture.
func drawStatus(dst *image.NRGBA, lines []string, pic image.Rectangle, outH int) {
	if len(lines) == 0 {
		return
	}
	y := pic.Max.Y + 6
	// One line only: a second line would need a taller strip, and a taller strip costs
	// more in the downscale a client applies than it gains in information.
	text := lines[0]
	for _, extra := range lines[1:] {
		text += "  ·  " + extra
	}
	labelLeft(dst, pic.Min.X, y, text)
}

// ---- tiny text helpers ----
//
// basicfont is 7x13 and already a dependency for the grid. Every label here is short
// digits, so a proportional face would buy nothing.

func labelLeft(dst *image.NRGBA, x, y int, s string) {
	face := basicfont.Face7x13
	d := &font.Drawer{
		Dst: dst, Src: &image.Uniform{frameText}, Face: face,
		Dot: fixed.P(x, y+face.Metrics().Ascent.Ceil()),
	}
	d.DrawString(s)
}

func labelRight(dst *image.NRGBA, xRight, y int, s string) {
	w := font.MeasureString(basicfont.Face7x13, s).Ceil()
	labelLeft(dst, xRight-w, y, s)
}

func labelCentred(dst *image.NRGBA, cx, y int, s string) {
	w := font.MeasureString(basicfont.Face7x13, s).Ceil()
	labelLeft(dst, cx-w/2, y, s)
}
