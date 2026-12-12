package platform

import "testing"

// 1/2 must be exact: it is the reason fractions are offered at all.
//
// At half, one model pixel covers exactly 2x2 physical pixels, so every coordinate read
// off the picture maps to a whole physical pixel with no rounding. That is the property
// that makes a click land where the model aimed.
func TestHalfScaleIsExact(t *testing.T) {
	s := ScaleHalf
	// On every common resolution, halving must divide without a remainder.
	for _, size := range [][2]int{
		{1920, 1080}, {2560, 1440}, {3840, 2160}, {1366, 768}, {1600, 900}, {3440, 1440},
	} {
		w, h := size[0], size[1]
		if w%2 != 0 || h%2 != 0 {
			continue // odd native sizes cannot halve exactly; nothing to assert
		}
		edge := s.LongEdge(w, h)
		longest := w
		if h > longest {
			longest = h
		}
		if edge*2 != longest {
			t.Errorf("%dx%d halved to %d, want exactly %d", w, h, edge, longest/2)
		}
	}
}

// 1/4 must also divide exactly, and must stay exact on the same resolutions.
func TestQuarterScaleIsExact(t *testing.T) {
	s := ScaleQuarter
	for _, size := range [][2]int{{1920, 1080}, {2560, 1440}, {3840, 2160}} {
		w, h := size[0], size[1]
		longest := w
		if h > longest {
			longest = h
		}
		if edge := s.LongEdge(w, h); edge*4 != longest {
			t.Errorf("%dx%d quartered to %d, want exactly %d", w, h, edge, longest/4)
		}
	}
}

// Full scale must mean "do not scale", which the capture path reads as 0.
func TestFullScaleMeansNative(t *testing.T) {
	if got := ScaleFull.LongEdge(1920, 1080); got != 0 {
		t.Errorf("full scale gave %d, want 0 (native)", got)
	}
}

// A person writes percentages; a model writes fractions. Both must parse.
func TestParseScaleAcceptsBothSpellings(t *testing.T) {
	ok := map[string]Scale{
		"1": ScaleFull, "100%": ScaleFull, "full": ScaleFull, "": ScaleFull,
		"1/2": ScaleHalf, "50%": ScaleHalf, "50": ScaleHalf, "half": ScaleHalf, "0.5": ScaleHalf,
		"1/4": ScaleQuarter, "25%": ScaleQuarter, "quarter": ScaleQuarter,
		"3/4": ScaleThreeQtr, "75%": ScaleThreeQtr, "0.75": ScaleThreeQtr,
	}
	for in, want := range ok {
		got, err := ParseScale(in)
		if err != nil {
			t.Errorf("ParseScale(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseScale(%q) = %v, want %v", in, got, want)
		}
	}
}

// Anything else must be refused with the list of what works, not coerced.
func TestParseScaleRefusesTheRest(t *testing.T) {
	for _, in := range []string{"abc", "1/3", "2/3", "0.4", "10%"} {
		if _, err := ParseScale(in); err == nil {
			t.Errorf("ParseScale(%q) was accepted; only 1, 1/2 and 1/4 are exact", in)
		}
	}
}

// Showing a stored pixel value back to a person must pick the nearest offered fraction,
// because a hand-edited config may hold a number no button corresponds to.
func TestScaleForLongEdge(t *testing.T) {
	cases := []struct {
		edge int
		want Scale
	}{
		{0, ScaleFull},
		{1920, ScaleFull},
		{960, ScaleHalf},
		// 1280 sits between 3/4 (1440) and 1/2 (960): 160 away from 1440, 320 from 960.
		// Nearest wins, so it reads as 3/4 — which is the honest answer for a hand-edited
		// value, rather than rounding it down to the value that happens to be the default.
		{1280, ScaleThreeQtr},
		{480, ScaleQuarter},
	}
	for _, c := range cases {
		got := ScaleForLongEdge(1920, 1080, c.edge)
		if got != c.want {
			t.Errorf("edge %d on a 1920 screen mapped to %v, want %v", c.edge, got, c.want)
		}
	}
}

// Percent is what a label shows.
func TestScalePercent(t *testing.T) {
	if ScaleHalf.Percent() != 50 {
		t.Errorf("half = %d%%, want 50", ScaleHalf.Percent())
	}
	if ScaleThreeQtr.Percent() != 75 {
		t.Errorf("three quarters = %d%%, want 75", ScaleThreeQtr.Percent())
	}
	if ScaleQuarter.Percent() != 25 {
		t.Errorf("quarter = %d%%, want 25", ScaleQuarter.Percent())
	}
	if ScaleFull.Percent() != 100 {
		t.Errorf("full = %d%%, want 100", ScaleFull.Percent())
	}
}
