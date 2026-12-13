package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Direction names for mouse_move_relative.
//
// The sign of a delta is easy to get backwards, and "turn the view left" is what a
// caller is actually thinking. Naming the eight directions removes one class of silent
// mistake — a view that swings the wrong way looks like a broken tool, not a typo.
var directions = map[string][2]int{
	"right":      {1, 0},
	"left":       {-1, 0},
	"down":       {0, 1},
	"up":         {0, -1},
	"down-right": {1, 1},
	"down-left":  {-1, 1},
	"up-right":   {1, -1},
	"up-left":    {-1, -1},
}

// Bounds on a relative move.
const (
	// maxRelativeDelta keeps a typo from spinning the view for a second.
	maxRelativeDelta = 4000
	// maxRelativeDuration bounds how long one call can hold the pointer. Past a few
	// seconds this stops being a gesture and becomes something to script.
	maxRelativeDuration = 3000
	// frameStep is the pacing used when a duration is given: one event per 60 Hz frame,
	// which is what a game samples at.
	frameStep = 16 * time.Millisecond
)

// MouseMoveRelativeIn are the parameters of mouse_move_relative.
type MouseMoveRelativeIn struct {
	CaptureFrames
	DX *int `json:"dx,omitempty" jsonschema:"horizontal delta in pixels, positive is right. Cannot be combined with direction"`
	DY *int `json:"dy,omitempty" jsonschema:"vertical delta in pixels, positive is down. Cannot be combined with direction"`

	// Direction is the readable form: give a compass direction plus a distance.
	Direction string `json:"direction,omitempty" jsonschema:"readable alternative to dx/dy: right, left, up, down, up-left, up-right, down-left, down-right. Combine with distance"`
	Distance  int    `json:"distance,omitempty" jsonschema:"how far to move along direction, in pixels"`

	Steps int `json:"steps,omitempty" jsonschema:"split the movement into this many events; default 1. Ignored when duration_ms is given, which paces the steps itself"`

	// DurationMs is the speed knob: spread the whole movement over this time.
	DurationMs int `json:"duration_ms,omitempty" jsonschema:"spread the movement over this many milliseconds instead of doing it in one instant. 200-600 gives a smooth pan; a game reads it as a continuous turn rather than a jump. The emergency stop interrupts it mid-way"`

	// Calibration turns pixels into something a person can reason about.
	//
	// It is optional because it has to be measured per machine and per game: mouse
	// sensitivity, DPI and the game's own sensitivity setting all multiply together.
	PixelsPerDegree *float64 `json:"pixels_per_degree,omitempty" jsonschema:"optional: how many pixels equal one degree of view rotation on this machine and game. Supply it to use degrees instead of pixels. Measure it once with a known 90 degree turn"`
}

// MouseMoveRelativeOut reports what was sent.
type MouseMoveRelativeOut struct {
	DX         int     `json:"dx"`
	DY         int     `json:"dy"`
	Steps      int     `json:"steps"`
	DurationMs int     `json:"duration_ms,omitempty"`
	Degrees    float64 `json:"degrees,omitempty"`
}

// resolveRelative turns the arguments into a single (dx, dy).
//
// Exactly one form is accepted. Mixing "dx/dy" with "direction/distance" would leave the
// reader guessing which one won, and a tool whose result depends on that guess is worse
// than one that refuses.
func resolveRelative(in MouseMoveRelativeIn) (int, int, error) {
	hasDelta := in.DX != nil || in.DY != nil
	hasDirection := strings.TrimSpace(in.Direction) != ""

	switch {
	case hasDelta && hasDirection:
		return 0, 0, fmt.Errorf("give either dx/dy or direction+distance, not both: which one should win is not something this tool will guess")
	case hasDirection:
		dir, ok := directions[strings.ToLower(strings.TrimSpace(in.Direction))]
		if !ok {
			names := make([]string, 0, len(directions))
			for k := range directions {
				names = append(names, k)
			}
			// Sorted so the message is stable.
			for i := 1; i < len(names); i++ {
				for j := i; j > 0 && names[j] < names[j-1]; j-- {
					names[j], names[j-1] = names[j-1], names[j]
				}
			}
			return 0, 0, fmt.Errorf("unknown direction %q; use one of %s", in.Direction, strings.Join(names, ", "))
		}
		d := in.Distance
		if d == 0 {
			return 0, 0, fmt.Errorf("direction %q needs a distance in pixels; a direction with no distance moves nothing", in.Direction)
		}
		if d < 0 {
			return 0, 0, fmt.Errorf("distance=%d is negative; use the opposite direction instead", d)
		}
		return dir[0] * d, dir[1] * d, nil
	case hasDelta:
		dx, dy := 0, 0
		if in.DX != nil {
			dx = *in.DX
		}
		if in.DY != nil {
			dy = *in.DY
		}
		return dx, dy, nil
	}
	return 0, 0, fmt.Errorf("nothing to move: give dx and dy, or direction and distance")
}

// MouseMoveRelative moves the pointer by a delta.
//
// This is the motion a 3D game understands. Such a game has taken the pointer — it hides
// the cursor and reads relative movement as "turn the camera" — so an absolute move
// either does nothing it can see or drags the view somewhere it did not ask for.
//
// Two knobs make it usable against a real camera:
//
//   - duration_ms paces the movement instead of dumping it in one instant. A game
//     samples raw input once per frame, so a 400 pixel jump in a single event is either
//     seen as one enormous flick or partly lost; spread over 400 ms it is a turn.
//   - pixels_per_degree converts the pixels into degrees, because "turn 45 degrees" is
//     the sentence a person says, and the number of pixels that means is a property of
//     their mouse, their DPI and the game's sensitivity setting.
func (s *Server) MouseMoveRelative(ctx context.Context, _ *mcp.CallToolRequest, in MouseMoveRelativeIn) (*mcp.CallToolResult, MouseMoveRelativeOut, error) {
	if err := s.writeGuard("mouse_move_relative"); err != nil {
		return nil, MouseMoveRelativeOut{}, err
	}
	dx, dy, err := resolveRelative(in)
	if err != nil {
		return nil, MouseMoveRelativeOut{}, err
	}
	if dx == 0 && dy == 0 {
		return nil, MouseMoveRelativeOut{}, fmt.Errorf("this would move nothing; give the direction you want")
	}
	if abs(dx) > maxRelativeDelta || abs(dy) > maxRelativeDelta {
		return nil, MouseMoveRelativeOut{}, fmt.Errorf("dx=%d dy=%d is beyond ±%d; that is a view spin, not a nudge", dx, dy, maxRelativeDelta)
	}
	if in.DurationMs < 0 || in.DurationMs > maxRelativeDuration {
		return nil, MouseMoveRelativeOut{}, fmt.Errorf("duration_ms=%d is outside 0..%d; a longer move should be several calls", in.DurationMs, maxRelativeDuration)
	}

	out := MouseMoveRelativeOut{DX: dx, DY: dy, DurationMs: in.DurationMs}
	if in.PixelsPerDegree != nil && *in.PixelsPerDegree > 0 {
		out.Degrees = float64(abs(dx)) / *in.PixelsPerDegree
	}

	if in.DurationMs == 0 {
		// One instant: keep it to a single call so the OS sees one gesture.
		steps := in.Steps
		if steps <= 0 {
			steps = 1
		}
		if err := s.Desktop.MoveRelative(ctx, dx, dy, steps); err != nil {
			return nil, MouseMoveRelativeOut{}, err
		}
		out.Steps = steps
		s.Logf("mouse_move_relative dx=%d dy=%d steps=%d", dx, dy, steps)
		return nil, out, nil
	}

	// Paced: one event per frame, with the stop checked between them. A two-second turn
	// that cannot be interrupted is a two-second turn the person cannot stop.
	steps := in.DurationMs / int(frameStep/time.Millisecond)
	if steps < 1 {
		steps = 1
	}
	if steps > 240 {
		steps = 240
	}
	out.Steps = steps
	perStep := time.Duration(in.DurationMs) * time.Millisecond / time.Duration(steps)

	sentX, sentY := 0, 0
	for i := 1; i <= steps; i++ {
		if err := s.writeGuard("mouse_move_relative"); err != nil {
			return nil, MouseMoveRelativeOut{}, fmt.Errorf("stopped after %d of %d steps: %w", i-1, steps, err)
		}
		tx := dx * i / steps
		ty := dy * i / steps
		if err := s.Desktop.MoveRelative(ctx, tx-sentX, ty-sentY, 1); err != nil {
			return nil, MouseMoveRelativeOut{}, err
		}
		sentX, sentY = tx, ty
		if i < steps {
			select {
			case <-time.After(perStep):
			case <-ctx.Done():
				return nil, MouseMoveRelativeOut{}, ctx.Err()
			}
		}
	}
	s.Logf("mouse_move_relative dx=%d dy=%d steps=%d over %dms", dx, dy, steps, in.DurationMs)
	return nil, out, nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
