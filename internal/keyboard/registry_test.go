package keyboard

import (
	"sync"
	"testing"
	"time"

	"winmcp/internal/keyspec"
)

func chord(t *testing.T, s string) keyspec.Chord {
	t.Helper()
	c, err := keyspec.Parse(s)
	if err != nil {
		t.Fatalf("parsing %q: %v", s, err)
	}
	return c
}

func TestHoldAndRelease(t *testing.T) {
	r := New()
	now := time.Unix(1000, 0)
	w := chord(t, "w")

	if !r.Hold(w, now) {
		t.Fatal("first Hold reported a repeat")
	}
	if r.Hold(w, now) {
		t.Error("second Hold reported a new press")
	}
	if r.Count() != 1 {
		t.Errorf("count = %d, want 1: a repeat must not become two entries", r.Count())
	}
	if !r.Release(w) {
		t.Error("Release reported it was not held")
	}
	if r.Release(w) {
		t.Error("second Release reported success on a key that was not down")
	}
	if r.Count() != 0 {
		t.Errorf("count = %d after release", r.Count())
	}
}

// A modifier chord is one entry, not one per part: "shift+w" is a single thing a
// caller holds and a single thing that gets released.
func TestChordHeldAsOneUnit(t *testing.T) {
	r := New()
	r.Hold(chord(t, "shift+w"), time.Now())
	if r.Count() != 1 {
		t.Fatalf("count = %d, want 1", r.Count())
	}
	held := r.Held()
	if len(held) != 1 || held[0].Chord.Name != "Shift+W" {
		t.Errorf("held = %+v", held)
	}
}

// Release order must be the reverse of press order: a person lets go of the modifier
// last, and an application that sees a bare "w" reacts differently.
func TestReleaseAllIsReversed(t *testing.T) {
	r := New()
	now := time.Now()
	r.Hold(chord(t, "shift"), now)
	r.Hold(chord(t, "w"), now)
	r.Hold(chord(t, "space"), now)

	got := r.ReleaseAll()
	want := []string{"Space", "W", "Shift"}
	if len(got) != len(want) {
		t.Fatalf("released %d chords, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Name != want[i] {
			t.Errorf("release order = %v, want %v", names(got), want)
			break
		}
	}
	if r.Count() != 0 {
		t.Errorf("registry not empty after ReleaseAll: %d", r.Count())
	}
}

func names(cs []keyspec.Chord) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func TestHeldKeepsPressOrderAndTime(t *testing.T) {
	r := New()
	t0 := time.Unix(500, 0)
	r.Hold(chord(t, "a"), t0)
	r.Hold(chord(t, "b"), t0.Add(2*time.Second))

	held := r.Held()
	if len(held) != 2 {
		t.Fatalf("held = %d", len(held))
	}
	if held[0].Chord.Name != "A" || held[1].Chord.Name != "B" {
		t.Errorf("order = %v", names([]keyspec.Chord{held[0].Chord, held[1].Chord}))
	}
	if !held[1].Since.After(held[0].Since) {
		t.Error("hold timestamps are not ordered")
	}
}

// ReleaseAll on an empty registry must be a no-op that returns nothing, because it is
// called on every stop and every shutdown.
func TestReleaseAllEmpty(t *testing.T) {
	r := New()
	if got := r.ReleaseAll(); len(got) != 0 {
		t.Errorf("released %v from an empty registry", names(got))
	}
	if r.Count() != 0 {
		t.Error("count changed")
	}
}

// Re-pressing after a release must work; a registry that remembered the old entry
// would silently refuse to hold the key again.
func TestHoldAfterRelease(t *testing.T) {
	r := New()
	w := chord(t, "w")
	r.Hold(w, time.Now())
	r.Release(w)
	if !r.Hold(w, time.Now()) {
		t.Error("re-holding a released key reported a repeat")
	}
	if r.Count() != 1 {
		t.Errorf("count = %d", r.Count())
	}
}

// The stop releases from another goroutine while tools hold and release.
func TestConcurrentHoldRelease(t *testing.T) {
	r := New()
	chords := []keyspec.Chord{
		chord(t, "w"), chord(t, "a"), chord(t, "s"), chord(t, "d"),
		chord(t, "shift+w"), chord(t, "space"),
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for n := 0; n < 200; n++ {
				c := chords[(seed+n)%len(chords)]
				r.Hold(c, time.Now())
				if n%3 == 0 {
					r.Release(c)
				}
				if n%17 == 0 {
					r.ReleaseAll()
				}
				_ = r.Held()
			}
		}(i)
	}
	wg.Wait()
	r.ReleaseAll()
	if r.Count() != 0 {
		t.Errorf("registry not empty after the final ReleaseAll: %d", r.Count())
	}
}

func TestNamesSorted(t *testing.T) {
	r := New()
	r.Hold(chord(t, "w"), time.Now())
	r.Hold(chord(t, "a"), time.Now())
	got := r.Names()
	if len(got) != 2 || got[0] != "A" || got[1] != "W" {
		t.Errorf("names = %v, want [A W]", got)
	}
}
