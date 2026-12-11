package platform

import (
	"testing"
	"time"

	"github.com/go-mswin/screencapture"
)

// The rules exist to stop one outcome: a black screenshot that looks like a working
// one. Each combination is checked because each is reachable — a caller may name a
// backend, and "auto" is the default everyone actually uses.
func TestShouldSkipDXGI(t *testing.T) {
	now := time.Now()
	recent := now.Add(-2 * time.Second)
	stale := now.Add(-DXGIRecheckAfter - time.Second)
	var zero time.Time

	cases := []struct {
		name   string
		want   screencapture.Backend
		since  time.Time
		expect bool
	}{
		{"auto, recently empty", screencapture.BackendAuto, recent, true},
		{"auto, nothing remembered", screencapture.BackendAuto, zero, false},
		{"auto, memory expired", screencapture.BackendAuto, stale, false},
		{"gdi was asked for", screencapture.BackendGDI, recent, false},
		{"explicit dxgi is honoured", screencapture.BackendDuplication, recent, false},
	}
	for _, c := range cases {
		if got := shouldSkipDXGI(c.want, c.since, now); got != c.expect {
			t.Errorf("%s: shouldSkipDXGI = %v, want %v", c.name, got, c.expect)
		}
	}

	// The expiry is the whole point: without it a game session pins the process to
	// GDI for good.
	if shouldSkipDXGI(screencapture.BackendAuto, stale, now) {
		t.Error("an empty-duplication memory never expires, so dxgi is never retried")
	}
}

func TestShouldRetryWithGDI(t *testing.T) {
	cases := []struct {
		want    screencapture.Backend
		uniform bool
		expect  bool
	}{
		{screencapture.BackendAuto, true, true},         // auto + blank: ask gdi
		{screencapture.BackendAuto, false, false},       // auto + content: done
		{screencapture.BackendGDI, true, false},         // already gdi: nothing to retry
		{screencapture.BackendDuplication, true, false}, // explicit dxgi: a black frame is the answer
		{screencapture.BackendDuplication, false, false},
	}
	for _, c := range cases {
		if got := shouldRetryWithGDI(c.want, c.uniform); got != c.expect {
			t.Errorf("shouldRetryWithGDI(%v, %v) = %v, want %v", c.want, c.uniform, got, c.expect)
		}
	}
}

// gdi retrying itself is pointless and would double the cost of every empty
// screenshot; this is the guard that stops it.
func TestGDI_IsNotRetried(t *testing.T) {
	if shouldRetryWithGDI(screencapture.BackendGDI, true) {
		t.Fatal("an empty gdi frame would be retried on gdi again")
	}
}

func TestShouldRememberDXGIEmpty(t *testing.T) {
	if !shouldRememberDXGIEmpty(screencapture.BackendAuto, true) {
		t.Error("an empty auto frame was not remembered, so the next call repeats the blank attempt")
	}
	if shouldRememberDXGIEmpty(screencapture.BackendAuto, false) {
		t.Error("a frame with content was remembered as empty")
	}
	if shouldRememberDXGIEmpty(screencapture.BackendDuplication, true) {
		t.Error("an explicit dxgi request was remembered as auto")
	}
}

// Without this the process would stay on GDI forever after one fullscreen session.
func TestShouldClearDXGIEmpty(t *testing.T) {
	since := time.Now().Add(-time.Second)
	if !shouldClearDXGIEmpty(since, false) {
		t.Error("content did not clear the remembered empty state")
	}
	if shouldClearDXGIEmpty(since, true) {
		t.Error("an empty frame cleared the empty state")
	}
	if shouldClearDXGIEmpty(time.Time{}, false) {
		t.Error("a clean state reported a clear")
	}
}
