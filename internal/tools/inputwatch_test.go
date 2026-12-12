package tools

// Tests for the note a model receives when somebody else touched the machine.
//
// The note is the whole point of the detector: without it, a model that sees an
// unexpected screen concludes the tool is broken. These tests drive the middleware the
// same way the MCP server does, so what they assert is what a model would actually
// read.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/watch"
)

// The note must be absent when nothing happened, and present when it did.
//
// A note on every call would be worse than none: a model that sees it constantly
// learns to skip it, and then the one time it matters it is skipped too.
func TestNoteAppearsOnlyWhenThereWasInput(t *testing.T) {
	s, fd, _ := newTestServer(t)

	// A quiet machine: the input tick never changes.
	res := runThroughMiddleware(t, s, "get_cursor")
	if text := textOf(res); strings.Contains(text, "预期外的输入") {
		t.Errorf("a quiet machine produced a note:\n%s", text)
	}

	// Now somebody moves the mouse between the two samples.
	fd.mu.Lock()
	fd.inputTick = 5000
	fd.cursorPos = [2]int32{300, 400}
	fd.mu.Unlock()

	res = runThroughMiddleware(t, s, "get_cursor")
	text := textOf(res)
	if !strings.Contains(text, "预期外的输入") {
		t.Errorf("input nobody claimed produced no note:\n%s", text)
	}
	if !strings.Contains(text, "300,400") {
		t.Errorf("the note does not mention where the pointer went:\n%s", text)
	}
}

// Input that lands inside the call must be flagged as the dangerous case, because the
// screen the model was looking at and the screen the action landed on may differ.
func TestNoteDuringCallIsFlagged(t *testing.T) {
	s, fd, _ := newTestServer(t)

	// The handler itself moves the tick, which is what "somebody acted while the tool
	// was running" looks like from the sampler's side.
	s.Watch.BeginCall("probe", fd.SampleInput("probe"))
	fd.mu.Lock()
	fd.inputTick = 9000
	fd.cursorPos = [2]int32{10, 20}
	fd.mu.Unlock()
	s.Watch.Observe(fd.SampleInput("mid"))
	s.Watch.EndCall("probe", fd.SampleInput("probe"))
	r := s.Watch.Drain()

	note := noteUnexpectedInput(r)
	if !strings.Contains(note, "执行期间") {
		t.Errorf("activity inside a call was not flagged as such: %q", note)
	}
	if !strings.Contains(note, "重新截图") {
		t.Errorf("the note does not say what to do about it: %q", note)
	}
}

// Between calls, the note must say so plainly — that is the common case and the one
// where the model most often blames the tool.
func TestNoteBetweenCallsIsNotAnAlarm(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.Watch.Observe(watch.Sample{At: time.Now(), Input: 100, Cursor: [2]int32{0, 0}})
	s.Watch.Observe(watch.Sample{At: time.Now(), Input: 200, Cursor: [2]int32{50, 50}})
	note := noteUnexpectedInput(s.Watch.Drain())
	if strings.Contains(note, "⚠") {
		t.Errorf("activity between calls was dressed as an alarm: %q", note)
	}
	if !strings.Contains(note, "有人动过") {
		t.Errorf("the note does not say a person may have acted: %q", note)
	}
}

// The note must never claim a count of inputs. The API cannot support one, and a
// precise-looking wrong number is worse than an honest interval count.
func TestNoteDoesNotClaimAnInputCount(t *testing.T) {
	r := watch.Report{Windows: 3, FirstAt: "10:00:00.000", LastAt: "10:00:02.000"}
	note := noteUnexpectedInput(r)
	if strings.Contains(note, "3 次") {
		t.Errorf("the note claims 3 inputs; GetLastInputInfo cannot count: %q", note)
	}
	if !strings.Contains(note, "3 段") {
		t.Errorf("the note does not describe windows of time: %q", note)
	}
}

// The image block must stay first: a client that renders only the image would lose it
// if the note were prepended.
func TestNoteGoesAfterTheImage(t *testing.T) {
	res := &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{MIMEType: "image/png", Data: []byte{1, 2, 3}},
		&mcp.TextContent{Text: "本图 1280x720"},
	}}
	appendNote(res, "提示：有人动过。")
	if len(res.Content) != 2 {
		t.Fatalf("content blocks = %d, want 2", len(res.Content))
	}
	if _, ok := res.Content[0].(*mcp.ImageContent); !ok {
		t.Error("the image is no longer the first content block")
	}
	if text := textOf(res); !strings.Contains(text, "有人动过") {
		t.Errorf("the note was not appended to the text block: %q", text)
	}
}

// Applying the note twice must not duplicate it: a middleware that runs twice (stdio
// and HTTP in one process) should not double the text.
func TestNoteIsNotDuplicated(t *testing.T) {
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "result"}}}
	note := "提示：有人动过。"
	appendNote(res, note)
	appendNote(res, note)
	if got := strings.Count(textOf(res), note); got != 1 {
		t.Errorf("the note appears %d times, want 1", got)
	}
}

// runThroughMiddleware drives one tools/call through the real middleware chain.
func runThroughMiddleware(t *testing.T, s *Server, tool string) mcp.Result {
	t.Helper()
	var handler mcp.MethodHandler = func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	}
	wrapped := s.InputWatchMiddleware()(handler)
	req := &mcp.ServerRequest[*mcp.CallToolParamsRaw]{
		Params: &mcp.CallToolParamsRaw{Name: tool},
	}
	res, err := wrapped(context.Background(), "tools/call", req)
	if err != nil {
		t.Fatalf("middleware: %v", err)
	}
	return res
}

// textOf returns the text blocks of a result joined together.
func textOf(res mcp.Result) string {
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}
