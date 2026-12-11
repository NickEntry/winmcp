package manager

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"winmcp/internal/config"
	"winmcp/internal/keyspec"
	"winmcp/internal/safety"
)

// fakeBinder records how many times it was started and what it holds, and can be
// made to fail for a given chord so the "rebind failed" path is reachable without
// a desktop.
type fakeBinder struct {
	stop, resume string
	// failOn makes Start fail when either chord equals it.
	failOn string

	mu     sync.Mutex
	starts int
	closes int
}

func (b *fakeBinder) Start() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.starts++
	if b.failOn != "" && (b.stop == b.failOn || b.resume == b.failOn) {
		return fmt.Errorf("RegisterHotKey(%s): the hotkey is already registered", b.failOn)
	}
	return nil
}

func (b *fakeBinder) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closes++
	return nil
}

func (b *fakeBinder) Chords() (string, string) { return b.stop, b.resume }

func (b *fakeBinder) counts() (starts, closes int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.closes
}

// withFakeBinder swaps NewBinder for the duration of a test and restores it.
func withFakeBinder(t *testing.T, failOn string) *[]*fakeBinder {
	t.Helper()
	orig := NewBinder
	var mu sync.Mutex
	var made []*fakeBinder
	NewBinder = func(state *safety.State, stop, resume string) (Binder, error) {
		b := &fakeBinder{stop: stop, resume: resume, failOn: failOn}
		mu.Lock()
		made = append(made, b)
		mu.Unlock()
		return b, nil
	}
	t.Cleanup(func() { NewBinder = orig })
	return &made
}

func newManager(t *testing.T) (*Manager, *safety.State, *config.File) {
	t.Helper()
	dir := t.TempDir()
	f := &config.File{Path: filepath.Join(dir, "winmcp.json")}
	cfg := config.Default()
	if err := f.Save(cfg); err != nil {
		t.Fatal(err)
	}
	st := safety.New()
	m := New(st, f, cfg)
	return m, st, f
}

func TestStartBinds(t *testing.T) {
	made := withFakeBinder(t, "")
	m, _, _ := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	if len(*made) != 1 {
		t.Fatalf("binders created = %d, want 1", len(*made))
	}
	stop, resume, err := m.Bindings()
	if err != nil {
		t.Fatal(err)
	}
	if stop != "Ctrl+Alt+Pause" || resume != "Ctrl+Alt+Home" {
		t.Errorf("bound %q / %q", stop, resume)
	}
}

// A chord already owned by another program must be a returned error naming the
// chord, not a warning: the process is supposed to refuse to start.
func TestStartFailsOnConflict(t *testing.T) {
	withFakeBinder(t, "Ctrl+Alt+Pause")
	m, _, _ := newManager(t)
	err := m.Start()
	if err == nil {
		t.Fatal("Start succeeded with a taken chord")
	}
	if !strings.Contains(err.Error(), "Ctrl+Alt+Pause") {
		t.Errorf("error %q does not name the chord", err)
	}
	if !strings.Contains(err.Error(), "winmcp.json") {
		t.Errorf("error %q does not say where to change it", err)
	}
}

// Changing a chord must rebind exactly once, and the new binding must be the one
// reported.
func TestApplyRebindsOnChordChange(t *testing.T) {
	made := withFakeBinder(t, "")
	m, _, f := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}

	cfg := m.Config()
	cfg.StopHotkey = "ctrl+alt+f12"
	if err := f.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}

	stop, resume, err := m.Bindings()
	if err != nil {
		t.Fatal(err)
	}
	if stop != "Ctrl+Alt+F12" || resume != "Ctrl+Alt+Home" {
		t.Errorf("bound %q / %q", stop, resume)
	}
	// One binder from Start, one from the rebind.
	if len(*made) != 2 {
		t.Fatalf("binders created = %d, want 2", len(*made))
	}
	if _, closes := (*made)[0].counts(); closes != 1 {
		t.Errorf("the first binder was closed %d times, want 1", closes)
	}
}

// A reload that changes nothing about the chords must NOT rebind. Rebinding drops
// the stop for a few milliseconds, which is a gap in the one guarantee this
// project makes.
func TestApplyDoesNotRebindWhenChordsUnchanged(t *testing.T) {
	made := withFakeBinder(t, "")
	m, _, f := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}

	cfg := m.Config()
	cfg.Screenshot.Downscale = 1600
	cfg.LogFile = "somewhere.log"
	if err := f.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}

	if len(*made) != 1 {
		t.Errorf("binders created = %d, want 1: a non-chord change must not rebind", len(*made))
	}
	if got := m.Settings().Downscale; got != 1600 {
		t.Errorf("downscale = %d, want 1600", got)
	}
	if got := m.Settings().LogFile; got != "somewhere.log" {
		t.Errorf("log file = %q", got)
	}
}

// When the new chords cannot be bound, the stop must end up ENGAGED. The old
// binding is already released at that point, so a server that stayed "running"
// would be moving the pointer with no way to stop it.
func TestFailedRebindEngagesStop(t *testing.T) {
	// Fail on the new chord only: the first Start uses the default pair.
	orig := NewBinder
	var calls int
	NewBinder = func(state *safety.State, stop, resume string) (Binder, error) {
		calls++
		b := &fakeBinder{stop: stop, resume: resume}
		if stop == "Ctrl+Alt+F12" {
			b.failOn = "Ctrl+Alt+F12"
		}
		return b, nil
	}
	t.Cleanup(func() { NewBinder = orig })

	m, st, f := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	if st.Stopped() {
		t.Fatal("the stop engaged on a successful start")
	}

	cfg := m.Config()
	cfg.StopHotkey = "ctrl+alt+f12"
	if err := f.Save(cfg); err != nil {
		t.Fatal(err)
	}
	err := m.Reload()
	if err == nil {
		t.Fatal("Reload succeeded with an unbindable chord")
	}
	if !strings.Contains(err.Error(), "stop has been engaged") {
		t.Errorf("error %q does not say the stop was engaged", err)
	}
	if !st.Stopped() {
		t.Fatal("the stop did not engage after a failed rebind")
	}
	if got := st.Snapshot().Source; got != string(safety.SourceRebindFailed) {
		t.Errorf("source = %q, want %q", got, safety.SourceRebindFailed)
	}
	if calls != 2 {
		t.Errorf("bind attempts = %d, want 2", calls)
	}
}

// A rejected config must leave the running one alone, not half-apply it.
func TestInvalidConfigLeavesRunningSettings(t *testing.T) {
	withFakeBinder(t, "")
	m, _, f := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	before := m.Settings()

	// Write a file with a broken chord, bypassing Save's validation the way a hand
	// edit would.
	if err := os.WriteFile(f.Path, []byte(`{"stop_hotkey":"ctrl+alt+nope"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(); err == nil {
		t.Fatal("a broken chord was accepted")
	}
	after := m.Settings()
	if after.StopHotkey != before.StopHotkey {
		t.Errorf("stop chord changed to %q after a rejected reload", after.StopHotkey)
	}
}

// Watch must pick up an external edit and apply it.
func TestWatchReloadsExternalEdit(t *testing.T) {
	withFakeBinder(t, "")
	m, _, f := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	defer close(stop)
	go m.Watch(20*time.Millisecond, stop)

	cfg := config.Default()
	cfg.Screenshot.Downscale = 900
	if err := f.Save(cfg); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m.Settings().Downscale == 900 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the watcher did not pick up the edit; downscale is still %d", m.Settings().Downscale)
}

// A bad external edit must be reported and skipped, not applied and not fatal.
func TestWatchSkipsBrokenEdit(t *testing.T) {
	withFakeBinder(t, "")
	m, _, f := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	var logs []string
	var mu sync.Mutex
	m.SetLogger(func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	})

	stop := make(chan struct{})
	defer close(stop)
	go m.Watch(20*time.Millisecond, stop)

	if err := os.WriteFile(f.Path, []byte(`{"stop_hotkey":""}`), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		found := false
		for _, l := range logs {
			if strings.Contains(l, "reload refused") {
				found = true
			}
		}
		mu.Unlock()
		if found {
			if m.Settings().StopHotkey != "Ctrl+Alt+Pause" {
				t.Errorf("the rejected edit changed the running chord to %q", m.Settings().StopHotkey)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the broken edit was not reported")
}

// The changed channel must fire on a successful reload, because that is how the
// panel learns to move to a new address.
func TestChangedChannelFires(t *testing.T) {
	withFakeBinder(t, "")
	m, _, _ := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	ch := m.Changed()
	cfg := m.Config()
	cfg.Screenshot.Downscale = 1000
	if err := m.Save(cfg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("the changed channel did not fire")
	}
}

func TestReservedForSynthesis(t *testing.T) {
	withFakeBinder(t, "")
	m, _, _ := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}

	c, _ := keyspec.Parse("ctrl+alt+home")
	if role, ok := m.ReservedForSynthesis(c); !ok || role != "resume" {
		t.Errorf("resume chord: role=%q reserved=%v", role, ok)
	}
	c, _ = keyspec.Parse("ctrl+alt+pause")
	if role, ok := m.ReservedForSynthesis(c); !ok || role != "stop" {
		t.Errorf("stop chord: role=%q reserved=%v", role, ok)
	}
	c, _ = keyspec.Parse("ctrl+shift+esc")
	if _, ok := m.ReservedForSynthesis(c); ok {
		t.Error("a normal chord was reported reserved")
	}

	// After a change, the reserved set moves with it.
	cfg := m.Config()
	cfg.ResumeHotkey = "ctrl+alt+f11"
	if err := m.Save(cfg); err != nil {
		t.Fatal(err)
	}
	c, _ = keyspec.Parse("ctrl+alt+f11")
	if _, ok := m.ReservedForSynthesis(c); !ok {
		t.Error("the new resume chord is not reserved")
	}
	c, _ = keyspec.Parse("ctrl+alt+home")
	if _, ok := m.ReservedForSynthesis(c); ok {
		t.Error("the old resume chord is still reserved")
	}
}

func TestCloseReleases(t *testing.T) {
	made := withFakeBinder(t, "")
	m, _, _ := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, closes := (*made)[0].counts(); closes != 1 {
		t.Errorf("closes = %d, want 1", closes)
	}
	// Closing twice must not double-release or panic.
	if err := m.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}
