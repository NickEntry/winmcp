package platform

// Inferring whether an application has taken the pointer.
//
// A captured pointer is pinned: the application stops asking the system to move it and
// reads raw deltas instead, so GetCursorPos returns the same value — normally the
// centre of the monitor — no matter how the mouse moves.
//
// The only way to know for certain is to move the pointer and see whether it stays.
// That is not acceptable here: a screenshot must not change what it is photographing,
// and a probe would also fight the person using the machine. So this is an inference
// from position alone, and it is reported as a hint rather than a fact.
//
// The inference has one clean signal: sitting exactly on the centre of a monitor. That
// is where a captured pointer lands and stays, and a hand does not park a pointer on an
// exact pixel and leave it there.

// looksCaptured reports whether a pointer position is consistent with an application
// having captured it.
func looksCaptured(x, y int) bool {
	mons, err := monitorCentres()
	if err != nil {
		return false
	}
	for _, c := range mons {
		// Exact equality, not a radius. A pointer near the centre is a hand resting
		// there; a pointer on the exact centre pixel, repeatedly, is the system
		// putting it back. A tolerance would turn "someone left the mouse in the
		// middle" into "the game has captured the pointer", which is the wrong answer
		// in the case that matters most: a desktop with a person using it.
		if x == c[0] && y == c[1] {
			return true
		}
	}
	return false
}

// cursorCentre is the centre of a monitor's working area in screen coordinates.
//
// Kept as a separate type from the monitor list so the pure function above can be
// tested without a desktop.
type cursorCentre [2]int

// centreOf computes the centre a captured pointer would be pinned to.
//
// The BOUNDS are used, not the work area: a captured pointer is pinned by the
// application to the full screen rectangle, and the taskbar is irrelevant once an
// application has taken the pointer.
func centreOf(bounds [4]int) cursorCentre {
	return cursorCentre{bounds[0] + bounds[2]/2, bounds[1] + bounds[3]/2}
}
