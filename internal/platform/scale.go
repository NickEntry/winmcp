package platform

// Choosing how much to shrink a screenshot.
//
// A model reads a downscaled picture and clicks on it, so the scale is not only a
// bandwidth decision — it decides whether a click can land on the pixel the model meant.
//
// Halving is special. At exactly 0.5, one model pixel covers exactly 2x2 physical
// pixels, so every model coordinate maps to a whole physical pixel with no ambiguity,
// and the round trip through the coordinate plan is exact. At 0.75 on a 1920-wide screen
// one model pixel covers 1.333 physical pixels: a coordinate lands partway through a
// pixel and the mapping has to round, which is where "the click is one pixel off"
// comes from.
//
// So the exact fractions are 1, 1/2 and 1/4 — the ones that divide exactly on any common
// resolution. 3/4 is offered too, because a person may want more detail and accept the
// rounding, but it is not the default and the description says which ones are exact.

import "fmt"

// Scale is the fraction of native size a screenshot is kept at.
//
// It is a rational pair rather than a float because the whole point is exactness: 1/2
// must be 1/2, not 0.5000000001 that rounds to an odd width.
type Scale struct {
	Num, Den int
}

// The scales offered by the control panel and accepted as a parameter.
var (
	ScaleFull     = Scale{1, 1}
	ScaleThreeQtr = Scale{3, 4}
	ScaleHalf     = Scale{1, 2}
	ScaleQuarter  = Scale{1, 4}
)

// ParseScale reads a scale written as "1", "1/2", "1/4" or a percentage like "50%".
//
// Percentages are accepted because a person thinks in them; fractions are accepted
// because a model writes them. Anything else is refused with the list of what works,
// rather than being silently coerced to something the caller did not ask for.
func ParseScale(s string) (Scale, error) {
	switch s {
	case "", "1", "100", "100%", "full":
		return ScaleFull, nil
	case "3/4", "0.75", "75", "75%", "three-quarters":
		// Not exact on most screens — at 0.75 one model pixel covers 1.333 physical
		// pixels — but a person may want the extra detail and accept the rounding. It
		// is offered, not defaulted, and the description says which is exact.
		return ScaleThreeQtr, nil
	case "1/2", "0.5", "50", "50%", "half":
		return ScaleHalf, nil
	case "1/4", "0.25", "25", "25%", "quarter":
		return ScaleQuarter, nil
	}
	return Scale{}, fmt.Errorf("scale %q is not one of 1, 3/4, 1/2, 1/4 (or 100%%, 75%%, 50%%, 25%%)", s)
}

// String renders the scale the way a person writes it.
func (s Scale) String() string {
	if s.Den == 0 || s.Num == s.Den {
		return "1"
	}
	if s.Num == 1 {
		return fmt.Sprintf("1/%d", s.Den)
	}
	return fmt.Sprintf("%d/%d", s.Num, s.Den)
}

// Percent is the scale as a whole percentage, for a label.
func (s Scale) Percent() int {
	if s.Den == 0 {
		return 100
	}
	return s.Num * 100 / s.Den
}

// LongEdge returns the longest edge an image of this native size should be reduced to,
// or 0 for native size.
//
// Returning the longest edge rather than the exact size keeps the existing capture path
// (which downscales to a longest edge) unchanged, and rounding is the same on both sides
// because both use the same factor.
func (s Scale) LongEdge(nativeW, nativeH int) int {
	if s.Den == 0 || s.Num <= 0 || s.Num >= s.Den {
		return 0
	}
	longest := nativeW
	if nativeH > longest {
		longest = nativeH
	}
	if longest <= 0 {
		return 0
	}
	edge := longest * s.Num / s.Den
	if edge < 1 {
		edge = 1
	}
	return edge
}

// ScaleForLongEdge is the inverse: which offered scale produced this longest edge, for
// showing a stored pixel value back to a person as a choice.
//
// It returns the closest offered scale, because a config written by hand may hold a
// pixel value that no longer corresponds to a button, and showing nothing selected
// would be worse than showing the nearest one.
func ScaleForLongEdge(nativeW, nativeH, edge int) Scale {
	if edge <= 0 {
		return ScaleFull
	}
	longest := nativeW
	if nativeH > longest {
		longest = nativeH
	}
	if longest <= 0 {
		return ScaleFull
	}
	ratio := float64(edge) / float64(longest)
	best, bestDiff := ScaleFull, 1.0
	for _, s := range []Scale{ScaleFull, ScaleThreeQtr, ScaleHalf, ScaleQuarter} {
		d := float64(s.Num) / float64(s.Den)
		diff := ratio - d
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			best, bestDiff = s, diff
		}
	}
	return best
}
