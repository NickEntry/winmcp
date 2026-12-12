package tools

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/keyspec"
	"winmcp/internal/platform"
	"winmcp/internal/script"
)

// historyDepth is how many finished jobs stay queryable.
const historyDepth = 8

// job is one running script.
type job struct {
	ID      string
	Name    string
	Steps   []script.Step
	Started time.Time

	mu      sync.Mutex
	current int
	log     []string
	result  *script.Result
	// finished is set when the job reaches a terminal state, and only then. It is
	// what makes elapsed_ms a measurement instead of a moving number: computing
	// time.Since(Started) on every snapshot kept growing after the job was done,
	// so a finished 8-second script reported 8.9s, then 22s when asked again
	// later. A caller comparing elapsed_ms across two polls saw time passing and
	// concluded the script was still doing something.
	finished time.Time
	cancel   context.CancelFunc
	done     chan struct{}
}

// Status is a snapshot of a job.
type Status struct {
	ID        string   `json:"id"`
	Name      string   `json:"name,omitempty"`
	State     string   `json:"state"`
	Step      int      `json:"step"`
	Total     int      `json:"total"`
	CurrentOp string   `json:"current_op,omitempty"`
	ElapsedMs int      `json:"elapsed_ms"`
	Log       []string `json:"log,omitempty"`
	Error     string   `json:"error,omitempty"`
}

func (j *job) snapshot() Status {
	j.mu.Lock()
	defer j.mu.Unlock()
	// A finished job reports the time it took, not the time since it started.
	// Both fields are read under the same lock that the runner takes when it
	// stamps finished, so a snapshot cannot see result set and finished unset.
	end := j.finished
	if end.IsZero() {
		end = time.Now()
	}
	st := Status{
		ID:        j.ID,
		Name:      j.Name,
		Step:      j.current,
		Total:     len(j.Steps),
		ElapsedMs: int(end.Sub(j.Started).Milliseconds()),
		Log:       append([]string(nil), j.log...),
	}
	if j.current > 0 && j.current <= len(j.Steps) {
		st.CurrentOp = script.Describe(j.Steps[j.current-1])
	}
	switch {
	case j.result == nil:
		st.State = "running"
	case j.result.Aborted:
		st.State = "aborted"
	case j.result.Err != nil:
		st.State = "failed"
	default:
		st.State = "done"
	}
	if j.result != nil && j.result.Err != nil {
		st.Error = j.result.Err.Error()
	}
	return st
}

// ScriptRunIn is one script.
type ScriptRunIn struct {
	// Name is for the log and the status reply.
	Name  string        `json:"name,omitempty" jsonschema:"a label for this script, shown in status and the log"`
	Steps []script.Step `json:"steps" jsonschema:"the ordered actions; every step is checked against the emergency stop before it runs"`
}

// ScriptRunOut is returned immediately; the script keeps running in the background.
type ScriptRunOut struct {
	ID    string `json:"id"`
	Total int    `json:"total"`
	State string `json:"state"`
	Hint  string `json:"hint,omitempty"`
}

// ScriptRun starts a script.
//
// It returns immediately instead of waiting: a script with a two-second key hold would
// otherwise block the call for two seconds and tell the caller nothing until it was
// over. Poll script_status for progress, script_abort to stop it.
func (s *Server) ScriptRun(ctx context.Context, _ *mcp.CallToolRequest, in ScriptRunIn) (*mcp.CallToolResult, ScriptRunOut, error) {
	if err := s.writeGuard("script_run"); err != nil {
		return nil, ScriptRunOut{}, err
	}
	if err := script.Validate(in.Steps); err != nil {
		return nil, ScriptRunOut{}, err
	}
	// One script at a time. Two scripts driving one pointer is not concurrency, it is a
	// race with no winner: each would see the other's half-finished state.
	s.scriptMu.Lock()
	if s.script != nil {
		running := s.script.snapshot()
		s.scriptMu.Unlock()
		return nil, ScriptRunOut{}, fmt.Errorf(
			"script %s is still running (step %d of %d). Wait for it, or call script_abort first",
			running.ID, running.Step, running.Total)
	}
	jobCtx, cancel := context.WithCancel(context.Background())
	j := &job{
		ID:      newJobID(),
		Name:    in.Name,
		Steps:   in.Steps,
		Started: time.Now(),
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	s.script = j
	s.scriptMu.Unlock()

	go s.runScript(jobCtx, j)

	s.Logf("script %s started (%d steps)", j.ID, len(in.Steps))
	return nil, ScriptRunOut{
		ID:    j.ID,
		Total: len(in.Steps),
		State: "running",
		Hint:  "poll script_status; script_abort stops it and releases any held keys",
	}, nil
}

// runScript executes a job and records how it ended.
func (s *Server) runScript(ctx context.Context, j *job) {
	defer close(j.done)
	defer j.cancel()

	acts := &scriptActions{srv: s, ctxSpace: "screen"}
	res := script.Run(ctx, j.Steps, acts, func(i int) {
		j.mu.Lock()
		j.current = i + 1
		j.log = append(j.log, script.Describe(j.Steps[i]))
		// Keep the log bounded: a 200-step script should not grow an unbounded reply.
		if len(j.log) > 50 {
			j.log = j.log[len(j.log)-50:]
		}
		j.mu.Unlock()
	})

	j.mu.Lock()
	j.result = &res
	// Stamped in the same critical section as result: snapshot() decides "done"
	// from result, so if these two were written separately a reader could see a
	// finished job whose elapsed time was still live.
	j.finished = time.Now()
	if res.Err != nil {
		j.log = append(j.log, "stopped: "+res.Err.Error())
	}
	j.mu.Unlock()

	s.Logf("script %s finished: ran %d of %d steps, err=%v", j.ID, res.StepsRun, res.Total, res.Err)

	// Free the slot so the next script can start, but keep the finished job around so
	// its result can still be read afterwards — "how did it end" is asked after it ends,
	// often after a later one has already run.
	s.scriptMu.Lock()
	if s.script == j {
		s.script = nil
	}
	s.history = append(s.history, j)
	if len(s.history) > historyDepth {
		s.history = s.history[len(s.history)-historyDepth:]
	}
	s.scriptMu.Unlock()
}

// ScriptStatusIn selects a job; empty means the current or last one.
type ScriptStatusIn struct {
	ID string `json:"id,omitempty" jsonschema:"the job id from script_run; omit for the most recent job"`
}

// ScriptStatus reports what a script is doing or how it ended.
func (s *Server) ScriptStatus(_ context.Context, _ *mcp.CallToolRequest, in ScriptStatusIn) (*mcp.CallToolResult, Status, error) {
	s.scriptMu.Lock()
	running := s.script
	var pick *job
	if in.ID == "" {
		// Most recent: the running one, else the newest finished one.
		if running != nil {
			pick = running
		} else if n := len(s.history); n > 0 {
			pick = s.history[n-1]
		}
	} else {
		if running != nil && running.ID == in.ID {
			pick = running
		} else {
			for i := len(s.history) - 1; i >= 0; i-- {
				if s.history[i].ID == in.ID {
					pick = s.history[i]
					break
				}
			}
		}
	}
	known := make([]string, 0, len(s.history)+1)
	if running != nil {
		known = append(known, running.ID)
	}
	for _, h := range s.history {
		known = append(known, h.ID)
	}
	s.scriptMu.Unlock()

	if pick == nil {
		if in.ID != "" {
			return nil, Status{}, fmt.Errorf("no script with id %q; still known: %v", in.ID, known)
		}
		return nil, Status{}, fmt.Errorf("no script has run yet")
	}
	return nil, pick.snapshot(), nil
}

// ScriptAbortIn selects a job.
type ScriptAbortIn struct {
	ID string `json:"id,omitempty" jsonschema:"the job to stop; omit for the running one"`
}

// ScriptAbortOut reports what happened.
type ScriptAbortOut struct {
	ID       string   `json:"id"`
	Stopped  bool     `json:"stopped"`
	Released []string `json:"released_keys,omitempty"`
	State    string   `json:"state"`
}

// ScriptAbort stops a running script.
//
// It is allowed while the emergency stop is engaged: aborting is the safe direction,
// and a person who has just hit stop should not find that they also have to wait for a
// script to finish.
func (s *Server) ScriptAbort(_ context.Context, _ *mcp.CallToolRequest, in ScriptAbortIn) (*mcp.CallToolResult, ScriptAbortOut, error) {
	s.scriptMu.Lock()
	j := s.script
	s.scriptMu.Unlock()
	if j == nil {
		return nil, ScriptAbortOut{ID: in.ID, Stopped: false, State: "none"}, fmt.Errorf("no script is running")
	}
	if in.ID != "" && j.ID != in.ID {
		return nil, ScriptAbortOut{ID: in.ID, Stopped: false, State: "running-other"},
			fmt.Errorf("script %s is running, not %s", j.ID, in.ID)
	}
	j.cancel()
	select {
	case <-j.done:
	case <-time.After(3 * time.Second):
		// The context is cancelled; the step in flight will return. Report rather than
		// hang: a stuck reply is worse than an honest "asked it to stop".
		return nil, ScriptAbortOut{ID: j.ID, Stopped: false, State: "stopping"},
			fmt.Errorf("asked script %s to stop but it has not returned within 3s", j.ID)
	}
	released := s.ReleaseHeldKeys()
	if buttons := s.ReleaseHeldButtons(); len(buttons) > 0 {
		released = append(released, buttons...)
	}
	s.Logf("script %s aborted", j.ID)
	return nil, ScriptAbortOut{ID: j.ID, Stopped: true, Released: released, State: "aborted"}, nil
}

// scriptActions adapts the tool server to the script runner.
type scriptActions struct {
	srv      *Server
	ctxSpace string
}

func (a *scriptActions) Guard(step int, op string) error {
	// -1 means "inside a repeated step", where naming the step would be misleading.
	if step < 0 {
		return a.srv.writeGuard("script:" + op)
	}
	return a.srv.writeGuard(fmt.Sprintf("script step %d (%s)", step+1, op))
}

func (a *scriptActions) Move(ctx context.Context, x, y float64) error {
	sx, sy, _, err := a.srv.resolve(x, y, a.ctxSpace, nil)
	if err != nil {
		return err
	}
	return a.srv.Desktop.MoveTo(ctx, sx, sy)
}

func (a *scriptActions) Click(ctx context.Context, x, y float64, button string, clicks int) error {
	sx, sy, _, err := a.srv.resolve(x, y, a.ctxSpace, nil)
	if err != nil {
		return err
	}
	b := platformButton(button)
	if clicks <= 0 {
		clicks = 1
	}
	return a.srv.Desktop.ClickAt(ctx, sx, sy, b, clicks)
}

func (a *scriptActions) Drag(ctx context.Context, fx, fy, tx, ty float64, button string) error {
	sfx, sfy, _, err := a.srv.resolve(fx, fy, a.ctxSpace, nil)
	if err != nil {
		return err
	}
	stx, sty, _, err := a.srv.resolve(tx, ty, a.ctxSpace, nil)
	if err != nil {
		return err
	}
	return a.srv.Desktop.DragFromTo(ctx, sfx, sfy, stx, sty, platformButton(button), 0)
}

func (a *scriptActions) Scroll(ctx context.Context, x, y float64, delta int) error {
	sx, sy, _, err := a.srv.resolve(x, y, a.ctxSpace, nil)
	if err != nil {
		return err
	}
	return a.srv.Desktop.ScrollAt(ctx, sx, sy, delta)
}

func (a *scriptActions) Type(ctx context.Context, text string) error {
	return a.srv.Desktop.TypeText(ctx, text)
}

func (a *scriptActions) Key(ctx context.Context, chord string) error {
	if err := a.srv.refuseReserved(chord); err != nil {
		return err
	}
	// Canonical spelling, like every other key path: the log, the registry and the
	// backend then agree on one name per key.
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	return a.srv.Desktop.PressKey(ctx, c.Name)
}

// KeyDown and KeyUp go through the same registry the tools use, so a key a script holds
// is released by the stop exactly like one held by key_down.
func (a *scriptActions) KeyDown(ctx context.Context, chord string) error {
	if err := a.srv.refuseReserved(chord); err != nil {
		return err
	}
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	return a.srv.holdKey(ctx, c)
}

func (a *scriptActions) KeyUp(ctx context.Context, chord string) error {
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	return a.srv.releaseKey(ctx, c, a.srv.HeldKeys().Has(c))
}

// platformButton maps a script's button name onto the platform type.
func platformButton(name string) platform.MouseButton {
	switch name {
	case "right":
		return platform.ButtonRight
	case "middle":
		return platform.ButtonMiddle
	}
	return platform.ButtonLeft
}

func (a *scriptActions) ReleaseHeld() []string {
	out := a.srv.ReleaseHeldKeys()
	return append(out, a.srv.ReleaseHeldButtons()...)
}

// newJobID returns a short, sortable id.
func newJobID() string {
	return fmt.Sprintf("s%d", time.Now().UnixNano()%1e9)
}
