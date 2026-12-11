package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"winmcp/internal/safety"
)

// Holding a key is a write: it changes the machine's state past the end of the call.
func TestKeyDownRefusedWhileStopped(t *testing.T) {
	s, fd, st := newTestServer(t)
	st.Stop(safety.SourceHotkey)
	if _, _, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: "w"}); !errors.Is(err, safety.ErrStopped) {
		t.Fatalf("key_down while stopped = %v, want ErrStopped", err)
	}
	if fd.writeCount() != 0 {
		t.Error("an input event reached the backend while stopped")
	}
}

// Releasing must stay possible while stopped. Blocking it would leave a key down at
// exactly the moment the machine is supposed to stop acting.
func TestKeyUpAllowedWhileStopped(t *testing.T) {
	s, fd, st := newTestServer(t)
	if _, _, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: "w"}); err != nil {
		t.Fatal(err)
	}
	st.Stop(safety.SourceHotkey)
	if _, _, err := s.KeyUp(context.Background(), nil, KeyUpIn{Key: "w"}); err != nil {
		t.Fatalf("key_up while stopped = %v, want success", err)
	}
	// The chord is sent in its canonical spelling, so the release matches what was
	// pressed even if the caller spelled it differently.
	if got := fd.lastWrite(); got != "up(W)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestKeyDownAndUpTrackState(t *testing.T) {
	s, fd, _ := newTestServer(t)
	_, out, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: "shift+w"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Key != "Shift+W" || out.Already {
		t.Errorf("out = %+v", out)
	}
	if len(out.Held) != 1 || out.Held[0] != "Shift+W" {
		t.Errorf("held = %v", out.Held)
	}
	if got := fd.lastWrite(); got != "down(Shift+W)" {
		t.Errorf("backend call = %q", got)
	}

	_, upOut, err := s.KeyUp(context.Background(), nil, KeyUpIn{Key: "shift+w"})
	if err != nil {
		t.Fatal(err)
	}
	if !upOut.WasHeld || len(upOut.Held) != 0 {
		t.Errorf("out = %+v", upOut)
	}
	if got := fd.lastWrite(); got != "up(Shift+W)" {
		t.Errorf("backend call = %q", got)
	}
}

// Pressing the same chord twice must not create two entries, or release-on-stop would
// have to guess how many releases to send.
func TestKeyDownIsIdempotent(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.KeyDown(context.Background(), nil, KeyDownIn{Key: "w"})
	_, out, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Already {
		t.Error("second key_down reported a new press")
	}
	if len(out.Held) != 1 {
		t.Errorf("held = %v, want one entry", out.Held)
	}
}

// The whole point of the registry: the stop lets go of everything.
func TestStopReleasesHeldKeys(t *testing.T) {
	s, fd, st := newTestServer(t)
	s.WireStopReleasesKeys()

	// Press order matters: a person presses the modifier first and lets go of it last.
	for _, k := range []string{"shift", "w"} {
		if _, _, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: k}); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.HeldKeys().Count(); got != 2 {
		t.Fatalf("held = %d, want 2", got)
	}

	st.Stop(safety.SourceHotkey)

	if got := s.HeldKeys().Count(); got != 0 {
		t.Errorf("%d key(s) still held after the stop", got)
	}
	// Reverse order: the modifier goes last, like a hand.
	if got := fd.lastWrite(); got != "up(Shift)" {
		t.Errorf("last backend call = %q, want the modifier released last", got)
	}
	// And nothing was left unreleased: two key_ups must have gone out.
	if n := countWrites(fd, "up("); n != 2 {
		t.Errorf("%d key-up events, want 2", n)
	}
}

// ReleaseHeldKeys is what shutdown calls; it must empty the registry even when one
// release fails.
func TestReleaseHeldKeysClearsEverything(t *testing.T) {
	s, fd, _ := newTestServer(t)
	s.KeyDown(context.Background(), nil, KeyDownIn{Key: "a"})
	s.KeyDown(context.Background(), nil, KeyDownIn{Key: "b"})

	released := s.ReleaseHeldKeys()
	if len(released) != 2 {
		t.Errorf("released %v, want 2", released)
	}
	if s.HeldKeys().Count() != 0 {
		t.Error("registry not empty")
	}
	if n := countWrites(fd, "up("); n != 2 {
		t.Errorf("%d key-up events", n)
	}
	// Calling again is a no-op.
	if again := s.ReleaseHeldKeys(); len(again) != 0 {
		t.Errorf("second release returned %v", again)
	}
}

func TestKeysHeldReportsDuration(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.KeyDown(context.Background(), nil, KeyDownIn{Key: "w"})
	_, out, err := s.KeysHeld(context.Background(), nil, KeysHeldIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || out.Held[0].Key != "W" {
		t.Fatalf("out = %+v", out)
	}
	if out.Held[0].HeldForSec < 0 || out.Held[0].HeldForSec > 5 {
		t.Errorf("held_for_sec = %d", out.Held[0].HeldForSec)
	}
	time.Sleep(10 * time.Millisecond) // keep the timing assertion honest
}

// The emergency chords must not be holdable either — holding the resume chord would be
// a way to fire the hotkey repeatedly.
func TestKeyDownRefusesEmergencyChords(t *testing.T) {
	s, fd, _ := newTestServer(t)
	for _, k := range []string{"ctrl+alt+home", "ctrl+alt+pause"} {
		if _, _, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: k}); err == nil {
			t.Errorf("key_down accepted %q", k)
		}
	}
	if fd.writeCount() != 0 {
		t.Error("an input event reached the backend")
	}
}

// key_up sends the release even when the registry has no record, because the OS side is
// what matters: a restart loses the registry, and a missed release is a stuck key.
func TestKeyUpSendsEvenWhenNotTracked(t *testing.T) {
	s, fd, _ := newTestServer(t)
	_, out, err := s.KeyUp(context.Background(), nil, KeyUpIn{Key: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if out.WasHeld {
		t.Error("was_held = true for something never held")
	}
	if got := fd.lastWrite(); got != "up(W)" {
		t.Errorf("no release was sent: %q", got)
	}
}

func TestKeyDownRejectsGarbage(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: "  "}); err == nil {
		t.Error("blank key accepted")
	}
	if _, _, err := s.KeyDown(context.Background(), nil, KeyDownIn{Key: "ctrl+nonsense"}); err == nil {
		t.Error("garbage key accepted")
	}
}

// countWrites counts backend calls with the given prefix.
func countWrites(fd *fakeDesktop, prefix string) int {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	n := 0
	for _, w := range fd.writes {
		if strings.HasPrefix(w, prefix) {
			n++
		}
	}
	return n
}

// alt_tab splits by action and the declaration must say so, because a model that reads
// "refused" would give up on releasing Alt and leave the modifier stuck.
func TestAltTabMixedUnderStop(t *testing.T) {
	s, fd, st := newTestServer(t)
	s.WireStopReleasesKeys()

	// Open the switcher while running, so there is something to commit.
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open"}); err != nil {
		t.Fatal(err)
	}
	if !s.AltTabActive() {
		t.Fatal("open did not hold Alt")
	}
	if got := fd.lastWrite(); got != "key(Tab)" {
		t.Errorf("backend call = %q", got)
	}

	st.Stop(safety.SourceHotkey)

	// The stop released Alt and cleared the preset.
	if s.AltTabActive() {
		t.Error("the stop left the switcher marked open")
	}
	if s.HeldKeys().Count() != 0 {
		t.Errorf("%d keys still held after the stop", s.HeldKeys().Count())
	}
	// And the write actions stay refused.
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open"}); !errors.Is(err, safety.ErrStopped) {
		t.Errorf("alt_tab open while stopped = %v, want ErrStopped", err)
	}
	// While commit/cancel report "not open" rather than "stopped" — they were reached
	// and answered, which is what being allowed means.
	_, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "commit"})
	if errors.Is(err, safety.ErrStopped) {
		t.Error("alt_tab commit was refused by the stop; releasing must always be possible")
	}
}

func TestAltTabRequiresOpen(t *testing.T) {
	s, _, _ := newTestServer(t)
	for _, action := range []string{"next", "commit", "cancel"} {
		if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: action}); err == nil {
			t.Errorf("%s without open was accepted", action)
		}
	}
}

func TestAltTabCommitReleasesAlt(t *testing.T) {
	s, fd, _ := newTestServer(t)
	s.AltTab(context.Background(), nil, AltTabIn{Action: "open"})
	s.AltTab(context.Background(), nil, AltTabIn{Action: "next", Times: 2})
	if s.HeldKeys().Count() != 1 {
		t.Errorf("held = %v, want Alt still down", s.HeldKeys().Names())
	}
	_, out, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "commit"})
	if err != nil {
		t.Fatal(err)
	}
	if out.AltHeld {
		t.Error("commit left Alt held")
	}
	if s.HeldKeys().Count() != 0 {
		t.Errorf("still held: %v", s.HeldKeys().Names())
	}
	if got := fd.lastWrite(); got != "up(Alt)" {
		t.Errorf("last backend call = %q, want the Alt release", got)
	}
}

func TestAltTabTimesBounds(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open", Times: 999}); err == nil {
		t.Error("999 tabs was accepted")
	}
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "commit", Times: 3}); err == nil {
		t.Error("times was accepted for commit")
	}
}

// The two-call form: step and release in one request. Three calls is what a careful test
// looks like; real use is "open, look, go there".
func TestAltTabTwoCallForm(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open"}); err != nil {
		t.Fatal(err)
	}
	if !s.AltTabActive() {
		t.Fatal("open did not hold Alt")
	}

	_, out, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "next", Times: 2, Commit: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.AltHeld {
		t.Error("next with commit=true left Alt held")
	}
	if s.AltTabActive() {
		t.Error("the preset still thinks the switcher is open")
	}
	if s.HeldKeys().Count() != 0 {
		t.Errorf("still held: %v", s.HeldKeys().Names())
	}
	// Two steps then the release: open's tab, two more tabs, then Alt up.
	fd.mu.Lock()
	got := append([]string(nil), fd.writes...)
	fd.mu.Unlock()
	tabs := 0
	for _, w := range got {
		if w == "key(Tab)" {
			tabs++
		}
	}
	if tabs != 3 {
		t.Errorf("%d Tab presses, want 3 (one from open, two from next)", tabs)
	}
	if got[len(got)-1] != "up(Alt)" {
		t.Errorf("last backend call = %q, want the Alt release", got[len(got)-1])
	}
}

// Coming back one entry must not mean cycling the whole list.
func TestAltTabReverse(t *testing.T) {
	s, fd, _ := newTestServer(t)
	s.AltTab(context.Background(), nil, AltTabIn{Action: "open"})
	// Backwards is Alt+Shift+Tab: Shift wraps the Tab press while Alt is already down.
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "next", Times: 1, Reverse: true}); err != nil {
		t.Fatal(err)
	}
	if got := fd.lastWrite(); got != "key(Shift+Tab)" {
		t.Errorf("backend call = %q, want a reverse step", got)
	}
}

func TestAltTabReverseOnOpen(t *testing.T) {
	s, fd, _ := newTestServer(t)
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open", Reverse: true}); err != nil {
		t.Fatal(err)
	}
	if got := fd.lastWrite(); got != "key(Shift+Tab)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestAltTabCommitFlagOnlyOnNext(t *testing.T) {
	s, _, _ := newTestServer(t)
	for _, action := range []string{"open", "commit", "cancel"} {
		if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: action, Commit: true}); err == nil {
			t.Errorf("commit=true was accepted for action=%s", action)
		}
	}
}

// After the two-call form, the preset is closed, so a stray commit reports "not open"
// rather than releasing an Alt that is not down.
func TestAltTabNoCommitAfterCommit(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.AltTab(context.Background(), nil, AltTabIn{Action: "open"})
	s.AltTab(context.Background(), nil, AltTabIn{Action: "next", Times: 1, Commit: true})
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "commit"}); err == nil {
		t.Error("a second commit succeeded")
	}
}
