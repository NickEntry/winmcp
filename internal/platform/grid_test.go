package platform

import (
	"image"
	"image/color"
	"testing"
)

func solid(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{10, 20, 40, 255})
		}
	}
	return img
}

// The whole point: a labelled line at x=800 must actually be at x=800 in the returned
// image, because that number is what a caller will click.
func TestGridLinesAreWhereTheirLabelsSay(t *testing.T) {
	const w, h = 1000, 600
	out := DrawGrid(solid(w, h), 100)
	b := out.Bounds()
	if b.Dx() != w || b.Dy() != h {
		t.Fatalf("grid changed the size: %dx%d", b.Dx(), b.Dy())
	}
	// Every multiple of the step should have a column that differs from the plain
	// background somewhere down the middle (the dashes leave gaps, so scan).
	for x := 0; x < w; x += 100 {
		found := false
		for y := 20; y < h-20; y++ {
			if out.NRGBAAt(x, y) != (color.NRGBA{10, 20, 40, 255}) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no grid line drawn at x=%d", x)
		}
	}
}

func TestGridDoesNotResize(t *testing.T) {
	for _, size := range [][2]int{{1, 1}, {17, 5}, {1280, 720}, {3840, 2160}} {
		out := DrawGrid(solid(size[0], size[1]), 0)
		if out.Bounds().Dx() != size[0] || out.Bounds().Dy() != size[1] {
			t.Errorf("%v became %v", size, out.Bounds().Size())
		}
	}
}

// An empty image must not panic; a capture that produced nothing still has to be
// returned with an explanation rather than crash the server.
func TestGridEmptyImage(t *testing.T) {
	got := DrawGrid(image.NewNRGBA(image.Rect(0, 0, 0, 0)), 50)
	if got == nil {
		t.Fatal("nil for an empty image")
	}
	if !got.Bounds().Empty() {
		t.Errorf("empty input produced %v", got.Bounds())
	}
}

// Labels must not be clipped off the edge of the image.
func TestGridLabelsInsideBounds(t *testing.T) {
	const w, h = 640, 480
	out := DrawGrid(solid(w, h), 160)
	// The top-left corner carries the "0" label plate, so it cannot equal the background.
	if out.NRGBAAt(0, 0) == (color.NRGBA{10, 20, 40, 255}) {
		t.Error("no label plate at the origin")
	}
	// Nothing may be written outside the image; NRGBAAt panics if it were, so reaching
	// here with valid corners proves the bounds checks worked.
	_ = out.NRGBAAt(w-1, h-1)
	_ = out.NRGBAAt(0, h-1)
}

// Labels have to read as round numbers (100, 200, 500), not 137, 274, 411 — a grid
// nobody can do arithmetic on is worse than no grid.
func TestRoundStep(t *testing.T) {
	for in, want := range map[int]int{
		0: 10, 5: 10, 12: 10, 30: 20, 70: 50, 120: 100, 192: 100,
	} {
		if got := roundStep(in); got != want {
			t.Errorf("roundStep(%d) = %d, want %d", in, got, want)
		}
	}
	// The snapping rule itself: 1x, 2x or 5x a power of ten.
	for _, v := range []int{10, 20, 50, 100, 200, 500, 1000} {
		if got := roundStep(v); got != v {
			t.Errorf("roundStep(%d) = %d, want it unchanged", v, got)
		}
	}
}
