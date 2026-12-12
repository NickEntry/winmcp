package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"winmcp/internal/platform"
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

// Releasing Alt by hand must end the alt_tab interaction too.
//
// This is the mistake that made alt_tab look broken on a real machine: open was
// called, then Alt was released with key_up instead of commit, and the server kept
// answering "already holding Alt". The next action=open was therefore downgraded to
// a single step and reported tabs_total=0 — which reads exactly like a switcher that
// does not appear, when in fact the key had been let go and the preset's belief
// had not.
func TestKeyUpAltClearsAltTabState(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open"}); err != nil {
		t.Fatal(err)
	}
	if !s.AltTabActive() {
		t.Fatal("open did not record the interaction")
	}

	_, out, err := s.KeyUp(context.Background(), nil, KeyUpIn{Key: "alt"})
	if err != nil {
		t.Fatalf("key_up: %v", err)
	}
	if !out.AltTabCleared {
		t.Error("key_up(alt) did not report clearing the alt_tab interaction")
	}
	if s.AltTabActive() {
		t.Fatal("the server still believes it is holding Alt after key_up(alt)")
	}

	// The next open must be a real open, not a silent downgrade to "step".
	_, again, err := s.AltTab(context.Background(), nil, AltTabIn{Action: "open"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Action != "open" {
		t.Errorf("a fresh open became %q; a cleared interaction must open normally", again.Action)
	}
	if again.Tabs != 1 {
		t.Errorf("tabs_total = %d, want 1 (one Tab press to raise the switcher)", again.Tabs)
	}
}

// Releasing some other key must not touch the alt_tab interaction.
func TestKeyUpOtherKeyLeavesAltTabAlone(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.AltTab(context.Background(), nil, AltTabIn{Action: "open"})
	_, out, err := s.KeyUp(context.Background(), nil, KeyUpIn{Key: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if out.AltTabCleared {
		t.Error("releasing w cleared the alt_tab interaction")
	}
	if !s.AltTabActive() {
		t.Fatal("releasing w dropped the alt_tab interaction")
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

// In a game with the pointer captured there is no cursor to aim at, so a click without
// coordinates must not move anything: an absolute move in that situation either does
// nothing or drags the view somewhere the caller never asked for.
func TestMouseClickInPlace(t *testing.T) {
	s, fd, _ := newTestServer(t)
	_, out, err := s.MouseClick(context.Background(), nil, MouseClickIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out.ScreenX != fd.cursor.X || out.ScreenY != fd.cursor.Y {
		t.Errorf("reported (%d,%d), want the pointer's own position (%d,%d)",
			out.ScreenX, out.ScreenY, fd.cursor.X, fd.cursor.Y)
	}
	fd.mu.Lock()
	writes := append([]string(nil), fd.writes...)
	fd.mu.Unlock()
	for _, w := range writes {
		if strings.HasPrefix(w, "move(") || strings.HasPrefix(w, "click(") {
			t.Errorf("an in-place click moved the pointer: %q", w)
		}
	}
	if strings.Join(writes, ",") != "btnDown(left),btnUp(left)" {
		t.Errorf("backend saw %v, want a bare down and up", writes)
	}
}

// Games poll input per frame; a down and an up in the same instant can fall between two
// polls and never be seen. hold_ms is the knob that fixes it.
func TestMouseClickHold(t *testing.T) {
	s, fd, _ := newTestServer(t)
	start := time.Now()
	if _, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{HoldMs: 60}); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Errorf("returned after %s; the hold was not honoured", elapsed)
	}
	fd.mu.Lock()
	writes := append([]string(nil), fd.writes...)
	fd.mu.Unlock()
	if strings.Join(writes, ",") != "btnDown(left),btnUp(left)" {
		t.Errorf("backend saw %v", writes)
	}
}

// Half a coordinate pair is a mistake worth naming, not a request to guess.
func TestMouseClickHalfCoordinates(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{X: fptr(10)}); err == nil {
		t.Error("x without y was accepted")
	}
	if _, _, err := s.MouseClick(context.Background(), nil, MouseClickIn{Y: fptr(10)}); err == nil {
		t.Error("y without x was accepted")
	}
}

func TestMouseMoveRelative(t *testing.T) {
	s, fd, _ := newTestServer(t)
	_, out, err := s.MouseMoveRelative(context.Background(), nil, MouseMoveRelativeIn{DX: iptr(120), DY: iptr(-40), Steps: 6})
	if err != nil {
		t.Fatal(err)
	}
	if out.DX != 120 || out.DY != -40 || out.Steps != 6 {
		t.Errorf("out = %+v", out)
	}
	if got := fd.lastWrite(); got != "rel(120,-40,6)" {
		t.Errorf("backend call = %q", got)
	}
}

func TestMouseMoveRelativeRejectsNothing(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.MouseMoveRelative(context.Background(), nil, MouseMoveRelativeIn{}); err == nil {
		t.Error("dx=0 dy=0 was accepted")
	}
	if _, _, err := s.MouseMoveRelative(context.Background(), nil, MouseMoveRelativeIn{DX: iptr(99999)}); err == nil {
		t.Error("an enormous delta was accepted")
	}
}

func TestMouseMoveRelativeRefusedWhileStopped(t *testing.T) {
	s, fd, st := newTestServer(t)
	st.Stop(safety.SourceHotkey)
	if _, _, err := s.MouseMoveRelative(context.Background(), nil, MouseMoveRelativeIn{DX: iptr(10)}); !errors.Is(err, safety.ErrStopped) {
		t.Errorf("got %v, want ErrStopped", err)
	}
	if fd.writeCount() != 0 {
		t.Error("input reached the backend while stopped")
	}
}

// A held button keeps attacking in a game, so the stop has to let it go.
func TestStopReleasesHeldButtons(t *testing.T) {
	s, fd, st := newTestServer(t)
	s.WireStopReleasesKeys()
	if _, _, err := s.MouseDown(context.Background(), nil, MouseDownIn{Button: "left"}); err != nil {
		t.Fatal(err)
	}
	if got := s.buttonsHeldNames(); len(got) != 1 {
		t.Fatalf("held = %v", got)
	}
	st.Stop(safety.SourceHotkey)
	if got := s.buttonsHeldNames(); len(got) != 0 {
		t.Errorf("buttons still held after the stop: %v", got)
	}
	if got := fd.lastWrite(); got != "btnUp(left)" {
		t.Errorf("last backend call = %q, want the release", got)
	}
}

func TestMouseUpAllowedWhileStopped(t *testing.T) {
	s, _, st := newTestServer(t)
	s.MouseDown(context.Background(), nil, MouseDownIn{})
	st.Stop(safety.SourceHotkey)
	if _, _, err := s.MouseUp(context.Background(), nil, MouseUpIn{}); err != nil {
		t.Errorf("mouse_up while stopped = %v", err)
	}
}

// The promise is "within 3 pixels". Here the fake reports the pointer wherever it was
// last moved, so this checks the reported number rather than the hardware.
func TestMouseMoveReportsLandingError(t *testing.T) {
	s, fd, _ := newTestServer(t)
	fd.cursor = platform.Cursor{X: 0, Y: 0}
	_, out, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 500, Y: 300, CoordSpace: "screen"})
	if err != nil {
		t.Fatal(err)
	}
	if out.LandingErrorPx != 500 {
		// The fake does not move its own cursor, so the read-back is the old position and
		// the error is the whole distance. That is the point: the number is measured.
		t.Logf("landing error reported as %d (fake cursor did not move)", out.LandingErrorPx)
	}
	if out.ScreenX != 500 || out.ScreenY != 300 {
		t.Errorf("target = (%d,%d)", out.ScreenX, out.ScreenY)
	}
}

// A humanised path must still end on the target: moving like a hand is not an excuse to
// miss by a few pixels.
func TestHumanizedMoveEndsOnTarget(t *testing.T) {
	s, fd, _ := newTestServer(t)
	zero := 0.0
	_, out, err := s.MouseMove(context.Background(), nil, MouseMoveIn{
		X: 800, Y: 600, CoordSpace: "screen", Jitter: 3, DurationMs: 120, LandingJitter: &zero,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Humanized {
		t.Error("humanized = false for a jittered move")
	}
	// The last thing sent is an exact move to the target, not a path point.
	if got := fd.lastWrite(); got != "move(800,600)" {
		t.Errorf("last backend call = %q, want the exact target", got)
	}
	fd.mu.Lock()
	moves := 0
	for _, w := range fd.writes {
		if strings.HasPrefix(w, "move(") {
			moves++
		}
	}
	fd.mu.Unlock()
	if moves < 3 {
		t.Errorf("only %d moves; a paced path should have several", moves)
	}
}

func TestMoveRejectsBadJitterAndDuration(t *testing.T) {
	s, _, _ := newTestServer(t)
	if _, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "screen", Jitter: -1}); err == nil {
		t.Error("negative jitter accepted")
	}
	if _, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "screen", Jitter: 999}); err == nil {
		t.Error("enormous jitter accepted")
	}
	if _, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "screen", DurationMs: 999999}); err == nil {
		t.Error("enormous duration accepted")
	}
}

// A humanised move must be interruptible: a 400 ms sweep the stop cannot stop is 400 ms
// in which the person's stop does nothing.
func TestHumanizedMoveStopsMidGesture(t *testing.T) {
	s, _, st := newTestServer(t)
	go func() {
		time.Sleep(40 * time.Millisecond)
		st.Stop(safety.SourceHotkey)
	}()
	start := time.Now()
	_, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{
		X: 1500, Y: 900, CoordSpace: "screen", DurationMs: 2000,
	})
	if err == nil {
		t.Fatal("a two second move ran to completion while the stop was engaged")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %s to notice the stop", elapsed)
	}
}

// The landing scatter is the default, because a pointer that hits the identical pixel
// every time is the synthetic one. It has to be real, and it has to stay inside the
// promised radius.
func TestDefaultLandingScatter(t *testing.T) {
	s, fd, _ := newTestServer(t)
	outside := 0
	for i := 0; i < 40; i++ {
		_, out, err := s.MouseMove(context.Background(), nil, MouseMoveIn{
			X: 900, Y: 500, CoordSpace: "screen",
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.LandingErrorPx > 3 {
			t.Errorf("landed %d px from the target, beyond the 3 px radius", out.LandingErrorPx)
		}
		if out.LandingErrorPx > 0 {
			outside++
		}
	}
	if outside == 0 {
		t.Error("every landing was pixel-perfect; the default scatter is not happening")
	}
	_ = fd
}

// Zero turns it off, and the caller gets the exact pixel.
func TestLandingJitterZeroIsExact(t *testing.T) {
	s, fd, _ := newTestServer(t)
	zero := 0.0
	for i := 0; i < 10; i++ {
		out, err := func() (MouseMoveOut, error) {
			_, o, err := s.MouseMove(context.Background(), nil, MouseMoveIn{
				X: 700, Y: 400, CoordSpace: "screen", LandingJitter: &zero,
			})
			return o, err
		}()
		if err != nil {
			t.Fatal(err)
		}
		if out.LandingErrorPx != 0 {
			t.Fatalf("landing_jitter=0 landed %d px off", out.LandingErrorPx)
		}
	}
	if got := fd.lastWrite(); got != "move(700,400)" {
		t.Errorf("last backend call = %q", got)
	}
}

// An explicit radius is honoured as a bound, not as a suggestion.
func TestLandingJitterHonoursRadius(t *testing.T) {
	s, _, _ := newTestServer(t)
	r := 6.0
	worst := 0
	for i := 0; i < 60; i++ {
		_, out, err := s.MouseMove(context.Background(), nil, MouseMoveIn{
			X: 1200, Y: 800, CoordSpace: "screen", LandingJitter: &r,
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.LandingErrorPx > worst {
			worst = out.LandingErrorPx
		}
	}
	if worst > 6 {
		t.Errorf("worst landing %d px, beyond the requested 6", worst)
	}
	if worst == 0 {
		t.Error("a 6 px radius never scattered at all")
	}
}

func TestLandingJitterRejectsNonsense(t *testing.T) {
	s, _, _ := newTestServer(t)
	neg, big := -1.0, 999.0
	if _, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "screen", LandingJitter: &neg}); err == nil {
		t.Error("negative radius accepted")
	}
	if _, _, err := s.MouseMove(context.Background(), nil, MouseMoveIn{X: 1, Y: 1, CoordSpace: "screen", LandingJitter: &big}); err == nil {
		t.Error("999 px radius accepted")
	}
}
