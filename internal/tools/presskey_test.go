package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"winmcp/internal/safety"
)

// The hole a RegisterHotKey design leaves open: the system delivers WM_HOTKEY for
// injected input too, so a press_key call carrying the resume chord would clear the
// stop from inside the tool layer. This test is the one that keeps the whole
// mechanism from being decorative.
func TestPressKeyRefusesResumeChord(t *testing.T) {
	s, fd, st := newTestServer(t)
	st.Stop(safety.SourceHotkey)

	_, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "ctrl+alt+home"})
	if err == nil {
		t.Fatal("press_key accepted the resume chord while stopped")
	}
	if !strings.Contains(err.Error(), "emergency resume chord") {
		t.Errorf("error %q does not say which chord it was", err)
	}
	if got := fd.writeCount(); got != 0 {
		t.Errorf("%d input event(s) reached the backend", got)
	}
	if !st.Stopped() {
		t.Fatal("the stop was cleared by a synthesised chord")
	}
}

// The stop chord is refused too: re-pressing it is harmless, but a model that can
// press it can also hold it, and a stop that fires while the model is mid-action
// looks like the stop "randomly" engaging.
func TestPressKeyRefusesStopChord(t *testing.T) {
	s, fd, _ := newTestServer(t)
	_, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "ctrl+alt+pause"})
	if err == nil {
		t.Fatal("press_key accepted the stop chord")
	}
	if got := fd.writeCount(); got != 0 {
		t.Errorf("%d input event(s) reached the backend", got)
	}
}

// Case and spacing must not be a way around it.
func TestPressKeyRefusalIgnoresSpelling(t *testing.T) {
	s, fd, _ := newTestServer(t)
	for _, spelling := range []string{"Ctrl+Alt+Home", "ctrl + alt + home", "ALT+CTRL+HOME", "alt+ctrl+home"} {
		if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: spelling}); err == nil {
			t.Errorf("press_key accepted %q", spelling)
		}
	}
	if got := fd.writeCount(); got != 0 {
		t.Errorf("%d input event(s) reached the backend", got)
	}
}

// A chord that is NOT an emergency chord must still work, or the refusal has eaten
// the feature.
func TestPressKeyAllowsOtherChords(t *testing.T) {
	s, fd, _ := newTestServer(t)
	for _, chord := range []string{"ctrl+shift+esc", "enter", "ctrl+alt+delete", "alt+f4"} {
		if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: chord}); err != nil {
			t.Errorf("press_key(%q): %v", chord, err)
		}
	}
	if got := fd.writeCount(); got != 4 {
		t.Errorf("%d chords reached the backend, want 4", got)
	}
}

// Changing the chords must move the refusal with them: that is what makes the
// reserved set the live bindings rather than a hard-coded pair.
func TestPressKeyRefusalFollowsReconfiguration(t *testing.T) {
	s, fd, _ := newTestServer(t)
	s.Config = fixedSettings{
		stop: "Ctrl+Alt+F12", resume: "Ctrl+Alt+F11",
		stopC: mustChord("ctrl+alt+f12"), resumeC: mustChord("ctrl+alt+f11"),
	}
	// The old pair is no longer reserved.
	if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "ctrl+alt+home"}); err != nil {
		t.Errorf("the previous resume chord is still refused: %v", err)
	}
	// The new one is.
	if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "ctrl+alt+f11"}); err == nil {
		t.Error("the new resume chord was not refused")
	}
	if got := fd.writeCount(); got != 1 {
		t.Errorf("%d chords reached the backend, want 1", got)
	}
}

// Without a Config (the compiled-in defaults) the refusal still has to work, or a
// mis-wired main would silently reopen the hole.
func TestPressKeyRefusesWithNilConfig(t *testing.T) {
	fd := &fakeDesktop{shot: testShot()}
	st := safety.New()
	s := New(fd, st)
	s.Config = nil
	if _, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "ctrl+alt+home"}); err == nil {
		t.Fatal("press_key accepted the default resume chord with no config")
	}
	if got := fd.writeCount(); got != 0 {
		t.Errorf("%d input event(s) reached the backend", got)
	}
}

// A malformed chord is reported as malformed rather than as reserved.
func TestPressKeyRejectsGarbage(t *testing.T) {
	s, fd, _ := newTestServer(t)
	_, _, err := s.PressKey(context.Background(), nil, PressKeyIn{Key: "ctrl+nonsense"})
	if err == nil {
		t.Fatal("garbage was accepted")
	}
	if errors.Is(err, safety.ErrStopped) {
		t.Error("a parse failure was reported as a stop refusal")
	}
	if got := fd.writeCount(); got != 0 {
		t.Errorf("%d input event(s) reached the backend", got)
	}
}
