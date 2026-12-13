package platform

import "testing"

// "Is the pointer captured" is three different situations, and one number could not
// answer all of them.
//
// Measured on real machines:
//   - Genshin's editor: pointer pinned to the centre, ClipCursor set to a point.
//   - Infinity Nikki: pointer moves freely, no clip, raw deltas still read.
//   - A desktop: pointer anywhere, no clip, nobody reading deltas.
//
// The old version reported one boolean inferred from position alone, so it said "not
// captured" for a pointer that was visibly pinned — a check that looks like it works and
// quietly says no.
func TestClipDistinguishesTheThreeCases(t *testing.T) {
	scr := winRect{Left: 0, Top: 0, Right: 1920, Bottom: 1080}

	t.Run("pinned: clip smaller than the desktop", func(t *testing.T) {
		// A one-pixel clip at the centre is what a pinning application sets.
		clip := winRect{Left: 960, Top: 540, Right: 961, Bottom: 541}
		if !isClipped(clip, scr) {
			t.Error("a one-pixel clip was not reported as clipped")
		}
	})

	t.Run("free: clip equal to the desktop is no clip", func(t *testing.T) {
		if isClipped(scr, scr) {
			t.Error("a clip equal to the whole desktop was reported as clipped")
		}
	})

	t.Run("larger than the desktop is also no clip", func(t *testing.T) {
		// A multi-monitor desktop can report a clip covering everything.
		big := winRect{Left: -1920, Top: 0, Right: 1920, Bottom: 1080}
		if isClipped(big, big) {
			t.Error("a clip covering the whole virtual desktop was reported as clipped")
		}
	})
}

// The centre hint and the clip fact must stay independent: a pointer at the centre with
// no clip is a hand, and a pointer off-centre with a clip is an application.
func TestCentreAndClipAreIndependent(t *testing.T) {
	centre := cursorCentre{960, 540}

	// A hand resting in the middle: centred, not clipped.
	if !withinCentre(centre, 960, 540) {
		t.Error("a pointer at the centre is not reported as centred")
	}
	// A clipped pointer somewhere else: not centred, but clipped.
	offCentre := winRect{Left: 100, Top: 100, Right: 200, Bottom: 200}
	if withinCentre(centre, 150, 150) {
		t.Error("an off-centre pointer was reported as centred")
	}
	if !isClipped(offCentre, winRect{Left: 0, Top: 0, Right: 1920, Bottom: 1080}) {
		t.Error("a clipped off-centre pointer was not reported as clipped")
	}
}
