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
	// One pixel of slack, not zero.
	//
	// Exact equality looked right and was wrong on the first real test: on a 1920x1080
	// screen the centre is 960,540 by division, but the game pinned the pointer at
	// 959,539 — the last pixel of the upper-left quadrant rather than the first of the
	// lower-right. A captured pointer sits on one of those two pixels depending on how
	// the application computes its centre, so a single pixel either way is the honest
	// tolerance.
	//
	// It stays at one because the distinction that matters is "pinned to the middle" vs
	// "a hand left the mouse somewhere near the middle", and a person's hand does not
	// land within a pixel of centre by accident.
	for _, c := range mons {
		if withinCentre(c, x, y) {
			return true
		}
	}
	return false
}

// withinCentre reports whether a point is on a monitor's centre pixel, give or take one.
//
// It is a separate function so the tolerance can be tested without a desktop.
func withinCentre(c cursorCentre, x, y int) bool {
	const slack = 1
	return abs(x-c[0]) <= slack && abs(y-c[1]) <= slack
}

// abs is the integer absolute value. It lives here, in a file with no build tag, because
// both the centre comparison above and the drag post-condition in desktop_windows.go need
// it: declaring it twice compiles on Linux and fails only on the Windows build, which is
// exactly the kind of split that wastes a round trip.
func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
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
