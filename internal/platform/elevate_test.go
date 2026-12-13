package platform

// When to ask for elevation.
//
// The rules matter more than the Win32 call: an MCP client reconnects, sometimes many times
// an hour, and a UAC prompt on each reconnect makes the program unusable. So the prompt is
// tied to "the question has not been asked" rather than to "elevation is needed".

import (
	"os"
	"path/filepath"
	"testing"
)

// withMarker points the marker at a temporary file so a test does not depend on where the
// test binary lives.
func withMarker(t *testing.T) (path string) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, ".elevation-asked")
	old := elevationMarkerOverride
	elevationMarkerOverride = func() string { return path }
	t.Cleanup(func() { elevationMarkerOverride = old })
	return path
}

// A query must never put a consent dialog on screen: --version is a question, and asking
// for administrator rights to answer it is hostile.
func TestQueriesNeverPrompt(t *testing.T) {
	withMarker(t)
	if NeedsElevationPrompt(false, false, true) {
		t.Error("a query run asked for elevation")
	}
}

// --no-elevate is an answer, not a hint.
func TestNoElevateIsObeyed(t *testing.T) {
	withMarker(t)
	if NeedsElevationPrompt(false, true, false) {
		t.Error("--no-elevate was ignored")
	}
}

// The first run asks; every run after it does not. That is the whole point: one
// interruption, remembered.
func TestFirstRunAsksAndTheSecondDoesNot(t *testing.T) {
	path := withMarker(t)

	if elevationDecided() {
		t.Fatal("a fresh marker directory reported the question as already answered")
	}

	if err := MarkElevationAsked(); err != nil {
		t.Fatalf("recording the decision: %v", err)
	}
	if !elevationDecided() {
		t.Error("the decision was not recorded")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the marker file is missing: %v", err)
	}
}

// A marker that cannot be located must count as "already decided", because asking on every
// start is worse than not asking at all.
func TestMissingMarkerLocationMeansDoNotAsk(t *testing.T) {
	old := elevationMarkerOverride
	elevationMarkerOverride = func() string { return "" }
	t.Cleanup(func() { elevationMarkerOverride = old })

	if !elevationDecided() {
		t.Error("with nowhere to record the answer, the question was treated as unanswered")
	}
}

// Recording must be safe to call twice: a crash mid-prompt means the caller may retry.
func TestMarkingIsRepeatable(t *testing.T) {
	withMarker(t)
	if err := MarkElevationAsked(); err != nil {
		t.Fatal(err)
	}
	if err := MarkElevationAsked(); err != nil {
		t.Errorf("recording twice failed: %v", err)
	}
}
