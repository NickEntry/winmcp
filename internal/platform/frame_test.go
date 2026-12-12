package platform

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

// frameTestImage is a picture with a distinct value at every pixel, so any overwritten
// pixel is detectable.
func frameTestImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 0x77, 0xff})
		}
	}
	return img
}

// The property the whole frame exists for: not one pixel of the screen is changed.
//
// A mark drawn inside the picture can cover the control the model is trying to inspect,
// and which pixel that will be is not knowable in advance. Framing is only worth its
// extra size if this holds exactly.
func TestFrameLeavesEveryScreenPixelAlone(t *testing.T) {
	const w, h = 400, 300
	src := frameTestImage(w, h)
	out := Frame(src, FrameSpec{
		HasCursor: true, CursorX: 200, CursorY: 150, CursorVisible: true,
		Lines: []string{"test"},
	})

	fr := out.Image.(*image.NRGBA)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			want := src.NRGBAAt(x, y)
			got := fr.NRGBAAt(out.PadX+x, out.PadY+y)
			if got != want {
				t.Fatalf("screen pixel %d,%d changed: %v -> %v (the frame must never touch the picture)",
					x, y, want, got)
			}
		}
	}
}

// The cursor guides must stay in the margin. A guide that crosses the picture is a mark
// inside the picture by another name.
func TestCursorGuidesStayInTheMargin(t *testing.T) {
	const w, h = 400, 300
	src := frameTestImage(w, h)
	out := Frame(src, FrameSpec{HasCursor: true, CursorX: 200, CursorY: 150, CursorVisible: true})
	fr := out.Image.(*image.NRGBA)

	// The row and column through the pointer, inside the picture, must be untouched.
	for x := 0; x < w; x++ {
		if got, want := fr.NRGBAAt(out.PadX+x, out.PadY+150), src.NRGBAAt(x, 150); got != want {
			t.Fatalf("guide crossed the picture at x=%d: %v -> %v", x, want, got)
		}
	}
	for y := 0; y < h; y++ {
		if got, want := fr.NRGBAAt(out.PadX+200, out.PadY+y), src.NRGBAAt(200, y); got != want {
			t.Fatalf("guide crossed the picture at y=%d: %v -> %v", y, want, got)
		}
	}
	// And the margin at that row must carry the accent colour.
	found := false
	for x := 0; x < out.PadX; x++ {
		if fr.NRGBAAt(x, out.PadY+150) == frameAccent {
			found = true
			break
		}
	}
	if !found {
		t.Error("no cursor guide in the left margin")
	}
}

// The canvas must be big enough for the picture plus every margin, and PadX/PadY must say
// where the picture is. Getting this wrong offsets every coordinate by the margin, which
// is exactly the bug coord.Plan.PadX exists to prevent.
func TestFrameGeometry(t *testing.T) {
	const w, h = 400, 300
	out := Frame(frameTestImage(w, h), FrameSpec{})
	fr := out.Image.(*image.NRGBA)

	if out.PadX != frameMargin || out.PadY != frameMargin {
		t.Errorf("pad = %d,%d, want %d,%d", out.PadX, out.PadY, frameMargin, frameMargin)
	}
	wantW := frameMargin + w + frameRight
	wantH := frameMargin + h + frameBottom
	if got := fr.Bounds().Dx(); got != wantW {
		t.Errorf("canvas width = %d, want %d", got, wantW)
	}
	if got := fr.Bounds().Dy(); got != wantH {
		t.Errorf("canvas height = %d, want %d", got, wantH)
	}
	// The picture's far corner must still be inside the canvas.
	if out.PadX+w > wantW || out.PadY+h > wantH {
		t.Error("the picture does not fit in the canvas")
	}
}

// A pointer outside the picture must produce no guides rather than guides at a clamped
// position, which would claim the pointer is somewhere it is not.
func TestCursorOutsidePictureDrawsNoGuides(t *testing.T) {
	const w, h = 200, 200
	out := Frame(frameTestImage(w, h), FrameSpec{HasCursor: true, CursorX: 500, CursorY: 500, CursorVisible: true})
	fr := out.Image.(*image.NRGBA)
	for x := 0; x < out.PadX; x++ {
		if fr.NRGBAAt(x, out.PadY+100) == frameAccent {
			t.Error("a guide was drawn for a pointer outside the picture")
		}
	}
}

// The status strip must contain the text it was given, or the numbers a reader needs are
// silently missing.
func TestStatusStripIsWritten(t *testing.T) {
	const w, h = 300, 200
	out := Frame(frameTestImage(w, h), FrameSpec{Lines: []string{"cursor 100,50"}})
	fr := out.Image.(*image.NRGBA)

	// The strip is below the picture. Look for non-background pixels there.
	stripTop := out.PadY + h + 2
	found := false
	for y := stripTop; y < fr.Bounds().Dy(); y++ {
		for x := out.PadX; x < fr.Bounds().Dx(); x++ {
			if fr.NRGBAAt(x, y) == frameText {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		t.Error("nothing was written in the status strip")
	}
}

// The rulers must label the picture's own coordinates, starting at 0 at its corner. A
// ruler that starts at the canvas edge would make every number wrong by the margin.
func TestRulersStartAtThePictureCorner(t *testing.T) {
	const w, h = 400, 300
	out := Frame(frameTestImage(w, h), FrameSpec{})
	fr := out.Image.(*image.NRGBA)

	// The first tick is the one labelling the picture's own x=0, and it sits in the top
	// margin directly above the picture's first column.
	found := false
	for y := 0; y < out.PadY; y++ {
		if fr.NRGBAAt(out.PadX, y) == frameTick {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("no tick above the picture's own x=0 (column %d, margin rows 0..%d)",
			out.PadX, out.PadY)
	}
}

// A zero-sized picture must not panic: the caller may hand over a failed capture.
func TestEmptyImageFramesSafely(t *testing.T) {
	out := Frame(image.NewNRGBA(image.Rect(0, 0, 0, 0)), FrameSpec{})
	if out.Image == nil {
		t.Fatal("nil image")
	}
}

// The legend helper must not produce an empty string for a normal grid.
func TestTileLabelIsReadable(t *testing.T) {
	if l := tileLabel(0, 0, 2, 2); strings.TrimSpace(l) == "" {
		t.Error("empty tile label")
	}
}

// A framed picture must still fit the caller's size limit.
//
// Scaling to the limit and then adding a margin produced a 1334x790 image for a 1280
// request. A client that caps image size then shrinks it again, which costs exactly the
// detail the scale was chosen to keep — so the picture has to be scaled down by the
// margin's worth before the frame goes on.
func TestFrameFitsTheSizeLimit(t *testing.T) {
	const limit = 1280
	// A 1920x1080 picture scaled to 1280 on its longest edge, as the capture does.
	pic := frameTestImage(1280, 720)
	framed := Frame(pic, FrameSpec{})

	totalW := framed.Image.Bounds().Dx()
	if totalW > limit+FrameWidth {
		t.Errorf("framed width = %d, want at most %d (the limit plus the margin)",
			totalW, limit+FrameWidth)
	}

	// What the caller must do instead: shrink the picture so picture+margin fits.
	innerEdge := limit - FrameWidth
	if innerEdge < 64 {
		innerEdge = 64
	}
	scaled := downscale(pic, innerEdge)
	fitted := Frame(scaled, FrameSpec{})
	if got := fitted.Image.Bounds().Dx(); got > limit {
		t.Errorf("picture scaled to %d then framed is %d wide, want at most %d",
			innerEdge, got, limit)
	}
	if got := fitted.Image.Bounds().Dy(); got > limit {
		t.Errorf("framed height = %d, want at most %d", got, limit)
	}
}
