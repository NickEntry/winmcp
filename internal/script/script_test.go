package script

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder is an Actions that writes down what it was asked to do, so a test asserts on
// the sequence rather than on a side effect nobody can see.
type recorder struct {
	mu    sync.Mutex
	calls []string
	// failAt makes the step with this index fail.
	failAt int
	// guardErr, when set, is returned by Guard from the given step onward.
	guardFrom int
	guardErr  error
	released  int
}

func newRecorder() *recorder { return &recorder{failAt: -1, guardFrom: -1} }

// f is a coordinate helper: steps take pointers so "absent" is distinguishable from 0.
func f(v float64) *float64 { return &v }

func pt(x, y float64) (*float64, *float64) { return f(x), f(y) }

func (r *recorder) record(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, s)
}

func (r *recorder) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *recorder) Guard(step int, op string) error {
	if r.guardErr != nil && step >= r.guardFrom {
		return r.guardErr
	}
	return nil
}
func (r *recorder) Move(_ context.Context, x, y float64) error {
	r.record("move")
	return nil
}
func (r *recorder) Click(_ context.Context, x, y float64, b string, n int) error {
	r.record("click")
	return nil
}
func (r *recorder) Drag(_ context.Context, a, b, c, d float64, btn string) error {
	r.record("drag")
	return nil
}
func (r *recorder) Scroll(_ context.Context, x, y float64, d int) error {
	r.record("scroll")
	return nil
}
func (r *recorder) Type(_ context.Context, s string) error { r.record("type"); return nil }
func (r *recorder) Key(_ context.Context, k string) error {
	r.record("key:" + k)
	return nil
}
func (r *recorder) KeyDown(_ context.Context, k string) error {
	r.record("down:" + k)
	return nil
}
func (r *recorder) KeyUp(_ context.Context, k string) error { r.record("up:" + k); return nil }
func (r *recorder) ReleaseHeld() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released++
	return nil
}

func TestValidateAcceptsAReasonableScript(t *testing.T) {
	x1, y1 := pt(100, 200)
	sx, sy := pt(1, 2)
	tx, ty := pt(3, 4)
	steps := []Step{
		{Op: "move", X: x1, Y: y1},
		{Op: "click", X: x1, Y: y1, Button: "left", Clicks: 2},
		{Op: "key_down", Key: "w"},
		{Op: "wait", Ms: 500},
		{Op: "key_up", Key: "w"},
		{Op: "type", Text: "hello"},
		{Op: "key", Key: "tab", Times: 3},
		{Op: "scroll", X: sx, Y: sy, Delta: -3},
		{Op: "drag", X: sx, Y: sy, ToX: tx, ToY: ty},
	}
	if err := Validate(steps); err != nil {
		t.Fatalf("valid script rejected: %v", err)
	}
}

// A bad step must be caught before anything moves: a script that fails at step 9 has
// already clicked seven times, and the caller cannot tell which parts were intended.
func TestValidateRejectsBeforeRunning(t *testing.T) {
	cases := []struct {
		name string
		step Step
		want string
	}{
		{"no steps", Step{}, ""},
		{"empty op", Step{Op: ""}, "op is empty"},
		{"unknown op", Step{Op: "teleport"}, "unknown op"},
		{"move without coords", Step{Op: "move"}, "needs x and y"},
		{"bad button", Step{Op: "click", X: f(1), Y: f(1), Button: "elbow"}, "unknown button"},
		{"too many clicks", Step{Op: "click", X: f(1), Y: f(1), Clicks: 9}, "outside 1..3"},
		{"drag without target", Step{Op: "drag", X: f(1), Y: f(1)}, "to_x/to_y"},
		{"zero delta", Step{Op: "scroll", X: f(1), Y: f(1)}, "outside ±1..±100"},
		{"type without text", Step{Op: "type"}, "needs text"},
		{"key without key", Step{Op: "key"}, "needs a key"},
		{"huge wait", Step{Op: "wait", Ms: MaxWaitMs + 1}, "exceeds"},
		{"zero wait", Step{Op: "wait"}, "positive ms"},
	}
	for _, c := range cases {
		err := Validate([]Step{c.step})
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if c.want != "" && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not mention %q", c.name, err, c.want)
		}
	}
}

func TestValidateReportsStepNumber(t *testing.T) {
	err := Validate([]Step{{Op: "move", X: f(1), Y: f(1)}, {Op: "nope"}})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error is %T, want *ValidationError", err)
	}
	if ve.Index != 1 {
		t.Errorf("index = %d, want 1 (the second step)", ve.Index)
	}
	if !strings.Contains(err.Error(), "step 2") {
		t.Errorf("message %q is not 1-based", err.Error())
	}
}

func TestValidateBoundsStepCount(t *testing.T) {
	steps := make([]Step, MaxSteps+1)
	for i := range steps {
		steps[i] = Step{Op: "wait", Ms: 1}
	}
	if err := Validate(steps); err == nil {
		t.Error("an oversized script was accepted")
	}
}

func TestRunExecutesInOrder(t *testing.T) {
	rec := newRecorder()
	x1, y1 := pt(1, 1)
	steps := []Step{
		{Op: "move", X: x1, Y: y1},
		{Op: "click", X: x1, Y: y1},
		{Op: "key_down", Key: "w"},
		{Op: "wait", Ms: 1},
		{Op: "key_up", Key: "w"},
	}
	res := Run(context.Background(), steps, rec, nil)
	if res.Err != nil {
		t.Fatalf("run failed: %v", res.Err)
	}
	want := []string{"move", "click", "down:w", "up:w"}
	got := rec.Calls()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if res.StepsRun != 5 || res.Total != 5 {
		t.Errorf("result = %+v", res)
	}
}

// The stop has to bite in the middle of a script, not only before it.
func TestRunStopsMidScript(t *testing.T) {
	rec := newRecorder()
	rec.guardFrom = 2
	rec.guardErr = errors.New("emergency stop is engaged")

	steps := []Step{
		{Op: "move", X: f(1), Y: f(1)},
		{Op: "move", X: f(2), Y: f(2)},
		{Op: "move", X: f(3), Y: f(3)},
		{Op: "move", X: f(4), Y: f(4)},
	}
	res := Run(context.Background(), steps, rec, nil)
	if res.Err == nil {
		t.Fatal("the script ran to the end while the stop was engaged")
	}
	if !res.Aborted {
		t.Error("result is not marked aborted")
	}
	if res.StepsRun != 2 {
		t.Errorf("ran %d steps, want 2", res.StepsRun)
	}
	if rec.released == 0 {
		t.Error("held keys were not released on abort")
	}
}

// Repeated key presses re-check the guard between repetitions: fifty tabs is fifty
// chances for the person to change their mind.
func TestRunChecksGuardBetweenRepeats(t *testing.T) {
	rec := newRecorder()
	rec.guardFrom = 0
	rec.guardErr = errors.New("stopped")

	res := Run(context.Background(), []Step{{Op: "key", Key: "tab", Times: 10}}, rec, nil)
	if res.Err == nil {
		t.Fatal("repeats ignored the guard")
	}
	if n := len(rec.Calls()); n != 0 {
		t.Errorf("%d key presses went out before the guard stopped them", n)
	}
}

func TestRunStopsOnStepError(t *testing.T) {
	rec := &failingActions{recorder: newRecorder(), failOn: "click"}
	steps := []Step{
		{Op: "move", X: f(1), Y: f(1)},
		{Op: "click", X: f(1), Y: f(1)},
		{Op: "move", X: f(2), Y: f(2)},
	}
	res := Run(context.Background(), steps, rec, nil)
	if res.Err == nil {
		t.Fatal("a failing step did not stop the script")
	}
	if !strings.Contains(res.Err.Error(), "step 2") {
		t.Errorf("error %q does not name the step", res.Err)
	}
	if rec.released == 0 {
		t.Error("held keys were not released after a failure")
	}
}

type failingActions struct {
	*recorder
	failOn string
}

func (f *failingActions) Click(ctx context.Context, x, y float64, b string, n int) error {
	return errors.New("input blocked")
}

// A cancelled context must end the script promptly, including in the middle of a wait.
func TestRunHonoursContext(t *testing.T) {
	rec := newRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	res := Run(ctx, []Step{{Op: "wait", Ms: 5000}, {Op: "move", X: f(1), Y: f(1)}}, rec, nil)
	if res.Err == nil {
		t.Fatal("a cancelled context did not stop the script")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %s to honour the cancel", elapsed)
	}
}

// onStep is how progress becomes visible while the script is still running.
func TestRunReportsProgress(t *testing.T) {
	rec := newRecorder()
	var reached []int
	var mu sync.Mutex
	Run(context.Background(), []Step{
		{Op: "move", X: f(1), Y: f(1)},
		{Op: "move", X: f(2), Y: f(2)},
		{Op: "move", X: f(3), Y: f(3)},
	}, rec, func(i int) {
		mu.Lock()
		reached = append(reached, i)
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	if len(reached) != 3 || reached[2] != 2 {
		t.Errorf("progress = %v", reached)
	}
}

func TestDescribeNeverLeaksTypedText(t *testing.T) {
	desc := Describe(Step{Op: "type", Text: "my-password"})
	if strings.Contains(desc, "password") {
		t.Errorf("describe leaked the text: %q", desc)
	}
	if !strings.Contains(desc, "11") {
		t.Errorf("describe does not report the length: %q", desc)
	}
}

func TestDescribeCoversEveryOp(t *testing.T) {
	for _, s := range []Step{
		{Op: OpMove}, {Op: OpClick}, {Op: OpDrag}, {Op: OpScroll},
		{Op: OpType}, {Op: OpKey, Key: "tab"}, {Op: OpKeyDown, Key: "alt"},
		{Op: OpKeyUp, Key: "alt"}, {Op: OpWait, Ms: 10},
	} {
		if got := Describe(s); strings.TrimSpace(got) == "" || got == s.Op {
			t.Errorf("Describe(%s) = %q, which says nothing about the step", s.Op, got)
		}
	}
}
