package platform

import (
	"image"
	"image/color"
	"testing"
)

// The reason tiling exists: a piece must fit under the limit, or the client downscales it
// exactly as it would have downscaled the whole picture.
func TestTilesFitUnderTheLimit(t *testing.T) {
	cases := []struct{ w, h, limit int }{
		{1920, 1080, 1800},
		{3840, 2160, 1800},
		{2560, 1080, 1800},
		{1800, 1000, 1800},
		{1799, 1799, 1800},
	}
	for _, c := range cases {
		img := image.NewNRGBA(image.Rect(0, 0, c.w, c.h))
		for _, tile := range Split(img, c.limit) {
			if tile.W > c.limit || tile.H > c.limit {
				t.Errorf("%dx%d cut at %d produced a %dx%d piece, which exceeds the limit",
					c.w, c.h, c.limit, tile.W, tile.H)
			}
		}
	}
}

// An image already within the limit must not be split: extra pieces cost tokens for
// nothing.
func TestImageWithinTheLimitIsOnePiece(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1280, 720))
	tiles := Split(img, 1800)
	if len(tiles) != 1 {
		t.Fatalf("got %d pieces, want 1", len(tiles))
	}
	if tiles[0].W != 1280 || tiles[0].H != 720 {
		t.Errorf("piece is %dx%d, want the whole image", tiles[0].W, tiles[0].H)
	}
}

// The pieces must cover every pixel exactly once. A gap loses content; an overlap makes
// a coordinate ambiguous between two pictures.
func TestTilesCoverEverythingExactlyOnce(t *testing.T) {
	const w, h = 3840, 2160
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	tiles := Split(img, 1800)

	var covered int
	seen := make(map[[2]int]bool, w*h)
	for _, tile := range tiles {
		covered += tile.W * tile.H
		for y := tile.Y; y < tile.Y+tile.H; y++ {
			for x := tile.X; x < tile.X+tile.W; x++ {
				key := [2]int{x, y}
				if seen[key] {
					t.Fatalf("pixel %d,%d appears in two pieces", x, y)
				}
				seen[key] = true
			}
		}
	}
	if covered != w*h {
		t.Errorf("pieces cover %d pixels, want %d", covered, w*h)
	}
	if len(seen) != w*h {
		t.Errorf("%d distinct pixels covered, want %d", len(seen), w*h)
	}
}

// The grid must be even: a 1920-wide screen cut at 1800 gives two 960 halves, not 1800
// and 120. An uneven grid wastes space in every piece but the first.
func TestTilesAreEvenlySized(t *testing.T) {
	cols, rows := TileGrid(1920, 1080, 1800)
	if cols != 2 || rows != 1 {
		t.Fatalf("grid = %dx%d, want 2x1", cols, rows)
	}
	_, _, w0, _ := TileBounds(1920, 1080, cols, rows, 0, 0)
	_, _, w1, _ := TileBounds(1920, 1080, cols, rows, 1, 0)
	if w0 != 960 || w1 != 960 {
		t.Errorf("widths = %d and %d, want 960 and 960", w0, w1)
	}
}

// A remainder must go to the last piece, so the widths still sum to the whole.
func TestTilesAbsorbTheRemainder(t *testing.T) {
	// 1901 across 3 columns: 633, 633, 635.
	x0, _, w0, _ := TileBounds(1901, 100, 3, 1, 0, 0)
	x1, _, w1, _ := TileBounds(1901, 100, 3, 1, 1, 0)
	x2, _, w2, _ := TileBounds(1901, 100, 3, 1, 2, 0)
	if x0 != 0 || x1 != 633 || x2 != 1266 {
		t.Errorf("origins = %d,%d,%d", x0, x1, x2)
	}
	if w0+w1+w2 != 1901 {
		t.Errorf("widths %d+%d+%d = %d, want 1901", w0, w1, w2, w0+w1+w2)
	}
	if w2 != 635 {
		t.Errorf("last width = %d, want the remainder 635", w2)
	}
}

// Pieces must be labelled so a reader can say which corner it is looking at.
func TestTileLabels(t *testing.T) {
	if got := tileLabel(0, 0, 2, 2); got != "A1" {
		t.Errorf("top-left = %q, want A1", got)
	}
	if got := tileLabel(1, 1, 2, 2); got != "B2" {
		t.Errorf("bottom-right = %q, want B2", got)
	}
}

// A limit of zero or less means "do not split", not "split into one pixel pieces".
func TestZeroLimitIsOnePiece(t *testing.T) {
	cols, rows := TileGrid(1920, 1080, 0)
	if cols != 1 || rows != 1 {
		t.Errorf("grid = %dx%d, want 1x1", cols, rows)
	}
}

// A piece must carry the pixels from its own region, not the top-left of the whole
// picture. Getting this wrong produces pieces that all look like the corner and nothing
// points at why.
func TestTileCarriesItsOwnPixels(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 200, 100))
	// Left half red, right half blue.
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			if x < 100 {
				img.SetNRGBA(x, y, color.NRGBA{255, 0, 0, 255})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{0, 0, 255, 255})
			}
		}
	}
	tiles := Split(img, 100)
	if len(tiles) != 2 {
		t.Fatalf("got %d pieces, want 2", len(tiles))
	}
	if got := tiles[0].Image.(*image.NRGBA).NRGBAAt(10, 10); got != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("first piece pixel = %v, want red", got)
	}
	if got := tiles[1].Image.(*image.NRGBA).NRGBAAt(10, 10); got != (color.NRGBA{0, 0, 255, 255}) {
		t.Errorf("second piece pixel = %v, want blue", got)
	}
	if tiles[1].X != 100 {
		t.Errorf("second piece origin = %d, want 100", tiles[1].X)
	}
}
