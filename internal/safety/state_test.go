package safety

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStopAndResumeByHuman(t *testing.T) {
	s := New()
	if s.Stopped() {
		t.Fatal("new state reports stopped")
	}
	if !s.Stop(SourceHotkey) {
		t.Fatal("first Stop returned false")
	}
	if s.Stopped() != true {
		t.Fatal("Stopped() false after Stop")
	}
	if !s.ResumeByHuman() {
		t.Fatal("ResumeByHuman returned false while stopped")
	}
	if s.Stopped() {
		t.Fatal("Stopped() true after ResumeByHuman")
	}
}

func TestStopIsIdempotent(t *testing.T) {
	s := New()
	s.Stop(SourceHotkey)
	first := s.Snapshot().Since
	if s.Stop(SourceHotkey) {
		t.Error("second Stop returned true; the counter would double-count")
	}
	if got := s.Snapshot(); got.Stops != 1 {
		t.Errorf("stops = %d, want 1", got.Stops)
	}
	if got := s.Snapshot().Since; got != first {
		t.Errorf("since changed on a repeated stop: %q -> %q", first, got)
	}
}

func TestResumeWhileRunningIsNoOp(t *testing.T) {
	s := New()
	if s.ResumeByHuman() {
		t.Error("ResumeByHuman returned true while running")
	}
	if got := s.Snapshot().Resumes; got != 0 {
		t.Errorf("resumes = %d, want 0", got)
	}
}

func TestBeforeWriteRefusesWhileStopped(t *testing.T) {
	s := New()
	if err := s.BeforeWrite("mouse_click"); err != nil {
		t.Fatalf("running state refused a write: %v", err)
	}
	s.Stop(SourceHotkey)
	err := s.BeforeWrite("mouse_click")
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("BeforeWrite = %v, want ErrStopped", err)
	}
	// The message has to name the operation, otherwise the model cannot tell
	// which of its calls was refused.
	if !strings.Contains(err.Error(), "mouse_click") {
		t.Errorf("error %q does not name the operation", err)
	}
}

func TestDenyAIResumeDoesNotChangeState(t *testing.T) {
	s := New()
	s.Stop(SourceHotkey)
	err := s.DenyAIResume()
	if !errors.Is(err, ErrHumanOnly) {
		t.Fatalf("DenyAIResume = %v, want ErrHumanOnly", err)
	}
	if !s.Stopped() {
		t.Fatal("DenyAIResume cleared the stop; that is the one thing it must never do")
	}
	if got := s.Snapshot().Resumes; got != 0 {
		t.Errorf("resumes = %d after a denied attempt, want 0", got)
	}
	if got := s.DeniedResumes(); got != 1 {
		t.Errorf("denied = %d, want 1", got)
	}
}

func TestSnapshotFields(t *testing.T) {
	s := New()
	s.Stop(SourceStartup)
	snap := s.Snapshot()
	if !snap.Stopped || snap.Source != string(SourceStartup) || snap.Since == "" {
		t.Errorf("snapshot = %+v", snap)
	}
	s.ResumeByHuman()
	snap = s.Snapshot()
	if snap.Stopped || snap.Since != "" || snap.Source != "" {
		t.Errorf("snapshot after resume = %+v", snap)
	}
	if snap.Stops != 1 || snap.Resumes != 1 {
		t.Errorf("counters = %d/%d, want 1/1", snap.Stops, snap.Resumes)
	}
}

// The state is read from tool handlers on many goroutines while the hotkey
// thread writes it. Under -race this is the test that would catch a torn read.
func TestConcurrentStopResume(t *testing.T) {
	s := New()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var okStops, okResumes int
	// The plan's acceptance list says 100 stop/resume cycles must not crash,
	// hang or leak. This runs the same cycle from several goroutines at once,
	// which is stricter.
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if s.Stop(SourceHotkey) {
					mu.Lock()
					okStops++
					mu.Unlock()
				}
				_ = s.BeforeWrite("type_text")
				_ = s.DenyAIResume()
				if s.ResumeByHuman() {
					mu.Lock()
					okResumes++
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	// Concurrent stops coalesce on purpose — the second one finds the flag
	// already set — so the total is at most 400, and every stop that DID
	// engage must have been cleared exactly once. What must hold is that the
	// counters agree with the flag and nothing is left engaged.
	snap := s.Snapshot()
	if s.Stopped() {
		t.Error("state is stopped after every goroutine resumed")
	}
	if snap.Stops != uint64(okStops) || snap.Resumes != uint64(okResumes) {
		t.Errorf("snapshot counters %d/%d disagree with the successful calls %d/%d",
			snap.Stops, snap.Resumes, okStops, okResumes)
	}
	if snap.Stops != snap.Resumes {
		t.Errorf("stops/resumes = %d/%d; every engaged stop must be cleared once", snap.Stops, snap.Resumes)
	}
	if okStops == 0 {
		t.Error("no stop ever engaged; the test proved nothing")
	}
	if got := s.DeniedResumes(); got != 400 {
		t.Errorf("denied = %d, want 400", got)
	}
}

func TestStopSourceRecorded(t *testing.T) {
	s := New()
	s.Stop(SourceStartup)
	if got := s.Snapshot().Source; got != string(SourceStartup) {
		t.Errorf("source = %q, want %q", got, SourceStartup)
	}
}

// A held key has to be let go the moment the stop engages, not on the next tool call:
// in a game, "next call" may be never, and the character keeps walking.
func TestStopHookRuns(t *testing.T) {
	s := New()
	ran := make(chan StopSource, 1)
	s.SetStopHook(func(src StopSource) { ran <- src })
	s.Stop(SourceHotkey)
	select {
	case got := <-ran:
		if got != SourceHotkey {
			t.Errorf("hook saw source %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("the stop hook never ran")
	}
}

// It must not run on resume, and must run again on a second stop.
func TestStopHookOnlyOnStop(t *testing.T) {
	s := New()
	var mu sync.Mutex
	var calls []StopSource
	s.SetStopHook(func(src StopSource) {
		mu.Lock()
		calls = append(calls, src)
		mu.Unlock()
	})
	s.Stop(SourceHotkey)
	s.ResumeByHuman()
	s.Stop(SourcePanel)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("hook ran %d times, want 2 (once per stop): %v", len(calls), calls)
	}
	if calls[0] != SourceHotkey || calls[1] != SourcePanel {
		t.Errorf("sources = %v", calls)
	}
}

// A panicking hook must not take the process down with it: the stop is the thing that
// has to keep working.
func TestStopHookPanicIsContained(t *testing.T) {
	s := New()
	var ran atomic.Bool
	s.SetStopHook(func(StopSource) {
		ran.Store(true)
		panic("boom")
	})
	s.Stop(SourceHotkey)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !ran.Load() {
		time.Sleep(5 * time.Millisecond)
	}
	if !ran.Load() {
		t.Fatal("hook did not run")
	}
	if !s.Stopped() {
		t.Error("the stop did not stay engaged after the hook panicked")
	}
	time.Sleep(50 * time.Millisecond) // give the panic a chance to surface
}
