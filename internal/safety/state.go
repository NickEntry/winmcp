// Package safety owns the emergency-stop state and the rule that decides who
// may clear it.
//
// The rule is the whole point of the project: a stop that the AI can undo is
// not a stop, it is a pause, and it fails exactly in the situation it exists
// for. So this package exposes no method that a tool handler could call to
// resume. The only way out is [State.ResumeByHuman], which the hotkey listener
// calls, and its name is a promise the tool layer is expected to keep.
package safety

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// ErrStopped is returned by every write operation while the emergency stop is
// engaged. It is a tool error rather than a protocol error: the model should
// see it, so it knows why its click did not happen.
var ErrStopped = errors.New("emergency stop is engaged")

// ErrHumanOnly is what the AI-facing resume path reports. It is deliberately a
// distinct error from ErrStopped so a caller cannot confuse "the stop is on"
// with "you may not clear it".
var ErrHumanOnly = errors.New("the emergency stop can only be cleared by a person at the keyboard")

// StopSource says what engaged the stop. Only the hotkey can do it today, but
// naming the source keeps the log honest if that ever changes.
type StopSource string

const (
	// SourceHotkey is a person pressing the stop chord.
	SourceHotkey StopSource = "hotkey"
	// SourceStartup is the stop being engaged before any input is accepted,
	// e.g. when the resume chord could not be registered.
	SourceStartup StopSource = "startup"
	// SourceRebindFailed is the stop being engaged because a new chord pair
	// could not be bound. The old pair is already released at that point, so
	// nothing can clear it and the process must say so rather than keep serving
	// input it cannot stop.
	SourceRebindFailed StopSource = "rebind-failed"
	// SourcePanel is a person pressing Stop in the control panel.
	SourcePanel StopSource = "panel"
)

// Snapshot is a copy of the state for reporting.
type Snapshot struct {
	Stopped bool   `json:"stopped"`
	Since   string `json:"since,omitempty"`
	Source  string `json:"source,omitempty"`
	Stops   uint64 `json:"stops"`
	Resumes uint64 `json:"resumes"`
	// Hotkey is filled in by the caller that knows the binding.
	Hotkey string `json:"hotkey,omitempty"`
	Resume string `json:"resume_hotkey,omitempty"`
}

// State is the emergency-stop flag plus the counters a person needs to tell
// "it never stopped" from "it stopped and recovered".
//
// The flag is an atomic so the check on the input hot path costs a load, and a
// mutex only guards the fields that are read when something is reported.
type State struct {
	stopped atomic.Bool

	mu      sync.Mutex
	since   time.Time
	source  StopSource
	stops   uint64
	resumes uint64
	// denied counts AI attempts to resume, which is worth reporting: a model
	// that keeps trying is a model that will keep trying after the stop too.
	denied uint64
	// onStop runs when the stop engages. It is how held keys get released: doing that
	// on the next tool call instead would leave them down for as long as nobody calls
	// anything, which in a game means the character keeps walking.
	onStop func(StopSource)
}

// SetStopHook installs a function to run when the stop engages.
//
// It runs synchronously, after the state is already set, so a stop is never delayed in
// taking effect — every write is refused before the hook is reached. It is synchronous
// rather than concurrent because ordering matters: the person pressed stop, and the
// keys should be released in that same moment, in a defined order. A panic is
// contained, because the process that just told everything to stop must keep running.
func (s *State) SetStopHook(fn func(StopSource)) {
	s.mu.Lock()
	s.onStop = fn
	s.mu.Unlock()
}

// New returns a running state.
func New() *State { return &State{} }

// Stopped reports whether write operations are currently refused.
func (s *State) Stopped() bool { return s.stopped.Load() }

// Stop engages the stop. It is idempotent: stopping twice keeps the first
// timestamp so the "since" a person sees is when it actually stopped.
func (s *State) Stop(source StopSource) bool {
	if !s.stopped.CompareAndSwap(false, true) {
		return false
	}
	s.mu.Lock()
	s.since = time.Now()
	s.source = source
	s.stops++
	hook := s.onStop
	s.mu.Unlock()

	if hook != nil {
		func() {
			defer func() { _ = recover() }()
			hook(source)
		}()
	}
	return true
}

// ResumeByHuman clears the stop. It is called from the hotkey listener and
// nowhere else — see the package comment. Calling it while running is a no-op
// so a double press of the resume chord does not inflate the counter.
func (s *State) ResumeByHuman() bool {
	if !s.stopped.CompareAndSwap(true, false) {
		return false
	}
	s.mu.Lock()
	s.since = time.Time{}
	s.source = ""
	s.resumes++
	s.mu.Unlock()
	return true
}

// DenyAIResume records an attempt to clear the stop from the tool layer and
// returns the error that attempt gets. There is no corresponding "allow".
func (s *State) DenyAIResume() error {
	s.mu.Lock()
	s.denied++
	s.mu.Unlock()
	return fmt.Errorf("%w. The AI cannot clear it, by design: press the resume chord instead.", ErrHumanOnly)
}

// BeforeWrite is the gate every write tool calls first. op names the action for
// the error message so the model can say which call was refused.
func (s *State) BeforeWrite(op string) error {
	if !s.stopped.Load() {
		return nil
	}
	s.mu.Lock()
	since := s.since
	source := s.source
	s.mu.Unlock()
	when := ""
	if !since.IsZero() {
		when = fmt.Sprintf(" since %s", since.Format(time.RFC3339))
	}
	from := ""
	if source != "" {
		from = fmt.Sprintf(" (%s)", source)
	}
	return fmt.Errorf("%w: %s refused%s%s", ErrStopped, op, when, from)
}

// Snapshot reports the current state.
func (s *State) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := Snapshot{
		Stopped: s.stopped.Load(),
		Stops:   s.stops,
		Resumes: s.resumes,
	}
	if !s.since.IsZero() {
		snap.Since = s.since.Format(time.RFC3339)
	}
	snap.Source = string(s.source)
	return snap
}

// DeniedResumes reports how many AI resume attempts were refused.
func (s *State) DeniedResumes() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.denied
}
