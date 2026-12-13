package tools

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/keyspec"
)

// altTabState records that this server is the one holding Alt right now.
//
// It is state rather than a flag on each call because Alt+Tab is not a single action:
// the switcher stays on screen only while Alt is physically down, so an interaction
// spans two calls — open, look, then finish. The registry already tracks the key; this
// only records that the preset owns it, so commit refuses to fire when it does not.
type altTabState struct {
	active bool
}

// AltTabIn selects what to do.
type AltTabIn struct {
	CaptureFrames
	Action string `json:"action" jsonschema:"open = hold Alt and press Tab to show the switcher; next = press Tab again while Alt is held; commit = release Alt and switch; cancel = Escape then release Alt"`
	Times  int    `json:"times,omitempty" jsonschema:"how many Tab presses in this call; default 1. Pressing Tab N times moves N entries forward in the switcher"`
	// Reverse steps backwards, i.e. Alt+Shift+Tab. Without it, overshooting by one entry
	// means going all the way round the list to come back.
	Reverse bool `json:"reverse,omitempty" jsonschema:"step backwards instead (Alt+Shift+Tab). Use it to come back one entry instead of cycling the whole list"`
	// Commit is the two-call form: step and release Alt in one request.
	//
	// The three-call form (open, next, commit) is what a careful test looks like. Real
	// use is "open, look, and go there" — waiting for a third call costs a round trip for
	// nothing.
	Commit bool `json:"commit,omitempty" jsonschema:"for action=next: release Alt at the end of this call, completing the switch. Two calls instead of three"`
}

// AltTabOut reports the state of the interaction.
type AltTabOut struct {
	Action      string `json:"action"`
	Tabs        int    `json:"tabs_total"`
	AltHeld     bool   `json:"alt_held"`
	FrontWindow string `json:"front_window,omitempty"`
	Next        string `json:"next_step,omitempty"`
}

// AltTab drives the window switcher the way a person does.
//
// The order matters and is the whole point: hold Alt, tap Tab once so the switcher
// appears, then LOOK, then tap Tab as many times as needed, then let go. A single call
// that did "Alt+Tab" and released immediately would pick the previously used window and
// give the model no chance to aim.
//
// Two shapes are supported:
//
//	open → (screenshot) → next{times, commit}     two calls, the common case
//	open → (screenshot) → next{times} → commit    three calls, when you want to check again
//
// open and next leave Alt down on purpose. The emergency stop releases it, so a person
// who hits stop while the switcher is up is not left with Alt stuck — that combination
// turns every later key press into a shortcut.
func (s *Server) AltTab(ctx context.Context, _ *mcp.CallToolRequest, in AltTabIn) (*mcp.CallToolResult, AltTabOut, error) {
	action := in.Action
	if action == "" {
		action = "open"
	}
	times := in.Times
	if times <= 0 {
		times = 1
	}
	if times > 50 {
		return nil, AltTabOut{}, fmt.Errorf("times=%d is too many; the switcher has at most a few dozen entries", times)
	}
	if action == "commit" || action == "cancel" {
		if in.Times != 0 {
			return nil, AltTabOut{}, fmt.Errorf("times only applies to open and next; commit and cancel take no count")
		}
		if in.Commit {
			return nil, AltTabOut{}, fmt.Errorf("commit=true only applies to action=next; commit is already a commit")
		}
	}
	if in.Commit && action != "next" {
		return nil, AltTabOut{}, fmt.Errorf("commit=true only applies to action=next, not %q", action)
	}

	alt, err := keyspec.Parse("alt")
	if err != nil {
		return nil, AltTabOut{}, err
	}
	tab, err := keyspec.Parse("tab")
	if err != nil {
		return nil, AltTabOut{}, err
	}
	// Backwards is Alt+Shift+Tab: the Shift is pressed around the Tab press, while Alt is
	// already physically down, so the system sees the three-key combination.
	stepChord := tab.Name
	if in.Reverse {
		stepChord = "shift+tab"
	}

	// open and next are writes: they change what the machine will do on the next
	// keypress. commit and cancel only release, so they stay allowed while stopped —
	// exactly like key_up.
	if action == "open" || action == "next" {
		if err := s.writeGuard("alt_tab " + action); err != nil {
			return nil, AltTabOut{}, err
		}
	}
	// Both emergency chords contain Alt; if the person has rebound one onto Alt plus
	// Tab this refuses rather than fighting the hotkey.
	if err := s.refuseReserved(stepChord); err != nil && (action == "open" || action == "next") {
		return nil, AltTabOut{}, err
	}

	out := AltTabOut{Action: action}

	switch action {
	case "open":
		if s.altTab.active {
			// Already holding Alt: treat a second open as "step", which is what a person
			// pressing Tab again would get.
			action = "next"
			out.Action = "next"
			break
		}
		if err := s.holdKey(ctx, alt); err != nil {
			return nil, AltTabOut{}, err
		}
		s.altTab.active = true
		out.Tabs += times
		for i := 0; i < times; i++ {
			if err := s.stepTab(ctx, stepChord, i); err != nil {
				s.abandonAltTab(ctx)
				return nil, AltTabOut{}, err
			}
		}
		out.Next = "screenshot to see which window is selected, then call alt_tab with action=next, " +
			"times=<how many more to step>, commit=true to finish in that same call"

	case "next":
		if !s.altTab.active {
			return nil, AltTabOut{}, fmt.Errorf("the switcher is not open: call alt_tab with action=open first. " +
				"Alt is not held, so pressing Tab would move focus inside the current window instead of switching")
		}
		out.Tabs += times
		for i := 0; i < times; i++ {
			if err := s.stepTab(ctx, stepChord, i); err != nil {
				s.abandonAltTab(ctx)
				return nil, AltTabOut{}, err
			}
		}
		if in.Commit {
			// The second half of the two-call form: step and let go together.
			if err := s.releaseKey(ctx, alt, true); err != nil {
				return nil, AltTabOut{}, err
			}
			s.altTab.active = false
			out.Action = "next+commit"
			out.Next = "switched; screenshot to confirm the window you expected is in front"
		} else {
			out.Next = "screenshot to check the selection, or call action=commit to switch now"
		}

	case "commit":
		if !s.altTab.active {
			return nil, AltTabOut{}, fmt.Errorf("the switcher is not open: nothing to commit")
		}
		// Releasing Alt is what actually performs the switch.
		if err := s.releaseKey(ctx, alt, true); err != nil {
			return nil, AltTabOut{}, err
		}
		s.altTab.active = false

	case "cancel":
		if !s.altTab.active {
			return nil, AltTabOut{}, fmt.Errorf("the switcher is not open: nothing to cancel")
		}
		esc, perr := keyspec.Parse("esc")
		if perr != nil {
			return nil, AltTabOut{}, perr
		}
		// Escape while Alt is held dismisses the switcher without switching.
		_ = s.Desktop.PressKey(ctx, esc.Name)
		s.abandonAltTab(ctx)

	default:
		return nil, AltTabOut{}, fmt.Errorf("unknown action %q: use open, next, commit or cancel", in.Action)
	}

	out.AltHeld = s.altTab.active
	if fw, ferr := s.Desktop.Foreground(ctx); ferr == nil {
		out.FrontWindow = fw
	}
	s.Logf("alt_tab %s (tabs=%d, reverse=%v, alt_held=%v)", out.Action, out.Tabs, in.Reverse, out.AltHeld)
	return nil, out, nil
}

// stepTab sends one Tab (or Shift+Tab) while checking the stop between repeats.
//
// The chord is canonicalised like every other key path, so the log and the backend agree
// on one spelling per key.
func (s *Server) stepTab(ctx context.Context, chord string, index int) error {
	if index > 0 {
		if err := s.writeGuard("alt_tab next"); err != nil {
			return err
		}
	}
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	return s.Desktop.PressKey(ctx, c.Name)
}

// abandonAltTab lets Alt go after a failure, so a half-finished interaction cannot leave
// the modifier down.
func (s *Server) abandonAltTab(ctx context.Context) {
	alt, err := keyspec.Parse("alt")
	if err != nil {
		s.altTab.active = false
		return
	}
	_ = s.releaseKey(ctx, alt, true)
	s.altTab.active = false
}

// resetAltTab is called by the stop hook so a stop during the switcher clears the
// preset's belief along with the key itself.
func (s *Server) resetAltTab() { s.altTab.active = false }

// AltTabActive reports whether the preset is holding Alt right now.
func (s *Server) AltTabActive() bool { return s.altTab.active }
