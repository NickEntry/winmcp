package tools

import (
	"context"
	"fmt"
	"math/rand"
	"time"

	"winmcp/internal/humanize"
)

// moveOptions shapes how the pointer travels.
type moveOptions struct {
	// Jitter is the sideways tremor in pixels.
	Jitter float64
	// DurationMs paces the travel; zero means one instant move.
	DurationMs int
	// Steps overrides the point count; zero derives it from DurationMs.
	Steps int
}

// Bounds.
const (
	// maxMoveDuration bounds one call. Past a few seconds this is not a gesture, it is
	// something that should be a script.
	maxMoveDuration = 3000
	// maxJitter bounds the tremor. Beyond this the pointer is shaking, not moving.
	maxJitter = 40
	// landingTolerance is the promise made in the tool description.
	landingTolerance = 3
)

// movePointer travels to a screen position and reports how far off it landed.
//
// The route is cosmetic; the destination is not. Three things enforce that:
//
//  1. The generated path starts at the current position and ends exactly at the target.
//  2. A final ordinary move is sent afterwards, unconditionally, so no arithmetic in the
//     path generator can leave the pointer a pixel short.
//  3. The result is read back and returned. If the OS put it further than
//     [landingTolerance] away, the caller is told, rather than left to discover it by
//     clicking the wrong thing.
func (s *Server) movePointer(ctx context.Context, tx, ty int, o moveOptions) (int, error) {
	if o.Jitter < 0 {
		return 0, fmt.Errorf("jitter=%.1f is negative; the tremor has no direction", o.Jitter)
	}
	if o.Jitter > maxJitter {
		return 0, fmt.Errorf("jitter=%.1f is beyond the %d pixel limit; that shakes the pointer rather than moving it", o.Jitter, maxJitter)
	}
	if o.DurationMs < 0 || o.DurationMs > maxMoveDuration {
		return 0, fmt.Errorf("duration_ms=%d is outside 0..%d; a longer move should be several calls", o.DurationMs, maxMoveDuration)
	}

	// The plain case: one move, and the OS lands where it was told.
	if o.DurationMs == 0 && o.Jitter == 0 {
		if err := s.Desktop.MoveTo(ctx, tx, ty); err != nil {
			return 0, err
		}
		return s.landingError(ctx, tx, ty), nil
	}

	from := humanize.Point{X: tx, Y: ty}
	if c, err := s.Desktop.Cursor(ctx); err == nil {
		from = humanize.Point{X: c.X, Y: c.Y}
	}
	steps := o.Steps
	if steps <= 0 {
		// One point per 60 Hz frame across the requested duration.
		steps = o.DurationMs / 16
	}
	if steps < 2 {
		steps = humanize.SuggestedSteps
	}
	if steps > 240 {
		steps = 240
	}

	path := humanize.Path(from, humanize.Point{X: tx, Y: ty}, humanize.Options{
		Steps:  steps,
		Jitter: o.Jitter,
		RNG:    rand.New(rand.NewSource(time.Now().UnixNano())),
	})

	var perStep time.Duration
	if o.DurationMs > 0 && len(path) > 1 {
		perStep = time.Duration(o.DurationMs) * time.Millisecond / time.Duration(len(path)-1)
	}

	// index 0 is where the pointer already is; sending a move to it would be a no-op.
	for i := 1; i < len(path); i++ {
		// The stop has to bite mid-gesture: a 400 ms sweep that cannot be interrupted is
		// 400 ms in which the person's stop does nothing.
		if err := s.writeGuard("mouse_move"); err != nil {
			return s.landingError(ctx, tx, ty), fmt.Errorf("stopped after %d of %d points: %w", i, len(path), err)
		}
		p := path[i]
		if err := s.Desktop.MoveTo(ctx, p.X, p.Y); err != nil {
			return 0, err
		}
		if perStep > 0 && i < len(path)-1 {
			select {
			case <-time.After(perStep):
			case <-ctx.Done():
				return s.landingError(ctx, tx, ty), ctx.Err()
			}
		}
	}

	// Unconditional final correction, in the same call, after the last paced sleep.
	if err := s.Desktop.MoveTo(ctx, tx, ty); err != nil {
		return 0, err
	}
	return s.landingError(ctx, tx, ty), nil
}

// landingError reads the pointer back and reports the distance from the target.
func (s *Server) landingError(ctx context.Context, tx, ty int) int {
	c, err := s.Desktop.Cursor(ctx)
	if err != nil {
		return -1 // unknown, not zero: zero would be a lie
	}
	return humanize.Distance(humanize.Point{X: c.X, Y: c.Y}, humanize.Point{X: tx, Y: ty})
}
