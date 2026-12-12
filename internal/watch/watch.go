// Package watch detects input that this program did not send.
//
// The problem it solves is not "log the user's activity". It is one specific and
// recurring mistake: a tool call returns something that does not match the screen, and
// the model concludes the tool is broken, when in fact a person moved the mouse or
// switched a window while it was thinking. A model that cannot tell those two apart
// will debug a tool that was never wrong.
//
// # Why there is no hook here
//
// The obvious implementation is a low-level mouse and keyboard hook. It is rejected on
// purpose. SetWindowsHookEx is one of the first things a game's anti-cheat looks for,
// and this program's whole reason to exist is driving a game it must not get banned
// from. It also cannot be reconciled with what the project says about itself: "no
// hooks, nothing injected into another process" is a promise, and a global hook would
// make it a lie.
//
// # Why there is no polling loop either
//
// The second obvious implementation is a timer reading GetLastInputInfo every few
// seconds. That is also rejected, for a smaller version of the same reason: a process
// that continuously watches system-wide input is the shape of a keylogger, and it does
// not need to be. Nothing here is needed between tool calls — a model cannot act on
// the information then anyway.
//
// So samples are taken at tool boundaries: one when a call begins, one when it ends.
// Two reads per call, zero reads while idle. The API usage then looks like what it
// is — a program checking a timestamp occasionally — and the question the report
// answers becomes the sharper one: did anything happen during THIS call.
//
// # What that costs, stated plainly
//
// GetLastInputInfo reports only the tick of the LAST input. It cannot count. So a
// report says which intervals contained input, never "12 inputs"; between two calls
// the only honest statement is "somebody touched the machine at some point in this
// gap", not how many times. Windows are counted, inputs are not.
//
// A game that captures the pointer pins it to one spot, so GetCursorPos returns the
// same value forever. In that state a report can say "someone touched the machine" and
// nothing about where the pointer went. That is a limit of the API, not a bug to be
// worked around later.
package watch

import (
	"fmt"
	"sync"
	"time"
)

// MaxRawSamples bounds the internal sample buffer.
//
// This buffer never leaves the process. At two samples per tool call it covers a few
// hundred calls, which is enough for a person debugging the detector to see what it
// actually observed. It is a ring: the oldest goes first.
const MaxRawSamples = 512

// MaxPathPoints bounds the polyline in a report. A person dragging a window across the
// screen produces many samples; the shape matters, the individual pixels do not, and
// every extra point is text the model has to read before it can act.
const MaxPathPoints = 12

// maxSpans bounds how many self-send windows are remembered for attribution. Sends
// happen in bursts, so a short history is enough; keeping it short also means a stale
// span cannot misattribute input minutes later.
const maxSpans = 64

// Tick is a GetTickCount value: milliseconds since boot, wrapping every ~49.7 days.
//
// Subtraction must go through the signed 32-bit difference, not plain uint32
// arithmetic, or a wrap makes an old timestamp look like a future one and every
// comparison in this file silently inverts.
type Tick uint32

// Sub returns t - u, correct across one wrap of the 32-bit counter.
func (t Tick) Sub(u Tick) time.Duration {
	return time.Duration(int32(uint32(t)-uint32(u))) * time.Millisecond
}

// Sample is one reading of the two APIs.
type Sample struct {
	// At is when the reading was taken, from the clock that also stamps reports.
	At time.Time
	// Input is GetLastInputInfo's dwTime: the tick of the most recent input of any
	// kind, from any source.
	Input Tick
	// Cursor is GetCursorPos at the same moment, in physical screen pixels.
	Cursor [2]int32
	// Self is the tick this program last sent input at, or 0 if it has not sent any
	// since the previous sample. The sampler reads it from the same place it brackets
	// its own SendInput calls, so attribution needs no extra bookkeeping here.
	Self Tick
	// Label names what this sample brackets: "before mouse_click", "after".
	Label string
}

// Window is one interval between consecutive samples that contained input this
// program did not send.
type Window struct {
	At       time.Time
	From, To [2]int32
	// Moved is false when the pointer did not move, which is what a locked pointer
	// (a fullscreen game) looks like. The window still counts: something happened.
	Moved bool
}

// Report summarises the windows since the previous drain.
type Report struct {
	// Windows is how many sampling intervals contained input this program did not
	// send. It is NOT a count of inputs: GetLastInputInfo cannot support that, and a
	// number that looks precise but means nothing is worse than no number.
	Windows int `json:"windows"`
	// DuringCall is the subset of Windows that happened inside the call itself,
	// which is the dangerous case: the screen the model was looking at and the screen
	// the action landed on may differ.
	DuringCall int `json:"during_call,omitempty"`
	// FirstAt and LastAt bracket the activity, empty when Windows is 0.
	FirstAt string `json:"first_at,omitempty"`
	LastAt  string `json:"last_at,omitempty"`
	// SpanMs is LastAt - FirstAt.
	SpanMs int `json:"span_ms,omitempty"`
	// Path is a coarse polyline of where the pointer was seen, at most MaxPathPoints
	// entries. It is a shape, not a recording.
	Path []string `json:"path,omitempty"`
	// PointerLocked is set when input was seen while the pointer did not move at all,
	// which means either a locked pointer or keyboard-only activity. The two cannot be
	// told apart with these APIs, and saying so is better than guessing.
	PointerLocked bool `json:"pointer_locked,omitempty"`
	// Sampled is how many samples the report was built from, so a reader can tell
	// "nothing happened" from "nothing was being watched".
	Sampled int `json:"sampled"`
}

// Empty reports whether nothing unexpected happened.
func (r Report) Empty() bool { return r.Windows == 0 }

// Watcher turns a stream of samples into windows of input this program did not send.
//
// The attribution rule is the whole design, and it is one comparison: input is ours
// when its tick falls inside a window during which this program was calling
// SendInput. Anything else is somebody else. That is possible because GetLastInputInfo
// reports the same clock SendInput's effects land on.
//
// The rule fails in one direction on purpose. If a person and this program act within
// the same few milliseconds, the input is attributed to the person. Over-reporting a
// person's presence is the safe error: the cost is a note the model can dismiss, while
// the cost of under-reporting is a model that debugs a tool that was never wrong.
type Watcher struct {
	mu sync.Mutex

	spans    []span
	prev     Sample
	havePrev bool
	// inCall marks that a call is open, so windows observed while it is are counted
	// as happening during it.
	inCall bool

	// raw is a ring buffer, program-only.
	raw    []Sample
	rawPos int

	// pending accumulates between drains.
	windows    []Window
	duringCall int
	sampled    int
}

type span struct{ from, to Tick }

// New returns a watcher with nothing observed yet.
func New() *Watcher {
	return &Watcher{raw: make([]Sample, 0, MaxRawSamples)}
}

// NoteSend records that this program sent input between two ticks.
//
// Callers bracket the actual SendInput call with two reads of GetTickCount. The
// bracket is what makes attribution possible: without it every sample would look like
// a person, which is exactly the failure the red test pins down.
func (w *Watcher) NoteSend(from, to Tick) {
	if to.Sub(from) < 0 {
		from, to = to, from
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.spans = append(w.spans, span{from: from, to: to})
	if len(w.spans) > maxSpans {
		w.spans = w.spans[len(w.spans)-maxSpans:]
	}
}

// isOurs reports whether a tick falls inside a window this program sent in.
func (w *Watcher) isOurs(t Tick) bool {
	for _, s := range w.spans {
		if s.from.Sub(t) <= 0 && t.Sub(s.from) <= s.to.Sub(s.from) {
			return true
		}
	}
	return false
}

// BeginCall marks the start of a tool call and takes the "before" sample.
//
// BeginCall and EndCall bracket every tool invocation. The pair is what makes the
// report answer the question that matters — did anything happen while this call was
// running — rather than a vague "something happened recently".
func (w *Watcher) BeginCall(name string, s Sample) {
	s.Label = "before " + name
	w.mu.Lock()
	w.inCall = true
	w.mu.Unlock()
	w.Observe(s)
}

// EndCall takes the "after" sample and closes the call.
func (w *Watcher) EndCall(name string, s Sample) {
	s.Label = "after " + name
	w.Observe(s)
	w.mu.Lock()
	w.inCall = false
	w.mu.Unlock()
}

// Observe feeds one sample and reports whether it opened a window of unexpected
// input.
func (w *Watcher) Observe(s Sample) (Window, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.pushRaw(s)
	w.sampled++

	// A sample that reports this program's own send is not itself an event, but it
	// does establish attribution for the input it produced.
	if s.Self != 0 {
		w.spans = append(w.spans, span{from: s.Self, to: s.Self})
		if len(w.spans) > maxSpans {
			w.spans = w.spans[len(w.spans)-maxSpans:]
		}
	}

	if !w.havePrev {
		w.prev = s
		w.havePrev = true
		return Window{}, false
	}
	prev := w.prev
	w.prev = s

	// No new input since the previous sample: nothing to attribute.
	if s.Input == prev.Input {
		return Window{}, false
	}
	// New input, and it is the program's own: not a person.
	if w.isOurs(s.Input) {
		return Window{}, false
	}

	win := Window{At: s.At, From: prev.Cursor, To: s.Cursor}
	win.Moved = win.From != win.To
	w.windows = append(w.windows, win)
	if w.inCall {
		w.duringCall++
	}
	return win, true
}

func (w *Watcher) pushRaw(s Sample) {
	if len(w.raw) < MaxRawSamples {
		w.raw = append(w.raw, s)
		return
	}
	// Full: overwrite the oldest. A ring is what keeps a long session from growing
	// without bound while still holding the recent past, which is the only part a
	// report ever uses.
	w.raw[w.rawPos] = s
	w.rawPos = (w.rawPos + 1) % MaxRawSamples
}

// Drain returns what happened since the previous drain and resets the accumulator.
//
// A drain is per tool call, so the note a model receives describes the gap it just
// came out of rather than the whole session. Draining is also what keeps the report
// from growing: a session that ran for an hour should not hand the model an hour of
// activity on the next call.
func (w *Watcher) Drain() Report {
	w.mu.Lock()
	defer w.mu.Unlock()

	r := Report{Windows: len(w.windows), DuringCall: w.duringCall, Sampled: w.sampled}

	if r.Windows == 0 {
		w.windows = nil
		w.duringCall = 0
		w.sampled = 0
		return r
	}
	// Read the windows before clearing them. Doing it the other way round left this
	// function indexing an empty slice — the fields were captured first, so the
	// count was right and only the timestamps and path blew up, which is the kind of
	// bug that passes a test that only checks the count.
	first := w.windows[0]
	last := w.windows[r.Windows-1]
	windows := w.windows
	w.windows = nil
	w.duringCall = 0
	w.sampled = 0

	r.FirstAt = first.At.Format("15:04:05.000")
	r.LastAt = last.At.Format("15:04:05.000")
	r.SpanMs = int(last.At.Sub(first.At).Milliseconds())

	// Build the polyline from the cursor positions actually seen, then thin it to
	// MaxPathPoints. Keeping every point would be a recording of somebody's screen
	// use; keeping the shape answers "where did the pointer go" and nothing more.
	pts := make([][2]int32, 0, len(windows)+1)
	pts = append(pts, first.From)
	anyMoved := false
	for _, win := range windows {
		if win.Moved {
			pts = append(pts, win.To)
			anyMoved = true
		}
	}
	if !anyMoved {
		r.PointerLocked = true
	}
	for _, p := range thin(pts, MaxPathPoints) {
		r.Path = append(r.Path, fmt.Sprintf("(%d,%d)", p[0], p[1]))
	}
	return r
}

// RawSamples returns a copy of the ring buffer, oldest first.
//
// It is for a person debugging the detector, not for a model: it is every sample,
// including the ones this program caused, and it is far too much text to put in a tool
// reply.
func (w *Watcher) RawSamples() []Sample {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]Sample, 0, len(w.raw))
	if len(w.raw) < MaxRawSamples || w.rawPos == 0 {
		out = append(out, w.raw...)
		return out
	}
	out = append(out, w.raw[w.rawPos:]...)
	out = append(out, w.raw[:w.rawPos]...)
	return out
}

// thin reduces a polyline to at most n points, always keeping the first and last.
//
// Evenly spaced selection rather than a curve-simplification algorithm: the goal is a
// readable shape, and evenly spaced points preserve the shape's extent in a way a
// tolerance-based simplifier does not guarantee when the path is mostly straight.
func thin(pts [][2]int32, n int) [][2]int32 {
	if len(pts) <= n {
		return pts
	}
	if n < 2 {
		return pts[:1]
	}
	out := make([][2]int32, 0, n)
	last := len(pts) - 1
	for i := 0; i < n; i++ {
		idx := i * last / (n - 1)
		out = append(out, pts[idx])
	}
	return out
}
