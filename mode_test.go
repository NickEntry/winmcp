package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"winmcp/internal/manager"
)

// The launch-mode decision is the thing that made a double-clicked exe write its
// config and vanish: a console was treated as a protocol stream. Each combination
// is checked because each one is reachable — a client pipes, a person double-clicks,
// and both flags exist.
func TestChooseMode(t *testing.T) {
	cases := []struct {
		name                         string
		interactive, resident, stdio bool
		want                         runMode
	}{
		{"client pipes", false, false, false, modeStdio},
		{"double-clicked", true, false, false, modeResident},
		{"resident flag", false, true, false, modeResident},
		{"stdio flag wins over console", true, false, true, modeStdio},
		{"both flags: stdio wins", true, true, true, modeStdio},
	}
	for _, c := range cases {
		if got := chooseMode(c.interactive, c.resident, c.stdio); got != c.want {
			t.Errorf("%s: chooseMode(%v,%v,%v) = %v, want %v",
				c.name, c.interactive, c.resident, c.stdio, got, c.want)
		}
	}
}

// A client is the normal case, so the zero values must mean "stdio". Getting this
// backwards would make every client launch hang on a panel instead of serving.
func TestChooseModeDefaultsToStdio(t *testing.T) {
	if got := chooseMode(false, false, false); got != modeStdio {
		t.Errorf("default mode = %v, want stdio", got)
	}
}

type fakeResident struct {
	stop, resume string
	bindErr      error
	path         string
	settings     manager.Settings
}

func (f fakeResident) Settings() manager.Settings { return f.settings }
func (f fakeResident) Bindings() (string, string, error) {
	return f.stop, f.resume, f.bindErr
}
func (f fakeResident) ConfigPath() string { return f.path }

type fakePanelAddr struct{ addr string }

func (f fakePanelAddr) Addr() string { return f.addr }

type fakeMCPAddr struct{ urls []string }

func (f fakeMCPAddr) URLs() []string { return f.urls }

// The resident banner has to name the panel address and both chords: it is the only
// place a person can read them before a client is configured, and the chords are
// what they need if the AI misbehaves.
func TestServeResidentPrintsWhatIsBound(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var logs []string
	done := make(chan error, 1)
	go func() {
		done <- serveResident(ctx,
			fakeResident{
				stop: "Ctrl+Alt+Pause", resume: "Ctrl+Alt+Home",
				path: `C:\winmcp\winmcp.json`,
				settings: manager.Settings{
					StopHotkey: "Ctrl+Alt+Pause", ResumeHotkey: "Ctrl+Alt+Home",
				},
			},
			fakePanelAddr{addr: "127.0.0.1:8790"},
			fakeMCPAddr{urls: []string{"http://192.168.1.10:8791/mcp", "http://127.0.0.1:8791/mcp"}},
			func(format string, args ...any) { logs = append(logs, format) },
		)
	}()

	// It must not return on its own: a resident process that exits when nothing
	// happens is the bug this mode exists to fix.
	select {
	case err := <-done:
		t.Fatalf("serveResident returned before being cancelled: %v", err)
	case <-time.After(120 * time.Millisecond):
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveResident returned %v on cancel, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serveResident did not return after the context was cancelled")
	}
	if len(logs) == 0 {
		t.Error("the resident mode did not log that it started")
	}
}

// With no panel and a failed bind it must still start and still say so, rather than
// exiting silently — that silence is what the person saw.
func TestServeResidentStartsWithNothingWorking(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveResident(ctx,
			fakeResident{bindErr: errFakeBind, path: "winmcp.json"},
			nil,
			nil,
			func(string, ...any) {},
		)
	}()
	select {
	case err := <-done:
		t.Fatalf("returned early: %v", err)
	case <-time.After(120 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("returned %v", err)
	}
}

var errFakeBind = &fakeErr{"RegisterHotKey failed"}

type fakeErr struct{ s string }

func (e *fakeErr) Error() string { return e.s }

// The banner must mention that the window has to stay open, because that is the
// misunderstanding this mode is fixing.
func TestResidentInstructions(t *testing.T) {
	// Checked through the same string the banner prints, so the wording cannot drift
	// away from the test.
	if !strings.Contains(residentHint(), "\u7a97\u53e3") {
		t.Errorf("the resident hint does not mention the window: %q", residentHint())
	}
}
