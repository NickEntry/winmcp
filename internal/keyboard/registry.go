// Package keyboard tracks which keys are currently held down.
//
// It exists because a held key is a state the server owns, not a one-off event. If
// that state is kept nowhere, three things break at once: you cannot release a key
// you forgot you pressed, you cannot tell what is stuck, and nothing can release them
// when the emergency stop fires. A key held in a game is not a cosmetic problem — W
// stays down and the character keeps walking while the person who pressed the stop is
// looking at a screen that has already stopped responding to them.
//
// The registry is pure state: it records what it was told and hands it back. Sending
// the actual key events stays in the platform layer, so this logic is testable without
// a desktop.
package keyboard

import (
	"sort"
	"sync"
	"time"

	"winmcp/internal/keyspec"
)

// Held is one key that is currently down, with when it went down.
type Held struct {
	Chord keyspec.Chord
	Since time.Time
}

// Registry records held keys.
type Registry struct {
	mu sync.Mutex
	// byName is keyed by the canonical chord name, so "ctrl+shift+w" pressed twice
	// is one entry rather than two.
	byName map[string]Held
	// order preserves the sequence they were pressed in, so ReleaseAll can let go in
	// reverse — the order a person's fingers would.
	order []string
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{byName: map[string]Held{}}
}

// Hold records a chord as down. It reports whether this was a new press, so the
// caller can tell "pressed" from "already down" without looking at the map.
//
// A repeat is idempotent on purpose: two key_down calls for the same chord leave one
// entry. The alternative — counting presses — would make the release rule ambiguous
// and a stuck key more likely, not less.
func (r *Registry) Hold(c keyspec.Chord, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := c.Name
	if _, exists := r.byName[name]; exists {
		return false
	}
	r.byName[name] = Held{Chord: c, Since: now}
	r.order = append(r.order, name)
	return true
}

// Release removes a chord. It reports whether it was actually held, so a caller can
// distinguish "released" from "was not down" — sending a key-up for something that was
// never down is harmless to the OS but hides a bug in the caller.
func (r *Registry) Release(c keyspec.Chord) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := c.Name
	if _, exists := r.byName[name]; !exists {
		return false
	}
	delete(r.byName, name)
	for i, n := range r.order {
		if n == name {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	return true
}

// Has reports whether a chord is currently held, without changing anything.
func (r *Registry) Has(c keyspec.Chord) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.byName[c.Name]
	return ok
}

// Held lists what is down, oldest first.
func (r *Registry) Held() []Held {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Held, 0, len(r.order))
	for _, name := range r.order {
		if h, ok := r.byName[name]; ok {
			out = append(out, h)
		}
	}
	return out
}

// ReleaseAll empties the registry and returns what was held, in the reverse of the
// order it went down.
//
// Reverse order matters: pressing shift then w and releasing w first is what a person
// does. Releasing the modifier first can make an application see a bare "w".
func (r *Registry) ReleaseAll() []keyspec.Chord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]keyspec.Chord, 0, len(r.order))
	for i := len(r.order) - 1; i >= 0; i-- {
		if h, ok := r.byName[r.order[i]]; ok {
			out = append(out, h.Chord)
		}
	}
	r.byName = map[string]Held{}
	r.order = nil
	return out
}

// Count reports how many chords are held.
func (r *Registry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.order)
}

// Names lists the held chord names, sorted, for a log line or a declaration.
func (r *Registry) Names() []string {
	held := r.Held()
	out := make([]string, 0, len(held))
	for _, h := range held {
		out = append(out, h.Chord.Name)
	}
	sort.Strings(out)
	return out
}
