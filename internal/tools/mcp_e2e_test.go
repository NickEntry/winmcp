package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/safety"
)

// TestMCPEndToEnd drives the real SDK over an in-memory transport.
//
// The unit tests above call handlers directly, which proves the logic but not the
// wire: a tool whose schema the SDK rejects, or an image block that serialises to
// the wrong field, would pass those and fail in a client. This one connects a real
// mcp.Client to a real mcp.Server and speaks JSON-RPC.
func TestMCPEndToEnd(t *testing.T) {
	s, fd, st := newTestServer(t)

	srv := mcp.NewServer(&mcp.Implementation{Name: "winmcp", Version: "test"}, nil)
	s.Register(srv)

	clientT, serverT := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// The server must connect first: the client initialises the session on connect.
	go func() {
		if err := srv.Run(ctx, serverT); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("server stopped: %v", err)
		}
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "test"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer session.Close()

	// ---- tools/list ----

	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	got := map[string]*mcp.Tool{}
	for _, tool := range list.Tools {
		got[tool.Name] = tool
	}
	want := []string{
		"screenshot", "list_monitors", "get_cursor",
		"mouse_move", "mouse_move_relative", "mouse_click", "mouse_drag", "mouse_scroll",
		"mouse_down", "mouse_up",
		"type_text", "press_key", "key_down", "key_up", "keys_held",
		"alt_tab", "script_run", "script_status", "script_abort",
		"emergency_status", "emergency_resume", "capabilities",
		"unexpected_inputs", "list_windows", "screenshot_window",
		"script_save", "script_list", "script_get", "script_delete",
	}
	for _, name := range want {
		tool, ok := got[name]
		if !ok {
			t.Errorf("tool %q is not registered", name)
			continue
		}
		if tool.Description == "" {
			t.Errorf("tool %q has no description", name)
		}
		// A tool with no input schema is one a client cannot call with arguments,
		// and one the model cannot see the parameters of.
		if tool.InputSchema == nil {
			t.Errorf("tool %q has no input schema", name)
		}
	}
	if len(list.Tools) != len(want) {
		t.Errorf("registered %d tools, want %d", len(list.Tools), len(want))
	}
	// The other direction: every registered tool must appear in `want`. Without this,
	// adding a tool and forgetting to list it here passed — which is exactly how
	// unexpected_inputs ended up registered but missing from capabilities' own tool
	// list, where a model reads it.
	for _, tool := range list.Tools {
		if !slices.Contains(want, tool.Name) {
			t.Errorf("tool %q is registered but not listed in this test's expectation", tool.Name)
		}
	}

	// ---- capabilities ----

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "capabilities", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("capabilities: %v", err)
	}
	if res.IsError {
		t.Fatalf("capabilities returned an error: %v", contentText(res))
	}
	var caps CapabilitiesOut
	if err := json.Unmarshal(structuredJSON(t, res), &caps); err != nil {
		t.Fatalf("capabilities structured content: %v", err)
	}
	if caps.Hotkey.Method != "RegisterHotKey" {
		t.Errorf("hotkey method over the wire = %q", caps.Hotkey.Method)
	}
	if len(caps.HooksInstalled) != 0 {
		t.Errorf("hooks_installed over the wire = %v", caps.HooksInstalled)
	}

	// ---- screenshot: a real image block on the wire ----

	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "screenshot",
		Arguments: map[string]any{"downscale": 640},
	})
	if err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	if res.IsError {
		t.Fatalf("screenshot returned an error: %v", contentText(res))
	}
	var imageBlock *mcp.ImageContent
	for _, c := range res.Content {
		if img, ok := c.(*mcp.ImageContent); ok {
			imageBlock = img
		}
	}
	if imageBlock == nil {
		t.Fatalf("no image content block on the wire; got %d block(s): %s", len(res.Content), contentTypes(res))
	}
	if imageBlock.MIMEType != "image/png" {
		t.Errorf("mime type = %q", imageBlock.MIMEType)
	}
	// The client decodes what the server sent, so this proves the SDK base64-encoded
	// the bytes exactly once rather than the tool pre-encoding them.
	raw, err := base64.StdEncoding.DecodeString(string(imageBlock.Data))
	if err == nil && len(raw) > 8 && string(raw[1:4]) == "PNG" {
		t.Fatal("the data arrived base64-of-base64: the tool must hand the SDK raw bytes")
	}
	if len(imageBlock.Data) < 8 || string(imageBlock.Data[1:4]) != "PNG" {
		t.Errorf("image data is not a PNG: % x", imageBlock.Data[:min(8, len(imageBlock.Data))])
	}

	// The metadata block has to arrive too, or a model sees a picture with no
	// coordinate space attached.
	var meta ScreenshotOut
	if err := json.Unmarshal(structuredJSON(t, res), &meta); err != nil {
		t.Fatalf("screenshot structured content: %v", err)
	}
	if meta.CoordSpace == "" || meta.ImageWidth == 0 {
		t.Errorf("screenshot metadata = %+v", meta)
	}

	// ---- a write through the wire ----

	// The plan came from the screenshot above, so model coordinates work.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "mouse_click",
		Arguments: map[string]any{"x": 320, "y": 180},
	})
	if err != nil {
		t.Fatalf("mouse_click: %v", err)
	}
	if res.IsError {
		t.Fatalf("mouse_click returned an error: %v", contentText(res))
	}
	// The default landing scatter means the pointer arrives within a few pixels rather
	// than exactly on the pixel, so this asserts the promise instead of an exact string.
	fd.mu.Lock()
	landed := fd.cursor
	fd.mu.Unlock()
	if d := humanizeDistance(landed.X, landed.Y, 640, 360); d > 3 {
		t.Errorf("landed %d px from (640,360), want within 3", d)
	}

	// ---- the stop, over the wire ----

	st.Stop(safety.SourceHotkey)
	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "mouse_click",
		Arguments: map[string]any{"x": 1, "y": 1, "coord_space": "screen"},
	})
	if err != nil {
		t.Fatalf("mouse_click while stopped: %v", err)
	}
	if !res.IsError {
		t.Fatal("a write succeeded while stopped")
	}
	if !strings.Contains(contentText(res), "emergency stop") {
		t.Errorf("the refusal does not mention the stop: %q", contentText(res))
	}

	// A read still works.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "emergency_status", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("emergency_status: %v", err)
	}
	if res.IsError {
		t.Fatalf("emergency_status while stopped: %v", contentText(res))
	}

	// emergency_resume is a tool error and leaves the state alone.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "emergency_resume", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("emergency_resume: %v", err)
	}
	if !res.IsError {
		t.Fatal("emergency_resume did not return a tool error")
	}
	if !st.Stopped() {
		t.Fatal("emergency_resume cleared the stop over the wire")
	}

	// And press_key cannot synthesise the way out.
	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "press_key",
		Arguments: map[string]any{"key": "ctrl+alt+home"},
	})
	if err != nil {
		t.Fatalf("press_key: %v", err)
	}
	if !res.IsError {
		t.Fatal("press_key synthesised the resume chord over the wire")
	}
	if !st.Stopped() {
		t.Fatal("the stop was cleared by a synthesised chord over the wire")
	}

	// ---- a schema violation is rejected before the handler runs ----

	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "mouse_click",
		Arguments: map[string]any{"x": "not a number", "y": 1},
	})
	if err != nil {
		t.Fatalf("invalid arguments: %v", err)
	}
	if !res.IsError {
		t.Error("a string x was accepted for a number field")
	}
}

// structuredJSON returns a result's structured content as JSON, falling back to the
// text block the SDK adds for pre-structured-content clients.
func structuredJSON(t *testing.T, res *mcp.CallToolResult) []byte {
	t.Helper()
	if res.StructuredContent != nil {
		b, err := json.Marshal(res.StructuredContent)
		if err == nil {
			return b
		}
	}
	return []byte(contentText(res))
}

func contentText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if txt, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, txt.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func contentTypes(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		switch c.(type) {
		case *mcp.TextContent:
			parts = append(parts, "text")
		case *mcp.ImageContent:
			parts = append(parts, "image")
		default:
			parts = append(parts, "other")
		}
	}
	return strings.Join(parts, ",")
}

// humanizeDistance is the pixel distance between two points.
func humanizeDistance(ax, ay, bx, by int) int {
	dx, dy := ax-bx, ay-by
	return int(math.Round(math.Hypot(float64(dx), float64(dy))))
}
