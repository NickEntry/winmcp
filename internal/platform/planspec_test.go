package platform

import (
	"image"
	"testing"

	"winmcp/internal/coord"
)

// The bug this pins down shipped TWICE.
//
// Both times the plan was built from the framed canvas instead of the picture inside it.
// Both times the screenshot looked right, the numbers looked plausible, and every
// coordinate was 48-52 pixels off. Both times the tests passed, because they exercised
// coord.Plan directly with hand-made arguments and never asked what the capture path
// actually passed in.
//
// So this test goes through the real entry point with a real framed picture, and asserts
// against the SCREEN position. A round trip cannot catch this: both directions would use
// the same wrong factor and agree with each other.
func TestPlanForShotUsesThePictureNotTheCanvas(t *testing.T) {
	const (
		nativeW, nativeH = 1920, 1080
		// The picture was scaled to fit the limit minus the margin, so it is 1156x650
		// and the framed canvas is 1210x720. These are the real numbers from the
		// machine where the bug was found.
		pictureW, pictureH = 1156, 650
	)
	bounds := coord.Rect{X: 0, Y: 0, W: nativeW, H: nativeH}

	// Build the frame for real, so the padding cannot drift from what the code uses.
	src := frameTestImage(pictureW, pictureH)
	framed := Frame(src, FrameSpec{})
	if got := framed.Image.Bounds().Dx(); got != 1210 {
		t.Fatalf("framed canvas is %d wide, want 1210; the test's constants are stale", got)
	}

	plan, err := PlanForShot(0, `\\.\DISPLAY1`, bounds, nativeW, nativeH,
		pictureW, pictureH, framed.PadX, framed.PadY)
	if err != nil {
		t.Fatal(err)
	}

	// The factor must be picture/native, never canvas/native.
	wantFX := float64(pictureW) / float64(nativeW)
	if diff := plan.FX - wantFX; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("FX = %.6f, want %.6f (picture %d / native %d); using the canvas would give %.6f",
			plan.FX, wantFX, pictureW, nativeW, float64(1210)/float64(nativeW))
	}

	// A real screen position must convert to the model coordinate arithmetic predicts.
	const screenX, screenY = 355, 1048
	mx, my := plan.ScreenToModel(screenX, screenY)
	wantX := float64(screenX)*wantFX + float64(framed.PadX)
	wantY := float64(screenY)*float64(pictureH)/float64(nativeH) + float64(framed.PadY)
	if diff := mx - wantX; diff > 0.5 || diff < -0.5 {
		t.Errorf("screen %d,%d -> model %.1f,%.1f, want %.1f,%.1f (off by %.1f)",
			screenX, screenY, mx, my, wantX, wantY, diff)
	}
	if diff := my - wantY; diff > 0.5 || diff < -0.5 {
		t.Errorf("screen %d,%d -> model y %.1f, want %.1f (off by %.1f)",
			screenX, screenY, my, wantY, diff)
	}

	// And the model coordinate must name the same screen pixel.
	dx, dy := plan.ModelToDisplay(mx, my)
	if dx != screenX || dy != screenY {
		t.Errorf("model %.1f,%.1f -> display %d,%d, want %d,%d", mx, my, dx, dy, screenX, screenY)
	}
}

// With no frame there is no padding and the picture is the whole image.
func TestPlanForShotWithoutFrame(t *testing.T) {
	plan, err := PlanForShot(0, `\\.\DISPLAY1`,
		coord.Rect{X: 0, Y: 0, W: 1920, H: 1080}, 1920, 1080, 1280, 720, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if plan.PadX != 0 || plan.PadY != 0 {
		t.Errorf("pad = %d,%d, want 0,0", plan.PadX, plan.PadY)
	}
	mx, my := plan.ScreenToModel(960, 540)
	if diff := mx - 640; diff > 0.5 || diff < -0.5 {
		t.Errorf("centre -> model x %.1f, want 640", mx)
	}
	if diff := my - 360; diff > 0.5 || diff < -0.5 {
		t.Errorf("centre -> model y %.1f, want 360", my)
	}
}

// A tiled picture must keep the whole picture's coordinate space.
//
// The pieces are the same screen cut up; a model reading piece B2 still has to name a
// coordinate in the picture's space, because that is what the mouse tools take. If the
// plan were built per piece, every coordinate would be relative to whichever piece the
// model happened to look at — and nothing would say which.
func TestTiledPlanKeepsTheWholePictureSpace(t *testing.T) {
	const nativeW, nativeH = 3840, 2160
	// A 4K screen at half scale: 1920x1080, which the tile limit does not split. Use
	// native scale instead so tiling actually happens.
	pictureW, pictureH := nativeW, nativeH
	bounds := coord.Rect{X: 0, Y: 0, W: nativeW, H: nativeH}

	plan, err := PlanForShot(0, `\\.\DISPLAY1`, bounds, nativeW, nativeH,
		pictureW, pictureH, 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	// The plan describes the whole picture, not a piece.
	if plan.ScaledW != pictureW || plan.ScaledH != pictureH {
		t.Errorf("plan covers %dx%d, want the whole %dx%d",
			plan.ScaledW, plan.ScaledH, pictureW, pictureH)
	}

	// A point in what would be the second tile still converts against the whole.
	const screenX, screenY = 3000, 1500
	mx, my := plan.ScreenToModel(screenX, screenY)
	if diff := mx - 3000; diff > 0.5 || diff < -0.5 {
		t.Errorf("screen %d -> model x %.1f, want 3000 (the whole picture's space)", screenX, mx)
	}
	if diff := my - 1500; diff > 0.5 || diff < -0.5 {
		t.Errorf("screen %d -> model y %.1f, want 1500", screenY, my)
	}

	// And the tiles cover that same space.
	tiles := Split(image.NewNRGBA(image.Rect(0, 0, pictureW, pictureH)), TileLimit)
	if len(tiles) < 2 {
		t.Fatalf("a 4K picture produced %d tiles, want at least 2", len(tiles))
	}
	var maxX, maxY int
	for _, tile := range tiles {
		if tile.X+tile.W > maxX {
			maxX = tile.X + tile.W
		}
		if tile.Y+tile.H > maxY {
			maxY = tile.Y + tile.H
		}
	}
	if maxX != pictureW || maxY != pictureH {
		t.Errorf("tiles extend to %d,%d, want %d,%d", maxX, maxY, pictureW, pictureH)
	}
}
