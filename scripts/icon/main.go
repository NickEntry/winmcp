// Command icon draws the application icon and writes it as a multi-size .ico.
//
// # Why a generator rather than a checked-in file
//
// An .ico is a container of PNGs at several sizes, and Windows picks one depending on where
// it is being drawn — 16 in the title bar, 32 on the desktop, 256 in the large-icon view.
// Writing them by hand means six files that drift apart the first time one is edited. Here
// the drawing is one function and every size is composed from it.
//
// The .ico is committed rather than generated during the build: an icon that changes
// whenever the generator is touched makes every build a new binary, and the icon is a
// design decision that should change deliberately.
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
)

// The sprite: 64 rows of 64 characters, 'c' for the cursor and '.' for nothing.
//
// A bitmap rather than shapes because at this size the exact pixel is the design. It is
// the outline of the standard Windows pointer, centred, with the tail thick enough to
// survive being drawn at 16 pixels.
const sprite = `
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
......................c.........................................
......................cc........................................
......................ccc.......................................
......................cccc......................................
......................ccccc.....................................
......................cccccc....................................
......................ccccccc...................................
......................cccccccc..................................
......................ccccccccc.................................
......................cccccccccc................................
......................ccccccccccc...............................
......................cccccccccccc..............................
......................ccccccccccccc.............................
......................cccccccccccccc............................
......................ccccccccccccccc...........................
......................cccccccccccccccc..........................
......................ccccccccccccccccc.........................
......................cccccccccccccccccc........................
......................ccccccccccccccccccc.......................
......................cccccccccccccccccccc......................
......................ccccccccccccccccccccc.....................
......................cccccccccccccccccccccc....................
......................ccccccccccccccccccccccc...................
......................cccccccccccccccccccccccc..................
......................ccccccccccccccccccccccccc.................
......................cccccccccccccccccccccccccc................
......................cccccccccccc..............................
......................ccccccccccccc.............................
......................ccccccccccccc.............................
......................ccccc.cccccccc............................
......................cccc..cccccccc............................
......................ccc...cccccccc............................
......................ccc....cccccccc...........................
......................cc.....cccccccc...........................
......................c.......cccccccc..........................
..............................cccccccc..........................
..............................cccccccc..........................
...............................cccccccc.........................
...............................cccccccc.........................
...............................ccccccccc........................
................................ccccccc.........................
................................cccc............................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
................................................................
`

var (
	colCursor  = color.NRGBA{0xff, 0xff, 0xff, 0xff}
	colOutline = color.NRGBA{0x0a, 0x0c, 0x10, 0xff}
	colBG      = color.NRGBA{0x24, 0x56, 0xb8, 0xff}
	colBGHI    = color.NRGBA{0x2f, 0x6a, 0xd4, 0xff}
)

// grid is the sprite as a lookup, built once.
var grid = func() [64][64]bool {
	var g [64][64]bool
	lines := bytes.Split([]byte(sprite), []byte("\n"))
	row := 0
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if row >= 64 {
			break
		}
		for x := 0; x < 64 && x < len(line); x++ {
			g[row][x] = line[x] == 'c'
		}
		row++
	}
	return g
}()

func inSprite(x, y int) bool {
	if x < 0 || y < 0 || x > 63 || y > 63 {
		return false
	}
	return grid[y][x]
}

// inSquare reports whether a grid point is inside the rounded background.
func inSquare(x, y int) bool {
	if x < 0 || y < 0 || x > 63 || y > 63 {
		return false
	}
	dx := min(x, 63-x)
	dy := min(y, 63-y)
	// A stepped corner rather than a curve: at 16px a curve is a smudge.
	return dx+dy >= 7
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// render composes the icon at one size.
func render(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	u := float64(size) / 64.0

	fill := func(gx, gy int, col color.NRGBA) {
		x0 := int(float64(gx) * u)
		y0 := int(float64(gy) * u)
		x1 := int(float64(gx+1) * u)
		y1 := int(float64(gy+1) * u)
		if x1 <= x0 {
			x1 = x0 + 1
		}
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for py := y0; py < y1 && py < size; py++ {
			for px := x0; px < x1 && px < size; px++ {
				img.SetNRGBA(px, py, col)
			}
		}
	}

	// Background, two bands rather than a gradient: a real gradient dithers into noise at
	// 16px.
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			if !inSquare(x, y) {
				continue
			}
			col := colBG
			if y < 26 {
				col = colBGHI
			}
			fill(x, y, col)
		}
	}

	// Cursor.
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			if inSprite(x, y) {
				fill(x, y, colCursor)
			}
		}
	}

	// Outline around the cursor: an empty pixel touching it.
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			if inSprite(x, y) {
				continue
			}
			if inSprite(x-1, y) || inSprite(x+1, y) || inSprite(x, y-1) || inSprite(x, y+1) {
				fill(x, y, colOutline)
			}
		}
	}

	// Outline around the square, outside it.
	for y := -1; y <= 64; y++ {
		for x := -1; x <= 64; x++ {
			if inSquare(x, y) {
				continue
			}
			if inSquare(x-1, y) || inSquare(x+1, y) || inSquare(x, y-1) || inSquare(x, y+1) {
				fill(x, y, colOutline)
			}
		}
	}
	return img
}

// writeICO packs PNGs into an .ico.
//
// The format is a small directory followed by the images: each entry gives the width and
// height as one byte (0 meaning 256), the colour count, the planes, the bit depth, the byte
// size and the offset. Every image here is a PNG, which Windows has accepted since Vista.
func writeICO(path string, sizes []int) error {
	type entry struct {
		size int
		data []byte
	}
	var entries []entry
	for _, s := range sizes {
		img := render(s)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return fmt.Errorf("encoding the %dpx icon: %w", s, err)
		}
		entries = append(entries, entry{size: s, data: buf.Bytes()})
	}

	var out bytes.Buffer
	// ICONDIR
	binary.Write(&out, binary.LittleEndian, uint16(0)) // reserved
	binary.Write(&out, binary.LittleEndian, uint16(1)) // type: icon
	binary.Write(&out, binary.LittleEndian, uint16(len(entries)))

	offset := 6 + 16*len(entries)
	for _, e := range entries {
		w := byte(e.size)
		if e.size >= 256 {
			w = 0 // 256 is encoded as 0
		}
		out.WriteByte(w)                                    // width
		out.WriteByte(w)                                    // height
		out.WriteByte(0)                                    // palette count
		out.WriteByte(0)                                    // reserved
		binary.Write(&out, binary.LittleEndian, uint16(1))  // planes
		binary.Write(&out, binary.LittleEndian, uint16(32)) // bit depth
		binary.Write(&out, binary.LittleEndian, uint32(len(e.data)))
		binary.Write(&out, binary.LittleEndian, uint32(offset))
		offset += len(e.data)
	}
	for _, e := range entries {
		out.Write(e.data)
	}
	return os.WriteFile(path, out.Bytes(), 0o644)
}

func main() {
	out := flag.String("o", "winmcp.ico", "output .ico file")
	preview := flag.String("preview", "", "also write PNGs at each size into this directory, for looking at")
	flag.Parse()

	// The sizes Windows actually asks for.
	sizes := []int{16, 24, 32, 48, 64, 128, 256}

	if err := writeICO(*out, sizes); err != nil {
		fmt.Fprintln(os.Stderr, "icon:", err)
		os.Exit(1)
	}
	fi, _ := os.Stat(*out)
	fmt.Printf("wrote %s (%d bytes, %d sizes)\n", *out, fi.Size(), len(sizes))

	if *preview != "" {
		if err := os.MkdirAll(*preview, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "icon:", err)
			os.Exit(1)
		}
		for _, s := range sizes {
			f, err := os.Create(fmt.Sprintf("%s/icon-%d.png", *preview, s))
			if err != nil {
				fmt.Fprintln(os.Stderr, "icon:", err)
				os.Exit(1)
			}
			png.Encode(f, render(s))
			f.Close()
		}
		fmt.Printf("wrote previews into %s\n", *preview)
	}
}
