//go:build windows

package platform

// The two reads the input detector needs.
//
// Both are documented user-mode APIs that any program may call. Neither installs
// anything, neither is per-process, neither appears in any hook list — which is the
// whole reason this file exists instead of a SetWindowsHookEx implementation. See
// internal/watch for why that matters.

import (
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"winmcp/internal/watch"
)

// lastInputInfo mirrors LASTINPUTINFO.
type lastInputInfo struct {
	CbSize uint32
	DwTime uint32
}

// InputTick returns the tick of the most recent input of any kind, from any source.
//
// The tick is GetTickCount's clock, which is also the clock this program's own
// SendInput calls land on. That shared clock is what makes attribution possible
// without a hook: a send is bracketed with two ticks, and any input timestamp inside
// the bracket is this program's.
func (d *desktop) InputTick() watch.Tick {
	var lii lastInputInfo
	lii.CbSize = uint32(unsafe.Sizeof(lii))
	r, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&lii)))
	if r == 0 {
		return 0
	}
	return watch.Tick(lii.DwTime)
}

// NowTick returns GetTickCount, the clock SendInput's effects are stamped with.
func (d *desktop) NowTick() watch.Tick {
	r, _, _ := procGetTickCount.Call()
	return watch.Tick(uint32(r))
}

// SampleInput takes one reading of both APIs for the detector.
//
// It is called twice per tool call — once before, once after — and never on a timer.
// A program that watches system-wide input continuously is shaped like a keylogger;
// one that checks a timestamp when it is about to act is not, and the information is
// only useful at those two moments anyway.
func (d *desktop) SampleInput(label string) watch.Sample {
	s := watch.Sample{At: time.Now(), Label: label}
	s.Input = d.InputTick()
	if c, err := d.Cursor(nil); err == nil {
		s.Cursor = [2]int32{int32(c.X), int32(c.Y)}
	}
	s.Self = lastSendTick()
	return s
}

// lastSend is the tick at which this program most recently called SendInput.
//
// Package-level rather than a field on desktop because sendInputs is a free function:
// every input path in this package funnels through it, including the ones that do not
// have a *desktop in hand, and one atomic is cheaper than threading a pointer through
// all of them for a value that is process-wide by nature.
var lastSend atomic.Uint32

// noteSelfSend records the bracket around a SendInput call.
//
// The end tick is what matters for attribution: GetLastInputInfo will report a tick
// inside this bracket, and anything inside it is this program's. The start tick is
// kept for the span-based path in the watcher, which is used when several sends happen
// between two samples.
func noteSelfSend(before, after uint32) {
	lastSend.Store(after)
	selfSpans.push(before, after)
}

func lastSendTick() watch.Tick { return watch.Tick(lastSend.Load()) }

// selfSpans is a small ring of recent send brackets, so a sample that covers more than
// one send can attribute all of them. Bounded for the same reason everything else here
// is bounded: a long session must not grow a list of every action it ever took.
var selfSpans = newSpanRing(32)

type spanRing struct {
	mu   sync.Mutex
	buf  [][2]uint32
	pos  int
	full bool
}

func newSpanRing(n int) *spanRing { return &spanRing{buf: make([][2]uint32, n)} }

func (r *spanRing) push(from, to uint32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf[r.pos] = [2]uint32{from, to}
	r.pos = (r.pos + 1) % len(r.buf)
	if r.pos == 0 {
		r.full = true
	}
}

// each calls fn for every stored bracket, oldest first.
func (r *spanRing) each(fn func(from, to uint32)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.buf)
	start := 0
	if r.full {
		start = r.pos
	}
	for i := 0; i < n; i++ {
		idx := (start + i) % n
		if !r.full && idx >= r.pos {
			break
		}
		fn(r.buf[idx][0], r.buf[idx][1])
	}
}
