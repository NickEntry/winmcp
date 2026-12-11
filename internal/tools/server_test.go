package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/platform"
)

// The declaration decides what the model will even try. Claiming a fullscreen game
// cannot be captured makes the model skip a screenshot it could have taken; this
// pins the claim to the mechanism that actually exists.
func TestCapabilitiesDeclareFullscreenCapture(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, out, err := s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Limits.CapturesFullscreenApps != "gdi-fallback" {
		t.Errorf("captures_fullscreen_apps = %q, want \"gdi-fallback\"", out.Limits.CapturesFullscreenApps)
	}
	if out.Capture.Fallback != "gdi" {
		t.Errorf("the declaration names fallback %q but claims a gdi-fallback capture path", out.Capture.Fallback)
	}
	// UAC is a real boundary and must keep saying so.
	if out.Limits.CapturesUAC {
		t.Error("the declaration claims the UAC secure desktop can be captured")
	}
}

// The capture notes are what a model reads before deciding how much to trust a
// black frame; they must mention both paths.
func TestCapabilitiesExplainTheFallback(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, out, err := s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"gdi", "fullscreen"} {
		if !containsFold(out.Capture.Notes, want) {
			t.Errorf("capture notes do not mention %q: %s", want, out.Capture.Notes)
		}
	}
}

func containsFold(haystack, needle string) bool {
	h, n := []rune(haystack), []rune(needle)
	if len(n) == 0 {
		return true
	}
	for i := 0; i+len(n) <= len(h); i++ {
		match := true
		for j := range n {
			a, b := h[i+j], n[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// The image is all a client may render, so the backend has to ride along in a text
// block. Without it a fallback capture is indistinguishable from a normal one.
func TestScreenshotReportsBackendInText(t *testing.T) {
	s, fd, _ := newTestServer(t)
	shot := testShot()
	shot.Backend = platform.BackendGDI
	shot.Note = "dxgi returned an empty frame; fell back to gdi"
	fd.shot = shot

	res, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{})
	if err != nil {
		t.Fatal(err)
	}
	var imageSeen, textSeen bool
	var text string
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcp.ImageContent:
			imageSeen = true
		case *mcp.TextContent:
			textSeen = true
			text += v.Text
		}
	}
	if !imageSeen {
		t.Fatal("no image block")
	}
	if !textSeen {
		t.Fatal("no text block, so the backend is invisible in a client that only shows the image")
	}
	for _, want := range []string{"后端 gdi", "fell back to gdi", "本图 1280x720", "屏幕 2560x1440", "scale 0.500"} {
		if !strings.Contains(text, want) {
			t.Errorf("the summary %q is missing %q", text, want)
		}
	}
}

// A uniform frame must say so in the text block too, not only in structured content.
func TestScreenshotWarningReachesTextBlock(t *testing.T) {
	s, fd, _ := newTestServer(t)
	shot := testShot()
	shot.Uniform = true
	fd.shot = shot

	res, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	for _, c := range res.Content {
		if v, ok := c.(*mcp.TextContent); ok {
			text += v.Text
		}
	}
	if !strings.Contains(text, "WARNING") {
		t.Errorf("the warning did not reach the visible text: %q", text)
	}
}

// The declaration lists every tool once. A duplicate is not cosmetic: a model reading
// the list to decide what exists sees a set, and a set with repeats is a sign the list
// was assembled by hand-editing rather than derived.
func TestToolListHasNoDuplicates(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, out, err := s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, name := range out.Tools {
		if seen[name] {
			t.Errorf("%q is listed twice", name)
		}
		seen[name] = true
	}
	// And the read-only / refused / allowed lists must all be subsets of it.
	for _, group := range [][]string{out.ReadOnlyTools, out.Emergency.RefusedTools, out.Emergency.AllowedTools} {
		for _, name := range group {
			if !seen[name] {
				t.Errorf("%q appears in a permission list but not in tools", name)
			}
		}
	}
}
