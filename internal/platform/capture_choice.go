package platform

import (
	"time"

	"github.com/go-mswin/screencapture"
)

// Backend choice, kept out of the Windows-only file so the rules can be tested on
// any machine.
//
// The rules themselves are small, and that is the point: they encode "an empty
// frame from duplication is not an answer, it is a reason to ask someone else".
// Getting them wrong is not a crash — it is a black screenshot that looks like a
// working one, which is the failure mode this whole file exists to prevent.

// DXGIRecheckAfter is how long an "empty duplication" memory is trusted before
// duplication is tried again.
//
// Without an expiry the memory is a one-way door: after one fullscreen session the
// process would use GDI forever, never noticing that the game closed and that the
// cheaper change-driven path is available again. Ten seconds costs at most one extra
// blank capture per ten seconds while a game is running, and heals within ten
// seconds after it exits.
const DXGIRecheckAfter = 10 * time.Second

// shouldSkipDXGI reports whether an "auto" capture should go straight to GDI
// because duplication was recently returning empty frames on this monitor.
//
// Only "auto" may skip: a caller that explicitly asked for dxgi is entitled to see
// dxgi's answer, including a black one. A zero `since` means nothing is remembered.
func shouldSkipDXGI(want screencapture.Backend, since, now time.Time) bool {
	if want != screencapture.BackendAuto || since.IsZero() {
		return false
	}
	return now.Sub(since) < DXGIRecheckAfter
}

// shouldRetryWithGDI reports whether a uniform frame should be retried on the GDI
// backend.
//
// Only "auto" retries. "gdi" already is the last resort, and "dxgi" was named
// explicitly, so retrying either would be answering a different question than the
// one asked.
func shouldRetryWithGDI(want screencapture.Backend, uniform bool) bool {
	return want == screencapture.BackendAuto && uniform
}

// shouldRememberDXGIEmpty reports whether a monitor should be marked as having an
// empty duplication output, so later "auto" captures skip it.
//
// It is the same condition as shouldRetryWithGDI, kept as its own name because it
// is written at a different place and means something different there: one decides
// what to return now, the other decides what to do next time.
func shouldRememberDXGIEmpty(want screencapture.Backend, uniform bool) bool {
	return want == screencapture.BackendAuto && uniform
}

// shouldClearDXGIEmpty reports whether a successful capture means the monitor's
// duplication is working again and the skip should be forgotten.
func shouldClearDXGIEmpty(since time.Time, uniform bool) bool {
	return !since.IsZero() && !uniform
}
