package platform

import (
	"image"
	"image/color"
	"testing"
)

// testImage is a picture with a distinct region, so an inset pasted over it can be
// told apart from the background.
func testImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x % 256), uint8(y % 256), 0x40, 0xff})
		}
	}
	return img
}

// The mark must appear at the pointer's position and nowhere else. A mark at the wrong
// place is worse than no mark: the model would aim at it.
func TestMarkIsAtThePointerPosition(t *testing.T) {
	img := testImage(400, 300)
	const px, py = 120, 90
	out := DrawCursorMark(img, CursorMark{X: px, Y: py, Visible: true})

	// Just outside the gap but inside the arm: must be the mark's colour.
	if got := out.NRGBAAt(px+8, py); got != markCore {
		t.Errorf("arm pixel = %v, want the mark colour %v", got, markCore)
	}
	// Far from the pointer: must be the original picture.
	if got, want := out.NRGBAAt(300, 200), img.NRGBAAt(300, 200); got != want {
		t.Errorf("untouched pixel = %v, want the original %v", got, want)
	}
}

// The centre pixel must stay visible. A mark that covers the thing it points at makes
// it impossible to tell whether the pointer is on the target.
func TestMarkDoesNotCoverThePoint(t *testing.T) {
	img := testImage(400, 300)
	const px, py = 200, 150
	out := DrawCursorMark(img, CursorMark{X: px, Y: py, Visible: true})
	if got, want := out.NRGBAAt(px, py), img.NRGBAAt(px, py); got != want {
		t.Errorf("the centre pixel was overwritten: %v, want %v", got, want)
	}
}

// A hidden pointer must be marked in a different colour, not left unmarked.
//
// "The system says the cursor is hidden here" is information. A game that draws its own
// crosshair and hides the system pointer looks exactly like a capture that lost the
// cursor — unless this distinction is drawn.
func TestHiddenPointerIsMarkedDifferently(t *testing.T) {
	img := testImage(400, 300)
	const px, py = 100, 100

	visible := DrawCursorMark(img, CursorMark{X: px, Y: py, Visible: true})
	hidden := DrawCursorMark(img, CursorMark{X: px, Y: py, Visible: false})

	if visible.NRGBAAt(px+8, py) == hidden.NRGBAAt(px+8, py) {
		t.Error("a hidden pointer is marked identically to a visible one")
	}
	if got := hidden.NRGBAAt(px+8, py); got != markHidden {
		t.Errorf("hidden mark = %v, want %v", got, markHidden)
	}
}

// The inset must be taken from the source, magnified, and pasted in the corner.
func TestInsetMagnifiesTheSource(t *testing.T) {
	img := testImage(600, 400)
	const px, py = 300, 200
	out := DrawCursorMark(img, CursorMark{
		X: px, Y: py, Visible: true,
		ZoomRadius: 40, ZoomScale: 2,
	})

	// The inset is 80x80 source pixels at 2x, so 160x160, in the bottom-right corner.
	boxW := 40 * 2 * 2
	ox := 600 - boxW - 8
	oy := 400 - boxW - 8
	if ox < 0 || oy < 0 {
		t.Fatalf("test geometry is wrong: inset at %d,%d", ox, oy)
	}
	// The inset's top-left corner maps to source (px-40, py-40) = (260,160), and
	// NearestNeighbour means it must be that exact pixel, not a blend.
	if got, want := out.NRGBAAt(ox+1, oy+1), img.NRGBAAt(260, 160); got != want {
		t.Errorf("inset pixel = %v, want the source pixel %v (magnifiers must not smooth)", got, want)
	}
	// The border must be the inset edge colour.
	if got := out.NRGBAAt(ox, oy); got != insetEdge {
		t.Errorf("inset border = %v, want %v", got, insetEdge)
	}
}

// A pointer near an edge must produce a smaller inset, not a box padded with black.
func TestInsetClampsAtTheEdge(t *testing.T) {
	img := testImage(600, 400)
	// Near the top-left corner: the crop can only extend right and down.
	out := DrawCursorMark(img, CursorMark{
		X: 10, Y: 10, Visible: true,
		ZoomRadius: 40, ZoomScale: 2,
	})
	// The crop is 50x50 (from 0 to 50 on both axes), so 100x100 at 2x.
	boxW := 50 * 2
	ox := 600 - boxW - 8
	oy := 400 - boxW - 8
	// Its top-left must be the source's top-left pixel, not black padding.
	if got, want := out.NRGBAAt(ox+1, oy+1), img.NRGBAAt(0, 0); got != want {
		t.Errorf("inset at the edge = %v, want the corner pixel %v", got, want)
	}
}

// A pointer outside the image must be clamped, not drawn off-canvas: a mark that
// silently vanishes reads as "the pointer is not on screen", which may be false.
func TestPointerOutsideTheImageIsClamped(t *testing.T) {
	img := testImage(200, 150)
	out := DrawCursorMark(img, CursorMark{X: -50, Y: 999, Visible: true})
	// Clamped to (0, 149); the arm at y=149-8 must be marked.
	if got := out.NRGBAAt(0, 149-8); got != markCore {
		t.Errorf("clamped mark missing at the edge: %v", got)
	}
}

// A huge inset must be dropped rather than swallowing the picture.
func TestOversizedInsetIsDropped(t *testing.T) {
	img := testImage(300, 200)
	out := DrawCursorMark(img, CursorMark{
		X: 150, Y: 100, Visible: true,
		ZoomRadius: 200, ZoomScale: 4,
	})
	// The crosshair must still be there; the inset must not have covered the middle.
	if got := out.NRGBAAt(150+8, 100); got != markCore {
		t.Errorf("crosshair = %v, want %v", got, markCore)
	}
}

// Each corner must place the inset where it was asked, and "none" must omit it while
// keeping the crosshair.
func TestInsetCornerPlacement(t *testing.T) {
	img := testImage(600, 400)
	boxW := 40 * 2 * 2 // radius 40, scale 2

	for _, corner := range []string{"br", "bl", "tr", "tl"} {
		out := DrawCursorMark(img, CursorMark{
			X: 300, Y: 200, Visible: true,
			ZoomRadius: 40, ZoomScale: 2, InsetCorner: corner,
		})
		var ox, oy int
		switch corner {
		case "bl":
			ox, oy = 8, 400-boxW-8
		case "tr":
			ox, oy = 600-boxW-8, 8
		case "tl":
			ox, oy = 8, 8
		default:
			ox, oy = 600-boxW-8, 400-boxW-8
		}
		if got := out.NRGBAAt(ox, oy); got != insetEdge {
			t.Errorf("corner %q: no border at %d,%d (got %v)", corner, ox, oy, got)
		}
		// And nothing at the opposite corner: only one inset is ever drawn.
		other := 8
		if corner == "tl" || corner == "bl" {
			other = 600 - boxW - 8
		}
		if got := out.NRGBAAt(other, 8); got == insetEdge {
			t.Errorf("corner %q: an inset also appeared elsewhere", corner)
		}
	}

	// "none" keeps the crosshair and draws no inset.
	out := DrawCursorMark(img, CursorMark{
		X: 300, Y: 200, Visible: true,
		ZoomRadius: 40, ZoomScale: 2, InsetCorner: "none",
	})
	if got := out.NRGBAAt(300+8, 200); got != markCore {
		t.Errorf("corner none: crosshair missing (%v)", got)
	}
	if got := out.NRGBAAt(600-boxW-8, 400-boxW-8); got == insetEdge {
		t.Error("corner none: an inset was still drawn")
	}
}

// An empty image must not panic: the caller may hand over a failed capture.
func TestEmptyImageIsSafe(t *testing.T) {
	out := DrawCursorMark(image.NewNRGBA(image.Rect(0, 0, 0, 0)), CursorMark{X: 10, Y: 10})
	if out == nil {
		t.Fatal("nil result for an empty image")
	}
}
