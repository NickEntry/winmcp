package tools

// The drag that silently did nothing.
//
// A 3D game captures the pointer, and a captured pointer ignores absolute positioning.
// DragFromTo positioned the pointer absolutely, so the press and release still arrived
// and the gesture became a click where the pointer already was — and the call returned
// success. On the real machine this was found by dragging twice and watching the pointer
// not move at all.
//
// Two things fix it: a relative form that a captured pointer does understand, and a
// post-condition check that turns the silent failure into a message naming the remedy.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"winmcp/internal/platform"
)

// The relative form must reach the backend as a delta, not as two positions.
func TestDragRelativeReachesTheBackendAsADelta(t *testing.T) {
	s, fd, _ := newTestServer(t)
	dx, dy := 300, -120
	if _, out, err := s.MouseDrag(context.Background(), nil, MouseDragIn{DX: &dx, DY: &dy}); err != nil {
		t.Fatalf("relative drag: %v", err)
	} else if !out.Relative {
		t.Error("the reply does not say the drag was relative")
	}
	if got := fd.allWrites(); !strings.Contains(got, "dragrel(300,-120,left)") {
		t.Errorf("backend writes = %q, want a relative drag of (300,-120)", got)
	}
	// And nothing absolute must have been sent: mixing the two is what made the original
	// call fail on a captured pointer.
	if got := fd.allWrites(); strings.Contains(got, "drag(") {
		t.Errorf("an absolute drag was also sent: %q", got)
	}
}

// Giving both forms at once must be refused: they mean different things and picking one
// silently would make the other look like it had no effect.
func TestDragRefusesBothFormsAtOnce(t *testing.T) {
	s, _, _ := newTestServer(t)
	dx := 10
	_, _, err := s.MouseDrag(context.Background(), nil, MouseDragIn{
		FromX: 1, FromY: 2, ToX: 3, ToY: 4, DX: &dx,
	})
	if err == nil {
		t.Fatal("both forms were accepted")
	}
	if !strings.Contains(err.Error(), "not both") {
		t.Errorf("the refusal does not say to choose: %v", err)
	}
}

// A zero delta is a mistake worth naming, not a no-op that reports success.
func TestDragRefusesZeroDelta(t *testing.T) {
	s, _, _ := newTestServer(t)
	zero := 0
	_, _, err := s.MouseDrag(context.Background(), nil, MouseDragIn{DX: &zero, DY: &zero})
	if err == nil {
		t.Fatal("a zero delta was accepted")
	}
	if !strings.Contains(err.Error(), "nothing") {
		t.Errorf("the refusal does not say it would drag nothing: %v", err)
	}
}

// When the backend reports that the pointer did not arrive, the reply must name the
// remedy. A caller reading "the pointer stayed put" would otherwise retry the same call.
func TestIgnoredDragNamesTheRelativeForm(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.failWith = platform.ErrDragIgnored

	_, _, err := s.MouseDrag(context.Background(), nil, MouseDragIn{
		FromX: 10, FromY: 10, ToX: 200, ToY: 200, CoordSpace: "screen",
	})
	if err == nil {
		t.Fatal("an ignored drag reported success")
	}
	msg := err.Error()
	for _, want := range []string{"captured the pointer", "dx", "dy"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message does not mention %q: %v", want, msg)
		}
	}
	// The underlying error must still be reachable, so a caller can test for it.
	if !errors.Is(err, platform.ErrDragIgnored) {
		t.Error("the underlying ErrDragIgnored is not wrapped")
	}
}
