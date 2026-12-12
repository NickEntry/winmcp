package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"winmcp/internal/safety"
	"winmcp/internal/script"
)

// runScriptAndWait starts a script and waits for it to finish, so a test can assert on
// the outcome rather than on a sleep.
func runScriptAndWait(t *testing.T, s *Server, steps []script.Step) Status {
	t.Helper()
	_, out, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{Steps: steps})
	if err != nil {
		t.Fatalf("script_run: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, st, err := s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: out.ID})
		if err != nil {
			t.Fatalf("script_status: %v", err)
		}
		if st.State != "running" {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("script %s did not finish", out.ID)
	return Status{}
}

func TestScriptRunsStepsInOrder(t *testing.T) {
	s, fd, _ := newTestServer(t)
	x, y := 100.0, 200.0
	st := runScriptAndWait(t, s, []script.Step{
		{Op: "move", X: &x, Y: &y},
		{Op: "key_down", Key: "w"},
		{Op: "wait", Ms: 10},
		{Op: "key_up", Key: "w"},
	})
	if st.State != "done" {
		t.Fatalf("state = %s, error = %s", st.State, st.Error)
	}
	if st.Step != 4 || st.Total != 4 {
		t.Errorf("step/total = %d/%d", st.Step, st.Total)
	}
	fd.mu.Lock()
	got := strings.Join(fd.writes, ",")
	fd.mu.Unlock()
	if !strings.Contains(got, "move(100,200)") || !strings.Contains(got, "down(W)") || !strings.Contains(got, "up(W)") {
		t.Errorf("backend saw %q", got)
	}
}

// Validation happens before anything moves: a script that fails at step 9 has already
// clicked seven times.
func TestScriptRejectsBeforeMoving(t *testing.T) {
	s, fd, _ := newTestServer(t)
	x := 1.0
	_, _, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{Steps: []script.Step{
		{Op: "move", X: &x, Y: &x},
		{Op: "teleport"},
	}})
	if err == nil {
		t.Fatal("an invalid script was accepted")
	}
	if fd.writeCount() != 0 {
		t.Errorf("%d input events went out before validation failed", fd.writeCount())
	}
}

// The stop has to bite mid-script, not only before it.
func TestScriptStopsMidway(t *testing.T) {
	s, _, st := newTestServer(t)
	_, out, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{Steps: []script.Step{
		{Op: "key_down", Key: "w"},
		{Op: "wait", Ms: 300},
		{Op: "key_up", Key: "w"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// Let step 1 run, then stop.
	time.Sleep(40 * time.Millisecond)
	st.Stop(safety.SourceHotkey)

	deadline := time.Now().Add(3 * time.Second)
	var status Status
	for time.Now().Before(deadline) {
		_, status, _ = s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: out.ID})
		if status.State != "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if status.State != "aborted" {
		t.Fatalf("state = %s, want aborted", status.State)
	}
	if !strings.Contains(status.Error, "emergency stop") {
		t.Errorf("error = %q, want it to name the stop", status.Error)
	}
	// The key must not still be down.
	if s.HeldKeys().Count() != 0 {
		t.Errorf("keys still held: %v", s.HeldKeys().Names())
	}
}

// Abort has to work while the stop is engaged: a person who just hit stop should not
// also have to wait for a script to finish.
func TestScriptAbortWhileStopped(t *testing.T) {
	s, _, st := newTestServer(t)
	_, out, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{Steps: []script.Step{
		{Op: "key_down", Key: "w"},
		{Op: "wait", Ms: 2000},
	}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	st.Stop(safety.SourceHotkey)

	_, ab, err := s.ScriptAbort(context.Background(), nil, ScriptAbortIn{ID: out.ID})
	if err != nil {
		// It may already have finished aborting itself via the stop; that is also fine.
		t.Logf("abort returned %v (the stop may have ended it first)", err)
	}
	_ = ab
	if s.HeldKeys().Count() != 0 {
		t.Errorf("keys still held: %v", s.HeldKeys().Names())
	}
}

// Two scripts driving one pointer is a race with no winner.
func TestOnlyOneScriptAtATime(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, _, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{Steps: []script.Step{
		{Op: "wait", Ms: 500},
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.ScriptRun(context.Background(), nil, ScriptRunIn{Steps: []script.Step{
		{Op: "key", Key: "tab"},
	}})
	if err == nil {
		t.Fatal("a second script started while the first was running")
	}
	if !strings.Contains(err.Error(), "still running") {
		t.Errorf("error = %q", err)
	}
}

// A finished script's elapsed time must be a measurement, not a clock.
//
// It used to be computed as time.Since(Started) on every snapshot, so asking a
// finished job twice gave two different answers and the number kept growing for
// as long as the process lived. On a real machine an 8-second wait reported 8.9s
// when first polled and 22s a while later, which reads exactly like "the script
// is still doing something" — the opposite of what a terminal state means.
func TestFinishedScriptElapsedTimeIsFrozen(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, out, err := s.ScriptRun(context.Background(), nil, ScriptRunIn{
		Steps: []script.Step{{Op: "wait", Ms: 20}},
	})
	if err != nil {
		t.Fatalf("script_run: %v", err)
	}
	var first Status
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, st, err := s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: out.ID})
		if err != nil {
			t.Fatalf("script_status: %v", err)
		}
		if st.State != "running" {
			first = st
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if first.State == "running" {
		t.Fatal("the script never finished")
	}

	// Real time passes between the two reads. A live clock would move; a
	// measurement must not.
	time.Sleep(120 * time.Millisecond)
	_, second, err := s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: out.ID})
	if err != nil {
		t.Fatalf("script_status (second read): %v", err)
	}
	if second.ElapsedMs != first.ElapsedMs {
		t.Errorf("elapsed_ms changed after the job finished: %d then %d; "+
			"a finished job must report how long it took, not how long ago it started",
			first.ElapsedMs, second.ElapsedMs)
	}
	if second.ElapsedMs > 2000 {
		t.Errorf("elapsed_ms = %d for a 20ms wait; the number is not measuring the script",
			second.ElapsedMs)
	}
}

// A finished script must stay readable: "how did it end" is asked after it ends.
func TestFinishedScriptRemainsQueryable(t *testing.T) {
	s, _, _ := newTestServer(t)
	first := runScriptAndWait(t, s, []script.Step{{Op: "key", Key: "tab"}})
	if first.State != "done" {
		t.Fatalf("state = %s", first.State)
	}
	// A second script runs, then the first can still be asked about.
	runScriptAndWait(t, s, []script.Step{{Op: "key", Key: "esc"}})
	_, st, err := s.ScriptStatus(context.Background(), nil, ScriptStatusIn{ID: first.ID})
	if err != nil {
		t.Fatalf("querying the older job: %v", err)
	}
	if st.ID != first.ID {
		t.Errorf("got job %s, want %s", st.ID, first.ID)
	}
}

func TestScriptRefusesEmergencyChords(t *testing.T) {
	s, fd, _ := newTestServer(t)
	st := runScriptAndWait(t, s, []script.Step{
		{Op: "key", Key: "ctrl+alt+home"},
	})
	if st.State == "done" {
		t.Fatal("a script synthesised the resume chord")
	}
	if !strings.Contains(st.Error, "emergency resume chord") {
		t.Errorf("error = %q", st.Error)
	}
	if fd.writeCount() != 0 {
		t.Errorf("%d input events went out", fd.writeCount())
	}
}

func TestScriptStatusWithoutAnyJob(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.ScriptStatus(context.Background(), nil, ScriptStatusIn{}); err == nil {
		t.Error("status reported success with no job")
	}
}

func TestScriptRepeatedKey(t *testing.T) {
	s, fd, _ := newTestServer(t)
	st := runScriptAndWait(t, s, []script.Step{{Op: "key", Key: "tab", Times: 3}})
	if st.State != "done" {
		t.Fatalf("state = %s", st.State)
	}
	fd.mu.Lock()
	n := 0
	for _, w := range fd.writes {
		if w == "key(Tab)" {
			n++
		}
	}
	fd.mu.Unlock()
	if n != 3 {
		t.Errorf("%d Tab presses, want 3", n)
	}
}

// The log must not carry typed text.
func TestScriptLogHidesTypedText(t *testing.T) {
	s, _, _ := newTestServer(t)
	st := runScriptAndWait(t, s, []script.Step{{Op: "type", Text: "hunter2-secret"}})
	if st.State != "done" {
		t.Fatalf("state = %s", st.State)
	}
	for _, line := range st.Log {
		if strings.Contains(line, "hunter2") || strings.Contains(line, "secret") {
			t.Errorf("log line leaks typed text: %q", line)
		}
	}
}

func TestScriptAbortWithNoScript(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.ScriptAbort(context.Background(), nil, ScriptAbortIn{}); err == nil {
		t.Error("abort reported success with nothing running")
	}
}
