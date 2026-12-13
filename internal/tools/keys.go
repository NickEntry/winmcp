package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/keyboard"
	"winmcp/internal/keyspec"
	"winmcp/internal/safety"
)

// KeyDownIn are the parameters of key_down.
type KeyDownIn struct {
	CaptureFrames
	Key string `json:"key" jsonschema:"one chord to hold down, e.g. \"w\", \"shift+w\", \"ctrl\". It stays down until key_up, a script ends, or the emergency stop fires"`
}

// KeyDownOut reports what is now held.
type KeyDownOut struct {
	Key     string   `json:"key"`
	Already bool     `json:"already_held"`
	Held    []string `json:"held_now"`
	Target  string   `json:"target"`
	Hint    string   `json:"hint,omitempty"`
}

// KeyDown holds a chord down.
//
// Holding is a state change that outlives the call, so it is refused while the stop is
// engaged exactly like every other write. The registry is what makes the release
// reliable: the stop releases everything, so a held key can never survive the one
// thing that is supposed to stop it.
func (s *Server) KeyDown(ctx context.Context, _ *mcp.CallToolRequest, in KeyDownIn) (*mcp.CallToolResult, KeyDownOut, error) {
	if err := s.writeGuard("key_down"); err != nil {
		return nil, KeyDownOut{}, err
	}
	if strings.TrimSpace(in.Key) == "" {
		return nil, KeyDownOut{}, fmt.Errorf("key is empty; pass one chord such as \"w\" or \"shift+w\"")
	}
	c, err := keyspec.Parse(in.Key)
	if err != nil {
		return nil, KeyDownOut{}, err
	}
	if role, reserved := s.isReserved(c); reserved {
		s.Logf("key_down refused: %q is the emergency %s chord", c.Name, role)
		return nil, KeyDownOut{}, fmt.Errorf(
			"%q is the emergency %s chord and cannot be synthesised: the system delivers a global hotkey "+
				"for injected input too. Ask the person to press it.", c.Name, role)
	}

	target := s.describeTarget(ctx)
	already := s.HeldKeys().Has(c)
	if err := s.holdKey(ctx, c); err != nil {
		return nil, KeyDownOut{}, err
	}
	s.Logf("key_down key=%q already=%v target=%q", c.Name, already, target)

	out := KeyDownOut{
		Key:     c.Name,
		Already: already,
		Held:    s.HeldKeys().Names(),
		Target:  target,
	}
	if !already {
		out.Hint = "held until key_up; the emergency stop also releases it"
	}
	return nil, out, nil
}

// KeyUpIn are the parameters of key_up.
type KeyUpIn struct {
	CaptureFrames
	Key string `json:"key" jsonschema:"the chord to release, spelled as it was held"`
}

// KeyUpOut reports what remains held.
type KeyUpOut struct {
	Key     string   `json:"key"`
	WasHeld bool     `json:"was_held"`
	Held    []string `json:"held_now"`
	Target  string   `json:"target"`
	// AltTabCleared is set when this release also dropped the alt_tab preset's
	// belief that it is holding Alt. Without that, the next action=open would be
	// silently downgraded to "step", which looks like a broken switcher.
	AltTabCleared bool `json:"alt_tab_cleared,omitempty"`
}

// KeyUp releases a chord.
//
// It is deliberately NOT gated by the emergency stop. Releasing is the safe direction:
// blocking it would leave a key down at exactly the moment the machine is supposed to
// stop responding, which is the worst possible time for a stuck key.
func (s *Server) KeyUp(ctx context.Context, _ *mcp.CallToolRequest, in KeyUpIn) (*mcp.CallToolResult, KeyUpOut, error) {
	if strings.TrimSpace(in.Key) == "" {
		return nil, KeyUpOut{}, fmt.Errorf("key is empty; pass the chord you held")
	}
	c, err := keyspec.Parse(in.Key)
	if err != nil {
		return nil, KeyUpOut{}, err
	}
	wasHeld := s.HeldKeys().Has(c)
	target := s.describeTarget(ctx)
	if err := s.releaseKey(ctx, c, wasHeld); err != nil {
		return nil, KeyUpOut{}, err
	}
	// Releasing Alt by hand ends the switcher interaction, so the preset must stop
	// believing it owns Alt. Two places recorded the same fact — the key registry and
	// altTab.active — and only the registry was updated here. The result was a server
	// that had let go of Alt while still answering "already holding it", so the next
	// action=open was downgraded to a single step with tabs_total=0, which reads
	// exactly like "Alt+Tab does not work".
	cleared := false
	if isAltKey(c) && s.altTab.active {
		s.altTab.active = false
		cleared = true
	}
	s.Logf("key_up key=%q was_held=%v alt_tab_cleared=%v target=%q", c.Name, wasHeld, cleared, target)
	return nil, KeyUpOut{Key: c.Name, WasHeld: wasHeld, Held: s.HeldKeys().Names(), Target: target, AltTabCleared: cleared}, nil
}

// isAltKey reports whether a chord is Alt itself (either hand, or the generic VK),
// with no other modifier in play.
//
// It is what decides whether a manual key_up also ends the alt_tab interaction: a
// person releasing Alt has ended it, whether or not they meant to.
func isAltKey(c keyspec.Chord) bool {
	if c.Mods != 0 {
		return false
	}
	switch c.VK {
	case 0x12, 0xA4, 0xA5: // VK_MENU, VK_LMENU, VK_RMENU
		return true
	}
	return false
}

// holdKey presses a chord down and records it.
//
// Both the tool and the script runner go through here, so a key held by a script is in
// the same registry the stop drains. Two paths that each kept their own list would be
// two chances to leave a key down.
func (s *Server) holdKey(ctx context.Context, c keyspec.Chord) error {
	if err := s.Desktop.KeyDown(ctx, c.Name); err != nil {
		return err
	}
	s.HeldKeys().Hold(c, time.Now())
	return nil
}

// releaseKey lets a chord go and forgets it.
//
// The key-up is sent even when the registry has no record: the OS side is what matters,
// and a stray release is harmless while a missed one is a stuck key. If the send fails
// and the key had been tracked, it is put back so the stop can try again.
func (s *Server) releaseKey(ctx context.Context, c keyspec.Chord, wasHeld bool) error {
	s.HeldKeys().Release(c)
	if err := s.Desktop.KeyUp(ctx, c.Name); err != nil {
		if wasHeld {
			s.HeldKeys().Hold(c, time.Now())
		}
		return err
	}
	return nil
}

// refuseReserved rejects a chord that names one of the emergency bindings.
//
// Shared by press_key, key_down and the script runner: a script that pressed the resume
// chord would be a way around the one rule this project will not bend.
func (s *Server) refuseReserved(chord string) error {
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	if role, reserved := s.isReserved(c); reserved {
		s.Logf("refused %q: it is the emergency %s chord", c.Name, role)
		return fmt.Errorf("%q is the emergency %s chord and cannot be synthesised: the system delivers a "+
			"global hotkey for injected input too. Ask the person to press it.", c.Name, role)
	}
	return nil
}

// KeysHeldIn has no parameters.
type KeysHeldIn struct{}

// HeldKey is one key that is down.
type HeldKey struct {
	Key        string `json:"key"`
	HeldForSec int    `json:"held_for_sec"`
}

// KeysHeldOut lists what is down.
type KeysHeldOut struct {
	Held  []HeldKey `json:"held"`
	Count int       `json:"count"`
}

// KeysHeld reports the chords currently held.
//
// Read-only and allowed while stopped, for the same reason screenshots are: after a
// stop, the first question is whether anything is still down.
func (s *Server) KeysHeld(_ context.Context, _ *mcp.CallToolRequest, _ KeysHeldIn) (*mcp.CallToolResult, KeysHeldOut, error) {
	now := time.Now()
	held := s.HeldKeys().Held()
	out := KeysHeldOut{Held: make([]HeldKey, 0, len(held)), Count: len(held)}
	for _, h := range held {
		out.Held = append(out.Held, HeldKey{
			Key:        h.Chord.Name,
			HeldForSec: int(now.Sub(h.Since).Seconds()),
		})
	}
	return nil, out, nil
}

// ReleaseHeldKeys lets go of everything currently down and reports what it was.
//
// This is what the emergency stop calls, and what shutdown calls. It is a method on the
// tool server rather than on the registry so it can also send the key-up events; the
// registry alone could only forget.
func (s *Server) ReleaseHeldKeys() []string {
	chords := s.HeldKeys().ReleaseAll()
	if len(chords) == 0 {
		return nil
	}
	released := make([]string, 0, len(chords))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, c := range chords {
		if err := s.Desktop.KeyUp(ctx, c.Name); err != nil {
			s.Logf("releasing held key %q failed: %v", c.Name, err)
			continue
		}
		released = append(released, c.Name)
	}
	if len(released) > 0 {
		s.Logf("released %d held key(s): %v", len(released), released)
	}
	return released
}

// WireStopReleasesKeys wires the emergency stop to the registry.
//
// It is the whole reason the registry exists: a held key that survives the stop is a
// machine that keeps acting after the person told it to stop.
func (s *Server) WireStopReleasesKeys() {
	if s.State == nil {
		return
	}
	s.State.SetStopHook(func(source safety.StopSource) {
		// One call does all of it: cancel the running script and wait for it to
		// return, drop the alt_tab belief, release every held key and button.
		//
		// The script has to go first. Releasing W while a script is between steps
		// only means the script presses W again on its next step, and the person who
		// pressed stop watches the character keep walking — the exact failure the
		// stop exists to prevent.
		released := s.Settle("emergency stop (" + string(source) + ")")
		if len(released) > 0 {
			s.Logf("emergency stop (%s) released: %v", source, released)
		}
	})
}

// HeldKeys returns the registry, creating it on first use so Server stays constructible
// without a separate init step.
func (s *Server) HeldKeys() *keyboard.Registry {
	s.heldOnce.Do(func() {
		if s.held == nil {
			s.held = keyboard.New()
		}
	})
	return s.held
}
