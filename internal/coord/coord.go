// Package coord maps between the pixels a vision model sees in a downscaled
// screenshot and the physical pixels of the virtual desktop.
//
// It is pure arithmetic with no Win32 in it, because this is the part of the
// project that silently produces "the click is 200 px off" and nothing else
// points at why.
//
// Three spaces are involved and they are not the same thing:
//
//	model   coordinates on the image the model was given (scaled, cropped to
//	        one monitor, origin at that image's top-left)
//	display physical pixels on one monitor, origin at the virtual screen's
//	        top-left (which can be negative), i.e. Display.Bounds
//	screen  the virtual desktop: physical pixels, origin at the primary
//	        display's top-left, shared by every monitor
//
// A Plan records one monitor's rectangle and the factor a screenshot was
// reduced by, which is everything needed to go model <-> display <-> screen.
package coord

import (
	"fmt"
	"math"
)

// Rect is a rectangle in physical pixels on the virtual screen.
type Rect struct {
	X, Y, W, H int
}

// Empty reports whether the rectangle encloses no area.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Contains reports whether the point is inside the rectangle. The right and
// bottom edges are exclusive, matching how pixel indices work.
func (r Rect) Contains(x, y int) bool {
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

// Plan is the mapping for one monitor at one moment.
//
// Bounds is the monitor's rectangle on the virtual screen (physical pixels).
// ScaledW/ScaledH is the size of the image the model was shown, which is what
// its coordinates are relative to.
type Plan struct {
	// Display is the monitor's index in the enumeration, and its name, so a
	// stale plan can be checked against the monitor the caller meant.
	DisplayIndex int
	DeviceName   string
	Bounds       Rect
	// NativeW/NativeH is the monitor's size in physical pixels.
	NativeW, NativeH int
	// ScaledW/ScaledH is the image size handed to the model.
	ScaledW, ScaledH int
	// PadX/PadY are how far the monitor's own image sits from the top-left of the
	// picture the model was given, in model pixels.
	//
	// A screenshot may be delivered inside a frame — a margin carrying coordinate
	// rulers and a status line, so nothing is drawn over the screen itself. When
	// that happens the model's (0,0) is the frame's corner, not the monitor's, and
	// every conversion has to subtract the margin first. Keeping the offset here
	// rather than in the caller is what stops "the click is 44 px off" from being
	// possible: the only code that knows about the frame is the code that built it.
	PadX, PadY int
	// FX and FY are model pixels per physical pixel along each axis. They are
	// two numbers rather than one because rounding the scaled size to whole
	// pixels changes the two ratios by different amounts: 2560x1440 at a 1366
	// long edge becomes 1366x768, whose width ratio is 0.53359 but whose
	// height ratio is 0.53333. Sharing one factor makes the far edge of one
	// axis unreachable, which shows up as a click that cannot hit the last
	// pixel row.
	FX, FY float64
}

// FactorOf returns the scale factor for a native size and a maximum edge. A
// maximum of zero or less, or a native edge already within it, means 1.
func FactorOf(nativeW, nativeH, maxEdge int) float64 {
	if maxEdge <= 0 || nativeW <= 0 || nativeH <= 0 {
		return 1
	}
	longest := nativeW
	if nativeH > longest {
		longest = nativeH
	}
	if longest <= maxEdge {
		return 1
	}
	return float64(maxEdge) / float64(longest)
}

// NewPlan builds a plan. maxEdge is the longest edge the model's image should
// have; zero means native size. The scaled size is rounded to whole pixels, and
// FX/FY are recomputed from the rounded size so model->display and
// display->model agree exactly on the pixel grid that was actually produced.
func NewPlan(index int, deviceName string, bounds Rect, nativeW, nativeH, maxEdge int) (Plan, error) {
	f := FactorOf(nativeW, nativeH, maxEdge)
	sw := int(math.Round(float64(nativeW) * f))
	sh := int(math.Round(float64(nativeH) * f))
	return PlanFromSizes(index, deviceName, bounds, nativeW, nativeH, sw, sh)
}

// PlanFromSizes builds a plan from the size an image actually came out as.
//
// It is the constructor to use when the scaling happened somewhere else — a
// capture that was resampled by the OS, or an image the model was handed at a
// size nobody predicted. Deriving the factor from the real size is what keeps
// the mapping honest; deriving it from a requested size and hoping the resampler
// agreed is how a click ends up a few pixels off with no error anywhere.
func PlanFromSizes(index int, deviceName string, bounds Rect, nativeW, nativeH, scaledW, scaledH int) (Plan, error) {
	if bounds.Empty() {
		return Plan{}, fmt.Errorf("coord: monitor %d has an empty rectangle %+v", index, bounds)
	}
	if nativeW <= 0 || nativeH <= 0 {
		return Plan{}, fmt.Errorf("coord: monitor %d reports %dx%d pixels", index, nativeW, nativeH)
	}
	if scaledW <= 0 || scaledH <= 0 {
		return Plan{}, fmt.Errorf("coord: image for monitor %d is %dx%d", index, scaledW, scaledH)
	}
	return Plan{
		DisplayIndex: index,
		DeviceName:   deviceName,
		Bounds:       bounds,
		NativeW:      nativeW,
		NativeH:      nativeH,
		ScaledW:      scaledW,
		ScaledH:      scaledH,
		FX:           float64(scaledW) / float64(nativeW),
		FY:           float64(scaledH) / float64(nativeH),
	}, nil
}

// WithPad returns the plan for an image that has a frame of the given margin around
// the monitor's own pixels.
//
// ScaledW/ScaledH are NOT changed, and that is the whole point. They describe the
// picture's own area — the thing FX and FY are derived from — and the margin sits
// outside it. The first version overwrote them with the framed image's size, which made
// FX = 1334/1920 instead of 1280/1920 and put every reported coordinate 48 pixels off
// on a real screenshot. It was self-consistent, so a round-trip test passed; only
// comparing against the actual screen position showed it.
func (p Plan) WithPad(padX, padY int) Plan {
	p.PadX, p.PadY = padX, padY
	return p
}

// ModelToDisplay converts a point on the model's image to physical pixels on
// this monitor.
//
// The rule is: the model pixel you name has a footprint on the monitor, and the
// pixel clicked is the one holding that footprint's TOP-LEFT corner. Concretely
// j = floor(x / FX).
//
// Why that rule rather than "nearest pixel centre", which sounds more precise:
// for an exact 2x downscale — 2560x1440 shown as 1280x720, the common case — the
// centre of a model pixel falls exactly on the boundary between two native
// pixels. Nearest-centre then has to break a tie, and it breaks it upwards, so
// model (0,0) becomes native (1,1). A click one pixel off at the origin is the
// kind of thing a user notices and cannot explain. The top-left rule has no tie
// to break: model (0,0) is always native (0,0), every result is inside the model
// pixel's own footprint, and the round trip through [Plan.DisplayToModel] is
// exact on the pixel grid.
//
// Points outside the image are clamped to it: a model that says (1400, 800) on a
// 1366x768 image meant the bottom-right corner, and clamping lands there instead
// of somewhere off the desktop.
func (p Plan) ModelToDisplay(x, y float64) (int, int) {
	if p.FX <= 0 || p.FY <= 0 {
		return 0, 0
	}
	// Undo the frame first: a coordinate the model read off the picture includes the
	// margin, and the monitor's own pixels start after it.
	x -= float64(p.PadX)
	y -= float64(p.PadY)
	// The epsilon absorbs floating-point error so that a point which is
	// mathematically on a pixel boundary does not floor to the pixel below it.
	px := math.Floor(x/p.FX + 1e-9)
	py := math.Floor(y/p.FY + 1e-9)
	return p.clampNative(px, py)
}

// DisplayToModel converts physical pixels on this monitor to the model's image.
// It is the exact inverse of ModelToDisplay on the pixel grid, so a point
// reported by get_cursor and echoed back lands on the same pixel.
func (p Plan) DisplayToModel(x, y int) (float64, float64) {
	return float64(x)*p.FX + float64(p.PadX), float64(y)*p.FY + float64(p.PadY)
}

// ModelToScreen converts a point on the model's image straight to virtual
// screen pixels, which is what SendInput wants.
func (p Plan) ModelToScreen(x, y float64) (int, int) {
	dx, dy := p.ModelToDisplay(x, y)
	return p.Bounds.X + dx, p.Bounds.Y + dy
}

// ScreenToModel is ModelToScreen's inverse, clamped to the monitor.
func (p Plan) ScreenToModel(x, y int) (float64, float64) {
	dx := x - p.Bounds.X
	dy := y - p.Bounds.Y
	return p.DisplayToModel(dx, dy)
}

// clampNative clamps a native-space point into the monitor.
func (p Plan) clampNative(px, py float64) (int, int) {
	ix := int(px)
	iy := int(py)
	if ix < 0 {
		ix = 0
	}
	if iy < 0 {
		iy = 0
	}
	if ix > p.NativeW-1 {
		ix = p.NativeW - 1
	}
	if iy > p.NativeH-1 {
		iy = p.NativeH - 1
	}
	return ix, iy
}

// ScreenToAbsolute converts virtual-screen pixels to the 0..65535 absolute
// coordinate SendInput wants for MOUSEEVENTF_ABSOLUTE.
//
// The normalisation is over the whole virtual desktop when MOUSEEVENTF_VIRTUALDESK
// is set, which is why the virtual bounds are required: using the primary
// monitor's size instead is the classic "works on one screen, lands on the
// wrong one with two" bug.
//
// The value is scaled by 65535 (not 65536) because that is what the API
// documents: the far edge of the desktop maps to 65535 exactly.
func ScreenToAbsolute(x, y int, virt Rect) (int32, int32) {
	if virt.W <= 1 || virt.H <= 1 {
		return 0, 0
	}
	ax := float64(x-virt.X) * 65535.0 / float64(virt.W-1)
	ay := float64(y-virt.Y) * 65535.0 / float64(virt.H-1)
	return int32(math.Round(clampF(ax, 0, 65535))), int32(math.Round(clampF(ay, 0, 65535)))
}

// AbsoluteToScreen is ScreenToAbsolute's inverse, used by tests and by
// get_cursor when reporting in absolute terms.
func AbsoluteToScreen(ax, ay int32, virt Rect) (int, int) {
	if virt.W <= 1 || virt.H <= 1 {
		return 0, 0
	}
	x := float64(ax)*float64(virt.W-1)/65535.0 + float64(virt.X)
	y := float64(ay)*float64(virt.H-1)/65535.0 + float64(virt.Y)
	return int(math.Round(x)), int(math.Round(y))
}

// PlanForScreen picks the plan whose monitor contains the given virtual-screen
// point, or the primary plan when none does.
func PlanForScreen(plans []Plan, primary int, x, y int) (Plan, bool) {
	for _, p := range plans {
		if p.Bounds.Contains(x, y) {
			return p, true
		}
	}
	if primary >= 0 && primary < len(plans) {
		return plans[primary], false
	}
	if len(plans) > 0 {
		return plans[0], false
	}
	return Plan{}, false
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
