package watch

import (
	"strings"
	"testing"
	"time"
)

// The test that has to be able to fail.
//
// If the detector cannot tell this program's own input from a person's, then every
// tool call would report "somebody moved the mouse" and the note would be noise —
// worse than no note, because a model that sees it constantly learns to ignore it.
//
// This drives a send and a person through the same tick, once attributed and once not.
// Attributed must be silent; unattributed must be reported. If the second one were
// silent too, the detector would be incapable of noticing anybody.
func TestOwnInputIsSilentAndForeignInputIsNot(t *testing.T) {
	const base = Tick(100_000)

	t.Run("attributed send is silent", func(t *testing.T) {
		w := New()
		w.Observe(Sample{At: time.Now(), Input: base, Cursor: [2]int32{0, 0}})

		// This program sends between these two reads.
		w.NoteSend(Tick(base+10), Tick(base+20))

		// The send lands, and the next sample sees it.
		_, reported := w.Observe(Sample{
			At: time.Now(), Input: Tick(base + 15), Cursor: [2]int32{0, 0},
		})
		if reported {
			t.Error("input this program sent was reported as somebody else's")
		}
		if r := w.Drain(); !r.Empty() {
			t.Errorf("drain after own input = %+v, want empty", r)
		}
	})

	t.Run("a sample carrying Self also attributes", func(t *testing.T) {
		w := New()
		w.Observe(Sample{At: time.Now(), Input: base, Cursor: [2]int32{0, 0}})
		// The sampler reports its own send tick inline instead of via NoteSend.
		_, reported := w.Observe(Sample{
			At: time.Now(), Input: Tick(base + 15), Cursor: [2]int32{0, 0},
			Self: Tick(base + 15),
		})
		if reported {
			t.Error("input carried by Self was reported as somebody else's")
		}
	})

	t.Run("unattributed input is a person", func(t *testing.T) {
		w := New()
		w.Observe(Sample{At: time.Now(), Input: base, Cursor: [2]int32{0, 0}})

		// Nobody claims this tick.
		_, reported := w.Observe(Sample{
			At: time.Now(), Input: Tick(base + 15), Cursor: [2]int32{300, 400},
		})
		if !reported {
			t.Fatal("input nobody claimed was not reported; the detector cannot see a person at all")
		}
		r := w.Drain()
		if r.Windows != 1 {
			t.Errorf("windows = %d, want 1", r.Windows)
		}
		if len(r.Path) == 0 {
			t.Error("no path recorded for a pointer that moved")
		}
	})
}

// Activity inside a call must be counted separately from activity between calls: the
// first is the dangerous one, because the screen the model was looking at and the
// screen the action landed on may differ.
func TestDuringCallIsCountedSeparately(t *testing.T) {
	w := New()
	w.Observe(Sample{At: time.Now(), Input: 100, Cursor: [2]int32{0, 0}})

	// A person acts between calls.
	w.Observe(Sample{At: time.Now(), Input: 200, Cursor: [2]int32{10, 0}})

	// A call starts, and a person acts during it.
	w.BeginCall("mouse_click", Sample{At: time.Now(), Input: 200, Cursor: [2]int32{10, 0}})
	w.Observe(Sample{At: time.Now(), Input: 300, Cursor: [2]int32{50, 0}})
	w.EndCall("mouse_click", Sample{At: time.Now(), Input: 300, Cursor: [2]int32{50, 0}})

	r := w.Drain()
	if r.Windows != 2 {
		t.Fatalf("windows = %d, want 2", r.Windows)
	}
	if r.DuringCall != 1 {
		t.Errorf("during_call = %d, want 1: exactly one window happened inside the call", r.DuringCall)
	}
}

// A sample with no new input must not open a window, however often it is taken. This
// is what makes bracketing a call with two reads cheap and silent.
func TestRepeatedSampleWithNoInputIsSilent(t *testing.T) {
	w := New()
	s := Sample{At: time.Now(), Input: 5000, Cursor: [2]int32{10, 10}}
	for i := 0; i < 50; i++ {
		if _, reported := w.Observe(s); reported {
			t.Fatalf("sample %d reported activity with no new input", i)
		}
	}
	if r := w.Drain(); !r.Empty() {
		t.Errorf("drain = %+v, want empty", r)
	}
}

// Drain must reset: the note describes the gap since the previous call, not the whole
// session.
func TestDrainResets(t *testing.T) {
	w := New()
	w.Observe(Sample{At: time.Now(), Input: 100, Cursor: [2]int32{0, 0}})
	w.Observe(Sample{At: time.Now(), Input: 200, Cursor: [2]int32{5, 5}})
	if r := w.Drain(); r.Windows != 1 {
		t.Fatalf("first drain = %d windows, want 1", r.Windows)
	}
	if r := w.Drain(); !r.Empty() {
		t.Errorf("second drain = %+v, want empty; drain did not reset", r)
	}
}

// The count is windows, not inputs. Five clicks inside one sampling interval are one
// window, because GetLastInputInfo reports only the last tick. The report must not
// imply otherwise by calling it a number of inputs.
func TestOneWindowPerIntervalNotPerInput(t *testing.T) {
	w := New()
	w.Observe(Sample{At: time.Now(), Input: 100, Cursor: [2]int32{0, 0}})
	w.Observe(Sample{At: time.Now(), Input: 150, Cursor: [2]int32{0, 0}})
	r := w.Drain()
	if r.Windows != 1 {
		t.Errorf("windows = %d, want 1: five clicks inside one interval are one window, "+
			"because the API reports only the last input", r.Windows)
	}
}

// A locked pointer produces input with no movement. That must still count as activity,
// and must be flagged rather than reported as a zero-length move.
func TestLockedPointerStillCounts(t *testing.T) {
	w := New()
	w.Observe(Sample{At: time.Now(), Input: 100, Cursor: [2]int32{960, 540}})
	w.Observe(Sample{At: time.Now(), Input: 300, Cursor: [2]int32{960, 540}})
	r := w.Drain()
	if r.Windows != 1 {
		t.Errorf("windows = %d, want 1: input with a still pointer is still input", r.Windows)
	}
	if !r.PointerLocked {
		t.Error("pointer_locked not set for activity with no movement")
	}
}

// The path must stay short, and must keep both endpoints.
func TestPathIsThinned(t *testing.T) {
	w := New()
	w.Observe(Sample{At: time.Now(), Input: 0, Cursor: [2]int32{0, 0}})
	for i := 1; i <= 200; i++ {
		w.Observe(Sample{
			At:     time.Now(),
			Input:  Tick(i * 10),
			Cursor: [2]int32{int32(i * 3), int32(i * 2)},
		})
	}
	r := w.Drain()
	if len(r.Path) > MaxPathPoints {
		t.Errorf("path has %d points, want at most %d", len(r.Path), MaxPathPoints)
	}
	if len(r.Path) < 2 {
		t.Errorf("path has %d points, want at least the endpoints", len(r.Path))
	}
	if !strings.Contains(r.Path[0], "(0,0)") {
		t.Errorf("first point = %q, want the start", r.Path[0])
	}
	if !strings.Contains(r.Path[len(r.Path)-1], "(600,400)") {
		t.Errorf("last point = %q, want the end", r.Path[len(r.Path)-1])
	}
}

// The ring buffer must overwrite the oldest, and RawSamples must return them in
// chronological order after wrapping.
func TestRawRingWraps(t *testing.T) {
	w := New()
	for i := 0; i < MaxRawSamples+100; i++ {
		w.Observe(Sample{At: time.Now(), Input: Tick(i), Cursor: [2]int32{int32(i), 0}})
	}
	got := w.RawSamples()
	if len(got) != MaxRawSamples {
		t.Fatalf("raw samples = %d, want %d", len(got), MaxRawSamples)
	}
	if got[0].Cursor[0] != 100 {
		t.Errorf("oldest kept sample = %d, want 100 (the buffer must drop the oldest)", got[0].Cursor[0])
	}
	if got[len(got)-1].Cursor[0] != int32(MaxRawSamples+99) {
		t.Errorf("newest sample = %d, want %d", got[len(got)-1].Cursor[0], MaxRawSamples+99)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Cursor[0] <= got[i-1].Cursor[0] {
			t.Fatalf("raw samples out of order at %d: %d then %d", i, got[i-1].Cursor[0], got[i].Cursor[0])
		}
	}
}

// GetTickCount wraps every ~49.7 days. A comparison that ignores the wrap makes an old
// timestamp look like a future one, and every attribution in this file inverts.
func TestTickSubAcrossWrap(t *testing.T) {
	before := Tick(0xFFFFFFFF - 10)
	after := Tick(5)
	if d := after.Sub(before); d != 16*time.Millisecond {
		t.Errorf("after.Sub(before) = %v, want 16ms across the wrap", d)
	}
	if d := before.Sub(after); d >= 0 {
		t.Errorf("before.Sub(after) = %v, want negative", d)
	}
}

// A span whose ends were recorded the wrong way round must still attribute correctly.
func TestSpanWithReversedEnds(t *testing.T) {
	w := New()
	w.NoteSend(Tick(200), Tick(100)) // reversed on purpose
	if !w.isOurs(Tick(150)) {
		t.Error("a reversed span stopped attributing input inside it")
	}
	if w.isOurs(Tick(250)) {
		t.Error("input outside the span was attributed to this program")
	}
}
