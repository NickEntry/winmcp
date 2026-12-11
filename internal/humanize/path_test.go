package humanize

import (
	"math"
	"math/rand"
	"testing"
)

// The endpoint is the promise. A path that ends two pixels off is a click that misses a
// small button, and the fact that it looked human on the way there does not help.
func TestPathEndpointsAreExact(t *testing.T) {
	cases := []struct{ from, to Point }{
		{Point{0, 0}, Point{1000, 500}},
		{Point{960, 540}, Point{961, 540}}, // one pixel
		{Point{100, 100}, Point{100, 700}}, // vertical
		{Point{1920, 1080}, Point{0, 0}},   // backwards across the screen
	}
	for _, c := range cases {
		p := Path(c.from, c.to, Options{Steps: 25, Jitter: SuggestedJitter})
		if p[0] != c.from {
			t.Errorf("%v: first point %v, want %v", c, p[0], c.from)
		}
		if p[len(p)-1] != c.to {
			t.Errorf("%v: last point %v, want %v", c, p[len(p)-1], c.to)
		}
	}
}

// And it has to land on the last point with enough room to spare that a 3-pixel tolerance
// holds even after the OS applies pointer acceleration.
func TestPathEndsWithinTolerance(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 200; i++ {
		from := Point{rng.Intn(1920), rng.Intn(1080)}
		to := Point{rng.Intn(1920), rng.Intn(1080)}
		p := Path(from, to, Options{Steps: 15, Jitter: SuggestedJitter, RNG: rng})
		if d := Distance(p[len(p)-1], to); d != 0 {
			t.Fatalf("landed %d px from the target", d)
		}
	}
}

// Jitter has to actually bend the path, or the feature is a no-op dressed as one.
func TestJitterBendsThePath(t *testing.T) {
	// A horizontal move: the tremor must push points off the straight line.
	straight := 0
	for _, p := range Path(Point{0, 500}, Point{1000, 500}, Options{
		Steps: 40, Jitter: 6, RNG: rand.New(rand.NewSource(1)),
	}) {
		if p.Y != 500 {
			straight++
		}
	}
	if straight == 0 {
		t.Fatal("a jittered path was perfectly straight")
	}

	// And with jitter 0 it must be exactly straight, so a caller asking for precision
	// gets precision.
	for _, p := range Path(Point{0, 500}, Point{1000, 500}, Options{Steps: 40}) {
		if p.Y != 500 {
			t.Fatalf("jitter=0 produced an off-line point %v", p)
		}
	}
}

// The tremor stays near the line: it is a tremor, not a detour.
func TestJitterStaysNearTheLine(t *testing.T) {
	const amp = 4.0
	path := Path(Point{0, 0}, Point{800, 0}, Options{
		Steps: 60, Jitter: amp, RNG: rand.New(rand.NewSource(11)),
	})
	worst := 0.0
	for _, p := range path {
		if d := math.Abs(float64(p.Y)); d > worst {
			worst = d
		}
	}
	// A mean-reverting walk with taper cannot exceed a few times the amplitude; anything
	// beyond that means the decay stopped working and the pointer wanders.
	if worst > amp*3 {
		t.Errorf("path strayed %.1f px from the line with amplitude %.1f", worst, amp)
	}
	if worst == 0 {
		t.Error("no deviation at all")
	}
}

// A short move with a big amplitude would be all tremor and no progress.
func TestJitterScalesDownForShortMoves(t *testing.T) {
	// 3 pixels total, amplitude 10: the tremor must not dominate.
	path := Path(Point{100, 100}, Point{103, 100}, Options{
		Steps: 10, Jitter: 10, RNG: rand.New(rand.NewSource(3)),
	})
	for _, p := range path {
		if math.Abs(float64(p.Y)-100) > 4 {
			t.Errorf("a 3 px move deviated %d px sideways", p.Y-100)
		}
	}
	if path[len(path)-1] != (Point{103, 100}) {
		t.Errorf("endpoint %v", path[len(path)-1])
	}
}

// Points move generally toward the target: a path that goes backwards reads as a
// malfunction, not as a hand.
func TestPathIsMonotonicAlongTheAxis(t *testing.T) {
	path := Path(Point{0, 0}, Point{1000, 0}, Options{
		Steps: 30, Jitter: 2, RNG: rand.New(rand.NewSource(5)),
	})
	prev := -1
	for _, p := range path {
		if p.X < prev-2 { // small rounding slack
			t.Fatalf("x went backwards: %d after %d", p.X, prev)
		}
		prev = p.X
	}
}

func TestPathHandlesZeroLength(t *testing.T) {
	p := Point{500, 500}
	path := Path(p, p, Options{Steps: 5, Jitter: 5})
	if path[0] != p || path[len(path)-1] != p {
		t.Errorf("path = %v", path)
	}
}

func TestPathMinimumSteps(t *testing.T) {
	path := Path(Point{0, 0}, Point{10, 10}, Options{Steps: 0})
	if len(path) < 2 {
		t.Errorf("path has %d points", len(path))
	}
	if path[len(path)-1] != (Point{10, 10}) {
		t.Errorf("endpoint %v", path[len(path)-1])
	}
}

// Ease in and out: the middle of the path covers more ground than either end.
func TestEaseInOutIsSlowerAtTheEnds(t *testing.T) {
	path := Path(Point{0, 0}, Point{1000, 0}, Options{Steps: 21})
	first := path[1].X - path[0].X
	middle := path[11].X - path[10].X
	last := path[20].X - path[19].X
	if !(middle > first && middle > last) {
		t.Errorf("steps first=%d middle=%d last=%d; the middle should be the fastest", first, middle, last)
	}
}

// The default landing scatter has to be real (otherwise it does nothing) and bounded
// (otherwise "within 3 pixels" is false).
func TestEndpointOffsetStaysWithinRadius(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	const radius = 3.0
	worst := 0.0
	for i := 0; i < 5000; i++ {
		dx, dy := EndpointOffset(radius, rng)
		d := math.Hypot(float64(dx), float64(dy))
		if d > radius {
			t.Fatalf("offset (%d,%d) is %.2f px out, beyond the %.0f px radius", dx, dy, d, radius)
		}
		if d > worst {
			worst = d
		}
	}
	if worst == 0 {
		t.Fatal("no offset was ever produced")
	}
}

// Concentrated near the centre, not spread evenly: an even disc reads as a pattern.
func TestEndpointOffsetIsConcentrated(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	const radius = 3.0
	inner, total := 0, 4000
	for i := 0; i < total; i++ {
		dx, dy := EndpointOffset(radius, rng)
		if math.Hypot(float64(dx), float64(dy)) <= radius/2 {
			inner++
		}
	}
	// A quarter-disc would be 25%; a hand-like distribution should be clearly above it
	// and clearly below "always dead centre".
	share := float64(inner) / float64(total)
	if share < 0.5 || share > 0.95 {
		t.Errorf("%.0f%% of landings were within half the radius; want a middle-heavy spread", share*100)
	}
}

func TestEndpointOffsetZeroRadius(t *testing.T) {
	for i := 0; i < 100; i++ {
		if dx, dy := EndpointOffset(0, nil); dx != 0 || dy != 0 {
			t.Fatalf("radius 0 produced an offset (%d,%d)", dx, dy)
		}
	}
}

func TestWithinRadius(t *testing.T) {
	target := Point{100, 100}
	if !WithinRadius(Point{103, 100}, target, 3) {
		t.Error("3 px away reported outside a 3 px radius")
	}
	if WithinRadius(Point{104, 100}, target, 3) {
		t.Error("4 px away reported inside a 3 px radius")
	}
}
