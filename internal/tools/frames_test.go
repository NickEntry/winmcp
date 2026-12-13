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

// The count asked for is the count delivered, even when the action returns instantly.
//
// The first design stopped the moment the action returned. A click returns in under a
// millisecond, so a request of six frames produced three on the real machine — the action
// was faster than the burst, and the part worth seeing had not happened yet. Frames are
// for what happens AFTER the input lands, so the burst keeps going.
func TestBurstDeliversTheCountAskedFor(t *testing.T) {
	s, _, _ := newTestServer(t)
	args := map[string]any{"capture_frames": 5, "capture_interval_ms": 1}
	res := runWithFrames(t, s, "mouse_click", args)

	if got := countImages(res); got != 5 {
		t.Errorf("got %d frames, want exactly 5: the count is the caller's to choose", got)
	}
}

// The interval is honoured, which means the call takes about frames x interval. That cost
// is the caller's to accept by choosing the numbers, so the test pins the relationship
// rather than pretending the burst is free.
func TestBurstHonoursTheInterval(t *testing.T) {
	s, _, _ := newTestServer(t)
	// Four frames at 50ms: three gaps, so roughly 150ms.
	args := map[string]any{"capture_frames": 4, "capture_interval_ms": 50}

	start := time.Now()
	res := runWithFrames(t, s, "mouse_click", args)
	elapsed := time.Since(start)

	if got := countImages(res); got != 4 {
		t.Fatalf("got %d frames, want 4", got)
	}
	if elapsed < 100*time.Millisecond {
		t.Errorf("a 4-frame burst at 50ms took %v; the interval was not honoured", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Errorf("a 4-frame burst at 50ms took %v, which is far longer than the intervals account for", elapsed)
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

// The recommended numbers in the description must be the ones the code actually uses.
//
// A description that recommends 10 frames at 100ms while the default is something else is
// worse than no recommendation: a caller follows it, gets different behaviour, and has no
// way to tell which number was in effect.
func TestDescriptionMatchesTheDefaults(t *testing.T) {
	if DefaultFrameCount != 10 {
		t.Errorf("DefaultFrameCount = %d, but the description recommends 10", DefaultFrameCount)
	}
	if DefaultFrameIntervalMs != 100 {
		t.Errorf("DefaultFrameIntervalMs = %d, but the description recommends 100ms", DefaultFrameIntervalMs)
	}
	if DefaultFrameEdge != 640 {
		t.Errorf("DefaultFrameEdge = %d, but the description says 640", DefaultFrameEdge)
	}

	// And the constants the description quotes must be the ones the parser applies.
	spec := frameRequestFrom(callWithArgs(t, "mouse_click", map[string]any{"capture_frames": 10}))
	if spec.IntervalMs != DefaultFrameIntervalMs {
		t.Errorf("a burst with no interval got %dms, but the description says %dms",
			spec.IntervalMs, DefaultFrameIntervalMs)
	}
	if spec.MaxEdge != DefaultFrameEdge {
		t.Errorf("a burst with no max edge got %d, but the description says %d",
			spec.MaxEdge, DefaultFrameEdge)
	}
}
