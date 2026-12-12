package platform

// Splitting a picture so its pieces survive a client's own downscale.
//
// A client that shrinks images to a longest edge of 2048 (or 1920) will happily destroy
// detail that was deliberately captured. Sending one large picture and hoping is not a
// plan: the loss happens after the picture leaves this process and cannot be detected
// from here.
//
// So when detail matters, the picture is cut into pieces whose longest edge is under the
// limit. Each piece then passes through untouched, and a model reads them as separate
// images.
//
// The pieces are cut to the SAME size rather than to a fixed tile size, so the grid is
// even: a 1920-wide screen cut at 1800 gives two 960-wide halves, not one 1800 and one
// 120. Uneven tiles waste space in every tile but the first and make "which tile is
// this" harder to answer.
//
// This is for reading detail, not for routine work. Every tile is a separate image with
// its own token cost, and the model has to hold several pictures in mind at once.

import (
	"image"
	"image/draw"
)

// TileLimit is the longest edge a piece is allowed to have.
//
// 1800, not 2048: some clients cap at 1920, and a piece that trips the cap is downscaled
// exactly like the whole picture would have been, which defeats the purpose. 1800 leaves
// room for a client that rounds or adds a border.
const TileLimit = 1800

// Tile is one piece of a split picture, with where it came from.
//
// X, Y are the piece's origin in the ORIGINAL picture's pixels, in model space. They
// travel with the piece because a reader has to be able to say "this is the top-right
// corner", and a model that only sees the pieces has no way to know.
type Tile struct {
	Image image.Image
	X, Y  int
	W, H  int
	Index int
	Cols  int
	Rows  int
	Label string
}

// TileGrid returns how many columns and rows an image needs so no piece exceeds limit.
//
// A limit of zero or less, or an image already within it, means one piece.
func TileGrid(w, h, limit int) (cols, rows int) {
	if limit <= 0 || w <= 0 || h <= 0 {
		return 1, 1
	}
	cols = (w + limit - 1) / limit
	rows = (h + limit - 1) / limit
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	return cols, rows
}

// TileBounds returns the rectangle of piece (col, row) in a w x h image cut into
// cols x rows pieces.
//
// The pieces are equal-sized except the last in each direction, which takes the
// remainder. That keeps the grid even and never loses a pixel: the widths always sum to
// w exactly.
func TileBounds(w, h, cols, rows, col, row int) (x, y, tw, th int) {
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	baseW := w / cols
	baseH := h / rows
	x = col * baseW
	y = row * baseH
	tw = baseW
	th = baseH
	// The last column and row take what is left, so the sum is exact even when the
	// width does not divide evenly.
	if col == cols-1 {
		tw = w - x
	}
	if row == rows-1 {
		th = h - y
	}
	return x, y, tw, th
}

// tileLabel names a piece the way a person reads a grid: letters across, numbers down.
func tileLabel(col, row, cols, rows int) string {
	name := string(rune('A' + col))
	if cols > 26 {
		// Past 26 columns a letter stops being readable; fall back to numbers.
		name = ""
	}
	if name != "" {
		return name + itoa(row+1)
	}
	return itoa(col+1) + "-" + itoa(row+1)
}

// itoa avoids pulling strconv into this file for two calls.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// Split cuts img into pieces no longer than limit on either edge.
//
// A picture already within the limit comes back as a single piece: splitting something
// that fits would cost tokens for nothing.
func Split(img image.Image, limit int) []Tile {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	cols, rows := TileGrid(w, h, limit)
	out := make([]Tile, 0, cols*rows)
	index := 0
	for row := 0; row < rows; row++ {
		for col := 0; col < cols; col++ {
			x, y, tw, th := TileBounds(w, h, cols, rows, col, row)
			if tw <= 0 || th <= 0 {
				continue
			}
			// A fresh copy rather than a sub-image view: the caller encodes each piece
			// separately, and a view that shares the parent's pixels would keep the
			// whole picture alive in memory for as long as any piece is referenced.
			//
			// draw.Draw with a Src copy is used rather than a per-pixel loop because
			// At() returns an interface value, and converting four million of them for
			// a 4K screenshot costs more than the copy itself.
			dst := image.NewNRGBA(image.Rect(0, 0, tw, th))
			draw.Draw(dst, dst.Bounds(), img, image.Point{X: b.Min.X + x, Y: b.Min.Y + y}, draw.Src)
			out = append(out, Tile{
				Image: dst,
				X:     x, Y: y, W: tw, H: th,
				Index: index,
				Cols:  cols,
				Rows:  rows,
				Label: tileLabel(col, row, cols, rows),
			})
			index++
		}
	}
	return out
}
