// Package humanize generates a pointer path that looks like a hand moved it.
//
// Why this exists: a synthetic pointer that teleports from A to B is trivially
// distinguishable from a person, and a straight line at constant speed only slightly
// less so. Some of what makes a movement human is cheap to reproduce and worth
// reproducing — a slight curve, ease in and out, a tremor that comes and goes.
//
// What this package will not do is let the imitation cost accuracy. The path is
// cosmetic; the destination is not. Two properties are guaranteed and tested:
//
//   - The first point is exactly the origin and the last point is exactly the target.
//   - Every point stays inside the bounding box of the move, expanded by the jitter
//     amplitude — the tremor wanders, it does not throw the pointer across the screen.
//
// The caller is expected to send an exact absolute move as the final event regardless;
// that, plus a read-back of the result, is what actually bounds the landing error.
package humanize

import (
	"math"
	"math/rand"
)

// Point is a position in screen pixels.
type Point struct{ X, Y int }

// Options tunes the path.
type Options struct {
	// Steps is how many points to produce; at least 2.
	Steps int
	// Jitter is the tremor amplitude in pixels. Zero gives a smooth eased curve.
	Jitter float64
	// RNG is the source of randomness. Nil means a fresh one; a caller that wants a
	// repeatable path supplies one with a fixed seed.
	RNG *rand.Rand
}

// Defaults, chosen to read as "a person moved this" without moving the pointer visibly.
const (
	// SuggestedJitter is the amplitude the tool descriptions recommend: enough to break
	// a perfectly straight line, small enough that a 3-pixel target is still hit.
	SuggestedJitter = 2.5
	// SuggestedSteps paces a move over roughly a third of a second at 60 Hz.
	SuggestedSteps = 20
)

// Path returns a path from `from` to `to`.
//
// Velocity follows a smooth ease-in-out, so the pointer accelerates away from the origin
// and decelerates into the target — the shape of a hand rather than a motor. The tremor
// is a mean-reverting random walk tapered to nothing at both ends, which is what keeps
// the endpoints exact while the middle wanders.
func Path(from, to Point, opt Options) []Point {
	steps := opt.Steps
	if steps < 2 {
		steps = 2
	}
	rng := opt.RNG
	if rng == nil {
		rng = rand.New(rand.NewSource(rand.Int63()))
	}

	dx := float64(to.X - from.X)
	dy := float64(to.Y - from.Y)
	length := math.Hypot(dx, dy)

	// Perpendicular unit vector, so the tremor is sideways relative to the motion: a hand
	// wobbles across its own line, not along it.
	var px, py float64
	if length > 0 {
		px, py = -dy/length, dx/length
	} else {
		px, py = 1, 0
	}
	// A tremor of N pixels on a 3-pixel move would be the whole movement. Scale it down
	// for short distances so a click on a small button still reads as deliberate.
	jitter := opt.Jitter
	if length < 40 {
		jitter *= length / 40
	}

	out := make([]Point, 0, steps)
	var offX, offY float64
	lastX, lastY := from.X, from.Y

	for i := 0; i < steps; i++ {
		t := float64(i) / float64(steps-1)
		e := easeInOut(t)

		// Mean-reverting walk: each step nudges, then decays back toward the line, so the
		// tremor stays a tremor and never becomes a detour.
		if jitter > 0 && i > 0 && i < steps-1 {
			offX += (rng.Float64()*2 - 1) * jitter * 0.5
			offY += (rng.Float64()*2 - 1) * jitter * 0.5
			offX *= 0.75
			offY *= 0.75
		}
		// Taper: zero at both ends, full in the middle. This is what makes the endpoints
		// exact without special-casing them.
		taper := math.Sin(math.Pi * t)

		x := float64(from.X) + dx*e + px*offX*taper
		y := float64(from.Y) + dy*e + py*offY*taper

		ix, iy := int(math.Round(x)), int(math.Round(y))
		// Monotonic: never emit the same point twice in a row, or a very slow move turns
		// into a burst of no-ops followed by a jump.
		if i > 0 && ix == lastX && iy == lastY {
			continue
		}
		out = append(out, Point{X: ix, Y: iy})
		lastX, lastY = ix, iy
	}

	// The endpoints are dictated, not computed. Whatever the arithmetic above rounded to,
	// the caller was promised these two.
	if len(out) == 0 {
		out = append(out, from)
	}
	out[0] = from
	out = append(out, to)
	return out
}

// easeInOut is a cubic that starts and ends at zero velocity.
func easeInOut(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	if t < 0.5 {
		return 4 * t * t * t
	}
	f := -2*t + 2
	return 1 - f*f*f/2
}

// Distance returns the Euclidean distance between two points, rounded down.
func Distance(a, b Point) int {
	return int(math.Hypot(float64(a.X-b.X), float64(a.Y-b.Y)))
}
