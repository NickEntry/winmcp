package tools

// Tests for the one thing every stop path must guarantee: after it, the machine is not
// still being driven.
//
// Three situations share that requirement — the emergency stop, script_abort, and the
// process going away — and they used to be three partial implementations. The failure
// they all guard against is the same one: something is still held, or still running,
// when the person has been told everything stopped.

import (
	"context"
	"strings"
	"testing"
	"time"

	"winmcp/internal/script"
)

// The stop must interrupt a long step, not wait for it to finish.
//
// A guard between steps is not enough: a script sitting in a 30-second wait is not
// between steps, it is inside one. Without cancelling the context the stop would be
// reported as done while the machine carried on for another thirty seconds, and the
// person who pressed it would be told something that was not true.
//
// This is the test that distinguishes "the script noticed on its next step" from
// "the stop actually reached into the running step". The first would pass a naive
// check; only the second keeps the promise the stop makes.
func TestStopInterruptsALongStep(t *testing.T) {
	s, _, st := newTestServer(t)
	s.WireStopReleasesKeys()

	start := time.Now()
	_, out, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{
		Steps: []script.Step{
			{Op: "wait", Ms: 30000},
		},
	})
	if err != nil {
		t.Fatalf("script_run: %v", err)
	}
	// Let it get into the wait before stopping.
	time.Sleep(50 * time.Millisecond)

	st.Stop("test")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, status, _ := s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: out.ID})
		if status.State != "running" {
			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Errorf("the script took %v to stop; the stop did not interrupt the wait", elapsed)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("a 30-second wait was still running 3 seconds after the stop; " +
		"the stop only reaches step boundaries, not the step in progress")
}

// The stop must cancel a running script, not just release the keys it happens to be
// holding at that instant.
//
// Releasing W while the script is between steps only means the script presses W again
// on its next step. The person presses stop, sees "released: W", and watches the
// character keep walking.
func TestStopCancelsRunningScript(t *testing.T) {
	s, fd, st := newTestServer(t)
	s.WireStopReleasesKeys()

	// Hold the backend inside key_down(w) so the stop arrives while the script is
	// genuinely mid-step, with W down.
	arrived := make(chan struct{})
	release := make(chan struct{})
	fd.onKeyDown = func(ctx context.Context, chord string) {
		if chord != "W" {
			return
		}
		close(arrived)
		// Wait for the release, or for the context to be cancelled — whichever comes
		// first. A real step behaves this way, so a settle here is prompt rather than
		// a three-second timeout that hides whether cancellation worked.
		select {
		case <-release:
		case <-ctx.Done():
		}
	}

	_, out, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{
		Steps: []script.Step{
			{Op: "key_down", Key: "w"},
			{Op: "wait", Ms: 5000},
			{Op: "key_up", Key: "w"},
		},
	})
	if err != nil {
		t.Fatalf("script_run: %v", err)
	}

	select {
	case <-arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("the script never reached key_down(w)")
	}

	// The person presses stop.
	st.Stop("test")
	close(release)

	// The script must reach a terminal state and must not have run its later steps.
	deadline := time.Now().Add(5 * time.Second)
	var status Status
	for time.Now().Before(deadline) {
		_, status, _ = s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: out.ID})
		if status.State != "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if status.State == "running" {
		t.Fatal("the stop did not cancel the script; it was still running afterwards")
	}

	// W must be up: the stop released it, and the cancelled script must not have
	// pressed it again or held it.
	if s.HeldKeys().Has(mustChord("w")) {
		t.Error("W is still held after the stop")
	}
	if !strings.Contains(fd.allWrites(), "up(W)") {
		t.Errorf("the backend never saw W released; writes = %v", fd.allWrites())
	}

	// The slot must be free: a script that is cancelled but still occupying the slot
	// makes the next script fail with "still running" rather than "the stop is on".
	//
	// The stop is still engaged here, so a new script must be refused for THAT reason
	// — which is the correct behaviour and proves the slot is free. Checking it this
	// way keeps the test honest about what it is asserting.
	if _, _, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{
		Steps: []script.Step{{Op: "key", Key: "esc"}},
	}); err == nil {
		t.Fatal("a script started while the stop was engaged")
	} else if strings.Contains(err.Error(), "still running") {
		t.Errorf("the cancelled script still occupies the slot: %v", err)
	}
}

// Settle reports what it released, and says so even when only a script was running.
func TestSettleReportsTheScriptItCancelled(t *testing.T) {
	s, fd, _ := newTestServer(t)

	arrived := make(chan struct{})
	release := make(chan struct{})
	fd.onKeyDown = func(ctx context.Context, chord string) {
		if chord != "W" {
			return
		}
		close(arrived)
		// Wait for the release, or for the context to be cancelled — whichever comes
		// first. A real step behaves this way, so a settle here is prompt rather than
		// a three-second timeout that hides whether cancellation worked.
		select {
		case <-release:
		case <-ctx.Done():
		}
	}

	_, out, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{
		Steps: []script.Step{
			{Op: "key_down", Key: "w"},
			{Op: "wait", Ms: 5000},
		},
	})
	if err != nil {
		t.Fatalf("script_run: %v", err)
	}
	select {
	case <-arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("the script never reached key_down(w)")
	}

	done := make(chan []string, 1)
	go func() {
		done <- s.Settle("test")
		close(release)
	}()

	select {
	case released := <-done:
		joined := strings.Join(released, ",")
		// The script is named, because cancelling it is what Settle did.
		if !strings.Contains(joined, "script:"+out.ID) {
			t.Errorf("released = %v, want the cancelled script %s named", released, out.ID)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Settle did not return; it is waiting on something that will never finish")
	}

	// W is released by the script itself when the cancellation reaches its guard, so
	// Settle does not have to name it — but the machine must still be clean. That is
	// the invariant worth asserting: what matters is that W is up, not which of the
	// two callers let it go.
	if s.HeldKeys().Has(mustChord("w")) {
		t.Error("W is still held after a settle")
	}
	if !strings.Contains(fd.allWrites(), "up(W)") {
		t.Errorf("the backend never saw W released; writes = %v", fd.allWrites())
	}
}

// Settle is safe with nothing held and nothing running: shutdown calls it unconditionally.
func TestSettleWithNothingToDo(t *testing.T) {
	s, _, _ := newTestServer(t)
	if got := s.Settle("test"); len(got) != 0 {
		t.Errorf("released = %v, want nothing", got)
	}
}

// A stale alt_tab belief must not survive a settle. It is not a key, but leaving it
// set is what made the next open get downgraded to a step that pressed no Tab.
func TestSettleClearsAltTabBelief(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open"}); err != nil {
		t.Fatal(err)
	}
	s.Settle("test")
	if s.AltTabActive() {
		t.Error("the alt_tab belief survived a settle")
	}
	if s.HeldKeys().Count() != 0 {
		t.Errorf("still held after settle: %v", s.HeldKeys().Names())
	}
}

// waitDone blocks until a job reaches a terminal state, so a test can assert on what
// happened after it rather than on a sleep.
func waitDone(t *testing.T, s *Server, id string) Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, st, err := s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: id})
		if err == nil && st.State != "running" {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("script %s never finished", id)
	return Status{}
}
