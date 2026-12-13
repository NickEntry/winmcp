package platform

// Deciding when to ask for elevation.
//
// The decision has no build tag because it is pure logic, and because the rules are the
// part that matters: the Win32 call that actually relaunches is trivial next to getting
// "when" right.

import (
	"os"
	"path/filepath"
	"strings"
)

// NeedsElevationPrompt reports whether this process should relaunch itself elevated.
//
// The rules, in order:
//
//  1. Never when the run is not a server: --version and --capabilities are questions, and
//     putting a consent dialog in front of a question is hostile.
//  2. Never when the person said not to. --no-elevate is an answer, not a hint.
//  3. Yes when --elevate was given explicitly. This is the escape hatch for a client that
//     always needs the elevated copy.
//  4. Otherwise: only on a first run.
//
// Rule 4 is the interesting one. An MCP client reconnects, sometimes many times an hour,
// and a UAC prompt on each reconnect would make the program unusable — so the prompt is
// tied to "this has not been decided yet" rather than to "this needs elevation". The marker
// file records that the question was asked; declining is a decision and is not asked again.
//
// The consequence is stated plainly rather than hidden: a person who declines once will
// not be asked again, and clicks into elevated windows will keep being discarded until they
// delete the marker or pass --elevate. That is the trade — one interruption, remembered.
func NeedsElevationPrompt(explicit, declined, isQuery bool, version string) bool {
	if isQuery {
		return false
	}
	if declined {
		return false
	}
	if explicit {
		// Already elevated? Then there is nothing to ask for.
		return !Elevated()
	}
	if Elevated() {
		return false
	}
	// First run of THIS version only.
	return !elevationDecided(version)
}

// elevationMarker is where "the elevation question has been answered" is recorded.
//
// It sits beside the executable rather than in the config: the config can be moved, shared
// between machines, or deleted to reset settings, and none of those should silently make
// the program start asking again.
func elevationMarker() string { return elevationMarkerOverride() }

// elevationMarkerOverride exists so a test can point the marker at a temporary directory
// instead of wherever the test binary happens to live.
var elevationMarkerOverride = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), ".elevation-asked")
}

// elevationDecided reports whether the question has been answered for THIS version.
//
// The version is part of the answer, not a detail beside it. A new build is a different
// binary — different behaviour, possibly a different reason to want elevation — and
// carrying an earlier "yes, I know" over to it means a fix shipped in that build never
// reaches the person: they install the new version, it starts unelevated, clicks into an
// elevated window are discarded, and nothing says why. That happened between 1.16.0 and
// 1.16.1 on the real machine.
//
// The cost is one UAC prompt per upgrade, which is a fair price for "the program asks about
// the version it is actually running".
func elevationDecided(version string) bool {
	p := elevationMarker()
	if p == "" {
		// Nowhere to record it. Asking every start would be worse than not asking, so a
		// failure to locate the marker counts as "already decided".
		return true
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == version
}

// MarkElevationAsked records that the question has been put to the person.
//
// It is called before the prompt rather than after, because the outcome is not always
// knowable: a declined prompt and a crash in the middle both leave the question answered
// from the program's point of view, and re-asking is the thing being avoided.
func MarkElevationAsked(version string) error {
	p := elevationMarker()
	if p == "" {
		return nil
	}
	// The file holds the version and nothing else: it is read back for comparison, so a
	// sentence around it would have to be parsed out again.
	return os.WriteFile(p, []byte(version+"\n"), 0o644)
}
