package tools

// The frame burst.
//
// Its purpose is narrow and worth restating, because the tests are about the property that
// makes it useful rather than about frame counts: some feedback exists for less than a
// second, and a single screenshot taken after the action misses it. A model that sees
// nothing concludes the button did nothing, when in fact something appeared and faded.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Off by default, and the default must cost nothing: no capture, no extra images.
func TestFrameBurstIsOffByDefault(t *testing.T) {
	s, fd, _ := newTestServer(t)
	res := runWithFrames(t, s, "mouse_click", nil)

	images := countImages(res)
	if images != 0 {
		t.Errorf("a call with no capture_frames produced %d images, want 0", images)
	}
	if fd.captureCount() != 0 {
		t.Errorf("the backend was asked to capture %d times for an action that did not request frames", fd.captureCount())
	}
}

// When asked, the burst must produce frames and say so in the text, because a client that
// renders only text would otherwise not know they exist.
func TestFrameBurstProducesFramesAndSaysSo(t *testing.T) {
	s, fd, _ := newTestServer(t)
	args := map[string]any{"capture_frames": 3, "capture_interval_ms": 10}
	res := runWithFrames(t, s, "mouse_click", args)

	images := countImages(res)
	if images < 2 {
		t.Errorf("got %d images, want at least 2 from a 3-frame burst", images)
	}
	if got := fd.captureCount(); got < 2 {
		t.Errorf("the backend captured %d times, want at least 2", got)
	}
	text := textOf(res)
	if !strings.Contains(text, "低清帧") {
		t.Errorf("the result does not mention the burst:\n%s", text)
	}
	// And it must say why, not just that frames exist.
	if !strings.Contains(text, "一瞬间") {
		t.Errorf("the note does not say what the frames are for:\n%s", text)
	}
}

// However fast the action, a burst must produce enough frames to compare.
//
// The first design stopped the moment the action returned. A click returns in under a
// millisecond, so the burst ended with ONE frame — and one picture of a thing that changed
// is not evidence that it changed. This test failed intermittently on exactly that, which
// is the kind of bug that ships because a test suite that runs once in a while passes.
func TestBurstAlwaysProducesEnoughToCompare(t *testing.T) {
	s, _, _ := newTestServer(t)
	// An action that returns instantly, and one frame requested.
	args := map[string]any{"capture_frames": 1, "capture_interval_ms": 1}
	res := runWithFrames(t, s, "mouse_click", args)

	if got := countImages(res); got < MinFrames {
		t.Errorf("got %d frames from an instant action, want at least %d: "+
			"one frame cannot show a change", got, MinFrames)
	}
}

// A burst must not hold the call open for its full duration when the action finishes
// early: the frames exist to explain the action, not to pace it.
func TestFrameBurstStopsWhenTheActionReturns(t *testing.T) {
	s, _, _ := newTestServer(t)
	// Ask for the maximum at a long interval. If the burst ran to completion the test
	// would take MaxFrames * interval; it must return almost immediately instead.
	args := map[string]any{"capture_frames": MaxFrames, "capture_interval_ms": 1000}

	start := time.Now()
	res := runWithFrames(t, s, "mouse_click", args)
	elapsed := time.Since(start)

	if elapsed > 500*time.Millisecond {
		t.Errorf("a fast action took %v with a 1s frame interval; the burst did not stop with the action", elapsed)
	}
	// It should still have produced the first frame, which is taken immediately.
	if countImages(res) == 0 {
		t.Error("no frames at all: the first frame must be taken before waiting for any interval")
	}
}

// The bounds must be enforced rather than trusted. A caller asking for a thousand frames
// would otherwise hold a call open for a hundred seconds.
func TestFrameBurstBounds(t *testing.T) {
	spec := frameRequestFrom(callWithArgs(t, "mouse_click", map[string]any{
		"capture_frames":      9999,
		"capture_interval_ms": 999999,
		"capture_max_edge":    -5,
	}))
	if spec.Frames != MaxFrames {
		t.Errorf("frames = %d, want the bound %d", spec.Frames, MaxFrames)
	}
	if spec.IntervalMs != MaxFrameIntervalMs {
		t.Errorf("interval = %d, want the bound %d", spec.IntervalMs, MaxFrameIntervalMs)
	}
	if spec.MaxEdge != DefaultFrameEdge {
		t.Errorf("max edge = %d, want the default %d for a non-positive value", spec.MaxEdge, DefaultFrameEdge)
	}
}

// Omitting the interval must use the default rather than zero, which would be a busy loop.
func TestFrameBurstDefaultsTheInterval(t *testing.T) {
	spec := frameRequestFrom(callWithArgs(t, "mouse_click", map[string]any{"capture_frames": 4}))
	if spec.IntervalMs != DefaultFrameIntervalMs {
		t.Errorf("interval = %d, want the default %d", spec.IntervalMs, DefaultFrameIntervalMs)
	}
	if spec.MaxEdge != DefaultFrameEdge {
		t.Errorf("max edge = %d, want the default %d", spec.MaxEdge, DefaultFrameEdge)
	}
}

// A capture failure must not lose the action's own result. The action is what the caller
// asked for; the frames are evidence about it.
func TestFrameBurstFailureKeepsTheActionResult(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.captureErr = errTestCapture

	args := map[string]any{"capture_frames": 2, "capture_interval_ms": 10}
	res := runWithFrames(t, s, "mouse_click", args)

	// The action still happened. A click is recorded as its down/up pair.
	if got := fd.allWrites(); !strings.Contains(got, "btnDown") {
		t.Errorf("the action did not run: %q", got)
	}
	// And the result is still there.
	if text := textOf(res); !strings.Contains(text, "click") && text == "" {
		t.Error("the action's own text was lost")
	}
	// No images, because none could be taken.
	if countImages(res) != 0 {
		t.Errorf("got %d images from a failing capture", countImages(res))
	}
}

// The frames must go after the action's own images and before its text, so a client that
// renders only the first image shows the action rather than a frame from mid-burst.
func TestFramesGoAfterTheActionsOwnImages(t *testing.T) {
	res := &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{MIMEType: "image/png", Data: []byte{1}},
		&mcp.TextContent{Text: "the action"},
	}}
	frames := []capturedFrame{
		{PNG: []byte{2}, Width: 10, Height: 10},
		{PNG: []byte{3}, Width: 10, Height: 10},
	}
	appendFrames(res, frames, frameRequest{Frames: 2, IntervalMs: 100, MaxEdge: 640})

	if len(res.Content) != 4 {
		t.Fatalf("content = %d blocks, want 4", len(res.Content))
	}
	if _, ok := res.Content[0].(*mcp.ImageContent); !ok {
		t.Error("the action's own image is no longer first")
	}
	if got := res.Content[0].(*mcp.ImageContent).Data[0]; got != 1 {
		t.Errorf("first image is %d, want the action's own (1)", got)
	}
	if _, ok := res.Content[3].(*mcp.TextContent); !ok {
		t.Error("the text block is no longer last")
	}
}

// Every action tool must advertise the parameter, or a model cannot know it exists.
func TestActionToolsAdvertiseFrameCapture(t *testing.T) {
	s, _, _ := newTestServer(t)
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	s.Register(srv)

	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil)
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The tools that change something. A read-only tool has nothing to explain with a
	// burst, so it does not carry the parameter.
	actions := map[string]bool{
		"mouse_move": true, "mouse_move_relative": true, "mouse_click": true,
		"mouse_drag": true, "mouse_scroll": true, "mouse_down": true, "mouse_up": true,
		"type_text": true, "press_key": true, "key_down": true, "key_up": true,
		"alt_tab": true, "script_run": true,
	}
	for _, tool := range list.Tools {
		if !actions[tool.Name] {
			continue
		}
		var schema map[string]any
		b, _ := json.Marshal(tool.InputSchema)
		if err := json.Unmarshal(b, &schema); err != nil {
			t.Fatalf("%s: schema is not JSON: %v", tool.Name, err)
		}
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["capture_frames"]; !ok {
			t.Errorf("tool %q does not advertise capture_frames, so a model cannot ask for frames", tool.Name)
		}
	}
}

// runWithFrames drives one tools/call through the frame middleware.
func runWithFrames(t *testing.T, s *Server, tool string, args map[string]any) mcp.Result {
	t.Helper()
	var handler mcp.MethodHandler = func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		// Stand in for the tool: record that it ran, so a test can tell the action from
		// the frames.
		_, _, _ = s.MouseClick(ctx, nil, MouseClickIn{CoordSpace: "screen"})
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: "click done"},
		}}, nil
	}
	wrapped := s.FrameCaptureMiddleware()(handler)
	res, err := wrapped(context.Background(), "tools/call", callWithArgs(t, tool, args))
	if err != nil {
		t.Fatalf("middleware: %v", err)
	}
	return res
}

// callWithArgs builds a tools/call request with raw JSON arguments.
func callWithArgs(t *testing.T, tool string, args map[string]any) mcp.Request {
	t.Helper()
	var raw json.RawMessage
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		raw = b
	}
	return &mcp.ServerRequest[*mcp.CallToolParamsRaw]{
		Params: &mcp.CallToolParamsRaw{Name: tool, Arguments: raw},
	}
}

func countImages(res mcp.Result) int {
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil {
		return 0
	}
	n := 0
	for _, c := range r.Content {
		if _, ok := c.(*mcp.ImageContent); ok {
			n++
		}
	}
	return n
}
