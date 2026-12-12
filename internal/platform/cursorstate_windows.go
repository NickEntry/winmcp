//go:build windows

package platform

// Reading what the system says about the pointer.
//
// GetCursorInfo is a read: it installs nothing, is not per-process, and appears in no
// hook list. It is the same call every screenshot tool makes when it wants to draw the
// cursor, and it is the only way to answer two questions a capture cannot:
//
//   - Is the cursor showing at all? A game that hides the system pointer and draws its
//     own crosshair looks exactly like a capture that lost the cursor.
//   - Has the system suppressed it? A touch session or a desktop with no pointer has
//     no cursor to find, which is different from one that was hidden.
//
// Nothing here sends input. A screenshot must not change what it is photographing,
// which rules out the one test that would settle "is the pointer captured" for certain.

import (
	"context"
	"unsafe"

	"github.com/go-mswin/screencapture"
	"golang.org/x/sys/windows"
)

// CURSORINFO flags.
const (
	cursorShowing    = 0x00000001
	cursorSuppressed = 0x00000002
)

type cursorInfo struct {
	CbSize      uint32
	Flags       uint32
	HCursor     windows.Handle
	PtScreenPos struct{ X, Y int32 }
}

// monitorCentres returns the centre of every monitor, in screen coordinates.
//
// It is what a captured pointer gets pinned to, so it is what looksCaptured compares
// against. Reading the monitor list is cheap and already done by list_monitors.
func monitorCentres() ([]cursorCentre, error) {
	ds, err := screencapture.Displays(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]cursorCentre, 0, len(ds))
	for _, m := range ds {
		out = append(out, centreOf([4]int{m.Bounds.X, m.Bounds.Y, m.Bounds.W, m.Bounds.H}))
	}
	return out, nil
}

// cursorState reports whether the cursor is showing, whether the system suppressed it,
// and whether the call succeeded at all.
func cursorState() (visible, suppressed, ok bool) {
	ci := cursorInfo{CbSize: uint32(unsafe.Sizeof(cursorInfo{}))}
	r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if r == 0 {
		return false, false, false
	}
	return ci.Flags&cursorShowing != 0, ci.Flags&cursorSuppressed != 0, true
}
