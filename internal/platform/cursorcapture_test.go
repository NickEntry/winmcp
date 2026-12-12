package platform

import "testing"

// The centre a captured pointer is pinned to is not always the one division gives.
//
// Measured on a 1920x1080 screen: division says 960,540, and the game pinned the pointer
// at 959,539 — the last pixel of the upper-left quadrant rather than the first of the
// lower-right. Exact equality reported "not captured" for a pointer that was very
// obviously captured, which is the worst kind of wrong: it looks like a working check
// that happens to say no.
func TestCapturedCentreToleratesOnePixel(t *testing.T) {
	cases := []struct {
		x, y int
		want bool
	}{
		{960, 540, true}, // division's answer
		{959, 539, true}, // what the game actually used
		{960, 539, true}, // mixed, which an application may well do
		{959, 540, true},
		{958, 540, false}, // two away is a hand, not a pin
		{962, 540, false},
		{0, 0, false},
	}
	for _, c := range cases {
		// The monitor centre is stubbed by the test's own bounds.
		got := withinCentre(cursorCentre{960, 540}, c.x, c.y)
		if got != c.want {
			t.Errorf("(%d,%d) within one pixel of (960,540) = %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

// A pointer in the middle of a multi-monitor desktop is only "captured" if it is in the
// middle of a monitor, not of the bounding box.
func TestCentreIsPerMonitor(t *testing.T) {
	// Two monitors side by side: 1920x1080 at 0,0 and 1920x1080 at 1920,0.
	left := centreOf([4]int{0, 0, 1920, 1080})
	right := centreOf([4]int{1920, 0, 1920, 1080})
	if left != (cursorCentre{960, 540}) {
		t.Errorf("left centre = %v, want (960,540)", left)
	}
	if right != (cursorCentre{2880, 540}) {
		t.Errorf("right centre = %v, want (2880,540)", right)
	}
	// The midpoint of the whole desktop (1920,540) is not a monitor centre, so a pointer
	// there is not evidence of capture.
	if withinCentre(left, 1920, 540) || withinCentre(right, 1920, 540) {
		t.Error("the seam between two monitors was treated as a monitor centre")
	}
}
