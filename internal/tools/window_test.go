package tools

// Capturing one window.
//
// The value of this over a display capture is that the picture contains only the window,
// and the coordinate contract is "add the window's origin". Both are easy to get wrong in
// ways that look plausible: a picture of the right window with the wrong origin makes
// every click land somewhere else.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"winmcp/internal/coord"
	"winmcp/internal/platform"
)

// The origin must be in the reply, because that is the whole coordinate contract.
func TestWindowCaptureReportsTheOrigin(t *testing.T) {
	s, fd, _ := newTestServer(t)
	img := testShot().Image
	plan, _ := coord.PlanFromSizes(-1, "Chrome_WidgetWin_1",
		coord.Rect{X: 100, Y: 50, W: 800, H: 600}, 800, 600, 800, 600)
	fd.windowShot = &platform.Shot{
		Image: img, Width: 800, Height: 600,
		MonitorIndex: -1, MonitorName: `msedge.exe — "Example"`,
		Bounds:      [4]int{100, 50, 800, 600},
		NativeWidth: 800, NativeHeight: 600,
		Backend: platform.BackendGDI, Plan: plan,
	}

	_, out, err := s.ScreenshotWindow(context.Background(), nil, ScreenshotWindowIn{ID: 42})
	if err != nil {
		t.Fatalf("screenshot_window: %v", err)
	}
	if out.ScreenX != 100 || out.ScreenY != 50 {
		t.Errorf("origin = (%d,%d), want (100,50); without it every coordinate is relative to nothing",
			out.ScreenX, out.ScreenY)
	}
	if out.WindowID != 42 {
		t.Errorf("window_id = %d, want 42", out.WindowID)
	}
	if fd.windowCaptureIDs[0] != 42 {
		t.Errorf("the backend was asked for window %d, want 42", fd.windowCaptureIDs[0])
	}
}

// The summary must spell out the addition, because a model reading only the text block
// needs the arithmetic, not just the numbers.
func TestWindowCaptureSummaryExplainsTheAddition(t *testing.T) {
	s, fd, _ := newTestServer(t)
	plan, _ := coord.PlanFromSizes(-1, "C", coord.Rect{X: 300, Y: 200, W: 400, H: 300}, 400, 300, 400, 300)
	fd.windowShot = &platform.Shot{
		Image: testShot().Image, Width: 400, Height: 300,
		MonitorIndex: -1, MonitorName: `app.exe — "T"`,
		Bounds:      [4]int{300, 200, 400, 300},
		NativeWidth: 400, NativeHeight: 300,
		Backend: platform.BackendGDI, Plan: plan,
	}
	res, _, err := s.ScreenshotWindow(context.Background(), nil, ScreenshotWindowIn{ID: 7})
	if err != nil {
		t.Fatal(err)
	}
	text := textOf(res)
	if !strings.Contains(text, "300 + x") || !strings.Contains(text, "200 + y") {
		t.Errorf("the summary does not show how to turn a picture coordinate into a screen pixel:\n%s", text)
	}
}

// A missing id must be refused with the remedy, not passed through as window 0.
func TestWindowCaptureRequiresAnID(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, _, err := s.ScreenshotWindow(context.Background(), nil, ScreenshotWindowIn{})
	if err == nil {
		t.Fatal("an empty id was accepted")
	}
	if !strings.Contains(err.Error(), "list_windows") {
		t.Errorf("the error does not say where to get an id: %v", err)
	}
}

// A blank capture must warn rather than being passed off as a picture. A fullscreen game
// renders to a swapchain PrintWindow cannot see, and a blank rectangle looks exactly like
// a successful capture of a black window.
func TestBlankWindowCaptureWarns(t *testing.T) {
	s, fd, _ := newTestServer(t)
	plan, _ := coord.PlanFromSizes(-1, "C", coord.Rect{X: 0, Y: 0, W: 10, H: 10}, 10, 10, 10, 10)
	fd.windowShot = &platform.Shot{
		Image: testShot().Image, Width: 10, Height: 10,
		MonitorName: "game.exe", Bounds: [4]int{0, 0, 10, 10},
		NativeWidth: 10, NativeHeight: 10,
		Backend: platform.BackendGDI, Plan: plan, Uniform: true,
	}
	_, out, err := s.ScreenshotWindow(context.Background(), nil, ScreenshotWindowIn{ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if out.Warning == "" {
		t.Error("a uniform capture produced no warning")
	}
	if !strings.Contains(out.Warning, "swapchain") {
		t.Errorf("the warning does not explain why a game captures blank: %q", out.Warning)
	}
}

// The list must say when a filter matched nothing but windows exist. "No windows" and
// "none matched" look identical otherwise, and a model would conclude the machine is
// empty.
func TestListWindowsDistinguishesEmptyFromUnmatched(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.windows = []platform.Window{
		{ID: 1, Title: "Example — Browser", AppName: "msedge.exe"},
		{ID: 2, Title: "Untitled — Notepad", AppName: "notepad.exe"},
	}

	// Filter that matches one.
	_, out, err := s.ListWindows(context.Background(), nil, ListWindowsIn{App: "notepad"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || out.Windows[0].ID != 2 {
		t.Errorf("filter by app = %+v, want the notepad window", out.Windows)
	}

	// Filter that matches none.
	_, out, err = s.ListWindows(context.Background(), nil, ListWindowsIn{Title: "zzz"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 0 {
		t.Fatalf("count = %d, want 0", out.Count)
	}
	if !strings.Contains(out.Note, "none matched") {
		t.Errorf("an unmatched filter is not distinguished from an empty machine: %q", out.Note)
	}

	// No windows at all.
	fd.windows = nil
	_, out, err = s.ListWindows(context.Background(), nil, ListWindowsIn{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Note, "no capturable windows") {
		t.Errorf("an empty list is not reported as such: %q", out.Note)
	}
}

// A gone handle must say so and point at the fix. Handles die with their window, and a
// caller that stored one will otherwise retry the same call.
func TestGoneWindowExplainsItself(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.windowErr = errors.New("window not found")
	_, _, err := s.ScreenshotWindow(context.Background(), nil, ScreenshotWindowIn{ID: 99})
	if err == nil {
		t.Fatal("a missing window was accepted")
	}
	if !strings.Contains(err.Error(), "window not found") {
		t.Errorf("the underlying error is not preserved: %v", err)
	}
}
