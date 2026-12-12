package coord

import (
	"math"
	"testing"
)

func TestFactorOf(t *testing.T) {
	cases := []struct {
		w, h, max int
		want      float64
	}{
		{2560, 1440, 1280, 0.5},
		{1920, 1080, 0, 1},
		{1280, 720, 1280, 1},
		{3840, 2160, 1920, 0.5},
		{1080, 1920, 1280, 1280.0 / 1920.0}, // portrait: the long edge is the height
		{800, 600, 1600, 1},
	}
	for _, c := range cases {
		if got := FactorOf(c.w, c.h, c.max); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("FactorOf(%d,%d,%d) = %v, want %v", c.w, c.h, c.max, got, c.want)
		}
	}
}

func TestNewPlanRoundsAndRefits(t *testing.T) {
	// 2560x1440 at max edge 1366 gives 1366x768.375 -> 1366x768, and the
	// factor is recomputed from 1366 so the round trip lands on the pixel grid
	// that was really produced rather than the ideal one.
	p, err := NewPlan(0, `\\.\DISPLAY1`, Rect{0, 0, 2560, 1440}, 2560, 1440, 1366)
	if err != nil {
		t.Fatal(err)
	}
	if p.ScaledW != 1366 || p.ScaledH != 768 {
		t.Fatalf("scaled = %dx%d, want 1366x768", p.ScaledW, p.ScaledH)
	}
	if math.Abs(p.FX-1366.0/2560.0) > 1e-12 {
		t.Errorf("FX = %v, want %v", p.FX, 1366.0/2560.0)
	}
	if math.Abs(p.FY-768.0/1440.0) > 1e-12 {
		t.Errorf("FY = %v, want %v", p.FY, 768.0/1440.0)
	}
	// The origin must map to the origin: an exact 2x downscale is the common
	// case and a click one pixel off at (0,0) is unexplainable to a user.
	if x, y := p.ModelToDisplay(0, 0); x != 0 || y != 0 {
		t.Errorf("origin = (%d,%d), want (0,0)", x, y)
	}
	// The far corner of the model image must land within one model pixel of the
	// monitor's far edge — the top-left rule cannot reach the last pixel exactly
	// when the ratio is not an integer, and one pixel is the bound.
	x, y := p.ModelToDisplay(float64(p.ScaledW-1), float64(p.ScaledH-1))
	if x < p.NativeW-3 || x > p.NativeW-1 || y < p.NativeH-3 || y > p.NativeH-1 {
		t.Errorf("far corner = (%d,%d), want within 2 px of (%d,%d)", x, y, p.NativeW-1, p.NativeH-1)
	}
}

func TestModelToDisplayClamps(t *testing.T) {
	p, _ := NewPlan(0, "d", Rect{0, 0, 1920, 1080}, 1920, 1080, 960)
	for _, c := range []struct{ x, y float64 }{{-50, -50}, {5000, 5000}, {1e9, -1e9}} {
		gx, gy := p.ModelToDisplay(c.x, c.y)
		if gx < 0 || gx > p.NativeW-1 || gy < 0 || gy > p.NativeH-1 {
			t.Errorf("ModelToDisplay(%v,%v) = (%d,%d) is off the monitor", c.x, c.y, gx, gy)
		}
	}
}

func TestRoundTripModelDisplay(t *testing.T) {
	p, _ := NewPlan(0, "d", Rect{0, 0, 3840, 2160}, 3840, 2160, 1280)
	// Every native pixel's model coordinate must map back to that pixel. This
	// is the property that decides whether a click lands where the model
	// pointed, so it is checked across the whole width rather than at a couple
	// of samples.
	bad := 0
	for x := 0; x < p.NativeW; x++ {
		mx, _ := p.DisplayToModel(x, 0)
		gx, _ := p.ModelToDisplay(mx, 0)
		if gx != x {
			if bad < 5 {
				t.Errorf("x=%d -> model %.6f -> %d", x, mx, gx)
			}
			bad++
		}
	}
	if bad > 0 {
		t.Errorf("%d of %d columns did not round trip", bad, p.NativeW)
	}
}

func TestSecondMonitorOffsets(t *testing.T) {
	// A monitor to the left of the primary has a negative origin. Clamping it
	// away is the bug this test exists for.
	left, _ := NewPlan(1, `\\.\DISPLAY2`, Rect{-1920, 0, 1920, 1080}, 1920, 1080, 0)
	x, y := left.ModelToScreen(0, 0)
	if x != -1920 || y != 0 {
		t.Errorf("model (0,0) on the left monitor = (%d,%d), want (-1920,0)", x, y)
	}
	x, y = left.ModelToScreen(1919, 1079)
	if x != -1 || y != 1079 {
		t.Errorf("far corner = (%d,%d), want (-1,1079)", x, y)
	}
}

func TestScreenToAbsoluteCoversVirtualDesktop(t *testing.T) {
	virt := Rect{-1920, 0, 3840, 1080}
	// Both far corners must hit the documented extremes exactly.
	if ax, ay := ScreenToAbsolute(-1920, 0, virt); ax != 0 || ay != 0 {
		t.Errorf("top-left = (%d,%d), want (0,0)", ax, ay)
	}
	if ax, ay := ScreenToAbsolute(1919, 1079, virt); ax != 65535 || ay != 65535 {
		t.Errorf("bottom-right = (%d,%d), want (65535,65535)", ax, ay)
	}
	// The primary monitor's origin sits in the middle of a two-screen desktop,
	// not at zero.
	ax, _ := ScreenToAbsolute(0, 0, virt)
	if ax <= 0 || ax >= 65535 {
		t.Errorf("primary origin absolute x = %d, want strictly between the extremes", ax)
	}
	// Out-of-range input clamps rather than wrapping.
	if ax, _ := ScreenToAbsolute(99999, 0, virt); ax != 65535 {
		t.Errorf("clamped x = %d, want 65535", ax)
	}
}

func TestAbsoluteRoundTrip(t *testing.T) {
	virt := Rect{0, 0, 2560, 1440}
	worst := 0
	for x := 0; x < 2560; x += 7 {
		ax, _ := ScreenToAbsolute(x, 0, virt)
		gx, _ := AbsoluteToScreen(ax, 0, virt)
		if d := gx - x; d > worst || -d > worst {
			if d < 0 {
				d = -d
			}
			worst = d
		}
	}
	// 16-bit quantisation of 2560 pixels is about 0.04 px, so anything above
	// one pixel means the formula is wrong rather than imprecise.
	if worst > 1 {
		t.Errorf("absolute round trip drifts by %d px", worst)
	}
}

func TestPlanForScreen(t *testing.T) {
	a, _ := NewPlan(0, "a", Rect{0, 0, 1920, 1080}, 1920, 1080, 0)
	b, _ := NewPlan(1, "b", Rect{1920, 0, 1920, 1080}, 1920, 1080, 0)
	plans := []Plan{a, b}

	if p, ok := PlanForScreen(plans, 0, 2000, 500); !ok || p.DeviceName != "b" {
		t.Errorf("point on the second monitor chose %q (contained=%v)", p.DeviceName, ok)
	}
	if p, ok := PlanForScreen(plans, 0, 10, 10); !ok || p.DeviceName != "a" {
		t.Errorf("point on the primary chose %q (contained=%v)", p.DeviceName, ok)
	}
	if p, ok := PlanForScreen(plans, 0, -50, -50); ok || p.DeviceName != "a" {
		t.Errorf("point off every monitor chose %q (contained=%v), want the primary with false", p.DeviceName, ok)
	}
	if _, ok := PlanForScreen(nil, -1, 0, 0); ok {
		t.Error("empty plan list reported containment")
	}
}

func TestEmptyRect(t *testing.T) {
	if !(Rect{}).Empty() {
		t.Error("zero rect reported non-empty")
	}
	if (Rect{0, 0, 1, 1}).Empty() {
		t.Error("1x1 rect reported empty")
	}
	if _, err := NewPlan(0, "d", Rect{}, 100, 100, 0); err == nil {
		t.Error("NewPlan accepted an empty rectangle")
	}
}

// A framed image must map back to the right screen pixel.
//
// This is the failure that would be invisible until someone clicked: a picture with a
// margin around it, coordinates read off it, and every click off by the margin. The
// round trip is what has to hold.
func TestPadRoundTrip(t *testing.T) {
	base, err := PlanFromSizes(0, `\\.\DISPLAY1`, Rect{X: 0, Y: 0, W: 1920, H: 1080}, 1920, 1080, 1280, 720)
	if err != nil {
		t.Fatal(err)
	}
	// A 44px margin on every side.
	const pad = 44
	framed := base.WithPad(pad, pad)

	// The monitor's top-left is at the margin, not at the frame's corner.
	if mx, my := framed.DisplayToModel(0, 0); mx != pad || my != pad {
		t.Errorf("display (0,0) -> model (%v,%v), want (%d,%d)", mx, my, pad, pad)
	}
	// And back.
	if dx, dy := framed.ModelToDisplay(pad, pad); dx != 0 || dy != 0 {
		t.Errorf("model (%d,%d) -> display (%d,%d), want (0,0)", pad, pad, dx, dy)
	}
	// The far corner.
	if mx, my := framed.DisplayToModel(1919, 1079); mx < pad || my < pad {
		t.Errorf("far corner mapped inside the margin: (%v,%v)", mx, my)
	}
	if dx, dy := framed.ModelToDisplay(float64(pad)+640, float64(pad)+360); dx != 960 || dy != 540 {
		t.Errorf("centre of the screen mapped to (%d,%d), want (960,540)", dx, dy)
	}

	// Clicking inside the margin must clamp to the screen edge, not fall outside it.
	if dx, dy := framed.ModelToDisplay(0, 0); dx != 0 || dy != 0 {
		t.Errorf("a point in the margin mapped to (%d,%d), want the screen's top-left", dx, dy)
	}
}

// The bug this pins down shipped for one build: WithPad overwrote ScaledW/ScaledH with
// the framed image's size, which silently changed FX and FY and put every reported
// coordinate 48 pixels off on a real 1920x1080 screen.
//
// The round-trip test above passed, because both directions used the same wrong factor.
// This one compares against the SCREEN position instead, which is the only thing that
// cannot be self-consistently wrong.
func TestPadDoesNotChangeTheScaleFactor(t *testing.T) {
	// A 1920x1080 screen delivered at 1280x720 inside a 44px frame.
	base, err := PlanFromSizes(0, `\\.\DISPLAY1`, Rect{X: 0, Y: 0, W: 1920, H: 1080}, 1920, 1080, 1280, 720)
	if err != nil {
		t.Fatal(err)
	}
	const pad = 44
	framed := base.WithPad(pad, pad)

	// The factor must be identical: the margin is outside the picture, not part of it.
	if framed.FX != base.FX || framed.FY != base.FY {
		t.Errorf("padding changed the scale factor: FX %.6f -> %.6f, FY %.6f -> %.6f",
			base.FX, framed.FX, base.FY, framed.FY)
	}

	// A real screen position, converted to model space, must land where arithmetic says.
	// 1134 screen pixels across on a 1920-wide screen shown at 1280 wide is 756 model
	// pixels, plus the 44px margin.
	const screenX, screenY = 1134, 588
	mx, my := framed.ScreenToModel(screenX, screenY)
	wantX := float64(screenX)*1280/1920 + pad
	wantY := float64(screenY)*720/1080 + pad
	if diff := mx - wantX; diff > 0.5 || diff < -0.5 {
		t.Errorf("screen %d,%d -> model %.1f,%.1f, want %.1f,%.1f (off by %.1f)",
			screenX, screenY, mx, my, wantX, wantY, diff)
	}

	// And back: the model coordinate must name the same screen pixel.
	dx, dy := framed.ModelToDisplay(wantX, wantY)
	if dx != screenX || dy != screenY {
		t.Errorf("model %.1f,%.1f -> display %d,%d, want %d,%d",
			wantX, wantY, dx, dy, screenX, screenY)
	}
}
