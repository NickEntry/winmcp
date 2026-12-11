package tools

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/platform"
)

// heldButtons tracks mouse buttons that are currently down.
//
// It lives next to the key registry and for the same reason: a held button is state the
// server owns, so the emergency stop has to be able to let it go. A left button held
// down in a game is not a cosmetic problem — the character keeps attacking, or the
// camera keeps turning, while the person who pressed stop watches a machine that is
// still acting.
type heldButtons struct {
	mu   sync.Mutex
	down map[string]time.Time
}

func newHeldButtons() *heldButtons { return &heldButtons{down: map[string]time.Time{}} }

// press records a button as down. It reports whether this was a new press.
func (h *heldButtons) press(b string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.down[b]; ok {
		return false
	}
	h.down[b] = time.Now()
	return true
}

// release records a button as up and reports whether it was down.
func (h *heldButtons) release(b string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.down[b]; !ok {
		return false
	}
	delete(h.down, b)
	return true
}

// list returns the buttons that are down, with how long each has been.
func (h *heldButtons) list() map[string]time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	out := make(map[string]time.Duration, len(h.down))
	for b, since := range h.down {
		out[b] = now.Sub(since)
	}
	return out
}

// clear empties the set and returns what was in it.
func (h *heldButtons) clear() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.down))
	for b := range h.down {
		out = append(out, b)
	}
	h.down = map[string]time.Time{}
	return out
}

// Buttons returns the held-button registry, creating it on first use.
func (s *Server) Buttons() *heldButtons {
	s.btnOnce.Do(func() {
		if s.buttons == nil {
			s.buttons = newHeldButtons()
		}
	})
	return s.buttons
}

// MouseDownIn are the parameters of mouse_down.
type MouseDownIn struct {
	Button string `json:"button,omitempty" jsonschema:"\"left\" (default), \"right\" or \"middle\""`
}

// MouseDownOut reports the button state.
type MouseDownOut struct {
	Button  string   `json:"button"`
	Already bool     `json:"already_down"`
	Held    []string `json:"held_now"`
}

// MouseDown holds a button down without moving the pointer.
func (s *Server) MouseDown(ctx context.Context, _ *mcp.CallToolRequest, in MouseDownIn) (*mcp.CallToolResult, MouseDownOut, error) {
	if err := s.writeGuard("mouse_down"); err != nil {
		return nil, MouseDownOut{}, err
	}
	b := in.Button
	if b == "" {
		b = "left"
	}
	if err := s.Desktop.MouseDown(ctx, platform.MouseButton(b)); err != nil {
		return nil, MouseDownOut{}, err
	}
	already := !s.Buttons().press(b)
	s.Logf("mouse_down button=%s already=%v", b, already)
	return nil, MouseDownOut{Button: b, Already: already, Held: s.buttonsHeldNames()}, nil
}

// MouseUpIn are the parameters of mouse_up.
type MouseUpIn struct {
	Button string `json:"button,omitempty" jsonschema:"the button to release; omit for left"`
}

// MouseUpOut reports the button state.
type MouseUpOut struct {
	Button  string   `json:"button"`
	WasHeld bool     `json:"was_down"`
	Held    []string `json:"held_now"`
}

// MouseUp releases a button.
//
// Allowed while the emergency stop is engaged, like key_up: releasing is the safe
// direction, and a button stuck down is exactly what a stop is supposed to prevent.
func (s *Server) MouseUp(ctx context.Context, _ *mcp.CallToolRequest, in MouseUpIn) (*mcp.CallToolResult, MouseUpOut, error) {
	b := in.Button
	if b == "" {
		b = "left"
	}
	wasHeld := s.Buttons().release(b)
	// Sent even when the registry has no record: the OS side is what matters, and a stray
	// release is harmless while a missed one is a button held into the next interaction.
	if err := s.Desktop.MouseUp(ctx, platform.MouseButton(b)); err != nil {
		if wasHeld {
			s.Buttons().press(b)
		}
		return nil, MouseUpOut{}, err
	}
	s.Logf("mouse_up button=%s was_down=%v", b, wasHeld)
	return nil, MouseUpOut{Button: b, WasHeld: wasHeld, Held: s.buttonsHeldNames()}, nil
}

// MouseMoveRelativeIn are the parameters of mouse_move_relative.
type MouseMoveRelativeIn struct {
	DX    int `json:"dx" jsonschema:"horizontal delta in pixels; positive moves right. In a game with the pointer captured this is how far the view turns right"`
	DY    int `json:"dy" jsonschema:"vertical delta in pixels; positive moves down. In a game with the pointer captured this is how far the view turns down"`
	Steps int `json:"steps,omitempty" jsonschema:"split the movement into this many events; default 1. Use several for a smooth pan, one for a single flick"`
}

// MouseMoveRelativeOut reports what was sent.
type MouseMoveRelativeOut struct {
	DX    int `json:"dx"`
	DY    int `json:"dy"`
	Steps int `json:"steps"`
}

// MouseMoveRelative moves the pointer by a delta.
//
// This is the motion a 3D game understands. Such a game has taken the pointer — it hides
// the cursor and reads relative movement as "turn the camera" — so an absolute move
// either does nothing it can see or drags the view somewhere it did not ask for.
func (s *Server) MouseMoveRelative(ctx context.Context, _ *mcp.CallToolRequest, in MouseMoveRelativeIn) (*mcp.CallToolResult, MouseMoveRelativeOut, error) {
	if err := s.writeGuard("mouse_move_relative"); err != nil {
		return nil, MouseMoveRelativeOut{}, err
	}
	if in.DX == 0 && in.DY == 0 {
		return nil, MouseMoveRelativeOut{}, fmt.Errorf("dx and dy are both 0, which would move nothing; give the direction you want")
	}
	// A bound far past any real gesture, so a typo ("dx": 99999) fails loudly instead of
	// spinning the view for a second.
	const limit = 4000
	if in.DX < -limit || in.DX > limit || in.DY < -limit || in.DY > limit {
		return nil, MouseMoveRelativeOut{}, fmt.Errorf("dx=%d dy=%d is beyond ±%d; that is a view spin, not a nudge", in.DX, in.DY, limit)
	}
	steps := in.Steps
	if steps <= 0 {
		steps = 1
	}
	if err := s.Desktop.MoveRelative(ctx, in.DX, in.DY, steps); err != nil {
		return nil, MouseMoveRelativeOut{}, err
	}
	s.Logf("mouse_move_relative dx=%d dy=%d steps=%d", in.DX, in.DY, steps)
	return nil, MouseMoveRelativeOut{DX: in.DX, DY: in.DY, Steps: steps}, nil
}

// buttonsHeldNames lists held buttons, sorted.
func (s *Server) buttonsHeldNames() []string {
	held := s.Buttons().list()
	out := make([]string, 0, len(held))
	for b := range held {
		out = append(out, b)
	}
	// Stable order so a test and a log line do not depend on map iteration.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// ReleaseHeldButtons lets go of every mouse button that is down.
func (s *Server) ReleaseHeldButtons() []string {
	names := s.Buttons().clear()
	if len(names) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var released []string
	for _, b := range names {
		if err := s.Desktop.MouseUp(ctx, platform.MouseButton(b)); err != nil {
			s.Logf("releasing held button %q failed: %v", b, err)
			continue
		}
		released = append(released, b)
	}
	if len(released) > 0 {
		s.Logf("released %d held mouse button(s): %v", len(released), released)
	}
	return released
}
