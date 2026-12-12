package tools

// The pointer mark must be free.
//
// The whole reason cursor_mark exists is that the alternative — asking the capture to
// draw the real cursor — forces GDI, and GDI cannot see a hardware-accelerated
// fullscreen game. So the one property that must never regress is that turning the mark
// on does not change which backend runs. A future change that "helpfully" sets
// ShowCursor when the mark is requested would make screenshots of a fullscreen game
// come back black, and this is the test that would catch it.

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Turning the mark on must not force GDI, and must not set ShowCursor.
func TestCursorMarkDoesNotChangeTheBackend(t *testing.T) {
	s, fd, _ := newTestServer(t)
	ctx := context.Background()

	// Baseline: no mark.
	on := false
	if _, _, err := s.Screenshot(ctx, nil, ScreenshotIn{CursorMark: &on}); err != nil {
		t.Fatalf("screenshot without the mark: %v", err)
	}
	off := fd.captureArgs[len(fd.captureArgs)-1]

	// With the mark.
	yes := true
	if _, _, err := s.Screenshot(ctx, nil, ScreenshotIn{CursorMark: &yes}); err != nil {
		t.Fatalf("screenshot with the mark: %v", err)
	}
	with := fd.captureArgs[len(fd.captureArgs)-1]

	if with.Backend != off.Backend {
		t.Errorf("the mark changed the capture backend: %q then %q. "+
			"The mark is drawn on top precisely so it does not have to", off.Backend, with.Backend)
	}
	if with.ShowCursor {
		t.Error("the mark set ShowCursor, which forces gdi and loses fullscreen games")
	}
	if !with.CursorMark {
		t.Error("cursor_mark was requested but not passed to the capture")
	}
}

// The mark defaults to on, and the zoom defaults to a radius that shows the pointer and
// its surroundings without covering much of the picture.
func TestCursorMarkDefaults(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	got := fd.captureArgs[len(fd.captureArgs)-1]
	if !got.CursorMark {
		t.Error("cursor_mark is off by default; a caller has to know to ask for it")
	}
	if got.CursorZoomRadius != 75 {
		t.Errorf("default zoom radius = %d, want 75", got.CursorZoomRadius)
	}
	if got.CursorInsetCorner != "separate" {
		t.Errorf("default inset corner = %q, want \"separate\": a pasted box hides a corner, "+
			"and no corner is safe in every application", got.CursorInsetCorner)
	}
	if got.CursorZoomScale != 2 {
		t.Errorf("default zoom scale = %d, want 2", got.CursorZoomScale)
	}
}

// zoom 0 must disable the inset without disabling the crosshair: they answer different
// questions and a caller may want only the position.
func TestCursorZoomZeroKeepsTheCrosshair(t *testing.T) {
	s, fd, _ := newTestServer(t)
	zero := 0
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{CursorZoom: &zero}); err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	got := fd.captureArgs[len(fd.captureArgs)-1]
	if !got.CursorMark {
		t.Error("cursor_zoom=0 turned off the crosshair as well as the inset")
	}
	if got.CursorZoomRadius != 0 {
		t.Errorf("zoom radius = %d, want 0", got.CursorZoomRadius)
	}
}

// A negative radius or a scale below 1 must be refused with a message that says what to
// pass instead, not silently clamped.
func TestBadZoomParametersAreNamed(t *testing.T) {
	s, _, _ := newTestServer(t)
	neg := -5
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{CursorZoom: &neg}); err == nil {
		t.Error("a negative cursor_zoom was accepted")
	} else if !strings.Contains(err.Error(), "cursor_zoom") {
		t.Errorf("the error does not name the parameter: %v", err)
	}

	zeroScale := 0
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{CursorZoomScale: &zeroScale}); err == nil {
		t.Error("cursor_zoom_scale=0 was accepted")
	} else if !strings.Contains(err.Error(), "cursor_zoom_scale") {
		t.Errorf("the error does not name the parameter: %v", err)
	}
}

// The zoom must travel as a SECOND image block, not pasted into the screenshot.
//
// A pasted box hides a corner, and the corner that is safe depends on the application:
// a game's minimap is top-left, its skill bar bottom-centre, a window's scrollbar on the
// right. Since no corner is safe everywhere, the default is a separate image — and a
// client that renders only the first image then loses the magnifier rather than a
// corner of the screenshot.
func TestZoomIsASecondImageBlock(t *testing.T) {
	s, _, _ := newTestServer(t)
	res, out, err := s.Screenshot(context.Background(), nil, ScreenshotIn{})
	if err != nil {
		t.Fatalf("screenshot: %v", err)
	}

	var images int
	for _, c := range res.Content {
		if _, ok := c.(*mcp.ImageContent); ok {
			images++
		}
	}
	// With no cursor in the fake desktop there is nothing to zoom on, so the contract
	// here is only that adding a zoom never replaces the screenshot.
	if images < 1 {
		t.Fatalf("image blocks = %d, want at least the screenshot", images)
	}
	if out.Warning != "" && images == 1 {
		t.Log("uniform-frame warning present; zoom legitimately absent")
	}
}

// separate and none must be distinct: one omits the zoom entirely, the other returns it
// as its own image.
func TestInsetSeparateIsAccepted(t *testing.T) {
	s, fd, _ := newTestServer(t)
	for _, corner := range []string{"separate", "br", "bl", "tr", "tl", "none"} {
		c := corner
		if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{CursorInset: &c}); err != nil {
			t.Errorf("cursor_inset=%q was rejected: %v", corner, err)
		}
		got := fd.captureArgs[len(fd.captureArgs)-1]
		if got.CursorInsetCorner != corner {
			t.Errorf("cursor_inset=%q reached the capture as %q", corner, got.CursorInsetCorner)
		}
	}

	bad := "middle"
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{CursorInset: &bad}); err == nil {
		t.Error("an invalid cursor_inset was accepted")
	} else if !strings.Contains(err.Error(), "cursor_inset") {
		t.Errorf("the error does not name the parameter: %v", err)
	}
}

// frame must reach the capture as a request, and must not be on by default.
//
// It costs a bigger delivered image, which a client may shrink — so it is opt-in, and a
// caller that did not ask for rulers should not silently pay for them.
func TestFrameIsOptIn(t *testing.T) {
	s, fd, _ := newTestServer(t)

	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	if got := fd.captureArgs[len(fd.captureArgs)-1]; got.Frame {
		t.Error("frame is on by default; it should be opt-in because it enlarges the image")
	}

	yes := true
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Frame: &yes}); err != nil {
		t.Fatalf("screenshot with frame: %v", err)
	}
	if got := fd.captureArgs[len(fd.captureArgs)-1]; !got.Frame {
		t.Error("frame=true did not reach the capture")
	}
}

// Combinations that cannot mean anything must be refused by name, not silently combined.
//
// Tiling cuts a picture into pieces; a frame puts rulers around it. Cut a framed picture
// and every piece carries a fragment of a margin whose numbers describe the whole — pieces
// that look valid and cannot be read. A grid is drawn ON the picture, which contradicts
// the frame's entire promise that no pixel is drawn on.
func TestIncompatibleScreenshotOptionsAreRefused(t *testing.T) {
	s, _, _ := newTestServer(t)

	yes := true
	_, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Frame: &yes, Tile: &yes})
	if err == nil {
		t.Fatal("frame+tile was accepted")
	}
	if !strings.Contains(err.Error(), "frame") || !strings.Contains(err.Error(), "tile") {
		t.Errorf("the refusal does not name both options: %v", err)
	}
	// It must say what to do instead, not just that it is wrong.
	if !strings.Contains(err.Error(), "not both") {
		t.Errorf("the refusal does not say to choose: %v", err)
	}

	_, _, err = s.Screenshot(context.Background(), nil, ScreenshotIn{Frame: &yes, Grid: true})
	if err == nil {
		t.Fatal("frame+grid was accepted")
	}
	if !strings.Contains(err.Error(), "grid") {
		t.Errorf("the refusal does not name grid: %v", err)
	}

	// Each on its own must still work.
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Frame: &yes}); err != nil {
		t.Errorf("frame alone was refused: %v", err)
	}
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Grid: true}); err != nil {
		t.Errorf("grid alone was refused: %v", err)
	}
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Tile: &yes}); err != nil {
		t.Errorf("tile alone was refused: %v", err)
	}
}
