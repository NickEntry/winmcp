// Package script runs an ordered list of input actions.
//
// It exists because the alternative — asking the model to make twenty tool calls to do
// one thing — is slow, and a dropped call in the middle leaves the machine somewhere in
// between: a key still down, a drag never released. A script is one call, one job, one
// place to look when it fails.
//
// Two rules shape the design:
//
//  1. Every step re-checks the emergency stop before it runs. A script is a long-lived
//     write, so the stop has to be able to bite in the middle of it, not only before.
//  2. Aborting releases whatever the script was holding down. A script that dies with
//     W still pressed has not stopped, it has changed the machine's state and walked
//     away from it.
package script

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Step is one action.
//
// Coordinates are in the space named by the script's CoordSpace, which defaults to
// screen pixels: a script is written to be repeatable, and screen pixels are the only
// space that does not change when somebody takes a screenshot at a different scale.
type Step struct {
	Op string `json:"op"`

	// x, y for move / click / drag / scroll.
	//
	// Pointers, because (0,0) is a perfectly good coordinate and "the field was left
	// out" is not the same thing. With plain floats a step that forgot its coordinates
	// would silently move the pointer to the top-left corner — a plausible-looking
	// action the caller never asked for.
	X   *float64 `json:"x,omitempty"`
	Y   *float64 `json:"y,omitempty"`
	ToX *float64 `json:"to_x,omitempty"`
	ToY *float64 `json:"to_y,omitempty"`

	Button string `json:"button,omitempty"`
	Clicks int    `json:"clicks,omitempty"`
	Delta  int    `json:"delta,omitempty"`

	Text string `json:"text,omitempty"`
	Key  string `json:"key,omitempty"`
	// Times repeats a key press within one step, e.g. tab three times.
	Times int `json:"times,omitempty"`
	Ms    int `json:"ms,omitempty"`
}

// The operations a script may use.
const (
	OpMove    = "move"
	OpClick   = "click"
	OpDrag    = "drag"
	OpScroll  = "scroll"
	OpType    = "type"
	OpKey     = "key"
	OpKeyDown = "key_down"
	OpKeyUp   = "key_up"
	OpWait    = "wait"
)

// MaxSteps bounds a script. A long script is either a mistake or should be several
// calls, and an unbounded one can hold the single-script slot forever.
const MaxSteps = 200

// MaxWaitMs bounds a single wait so one step cannot silently hang a job.
const MaxWaitMs = 30000

// ValidationError names the step that is wrong.
type ValidationError struct {
	Index int
	Why   string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("step %d: %s", e.Index+1, e.Why)
}

// Validate checks the whole script before any of it runs.
//
// It is a separate pass on purpose: a script that fails at step 9 has already moved the
// pointer seven times, and the caller is left guessing which part was intended.
func Validate(steps []Step) error {
	if len(steps) == 0 {
		return fmt.Errorf("the script has no steps")
	}
	if len(steps) > MaxSteps {
		return fmt.Errorf("the script has %d steps; the limit is %d", len(steps), MaxSteps)
	}
	for i, s := range steps {
		op := strings.ToLower(strings.TrimSpace(s.Op))
		if op == "" {
			return &ValidationError{Index: i, Why: "op is empty"}
		}
		switch op {
		case OpMove:
			if !s.hasXY() {
				return &ValidationError{Index: i, Why: "move needs x and y"}
			}
		case OpClick:
			if !s.hasXY() {
				return &ValidationError{Index: i, Why: "click needs x and y"}
			}
			switch s.Button {
			case "", "left", "right", "middle":
			default:
				return &ValidationError{Index: i, Why: fmt.Sprintf("unknown button %q", s.Button)}
			}
			if s.Clicks < 0 || s.Clicks > 3 {
				return &ValidationError{Index: i, Why: fmt.Sprintf("clicks=%d is outside 1..3", s.Clicks)}
			}
		case OpDrag:
			if !s.hasXY() || !s.hasTo() {
				return &ValidationError{Index: i, Why: "drag needs from x/y and to_x/to_y"}
			}
		case OpScroll:
			if !s.hasXY() {
				return &ValidationError{Index: i, Why: "scroll needs x and y"}
			}
			if s.Delta == 0 || s.Delta < -100 || s.Delta > 100 {
				return &ValidationError{Index: i, Why: fmt.Sprintf("delta=%d is outside ±1..±100", s.Delta)}
			}
		case OpType:
			if s.Text == "" {
				return &ValidationError{Index: i, Why: "type needs text"}
			}
		case OpKey, OpKeyDown, OpKeyUp:
			if strings.TrimSpace(s.Key) == "" {
				return &ValidationError{Index: i, Why: op + " needs a key"}
			}
			if s.Times < 0 || s.Times > 50 {
				return &ValidationError{Index: i, Why: fmt.Sprintf("times=%d is outside 1..50", s.Times)}
			}
		case OpWait:
			if s.Ms <= 0 {
				return &ValidationError{Index: i, Why: "wait needs a positive ms"}
			}
			if s.Ms > MaxWaitMs {
				return &ValidationError{Index: i, Why: fmt.Sprintf("wait %dms exceeds the %dms limit", s.Ms, MaxWaitMs)}
			}
		default:
			return &ValidationError{Index: i, Why: fmt.Sprintf("unknown op %q; use one of %s", s.Op,
				strings.Join([]string{OpMove, OpClick, OpDrag, OpScroll, OpType, OpKey, OpKeyDown, OpKeyUp, OpWait}, ", "))}
		}
	}
	return nil
}

func finite(v float64) bool { return v == v && v < 1e9 && v > -1e9 }

// hasXY reports whether both coordinates were supplied and are usable.
func (s Step) hasXY() bool {
	return s.X != nil && s.Y != nil && finite(*s.X) && finite(*s.Y)
}

// hasTo reports whether the drag target was supplied.
func (s Step) hasTo() bool {
	return s.ToX != nil && s.ToY != nil && finite(*s.ToX) && finite(*s.ToY)
}

// xy returns the coordinates, or zero if they are absent. Only call it after Validate.
func (s Step) xy() (float64, float64) {
	if s.X == nil || s.Y == nil {
		return 0, 0
	}
	return *s.X, *s.Y
}

// to returns the drag target, or zero. Only call it after Validate.
func (s Step) to() (float64, float64) {
	if s.ToX == nil || s.ToY == nil {
		return 0, 0
	}
	return *s.ToX, *s.ToY
}

// Actions is what a script can do. The tool layer implements it; keeping it an interface
// means the runner has no idea whether it is driving a real desktop or a fake one.
type Actions interface {
	// Guard is called before every step. It returns a non-nil error when the emergency
	// stop is engaged, and the script stops there.
	Guard(step int, op string) error
	Move(ctx context.Context, x, y float64) error
	Click(ctx context.Context, x, y float64, button string, clicks int) error
	Drag(ctx context.Context, fx, fy, tx, ty float64, button string) error
	Scroll(ctx context.Context, x, y float64, delta int) error
	Type(ctx context.Context, text string) error
	Key(ctx context.Context, chord string) error
	KeyDown(ctx context.Context, chord string) error
	KeyUp(ctx context.Context, chord string) error
	// ReleaseHeld lets go of everything the script left down.
	ReleaseHeld() []string
}

// Result is what a finished script reports.
type Result struct {
	StepsRun int
	Total    int
	Err      error
	// Aborted is true when the job was stopped on purpose rather than failing.
	Aborted bool
}

// Run executes steps against actions until they finish, the context is cancelled, or a
// step fails.
//
// onStep is called after each successful step so the job's progress is visible from
// another call while this one is still running — a script with a two-second wait would
// otherwise look hung.
func Run(ctx context.Context, steps []Step, acts Actions, onStep func(index int)) Result {
	normalised := make([]Step, len(steps))
	for i, s := range steps {
		s.Op = strings.ToLower(strings.TrimSpace(s.Op))
		normalised[i] = s
	}

	for i, s := range normalised {
		// The guard runs before every step, including the first: the stop could have
		// engaged between the call arriving and this goroutine starting.
		if err := acts.Guard(i, s.Op); err != nil {
			acts.ReleaseHeld()
			return Result{StepsRun: i, Total: len(normalised), Err: err, Aborted: true}
		}
		if err := ctx.Err(); err != nil {
			acts.ReleaseHeld()
			return Result{StepsRun: i, Total: len(normalised), Err: err, Aborted: true}
		}

		if err := do(ctx, s, acts); err != nil {
			acts.ReleaseHeld()
			return Result{StepsRun: i, Total: len(normalised), Err: fmt.Errorf("step %d (%s): %w", i+1, s.Op, err)}
		}
		if onStep != nil {
			onStep(i)
		}
	}
	return Result{StepsRun: len(normalised), Total: len(normalised)}
}

// do performs one step.
func do(ctx context.Context, s Step, acts Actions) error {
	switch s.Op {
	case OpMove:
		x, y := s.xy()
		return acts.Move(ctx, x, y)
	case OpClick:
		x, y := s.xy()
		return acts.Click(ctx, x, y, s.Button, s.Clicks)
	case OpDrag:
		x, y := s.xy()
		tx, ty := s.to()
		return acts.Drag(ctx, x, y, tx, ty, s.Button)
	case OpScroll:
		x, y := s.xy()
		return acts.Scroll(ctx, x, y, s.Delta)
	case OpType:
		return acts.Type(ctx, s.Text)
	case OpKey:
		times := s.Times
		if times <= 0 {
			times = 1
		}
		for n := 0; n < times; n++ {
			// A stop mid-repeat must bite: fifty tabs is fifty chances for the person
			// to change their mind.
			if err := acts.Guard(-1, s.Op); err != nil {
				return err
			}
			if err := acts.Key(ctx, s.Key); err != nil {
				return err
			}
		}
		return nil
	case OpKeyDown:
		return acts.KeyDown(ctx, s.Key)
	case OpKeyUp:
		return acts.KeyUp(ctx, s.Key)
	case OpWait:
		return wait(ctx, time.Duration(s.Ms)*time.Millisecond)
	}
	return fmt.Errorf("unknown op %q", s.Op)
}

// wait sleeps unless the context ends first.
func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Describe renders a step in one line, for a log or a status reply.
func Describe(s Step) string {
	switch s.Op {
	case OpMove:
		x, y := s.xy()
		return fmt.Sprintf("move(%.0f,%.0f)", x, y)
	case OpClick:
		b := s.Button
		if b == "" {
			b = "left"
		}
		n := s.Clicks
		if n <= 0 {
			n = 1
		}
		x, y := s.xy()
		return fmt.Sprintf("click(%.0f,%.0f,%s×%d)", x, y, b, n)
	case OpDrag:
		x, y := s.xy()
		tx, ty := s.to()
		return fmt.Sprintf("drag(%.0f,%.0f→%.0f,%.0f)", x, y, tx, ty)
	case OpScroll:
		x, y := s.xy()
		return fmt.Sprintf("scroll(%.0f,%.0f,%+d)", x, y, s.Delta)
	case OpType:
		// Never the text itself: the log must not carry what was typed.
		return fmt.Sprintf("type(%d chars)", len([]rune(s.Text)))
	case OpKey:
		t := s.Times
		if t <= 0 {
			t = 1
		}
		if t == 1 {
			return "key(" + s.Key + ")"
		}
		return fmt.Sprintf("key(%s)×%d", s.Key, t)
	case OpKeyDown:
		return "key_down(" + s.Key + ")"
	case OpKeyUp:
		return "key_up(" + s.Key + ")"
	case OpWait:
		return fmt.Sprintf("wait(%dms)", s.Ms)
	}
	return s.Op
}
