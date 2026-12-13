package platform

// When to ask for elevation.
//
// The rules matter more than the Win32 call: an MCP client reconnects, sometimes many times
// an hour, and a UAC prompt on each reconnect makes the program unusable. So the prompt is
// tied to "this version has not been asked about" rather than to "this start".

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
	if NeedsElevationPrompt(false, false, true, "1.0.0") {
		t.Error("a query run asked for elevation")
	}
}

// --no-elevate is an answer, not a hint.
func TestNoElevateIsObeyed(t *testing.T) {
	withMarker(t)
	if NeedsElevationPrompt(false, true, false, "1.0.0") {
		t.Error("--no-elevate was ignored")
	}
}

// The first run of a version asks; the second does not.
func TestSameVersionAsksOnce(t *testing.T) {
	withMarker(t)

	if elevationDecided("1.16.0") {
		t.Fatal("a fresh marker directory reported the question as already answered")
	}
	if err := MarkElevationAsked("1.16.0"); err != nil {
		t.Fatalf("recording the decision: %v", err)
	}
	if !elevationDecided("1.16.0") {
		t.Error("the decision was not recorded for the version that made it")
	}
}

// A different version must ask again.
//
// This is the bug that shipped: the marker held no version, so installing 1.16.1 over
// 1.16.0 found an existing file and skipped the prompt. The person upgraded and silently
// lost elevation, which means clicks into an elevated window were discarded with no error.
func TestNewVersionAsksAgain(t *testing.T) {
	withMarker(t)

	if err := MarkElevationAsked("1.16.0"); err != nil {
		t.Fatal(err)
	}
	if elevationDecided("1.16.1") {
		t.Error("a new version was treated as already answered, so it would start unelevated and silently lose input")
	}
	if !elevationDecided("1.16.0") {
		t.Error("the old version's answer was lost")
	}
}

// The marker holds the version and nothing else, because it is read back for comparison.
func TestMarkerHoldsTheVersion(t *testing.T) {
	path := withMarker(t)
	if err := MarkElevationAsked("2.5.1"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if got != "2.5.1\n" {
		t.Errorf("marker holds %q, want exactly the version and a newline", got)
	}
}

// A marker that cannot be located must count as "already decided", because asking on every
// start is worse than not asking at all.
func TestMissingMarkerLocationMeansDoNotAsk(t *testing.T) {
	old := elevationMarkerOverride
	elevationMarkerOverride = func() string { return "" }
	t.Cleanup(func() { elevationMarkerOverride = old })

	if !elevationDecided("1.0.0") {
		t.Error("with nowhere to record the answer, the question was treated as unanswered")
	}
}

// Recording must be safe to call twice: a crash mid-prompt means the caller may retry.
func TestMarkingIsRepeatable(t *testing.T) {
	withMarker(t)
	if err := MarkElevationAsked("1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := MarkElevationAsked("1.0.0"); err != nil {
		t.Errorf("recording twice failed: %v", err)
	}
}

// A marker written by an older build — a bare sentence, no version — must not count as
// having answered for any version. Otherwise the first upgrade after this change would
// still be skipped.
func TestOldStyleMarkerDoesNotCountAsAnswered(t *testing.T) {
	path := withMarker(t)
	old := "The elevation prompt has been shown once. Delete this file to be asked again.\n"
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if elevationDecided("1.16.1") {
		t.Error("a marker from before the version was recorded suppressed the prompt")
	}
}
