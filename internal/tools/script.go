package tools

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/keyspec"
	"winmcp/internal/platform"
	"winmcp/internal/script"
)

// historyDepth is how many finished jobs stay queryable.
const historyDepth = 8

// Settle stops any running script and lets go of everything held down.
//
// Three situations need the same thing, and they had three separate partial
// implementations: the emergency stop released keys and buttons but left a script
// running; shutdown released keys and buttons from a deferred call that os.Exit skips;
// and script_abort cancelled a job but knew nothing about a second one. A machine
// handed back to a person must not be walking, holding a button, or still being driven
// by a job — so this is one function, called from all three.
//
// Order matters. The script is cancelled and awaited first: a script that is still
// running when the keys are released will simply press them again on its next step,
// and the caller would see "released" while the machine kept moving. Only after the
// job has actually returned is it safe to say what is held.
//
// It returns what was released, for the log and for the reply. It never returns an
// error: every caller is on a path where it must finish (a stop, an abort, a process
// going away), and a failure to release one thing must not prevent releasing the rest.
func (s *Server) Settle(reason string) []string {
	var released []string

	// 1. Stop the script, if any, and wait for it to actually return.
	if id, ok := s.cancelRunningScript(); ok {
		s.Logf("%s: cancelled script %s", reason, id)
		released = append(released, "script:"+id)
	}

	// 2. Drop the alt_tab preset's belief. It is not a key, but a stale belief is
	// what made a later open get downgraded to a step with no Tab press.
	s.resetAltTab()

	// 3. Let go of keys and buttons, and say which.
	if keys := s.ReleaseHeldKeys(); len(keys) > 0 {
		released = append(released, keys...)
	}
	if buttons := s.ReleaseHeldButtons(); len(buttons) > 0 {
		released = append(released, buttons...)
	}
	return released
}

// cancelRunningScript cancels the running job and waits for the runner to return.
//
// The wait is bounded. A step blocked in a Win32 call cannot be interrupted from here,
// and hanging a stop or a shutdown behind it would be worse than reporting that it is
// still stopping.
func (s *Server) cancelRunningScript() (string, bool) {
	s.scriptMu.Lock()
	j := s.script
	s.scriptMu.Unlock()
	if j == nil {
		return "", false
	}
	j.cancel()
	select {
	case <-j.done:
	case <-time.After(3 * time.Second):
		s.Logf("script %s did not return within 3s of being cancelled", j.ID)
	}
	return j.ID, true
}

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
	// frames holds the bursts taken for steps that asked for them, keyed by step index.
	frames map[int][]capturedFrame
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
	// Frames counts the bursts taken, per step index, so a reader can tell "no frames
	// were asked for" from "frames were asked for and this step has none yet".
	FrameSteps []int `json:"frame_steps,omitempty"`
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
	for idx := range j.frames {
		st.FrameSteps = append(st.FrameSteps, idx+1)
	}
	sort.Ints(st.FrameSteps)
	return st
}

// ScriptRunIn is one script.
type ScriptRunIn struct {
	CaptureFrames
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

	// A step that asked for frames gets a burst around itself.
	//
	// Per step rather than per script: a burst is expensive and only some steps have
	// anything worth watching. A script that captured around every step would produce
	// dozens of images nobody reads.
	acts.onStep = func(i int) {
		spec := frameRequest{
			Frames:     j.Steps[i].CaptureFrames,
			IntervalMs: j.Steps[i].CaptureIntervalMs,
			MaxEdge:    j.Steps[i].CaptureMaxEdge,
		}
		if spec.zero() {
			return
		}
		if spec.IntervalMs <= 0 {
			spec.IntervalMs = DefaultFrameIntervalMs
		}
		if spec.MaxEdge <= 0 {
			spec.MaxEdge = DefaultFrameEdge
		}
		if spec.Frames > MaxFrames {
			spec.Frames = MaxFrames
		}
		frames := s.captureBurst(ctx, spec)
		j.mu.Lock()
		if j.frames == nil {
			j.frames = map[int][]capturedFrame{}
		}
		j.frames[i] = frames
		j.mu.Unlock()
	}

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

// currentJob finds a job by id, or the most recent one when id is empty.
//
// The caller holds scriptMu; this does not take it again.
func (s *Server) currentJob(id string) *job {
	if id == "" {
		if s.script != nil {
			return s.script
		}
		if n := len(s.history); n > 0 {
			return s.history[n-1]
		}
		return nil
	}
	if s.script != nil && s.script.ID == id {
		return s.script
	}
	for _, j := range s.history {
		if j.ID == id {
			return j
		}
	}
	return nil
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

// ScriptFrames returns the bursts taken for a job, in step order.
//
// It is a separate call from script_status because the images are large: a status poll
// that carried sixteen frames every time would make polling expensive, and polling is
// what a caller does while waiting.
func (s *Server) ScriptFrames(_ context.Context, _ *mcp.CallToolRequest, in ScriptStatusIn) (*mcp.CallToolResult, ScriptFramesOut, error) {
	s.scriptMu.Lock()
	j := s.currentJob(in.ID)
	s.scriptMu.Unlock()
	if j == nil {
		return nil, ScriptFramesOut{}, fmt.Errorf("no script with that id")
	}
	j.mu.Lock()
	frames := make(map[int][]capturedFrame, len(j.frames))
	for k, v := range j.frames {
		frames[k] = v
	}
	j.mu.Unlock()

	out := ScriptFramesOut{ID: j.ID}
	content := make([]mcp.Content, 0, 16)
	indices := make([]int, 0, len(frames))
	for idx := range frames {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	for _, idx := range indices {
		for _, f := range frames[idx] {
			if f.Err != nil {
				continue
			}
			content = append(content, &mcp.ImageContent{MIMEType: "image/png", Data: f.PNG})
			out.Frames++
		}
		out.Steps = append(out.Steps, idx+1)
	}
	if out.Frames == 0 {
		return nil, out, fmt.Errorf("this script took no frames: set capture_frames on a step")
	}
	content = append(content, &mcp.TextContent{Text: fmt.Sprintf(
		"%d 张低清帧，来自第 %v 步。按步骤顺序排列。", out.Frames, out.Steps)})
	return &mcp.CallToolResult{Content: content}, out, nil
}

// ScriptFramesOut describes what was returned.
type ScriptFramesOut struct {
	ID     string `json:"id"`
	Frames int    `json:"frames"`
	Steps  []int  `json:"steps,omitempty"`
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
	// The job has returned, so nothing will press anything again. Settle releases what
	// it left down — and also anything else that was held before the script started,
	// which the old code released only by accident of calling the same helpers.
	released := s.Settle("script abort")
	s.Logf("script %s aborted", j.ID)
	return nil, ScriptAbortOut{ID: j.ID, Stopped: true, Released: released, State: "aborted"}, nil
}

// scriptActions adapts the tool server to the script runner.
type scriptActions struct {
	srv      *Server
	ctxSpace string
	// onStep runs the per-step bracket. It is a field rather than a method so a caller
	// that does not need one pays nothing; the StepStarting method is what the runner
	// calls and it is a no-op when this is nil.
	onStep func(index int)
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

// DragRelative is the delta form, which is the only one a captured pointer acts on.
func (a *scriptActions) DragRelative(ctx context.Context, dx, dy int, hold *script.Hold) error {
	h := platform.Hold{Button: platform.ButtonLeft}
	if hold != nil {
		if hold.Button != "" {
			h = platform.Hold{Button: platform.MouseButton(hold.Button)}
		} else if hold.Keys != "" {
			h = platform.Hold{Keys: hold.Keys}
		}
	}
	return a.srv.Desktop.DragRelative(ctx, dx, dy, h, 0)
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

// StepStarting runs the per-step bracket: the frame burst, when the step asked for one.
func (a *scriptActions) StepStarting(index int) {
	if a.onStep != nil {
		a.onStep(index)
	}
}

func (a *scriptActions) ReleaseHeld() []string {
	out := a.srv.ReleaseHeldKeys()
	return append(out, a.srv.ReleaseHeldButtons()...)
}

// newJobID returns a short, sortable id.
func newJobID() string {
	return fmt.Sprintf("s%d", time.Now().UnixNano()%1e9)
}
