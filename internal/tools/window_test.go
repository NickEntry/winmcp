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
	fd.windows = []platform.Window{{ID: 42, Title: "Example", W: 800, H: 600, X: 100, Y: 50}}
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
	fd.windows = []platform.Window{{ID: 7, Title: "T", W: 400, H: 300, X: 300, Y: 200}}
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
	if !strings.Contains(text, "(300+x, 200+y)") {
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
	fd.windows = []platform.Window{{ID: 1, Title: "game", W: 10, H: 10}}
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
	// The message must say the handle is dead and what to do. It now comes from the
	// lookup that happens before the capture, not from the capture itself.
	if !strings.Contains(err.Error(), "list windows again") {
		t.Errorf("the message does not say to list again: %v", err)
	}
}

// A window capture must not become the default coordinate space.
//
// Measured on the real machine: window captures were off by a lot and display captures
// were fine. The window plan was overwriting the display plan, so a later default
// coord_space="model" click added the window's origin to a coordinate that was already a
// screen pixel — shifted by however far the window sat from the corner.
func TestWindowCaptureDoesNotPoisonTheDisplayPlan(t *testing.T) {
	s, fd, _ := newTestServer(t)
	ctx := context.Background()

	// A display capture establishes the screen coordinate space.
	displayPlan, _ := coord.PlanFromSizes(0, `\\.\DISPLAY1`,
		coord.Rect{X: 0, Y: 0, W: 1920, H: 1080}, 1920, 1080, 960, 540)
	fd.shot = &platform.Shot{
		Image: testShot().Image, Width: 960, Height: 540,
		MonitorIndex: 0, MonitorName: `\\.\DISPLAY1`,
		Bounds:      [4]int{0, 0, 1920, 1080},
		NativeWidth: 1920, NativeHeight: 1080,
		Backend: platform.BackendDuplication, Plan: displayPlan,
	}
	if _, _, err := s.Screenshot(ctx, nil, ScreenshotIn{}); err != nil {
		t.Fatalf("screenshot: %v", err)
	}

	// Then a window capture, whose origin is not the screen's.
	winPlan, _ := coord.PlanFromSizes(-1, "C",
		coord.Rect{X: 224, Y: 104, W: 1266, H: 853}, 1266, 853, 1266, 853)
	fd.windows = []platform.Window{{ID: 7, Title: "T", W: 1266, H: 853, X: 224, Y: 104}}
	fd.windowShot = &platform.Shot{
		Image: testShot().Image, Width: 1266, Height: 853,
		MonitorIndex: -1, MonitorName: "app",
		Bounds:      [4]int{224, 104, 1266, 853},
		NativeWidth: 1266, NativeHeight: 853,
		Backend: platform.BackendGDI, Plan: winPlan,
	}
	if _, _, err := s.ScreenshotWindow(ctx, nil, ScreenshotWindowIn{ID: 7}); err != nil {
		t.Fatalf("screenshot_window: %v", err)
	}

	// A default (model-space) click must still resolve through the DISPLAY plan.
	// On a 960-wide picture of a 1920 screen, model (480,270) is screen (960,540).
	sx, sy, _, err := s.resolve(480, 270, "", nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if sx != 960 || sy != 540 {
		t.Errorf("model (480,270) resolved to (%d,%d), want (960,540); "+
			"the window capture replaced the display plan", sx, sy)
	}
}

// Both capture tools must agree about how much to shrink, or a coordinate carried from one
// picture to the other is wrong by the ratio.
func TestWindowCaptureHonoursTheSameScaleAsScreenshot(t *testing.T) {
	s, fd, _ := newTestServer(t)
	ctx := context.Background()

	// Configure 1/2, the way a real config would.
	s.Config = fixedSettings{
		stop: "Ctrl+Alt+Pause", resume: "Ctrl+Alt+Home",
		stopC: mustChord("ctrl+alt+pause"), resumeC: mustChord("ctrl+alt+home"),
		scale: "1/2",
	}
	fd.windows = []platform.Window{{ID: 9, Title: "T", W: 1266, H: 853, X: 100, Y: 50}}
	fd.windowShot = &platform.Shot{
		Image: testShot().Image, Width: 633, Height: 427,
		MonitorIndex: -1, MonitorName: "app",
		Bounds:      [4]int{100, 50, 1266, 853},
		NativeWidth: 1266, NativeHeight: 853,
		Backend: platform.BackendGDI,
	}
	if _, _, err := s.ScreenshotWindow(ctx, nil, ScreenshotWindowIn{ID: 9}); err != nil {
		t.Fatalf("screenshot_window: %v", err)
	}

	// The requested longest edge must be half of the window's 1266, not the configured
	// pixel default of 960 (which would not shrink this window at all).
	got := fd.lastWindowMaxEdge()
	if want := 1266 / 2; got != want {
		t.Errorf("window capture asked for max edge %d, want %d (half of the window, "+
			"matching screenshot's 1/2)", got, want)
	}
}

// A scale given explicitly on the call must win over the configured one.
func TestWindowCaptureTakesAnExplicitScale(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.windows = []platform.Window{{ID: 3, Title: "T", W: 800, H: 600}}
	fd.windowShot = &platform.Shot{
		Image: testShot().Image, Width: 200, Height: 150,
		MonitorName: "app", Bounds: [4]int{0, 0, 800, 600},
		NativeWidth: 800, NativeHeight: 600, Backend: platform.BackendGDI,
	}
	quarter := "1/4"
	if _, _, err := s.ScreenshotWindow(context.Background(), nil, ScreenshotWindowIn{ID: 3, Scale: &quarter}); err != nil {
		t.Fatalf("screenshot_window: %v", err)
	}
	if got, want := fd.lastWindowMaxEdge(), 800/4; got != want {
		t.Errorf("max edge = %d, want %d", got, want)
	}
}

// The summary must warn that this picture's coordinates are not the display's, because a
// caller that assumes they are clicks in the wrong place.
func TestWindowCaptureSaysItsCoordinatesAreItsOwn(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.windows = []platform.Window{{ID: 5, Title: "T", W: 400, H: 300, X: 300, Y: 200}}
	plan, _ := coord.PlanFromSizes(-1, "C", coord.Rect{X: 300, Y: 200, W: 400, H: 300}, 400, 300, 400, 300)
	fd.windowShot = &platform.Shot{
		Image: testShot().Image, Width: 400, Height: 300,
		MonitorName: "app", Bounds: [4]int{300, 200, 400, 300},
		NativeWidth: 400, NativeHeight: 300, Backend: platform.BackendGDI, Plan: plan,
	}
	res, _, err := s.ScreenshotWindow(context.Background(), nil, ScreenshotWindowIn{ID: 5})
	if err != nil {
		t.Fatal(err)
	}
	text := textOf(res)
	if !strings.Contains(text, "只对这张图有效") {
		t.Errorf("the summary does not say the coordinates are picture-specific:\n%s", text)
	}
	if !strings.Contains(text, "screen") {
		t.Errorf("the summary does not say how to turn them into screen pixels:\n%s", text)
	}
}
