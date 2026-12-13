package tools

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/coord"
	"winmcp/internal/keyspec"
	"winmcp/internal/platform"
	"winmcp/internal/safety"
	"winmcp/internal/script"
	"winmcp/internal/watch"
)

// fakeDesktop records what the tool layer asked the OS to do, so a test can
// assert on the exact calls rather than on a side effect nobody can see.
type fakeDesktop struct {
	mu sync.Mutex

	// writes is every input call that reached the backend.
	writes []string
	// reads is every read call.
	reads []string

	monitors []platform.Monitor
	cursor   platform.Cursor
	shot     *platform.Shot
	failWith error
	// captureErr is returned by Capture only.
	captureErr error
	// captureArgs records the arguments of every Capture call.
	captureArgs []captureArg
	// onKeyDown runs inside KeyDown, before the call is recorded. Tests use it to
	// hold the backend at a known point in a script.
	onKeyDown func(ctx context.Context, chord string)

	// windows / windowShot / windowErr are the window-capture surface.
	windows          []platform.Window
	windowShot       *platform.Shot
	windowErr        error
	windowsErr       error
	windowCaptureIDs []uint64
	lastWindowEdge   int

	// inputTick and cursorPos are what SampleInput reports. Defaults describe a
	// machine nobody is touching.
	inputTick watch.Tick
	cursorPos [2]int32
}

// captureArg is what a Capture call was asked for.
type captureArg struct {
	Index             int
	MaxEdge           int
	Backend           string
	ShowCursor        bool
	Grid              bool
	CursorMark        bool
	CursorZoomRadius  int
	CursorZoomScale   int
	CursorInsetCorner string
	Frame             bool
}

func (f *fakeDesktop) Monitors(context.Context) ([]platform.Monitor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, "monitors")
	return f.monitors, nil
}

func (f *fakeDesktop) Capture(_ context.Context, req platform.CaptureRequest) (*platform.Shot, error) {
	index, maxEdge, backend, showCursor := req.MonitorIndex, req.MaxEdge, req.Backend, req.ShowCursor
	_ = req.Grid
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, fmt.Sprintf("capture(%d,%d,%s)", index, maxEdge, backend))
	f.captureArgs = append(f.captureArgs, captureArg{
		Index: index, MaxEdge: maxEdge, Backend: backend, ShowCursor: showCursor, Grid: req.Grid,
		CursorMark: req.CursorMark, CursorZoomRadius: req.CursorZoomRadius, CursorZoomScale: req.CursorZoomScale,
		CursorInsetCorner: req.CursorInsetCorner,
		Frame:             req.Frame,
	})
	if f.captureErr != nil {
		return nil, f.captureErr
	}
	if f.shot == nil {
		return nil, errors.New("no shot configured")
	}
	return f.shot, nil
}

func (f *fakeDesktop) Cursor(context.Context) (platform.Cursor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, "cursor")
	return f.cursor, nil
}

func (f *fakeDesktop) record(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWith != nil {
		return f.failWith
	}
	f.writes = append(f.writes, s)
	return nil
}

func (f *fakeDesktop) MoveTo(_ context.Context, x, y int) error {
	if err := f.record(fmt.Sprintf("move(%d,%d)", x, y)); err != nil {
		return err
	}
	// Track the cursor, so landing_error_px is measured rather than always stale.
	f.mu.Lock()
	f.cursor = platform.Cursor{X: x, Y: y}
	f.mu.Unlock()
	return nil
}

func (f *fakeDesktop) MoveRelative(_ context.Context, dx, dy, steps int) error {
	return f.record(fmt.Sprintf("rel(%d,%d,%d)", dx, dy, steps))
}

func (f *fakeDesktop) MouseDown(_ context.Context, b platform.MouseButton) error {
	return f.record("btnDown(" + string(b) + ")")
}

func (f *fakeDesktop) MouseUp(_ context.Context, b platform.MouseButton) error {
	return f.record("btnUp(" + string(b) + ")")
}

func (f *fakeDesktop) ClickAt(_ context.Context, x, y int, b platform.MouseButton, n int) error {
	if err := f.record(fmt.Sprintf("click(%d,%d,%s,%d)", x, y, b, n)); err != nil {
		return err
	}
	f.mu.Lock()
	f.cursor = platform.Cursor{X: x, Y: y}
	f.mu.Unlock()
	return nil
}

// windows is what Windows() reports; a test sets it when it needs a list.
func (f *fakeDesktop) Windows(context.Context) ([]platform.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.windowsErr != nil {
		return nil, f.windowsErr
	}
	return append([]platform.Window(nil), f.windows...), nil
}

func (f *fakeDesktop) CaptureWindow(_ context.Context, req platform.WindowCaptureRequest) (*platform.Shot, error) {
	f.mu.Lock()
	f.windowCaptureIDs = append(f.windowCaptureIDs, req.ID)
	f.lastWindowEdge = req.MaxEdge
	shot, err := f.windowShot, f.windowErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if shot == nil {
		return nil, errors.New("no window shot configured")
	}
	return shot, nil
}

func (f *fakeDesktop) lastWindowMaxEdge() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.windowCaptureIDs) == 0 {
		return -1
	}
	return f.lastWindowEdge
}

func (f *fakeDesktop) DragRelative(_ context.Context, dx, dy int, hold platform.Hold, _ int) error {
	return f.record(fmt.Sprintf("dragrel(%d,%d,%s)", dx, dy, hold.Describe()))
}

func (f *fakeDesktop) DragFromTo(_ context.Context, fx, fy, tx, ty int, b platform.MouseButton, steps int) error {
	return f.record(fmt.Sprintf("drag(%d,%d,%d,%d,%s)", fx, fy, tx, ty, b))
}

func (f *fakeDesktop) ScrollAt(_ context.Context, x, y, d int) error {
	return f.record(fmt.Sprintf("scroll(%d,%d,%d)", x, y, d))
}

func (f *fakeDesktop) TypeText(_ context.Context, text string) error {
	return f.record("type(" + text + ")")
}

func (f *fakeDesktop) PressKey(_ context.Context, chord string) error {
	return f.record("key(" + chord + ")")
}

func (f *fakeDesktop) KeyDown(ctx context.Context, chord string) error {
	// onKeyDown, when set, runs inside the call. A test uses it to hold the backend
	// mid-script, so it can engage the stop while a key is genuinely down rather than
	// after everything has already finished.
	//
	// It receives the context so a test can model an interruptible step, which is what
	// a real wait is: the stop cancels the script and the step returns promptly. A
	// blocker that ignored the context would make every settle look like it timed out.
	if f.onKeyDown != nil {
		f.onKeyDown(ctx, chord)
	}
	return f.record("down(" + chord + ")")
}

func (f *fakeDesktop) KeyUp(_ context.Context, chord string) error {
	return f.record("up(" + chord + ")")
}

func (f *fakeDesktop) Foreground(context.Context) (string, error) {
	return "notepad.exe — \"Untitled\"", nil
}

// SampleInput feeds the input detector from the test.
//
// The defaults describe a quiet machine: the last input tick stays put and the cursor
// does not move, so a sample never invents activity. A test that wants activity sets
// inputTick or cursorPos explicitly.
func (f *fakeDesktop) SampleInput(label string) watch.Sample {
	f.mu.Lock()
	defer f.mu.Unlock()
	return watch.Sample{
		At:     time.Now(),
		Input:  f.inputTick,
		Cursor: f.cursorPos,
		Label:  label,
	}
}

func (f *fakeDesktop) Close() error { return nil }

func (f *fakeDesktop) captureCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.captureArgs)
}

func (f *fakeDesktop) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeDesktop) lastWrite() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) == 0 {
		return ""
	}
	return f.writes[len(f.writes)-1]
}

// allWrites returns every recorded write as one string, so a test can ask whether a
// particular event was ever seen rather than only what happened last.
func (f *fakeDesktop) allWrites() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.writes, " ")
}

// testShot builds a 1280x720 image of a 2560x1440 monitor at (0,0), which is the
// common downscale case.
func testShot() *platform.Shot {
	img := image.NewNRGBA(image.Rect(0, 0, 1280, 720))
	img.Set(0, 0, color.NRGBA{255, 0, 0, 255})
	img.Set(1, 1, color.NRGBA{0, 255, 0, 255})
	plan, _ := coord.PlanFromSizes(0, `\\.\DISPLAY1`, coord.Rect{X: 0, Y: 0, W: 2560, H: 1440}, 2560, 1440, 1280, 720)
	return &platform.Shot{
		Image:        img,
		Width:        1280,
		Height:       720,
		MonitorIndex: 0,
		MonitorName:  `\\.\DISPLAY1`,
		Bounds:       [4]int{0, 0, 2560, 1440},
		NativeWidth:  2560,
		NativeHeight: 1440,
		Backend:      platform.BackendDuplication,
		CapturedAt:   "2026-12-11T18:00:00+08:00",
		Plan:         plan,
	}
}

func newTestServer(t *testing.T) (*Server, *fakeDesktop, *safety.State) {
	t.Helper()
	fd := &fakeDesktop{
		monitors: []platform.Monitor{{Index: 0, Name: `\\.\DISPLAY1`, Width: 2560, Height: 1440, PixelWidth: 2560, PixelHeight: 1440, DPI: 96, Scale: 1, Primary: true}},
		shot:     testShot(),
	}
	st := safety.New()
	s := New(fd, st)
	s.Config = fixedSettings{
		stop:    "Ctrl+Alt+Pause",
		resume:  "Ctrl+Alt+Home",
		stopC:   mustChord("ctrl+alt+pause"),
		resumeC: mustChord("ctrl+alt+home"),
	}
	return s, fd, st
}

// fixedSettings is a Settings with fixed values, so a test does not depend on the
// config package.
type fixedSettings struct {
	stop, resume   string
	stopC, resumeC keyspec.Chord
	downscale      int
	scale          string
	backend        string
	monitorIndex   int
}

func (f fixedSettings) Values() SettingsSnapshot {
	d := f.downscale
	if d == 0 {
		d = DefaultMaxEdge
	}
	b := f.backend
	if b == "" {
		b = "auto"
	}
	return SettingsSnapshot{
		StopHotkey:   f.stop,
		ResumeHotkey: f.resume,
		Downscale:    d,
		Scale:        f.scale,
		Backend:      b,
		MonitorIndex: f.monitorIndex,
	}
}

func (f fixedSettings) ReservedForSynthesis(c keyspec.Chord) (string, bool) {
	if c.VK == f.stopC.VK && c.Mods == f.stopC.Mods {
		return "stop", true
	}
	if c.VK == f.resumeC.VK && c.Mods == f.resumeC.Mods {
		return "resume", true
	}
	return "", false
}

func (f fixedSettings) CurrentBindings() (string, string) { return f.stop, f.resume }

func mustChord(s string) keyspec.Chord {
	c, err := keyspec.Parse(s)
	if err != nil {
		panic(err)
	}
	return c
}

// ---- the stop gate ----

// Every write tool must refuse while stopped, and must not reach the backend.
// This is the plan's hard rule 2, checked tool by tool rather than argued.
func TestWriteToolsRefuseWhileStopped(t *testing.T) {
	s, fd, st := newTestServer(t)
	// Establish a plan so a coordinate error cannot be mistaken for a stop
	// refusal.
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	st.Stop(safety.SourceHotkey)
	before := fd.writeCount()

	cases := []struct {
		name string
		call func() error
	}{
		{"mouse_move", func() error {
			_, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 10, Y: 10})
			return err
		}},
		{"mouse_click", func() error {
			_, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{X: fptr(10), Y: fptr(10)})
			return err
		}},
		{"mouse_drag", func() error {
			_, _, err := s.MouseDrag(context.Background(), nil, MouseDragIn{FromX: 1, FromY: 1, ToX: 2, ToY: 2})
			return err
		}},
		{"mouse_scroll", func() error {
			_, _, err := s.MouseScroll(context.Background(), nil, MouseScrollIn{X: 1, Y: 1, Delta: 1})
			return err
		}},
		{"type_text", func() error {
			_, _, err := s.TypeText(context.Background(), nil, TypeTextIn{Text: "hello"})
			return err
		}},
		{"press_key", func() error {
			_, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "enter"})
			return err
		}},
	}
	for _, c := range cases {
		err := c.call()
		if !errors.Is(err, safety.ErrStopped) {
			t.Errorf("%s while stopped = %v, want ErrStopped", c.name, err)
		}
	}
	if got := fd.writeCount(); got != before {
		t.Errorf("%d input call(s) reached the backend while stopped", got-before)
	}
}

// The read-only tools must keep working while stopped, so a person can see where
// the AI got to.
func TestReadToolsWorkWhileStopped(t *testing.T) {
	s, _, st := newTestServer(t)
	st.Stop(safety.SourceHotkey)

	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Errorf("screenshot while stopped: %v", err)
	}
	if _, _, err := s.ListMonitors(context.Background(), nil, ListMonitorsIn{}); err != nil {
		t.Errorf("list_monitors while stopped: %v", err)
	}
	if _, _, err := s.GetCursor(context.Background(), nil, GetCursorIn{}); err != nil {
		t.Errorf("get_cursor while stopped: %v", err)
	}
	if _, _, err := s.Capabilities(context.Background(), nil, CapabilitiesIn{}); err != nil {
		t.Errorf("capabilities while stopped: %v", err)
	}
	_, out, err := s.EmergencyStatus(context.Background(), nil, EmergencyStatusIn{})
	if err != nil {
		t.Fatalf("emergency_status while stopped: %v", err)
	}
	if !out.Stopped {
		t.Error("emergency_status reported running while stopped")
	}
}

// emergency_resume must fail AND leave the state alone. Both halves matter: a
// resume that fails but clears the flag is the worst of both.
func TestEmergencyResumeRefusesAndDoesNotClear(t *testing.T) {
	s, _, st := newTestServer(t)
	st.Stop(safety.SourceHotkey)

	_, _, err := s.EmergencyResume(context.Background(), nil, EmergencyResumeIn{})
	if err == nil {
		t.Fatal("emergency_resume returned no error")
	}
	if !errors.Is(err, safety.ErrHumanOnly) {
		t.Errorf("error = %v, want ErrHumanOnly", err)
	}
	if !strings.Contains(err.Error(), "Ctrl+Alt+Home") {
		t.Errorf("error %q does not name the resume chord", err)
	}
	if !st.Stopped() {
		t.Fatal("emergency_resume cleared the stop")
	}
	// And a write is still refused afterwards.
	if _, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "screen"}); !errors.Is(err, safety.ErrStopped) {
		t.Errorf("write after a denied resume = %v, want ErrStopped", err)
	}
}

func TestEmergencyResumeRefusesWhileRunningToo(t *testing.T) {
	s, _, st := newTestServer(t)
	if _, _, err := s.EmergencyResume(context.Background(), nil, EmergencyResumeIn{}); err == nil {
		t.Fatal("emergency_resume succeeded while running")
	}
	if st.Stopped() {
		t.Error("emergency_resume engaged the stop")
	}
}

// ---- screenshot ----

func TestScreenshotReturnsImageAndMetadata(t *testing.T) {
	s, fd, _ := newTestServer(t)
	res, out, err := s.Screenshot(context.Background(), nil, ScreenshotIn{})
	if err != nil {
		t.Fatal(err)
	}
	// Two blocks: the image, then a one-line summary. The image must come first so a
	// client that renders images puts the picture where the eye lands.
	if len(res.Content) != 2 {
		t.Fatalf("content blocks = %d, want 2 (image + summary)", len(res.Content))
	}
	img, ok := res.Content[0].(*mcp.ImageContent)
	if !ok {
		t.Fatalf("content[0] is %T, want *mcp.ImageContent", res.Content[0])
	}
	if _, ok := res.Content[1].(*mcp.TextContent); !ok {
		t.Fatalf("content[1] is %T, want *mcp.TextContent", res.Content[1])
	}
	if img.MIMEType != "image/png" {
		t.Errorf("mime type = %q", img.MIMEType)
	}
	// A PNG signature, not a base64 string: the SDK does the encoding.
	if len(img.Data) < 8 || string(img.Data[1:4]) != "PNG" {
		t.Errorf("data does not start with a PNG signature: % x", img.Data[:min(8, len(img.Data))])
	}
	if out.ImageWidth != 1280 || out.ImageHeight != 720 {
		t.Errorf("image size = %dx%d", out.ImageWidth, out.ImageHeight)
	}
	if out.NativeWidth != 2560 || out.NativeHeight != 1440 {
		t.Errorf("native size = %dx%d", out.NativeWidth, out.NativeHeight)
	}
	if out.Backend != "dxgi" {
		t.Errorf("backend = %q, want dxgi", out.Backend)
	}
	if out.CoordSpace == "" {
		t.Error("coord_space is empty; a model reading only this block would not know what the numbers mean")
	}
	if got := fd.reads[0]; !strings.HasPrefix(got, "capture(") {
		t.Errorf("first backend call = %q", got)
	}
}

func TestScreenshotDefaultDownscale(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	if len(fd.captureArgs) != 1 {
		t.Fatalf("capture calls = %d", len(fd.captureArgs))
	}
	if got := fd.captureArgs[0].MaxEdge; got != DefaultMaxEdge {
		t.Errorf("default downscale = %d, want %d", got, DefaultMaxEdge)
	}
	if got := fd.captureArgs[0].Backend; got != "auto" {
		t.Errorf("default backend = %q, want auto", got)
	}
}

func TestScreenshotDownscaleZeroIsNative(t *testing.T) {
	s, fd, _ := newTestServer(t)
	zero := 0
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Downscale: &zero}); err != nil {
		t.Fatal(err)
	}
	if got := fd.captureArgs[0].MaxEdge; got != 0 {
		t.Errorf("downscale=0 reached the backend as %d, want 0 (native)", got)
	}
}

// A configured default must be used when the call omits the field, and the call's
// own value must win when it gives one.
func TestScreenshotUsesConfiguredDefaults(t *testing.T) {
	s, fd, _ := newTestServer(t)
	s.Config = fixedSettings{
		stop: "Ctrl+Alt+Pause", resume: "Ctrl+Alt+Home",
		stopC: mustChord("ctrl+alt+pause"), resumeC: mustChord("ctrl+alt+home"),
		downscale: 800, backend: "gdi", monitorIndex: 0,
	}
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	got := fd.captureArgs[0]
	if got.MaxEdge != 800 || got.Backend != "gdi" || got.Index != 0 {
		t.Errorf("capture args = %+v, want {0 800 gdi}", got)
	}
	// An explicit argument wins over the configured default.
	override := 1600
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Downscale: &override, Backend: "dxgi"}); err != nil {
		t.Fatal(err)
	}
	got = fd.captureArgs[1]
	if got.MaxEdge != 1600 || got.Backend != "dxgi" {
		t.Errorf("override args = %+v, want {0 1600 dxgi}", got)
	}
}

func TestScreenshotNegativeDownscale(t *testing.T) {
	s, _, _ := newTestServer(t)
	neg := -5
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{Downscale: &neg}); err == nil {
		t.Fatal("negative downscale was accepted")
	}
}

func TestScreenshotUniformWarning(t *testing.T) {
	s, fd, _ := newTestServer(t)
	shot := testShot()
	shot.Uniform = true
	fd.shot = shot
	_, out, err := s.Screenshot(context.Background(), nil, ScreenshotIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Warning == "" {
		t.Error("a uniform frame came back without a warning")
	}
}

func TestScreenshotBackendError(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.captureErr = fmt.Errorf("dxgi refused")
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err == nil {
		t.Fatal("a backend error was swallowed")
	}
}

// ---- coordinates ----

// The central promise: a model coordinate on the screenshot maps to the right
// physical pixel, and a click uses it.
func TestClickUsesModelCoordinates(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	// Model (640, 360) is the centre of a 1280x720 image of a 2560x1440 monitor,
	// so it must be (1280, 720) on screen.
	// landing_jitter=0 keeps this test about the coordinate mapping rather than about the
	// scatter, which has its own tests.
	zero := 0.0
	_, out, err := s.MouseClick(context.Background(), nil, MouseClickIn{X: fptr(640), Y: fptr(360), LandingJitter: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if out.ScreenX != 1280 || out.ScreenY != 720 {
		t.Errorf("screen = (%d,%d), want (1280,720)", out.ScreenX, out.ScreenY)
	}
	if got := fd.lastWrite(); got != "click(1280,720,left,1)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestClickScreenSpaceSkipsThePlan(t *testing.T) {
	s, fd, _ := newTestServer(t)
	// No screenshot: model coordinates must fail, screen coordinates must work.
	if _, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{X: fptr(10), Y: fptr(10)}); !errors.Is(err, platform.ErrNoPlan) {
		t.Fatalf("click without a screenshot = %v, want ErrNoPlan", err)
	}
	zero := 0.0
	if _, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{X: fptr(10), Y: fptr(20), CoordSpace: "screen", LandingJitter: &zero}); err != nil {
		t.Fatalf("click in screen space: %v", err)
	}
	if got := fd.lastWrite(); got != "click(10,20,left,1)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestNoPlanErrorMentionsTheFix(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1})
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "screenshot") || !strings.Contains(msg, "coord_space") {
		t.Errorf("error %q does not tell the caller what to do", msg)
	}
}

func TestUnknownCoordSpace(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "pixels"}); err == nil {
		t.Fatal("unknown coord_space was accepted")
	}
}

func TestModelCoordinatesClamp(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	_, out, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 5000, Y: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if out.ScreenX != 2559 || out.ScreenY != 1439 {
		t.Errorf("clamped to (%d,%d), want (2559,1439)", out.ScreenX, out.ScreenY)
	}
	_ = fd
}

func TestDragConvertsBothEnds(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.MouseDrag(context.Background(), nil, MouseDragIn{FromX: 0, FromY: 0, ToX: 1279, ToY: 719}); err != nil {
		t.Fatal(err)
	}
	// The top-left rule means the last model pixel covers the last two native
	// pixels, so the far edge lands one pixel short of the very last one. That is
	// the documented cost of an exact origin.
	if got := fd.lastWrite(); got != "drag(0,0,2558,1438,left)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestScrollPassesDelta(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.MouseScroll(context.Background(), nil, MouseScrollIn{X: 0, Y: 0, Delta: -3, CoordSpace: "screen"}); err != nil {
		t.Fatal(err)
	}
	if got := fd.lastWrite(); got != "scroll(0,0,-3)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestClickButtonAndCount(t *testing.T) {
	s, fd, _ := newTestServer(t)
	two := 2
	zero := 0.0
	if _, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{X: fptr(5), Y: fptr(5), Button: "right", Clicks: &two, CoordSpace: "screen", LandingJitter: &zero}); err != nil {
		t.Fatal(err)
	}
	if got := fd.lastWrite(); got != "click(5,5,right,2)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestCursorReportsModelCoordinates(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	fd.cursor = platform.Cursor{X: 1280, Y: 720}
	_, out, err := s.GetCursor(context.Background(), nil, GetCursorIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.ModelX == nil || out.ModelY == nil {
		t.Fatal("model coordinates missing")
	}
	// (1280,720) on a 2560x1440 monitor is the centre of a 1280x720 image.
	if *out.ModelX < 639 || *out.ModelX > 641 || *out.ModelY < 359 || *out.ModelY > 361 {
		t.Errorf("model = (%.2f,%.2f), want about (640,360)", *out.ModelX, *out.ModelY)
	}
}

func TestCursorOffTheCapturedMonitor(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{}); err != nil {
		t.Fatal(err)
	}
	fd.cursor = platform.Cursor{X: 9999, Y: 9999}
	_, out, err := s.GetCursor(context.Background(), nil, GetCursorIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.ModelX != nil {
		t.Error("model coordinates reported for a point outside the captured monitor")
	}
}

// ---- typing ----

func TestTypeTextChunksAndKeepsCharacters(t *testing.T) {
	s, fd, _ := newTestServer(t)
	text := strings.Repeat("猫", MaxTextChunk*2+5)
	_, out, err := s.TypeText(context.Background(), nil, TypeTextIn{Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if out.Chars != len([]rune(text)) {
		t.Errorf("chars = %d, want %d", out.Chars, len([]rune(text)))
	}
	if out.Chunks != 3 {
		t.Errorf("chunks = %d, want 3", out.Chunks)
	}
	// Every character must arrive, in order, and none split in half.
	fd.mu.Lock()
	joined := strings.Join(fd.writes, "")
	fd.mu.Unlock()
	if strings.Count(joined, "猫") != len([]rune(text)) {
		t.Errorf("characters lost or split: %q", joined)
	}
}

func TestTypeTextEmpty(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.TypeText(context.Background(), nil, TypeTextIn{Text: ""}); err == nil {
		t.Fatal("empty text was accepted")
	}
}

// A stop arriving mid-typing must interrupt it. The state is flipped from the
// test while the tool is between chunks, which is exactly the window the plan
// describes.
func TestTypeTextInterruptedByStop(t *testing.T) {
	s, fd, st := newTestServer(t)
	// Stop after the first chunk by hooking the backend.
	var once sync.Once
	interrupting := &interruptingDesktop{fakeDesktop: fd, after: 1, stop: func() { st.Stop(safety.SourceHotkey) }, once: &once}
	s.Desktop = interrupting

	text := strings.Repeat("a", MaxTextChunk*4)
	_, _, err := s.TypeText(context.Background(), nil, TypeTextIn{Text: text})
	if !errors.Is(err, safety.ErrStopped) {
		t.Fatalf("typing was not interrupted: %v", err)
	}
	if got := fd.writeCount(); got != 1 {
		t.Errorf("backend received %d chunks, want 1 before the stop", got)
	}
	if !st.Stopped() {
		t.Error("state is not stopped")
	}
}

// interruptingDesktop stops the state after a number of TypeText calls.
type interruptingDesktop struct {
	*fakeDesktop
	after int
	once  *sync.Once
	stop  func()
	calls int
	mu    sync.Mutex
}

func (d *interruptingDesktop) TypeText(ctx context.Context, text string) error {
	d.mu.Lock()
	d.calls++
	n := d.calls
	d.mu.Unlock()
	if err := d.fakeDesktop.TypeText(ctx, text); err != nil {
		return err
	}
	if n == d.after {
		d.once.Do(d.stop)
	}
	return nil
}

func TestPressKeyEmpty(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "  "}); err == nil {
		t.Fatal("blank key was accepted")
	}
}

func TestPressKeyPassesChord(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "ctrl+shift+esc"}); err != nil {
		t.Fatal(err)
	}
	if got := fd.lastWrite(); got != "key(ctrl+shift+esc)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestBackendErrorIsReported(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.failWith = fmt.Errorf("%w: 0 of 3 events", platform.ErrInputBlocked)
	_, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{X: fptr(1), Y: fptr(1), CoordSpace: "screen"})
	if !errors.Is(err, platform.ErrInputBlocked) {
		t.Errorf("error = %v, want ErrInputBlocked", err)
	}
}

// ---- capabilities and status ----

func TestCapabilitiesDeclaresNoHooks(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, out, err := s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Capture.Hooking {
		t.Error("capabilities claims hooking")
	}
	if len(out.HooksInstalled) != 0 {
		t.Errorf("hooks_installed = %v, want empty", out.HooksInstalled)
	}
	if out.Hotkey.Method != "RegisterHotKey" {
		t.Errorf("hotkey method = %q", out.Hotkey.Method)
	}
	if out.Hotkey.AICanClearStop {
		t.Error("capabilities claims the AI can clear the stop")
	}
	if out.Hotkey.Stop != "Ctrl+Alt+Pause" || out.Hotkey.Resume != "Ctrl+Alt+Home" {
		t.Errorf("chords = %q / %q", out.Hotkey.Stop, out.Hotkey.Resume)
	}
	if out.Capture.Injects {
		t.Error("capabilities claims injection")
	}
}

func TestCapabilitiesTracksTheStop(t *testing.T) {
	s, _, st := newTestServer(t)
	_, out, _ := s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	if out.Emergency.Engaged {
		t.Error("emergency reported engaged while running")
	}
	st.Stop(safety.SourceHotkey)
	_, out, _ = s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	if !out.Emergency.Engaged {
		t.Error("emergency not reported engaged while stopped")
	}
}

// The refused and allowed lists must match what the tools actually do. A
// declaration that disagrees with the behaviour is worse than none.
func TestCapabilityListsMatchBehaviour(t *testing.T) {
	s, _, st := newTestServer(t)
	_, caps, _ := s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	st.Stop(safety.SourceHotkey)

	// Everything declared as refused must actually be refused.
	for _, name := range caps.Emergency.RefusedTools {
		if err := callByName(t, s, name); !errors.Is(err, safety.ErrStopped) {
			t.Errorf("%s is declared refused but returned %v", name, err)
		}
	}
	// Everything declared as allowed must actually work.
	for _, name := range caps.Emergency.AllowedTools {
		if err := callByName(t, s, name); err != nil && errors.Is(err, safety.ErrStopped) {
			t.Errorf("%s is declared allowed but was refused", name)
		}
	}
}

// callByName invokes a tool the way a client would, for the declaration test.
func callByName(t *testing.T, s *Server, name string) error {
	t.Helper()
	ctx := context.Background()
	switch name {
	case "screenshot":
		_, _, err := s.Screenshot(ctx, nil, ScreenshotIn{})
		return err
	case "list_monitors":
		_, _, err := s.ListMonitors(ctx, nil, ListMonitorsIn{})
		return err
	case "get_cursor":
		_, _, err := s.GetCursor(ctx, nil, GetCursorIn{})
		return err
	case "mouse_move":
		_, _, err := s.MouseMove(ctx, nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "screen"})
		return err
	case "mouse_click":
		_, _, err := s.MouseClick(ctx, nil, MouseClickIn{X: fptr(1), Y: fptr(1), CoordSpace: "screen"})
		return err
	case "mouse_drag":
		_, _, err := s.MouseDrag(ctx, nil, MouseDragIn{FromX: 1, FromY: 1, ToX: 2, ToY: 2, CoordSpace: "screen"})
		return err
	case "mouse_scroll":
		_, _, err := s.MouseScroll(ctx, nil, MouseScrollIn{X: 1, Y: 1, Delta: 1, CoordSpace: "screen"})
		return err
	case "type_text":
		_, _, err := s.TypeText(ctx, nil, TypeTextIn{Text: "x"})
		return err
	case "press_key":
		_, _, err := s.PressKey(ctx, nil, PressKeyIn{Key: "enter"})
		return err
	case "key_down":
		_, _, err := s.KeyDown(ctx, nil, KeyDownIn{Key: "w"})
		return err
	case "key_up":
		_, _, err := s.KeyUp(ctx, nil, KeyUpIn{Key: "w"})
		return err
	case "keys_held":
		_, _, err := s.KeysHeld(ctx, nil, KeysHeldIn{})
		return err
	case "mouse_move_relative":
		_, _, err := s.MouseMoveRelative(ctx, nil, MouseMoveRelativeIn{DX: iptr(10), DY: iptr(5)})
		return err
	case "mouse_down":
		_, _, err := s.MouseDown(ctx, nil, MouseDownIn{})
		return err
	case "mouse_up":
		_, _, err := s.MouseUp(ctx, nil, MouseUpIn{})
		return err
	case "alt_tab":
		_, _, err := s.AltTab(ctx, nil, AltTabIn{Action: "open"})
		return err
	case "script_run":
		_, _, err := s.ScriptRun(ctx, nil, ScriptRunIn{Steps: []script.Step{{Op: "key", Key: "tab"}}})
		return err
	case "script_status":
		_, _, err := s.ScriptStatus(ctx, nil, ScriptStatusIn{})
		return err
	case "script_abort":
		_, _, err := s.ScriptAbort(ctx, nil, ScriptAbortIn{})
		return err
	case "emergency_status":
		_, _, err := s.EmergencyStatus(ctx, nil, EmergencyStatusIn{})
		return err
	case "emergency_resume":
		_, _, err := s.EmergencyResume(ctx, nil, EmergencyResumeIn{})
		return err
	case "capabilities":
		_, _, err := s.Capabilities(ctx, nil, CapabilitiesIn{})
		return err
	case "unexpected_inputs":
		_, _, err := s.UnexpectedInputs(ctx, nil, UnexpectedInputsIn{})
		return err
	case "list_windows":
		_, _, err := s.ListWindows(ctx, nil, ListWindowsIn{})
		return err
	case "screenshot_window":
		_, _, err := s.ScreenshotWindow(ctx, nil, ScreenshotWindowIn{ID: 1})
		return err
	case "script_list":
		_, _, err := s.ScriptList(ctx, nil, ScriptListIn{})
		return err
	case "script_get":
		_, _, err := s.ScriptGet(ctx, nil, ScriptGetIn{Name: "x"})
		return err
	case "script_save":
		_, _, err := s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "x"})
		return err
	case "script_delete":
		_, _, err := s.ScriptDelete(ctx, nil, ScriptDeleteIn{Name: "x"})
		return err
	case "script_frames":
		_, _, err := s.ScriptFrames(ctx, nil, ScriptStatusIn{})
		return err
	case "update_check":
		// A network call in a test that only checks the declaration. It is expected to
		// fail offline, and the test only cares that it is not refused by the stop.
		_, _, err := s.UpdateCheck(ctx, nil, UpdateCheckIn{})
		return err
	case "update_apply":
		_, _, err := s.UpdateApply(ctx, nil, UpdateApplyIn{})
		return err
	}
	t.Fatalf("unknown tool %q", name)
	return nil
}

func TestEmergencyStatusCounts(t *testing.T) {
	s, _, st := newTestServer(t)
	st.Stop(safety.SourceHotkey)
	st.ResumeByHuman()
	st.Stop(safety.SourceHotkey)
	_, out, err := s.EmergencyStatus(context.Background(), nil, EmergencyStatusIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stops != 2 || out.Resumes != 1 {
		t.Errorf("stops/resumes = %d/%d, want 2/1", out.Stops, out.Resumes)
	}
	if !out.Stopped {
		t.Error("status says running while stopped")
	}
	if !strings.Contains(out.HowToResume, "Ctrl+Alt+Home") {
		t.Errorf("how_to_resume %q does not name the chord", out.HowToResume)
	}
}

// ---- the action log ----

// The log must record the action and the target, and must never contain the text
// that was typed. This is the plan's hardening item 5.
func TestLogNeverContainsTypedText(t *testing.T) {
	s, _, _ := newTestServer(t)
	var lines []string
	var mu sync.Mutex
	s.Logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	secret := "hunter2-我的密码"
	if _, _, err := s.TypeText(context.Background(), nil, TypeTextIn{Text: secret}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "enter"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lines) == 0 {
		t.Fatal("nothing was logged")
	}
	for _, l := range lines {
		if strings.Contains(l, "hunter2") || strings.Contains(l, "密码") {
			t.Errorf("log line contains typed text: %q", l)
		}
	}
	// But the action and the target must be there, otherwise the log is useless.
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "type_text") {
		t.Errorf("log does not name the action: %q", joined)
	}
	if !strings.Contains(joined, "notepad.exe") {
		t.Errorf("log does not name the target: %q", joined)
	}
	if !strings.Contains(joined, fmt.Sprintf("chars=%d", len([]rune(secret)))) {
		t.Errorf("log does not record the length: %q", joined)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// show_cursor must reach the backend. Without it there is no way to see where the
// pointer is: a capture never contains the cursor, so "did the move land" has no
// picture to answer it.
func TestScreenshotPassesShowCursor(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.Screenshot(context.Background(), nil, ScreenshotIn{ShowCursor: true}); err != nil {
		t.Fatal(err)
	}
	if len(fd.captureArgs) != 1 || !fd.captureArgs[0].ShowCursor {
		t.Fatalf("capture args = %+v, want ShowCursor set", fd.captureArgs)
	}
}

// The declaration has to carry the elevation fact, because a non-elevated server
// silently cannot click an elevated window.
func TestCapabilitiesReportsElevation(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, out, err := s.Capabilities(context.Background(), nil, CapabilitiesIn{})
	if err != nil {
		t.Fatal(err)
	}
	// On the test host this is false; what matters is that it is present and that a
	// non-elevated server says so in the notes the model reads.
	if out.Elevated && platform.Elevated() == false {
		t.Error("elevated reported true on a non-elevated process")
	}
	if out.Input.Elevation.Note == "" {
		t.Error("the input declaration has no elevation note")
	}
	if !strings.Contains(strings.ToLower(out.Input.Elevation.Note), "uipi") {
		t.Errorf("the elevation note does not name UIPI: %s", out.Input.Elevation.Note)
	}
	if out.Input.Method != "SendInput" {
		t.Errorf("input method = %q", out.Input.Method)
	}
}

// fptr is a coordinate helper: mouse_click takes pointers so that "no coordinates" and
// "(0,0)" are different requests.
func fptr(v float64) *float64 { return &v }

// iptr helpers for the optional delta fields.
func iptr(v int) *int { return &v }

// errTestCapture stands in for a capture that failed.
var errTestCapture = errors.New("test: capture failed")
