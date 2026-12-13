package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/keyspec"
	"winmcp/internal/platform"
)

// MouseMoveIn are the parameters of mouse_move.
type MouseMoveIn struct {
	CaptureFrames
	X          float64 `json:"x" jsonschema:"x coordinate; by default on the last screenshot's image"`
	Y          float64 `json:"y" jsonschema:"y coordinate; by default on the last screenshot's image"`
	CoordSpace string  `json:"coord_space,omitempty" jsonschema:"\"model\" (default, coordinates on the last screenshot) or \"screen\" (physical pixels)"`
	Monitor    *int    `json:"monitor_index,omitempty" jsonschema:"which monitor's screenshot the coordinates refer to; omit for the last one"`

	// Jitter is the sideways tremor along the path, in pixels.
	Jitter float64 `json:"jitter,omitempty" jsonschema:"sideways tremor along the path in pixels, to look like a hand rather than a teleport. Suggested 2-3. 0 is a straight eased move; nothing lands less accurately, the endpoint is exact either way"`
	// DurationMs paces the movement.
	DurationMs int `json:"duration_ms,omitempty" jsonschema:"move over this many milliseconds instead of teleporting. Suggested 250-450. The emergency stop interrupts it between steps"`
	// Steps overrides the number of points.
	Steps int `json:"steps,omitempty" jsonschema:"how many points the path has; omit to derive it from duration_ms at about one per 60Hz frame"`

	// LandingJitter is how far from the target the pointer may end up.
	//
	// A pointer lands on the same pixel every time only if a program put it there. Three
	// pixels of scatter is what aiming looks like, and every real UI tolerates it. Set 0
	// to demand the exact pixel.
	LandingJitter *float64 `json:"landing_jitter,omitempty" jsonschema:"how far from the target the pointer may end up, in pixels. DEFAULT 3: a hand does not land on the same pixel twice, and that scatter is what stops clicks looking synthetic. Set 0 to land exactly"`
}

// MouseMoveOut reports where the pointer went.
type MouseMoveOut struct {
	ScreenX int    `json:"screen_x"`
	ScreenY int    `json:"screen_y"`
	Target  string `json:"target"`
	// LandingErrorPx is how far the pointer actually ended up from the requested point,
	// measured by reading it back. It is reported rather than assumed because the promise
	// is "within 3 pixels", and a promise nobody checks is a hope.
	LandingErrorPx int  `json:"landing_error_px"`
	Humanized      bool `json:"humanized"`
}

// MouseMove moves the pointer.
func (s *Server) MouseMove(ctx context.Context, _ *mcp.CallToolRequest, in MouseMoveIn) (*mcp.CallToolResult, MouseMoveOut, error) {
	if err := s.writeGuard("mouse_move"); err != nil {
		return nil, MouseMoveOut{}, err
	}
	sx, sy, _, err := s.resolve(in.X, in.Y, in.CoordSpace, in.Monitor)
	if err != nil {
		return nil, MouseMoveOut{}, err
	}
	target := s.describeTarget(ctx)
	mo := moveOptions{
		Jitter:     in.Jitter,
		DurationMs: in.DurationMs,
		Steps:      in.Steps,
	}
	if in.LandingJitter != nil {
		mo.LandingRadius = *in.LandingJitter
		mo.landingSet = true
	}
	landed, err := s.movePointer(ctx, sx, sy, mo)
	if err != nil {
		return nil, MouseMoveOut{}, err
	}
	s.Logf("mouse_move screen=(%d,%d) jitter=%.1f duration=%dms landed_err=%dpx target=%q",
		sx, sy, in.Jitter, in.DurationMs, landed, target)
	return nil, MouseMoveOut{
		ScreenX: sx, ScreenY: sy, Target: target,
		LandingErrorPx: landed,
		Humanized:      in.Jitter > 0 || in.DurationMs > 0,
	}, nil
}

// MouseClickIn are the parameters of mouse_click.
type MouseClickIn struct {
	CaptureFrames
	// X and Y are pointers so that leaving them out means "where the pointer already
	// is" rather than "the top-left corner". In a game with the pointer captured, that
	// difference is the whole tool: there is no cursor to aim at, and a coordinate click
	// either does nothing or drags the view away.
	X             *float64 `json:"x,omitempty" jsonschema:"x coordinate on the last screenshot's image; OMIT to click where the pointer already is, which is what a game with the pointer captured needs"`
	Y             *float64 `json:"y,omitempty" jsonschema:"y coordinate on the last screenshot's image; OMIT together with x to click in place"`
	Button        string   `json:"button,omitempty" jsonschema:"\"left\" (default), \"right\" or \"middle\""`
	Clicks        *int     `json:"clicks,omitempty" jsonschema:"1 (default), 2 for a double click, 3 for a triple click"`
	HoldMs        int      `json:"hold_ms,omitempty" jsonschema:"hold the button down for this many milliseconds before releasing. Use 30-80 when a game misses the click: it polls input per frame and a down+up in the same instant can fall between two frames"`
	Jitter        float64  `json:"jitter,omitempty" jsonschema:"sideways tremor along the approach in pixels, suggested 2-3. Only applies when x and y are given"`
	DurationMs    int      `json:"duration_ms,omitempty" jsonschema:"approach the target over this many milliseconds instead of teleporting; suggested 250-450"`
	LandingJitter *float64 `json:"landing_jitter,omitempty" jsonschema:"how far from the target the click may land, in pixels. DEFAULT 3 — aiming has scatter, and a click on the identical pixel every time is the synthetic one. Set 0 to demand the exact pixel"`
	CoordSpace    string   `json:"coord_space,omitempty" jsonschema:"\"model\" (default) or \"screen\""`
	Monitor       *int     `json:"monitor_index,omitempty" jsonschema:"which monitor's screenshot the coordinates refer to"`
}

// MouseClickOut reports what was clicked.
type MouseClickOut struct {
	ScreenX int    `json:"screen_x"`
	ScreenY int    `json:"screen_y"`
	Button  string `json:"button"`
	Clicks  int    `json:"clicks"`
	Target  string `json:"target"`
}

// MouseClick clicks, optionally moving first.
//
// Two shapes, and which one is right depends on whether a cursor exists:
//
//   - With x and y: move there and click. What a desktop wants.
//   - Without: click where the pointer already is. What a 3D game wants, because it has
//     taken the pointer and there is no cursor position to speak of.
//
// hold_ms exists because games poll input once per frame. A down and an up that arrive
// in the same instant can land between two polls, and the click is simply never seen;
// holding for two or three frames makes it visible.
func (s *Server) MouseClick(ctx context.Context, _ *mcp.CallToolRequest, in MouseClickIn) (*mcp.CallToolResult, MouseClickOut, error) {
	if err := s.writeGuard("mouse_click"); err != nil {
		return nil, MouseClickOut{}, err
	}
	button := platform.MouseButton(in.Button)
	if button == "" {
		button = platform.ButtonLeft
	}
	count := 1
	if in.Clicks != nil {
		count = *in.Clicks
	}
	target := s.describeTarget(ctx)

	atCursor := in.X == nil || in.Y == nil
	var sx, sy int
	if atCursor {
		if in.X != nil || in.Y != nil {
			return nil, MouseClickOut{}, fmt.Errorf("x and y must be given together, or both left out to click where the pointer already is")
		}
		if c, err := s.Desktop.Cursor(ctx); err == nil {
			sx, sy = c.X, c.Y
		}
	} else {
		var err error
		sx, sy, _, err = s.resolve(*in.X, *in.Y, in.CoordSpace, in.Monitor)
		if err != nil {
			return nil, MouseClickOut{}, err
		}
	}

	mo := s.clickMoveOptions(in)
	// Scatter is on unless the caller asked for the exact pixel. The atomic single-batch
	// click cannot scatter: it moves to the target and clicks, which by construction lands
	// on the pixel. So "default human" and "one atomic call" are mutually exclusive, and
	// the default wins.
	scatter := !mo.landingSet || mo.LandingRadius > 0
	needsSteps := in.HoldMs > 0 || in.Jitter > 0 || in.DurationMs > 0 || scatter

	switch {
	case atCursor:
		// No movement at all: there is no landing to scatter.
		hold := time.Duration(in.HoldMs) * time.Millisecond
		for i := 0; i < count; i++ {
			if err := s.Desktop.MouseDown(ctx, button); err != nil {
				return nil, MouseClickOut{}, err
			}
			if hold > 0 {
				select {
				case <-time.After(hold):
				case <-ctx.Done():
					_ = s.Desktop.MouseUp(ctx, button)
					return nil, MouseClickOut{}, ctx.Err()
				}
			}
			if err := s.Desktop.MouseUp(ctx, button); err != nil {
				return nil, MouseClickOut{}, err
			}
		}

	case needsSteps:
		// Move first, then click in place: the arrival is what should look like a hand;
		// the button press must land where the pointer actually is.
		if _, err := s.movePointer(ctx, sx, sy, mo); err != nil {
			return nil, MouseClickOut{}, err
		}
		hold := time.Duration(in.HoldMs) * time.Millisecond
		for i := 0; i < count; i++ {
			if err := s.Desktop.MouseDown(ctx, button); err != nil {
				return nil, MouseClickOut{}, err
			}
			if hold > 0 {
				select {
				case <-time.After(hold):
				case <-ctx.Done():
					_ = s.Desktop.MouseUp(ctx, button)
					return nil, MouseClickOut{}, ctx.Err()
				}
			}
			if err := s.Desktop.MouseUp(ctx, button); err != nil {
				return nil, MouseClickOut{}, err
			}
		}

	default:
		// landing_jitter was explicitly 0 and nothing else was asked for: one atomic batch
		// that moves and clicks together, which cannot be interrupted between the two.
		if err := s.Desktop.ClickAt(ctx, sx, sy, button, count); err != nil {
			return nil, MouseClickOut{}, err
		}
	}
	where := fmt.Sprintf("screen=(%d,%d)", sx, sy)
	if atCursor {
		where = fmt.Sprintf("in_place=(%d,%d)", sx, sy)
	}
	s.Logf("mouse_click %s button=%s clicks=%d hold_ms=%d target=%q",
		where, button, count, in.HoldMs, target)
	out := MouseClickOut{ScreenX: sx, ScreenY: sy, Button: string(button), Clicks: count, Target: target}
	return nil, out, nil
}

// MouseDragIn are the parameters of mouse_drag.
type MouseDragIn struct {
	CaptureFrames
	// Absolute form: from_x/from_y and to_x/to_y.
	FromX float64 `json:"from_x,omitempty" jsonschema:"x of the press point (absolute form)"`
	FromY float64 `json:"from_y,omitempty" jsonschema:"y of the press point (absolute form)"`
	ToX   float64 `json:"to_x,omitempty" jsonschema:"x of the release point (absolute form)"`
	ToY   float64 `json:"to_y,omitempty" jsonschema:"y of the release point (absolute form)"`
	// Relative form: dx/dy, which is the only one a captured pointer understands.
	//
	// Pointers so a zero delta is distinguishable from an omitted field: (0,0) is a
	// mistake worth naming, and an omitted dx is a different request entirely.
	DX *int `json:"dx,omitempty" jsonschema:"relative form: horizontal pixels to drag. Use this when the target has captured the pointer (a 3D game): it ignores absolute positioning, so the absolute form silently does nothing there"`
	DY *int `json:"dy,omitempty" jsonschema:"relative form: vertical pixels to drag"`

	// Hold is what to press for the duration of the drag.
	//
	// It is separate from Button because a drag is a shape of gesture, not a mouse
	// action: one editor turns the camera on the right button, another on the middle, and
	// some want a keyboard chord held while the pointer moves.
	Hold *HoldIn `json:"hold,omitempty" jsonschema:"what to hold during a relative drag: {button: \"right\"} or {keys: \"ctrl\"}. Omit for the left button"`

	Button     string `json:"button,omitempty" jsonschema:"\"left\" (default), \"right\" or \"middle\". Shorthand for hold={button:...}; give hold instead when a chord is needed"`
	CoordSpace string `json:"coord_space,omitempty" jsonschema:"\"model\" (default) or \"screen\""`
	Monitor    *int   `json:"monitor_index,omitempty" jsonschema:"which monitor's screenshot the coordinates refer to"`
}

// HoldIn is what a drag presses.
type HoldIn struct {
	Button string `json:"button,omitempty" jsonschema:"\"left\", \"right\" or \"middle\""`
	Keys   string `json:"keys,omitempty" jsonschema:"a key or chord to hold instead of a button, e.g. \"ctrl\" or \"shift+alt\""`
}

// resolveHold turns the two ways of naming what a drag presses into one.
//
// hold is the explicit form; button is the shorthand kept from before hold existed. Giving
// both is refused rather than silently preferring one: they are two answers to the same
// question, and a caller that gave both is confused about which is in effect.
func resolveHold(h *HoldIn, shorthand string) (platform.Hold, error) {
	if h != nil && shorthand != "" {
		return platform.Hold{}, fmt.Errorf("give either hold or button, not both: they are two ways of naming what the drag presses")
	}
	if h != nil {
		if h.Button != "" && h.Keys != "" {
			return platform.Hold{}, fmt.Errorf("hold takes a button or keys, not both: holding a button and a chord at once is a different gesture")
		}
		if h.Button == "" && h.Keys == "" {
			return platform.Hold{}, fmt.Errorf("hold is empty: give {button: \"right\"} or {keys: \"ctrl\"}, or omit it for the left button")
		}
		if h.Keys != "" {
			return platform.Hold{Keys: h.Keys}, nil
		}
		return platform.Hold{Button: platform.MouseButton(h.Button)}, nil
	}
	if shorthand != "" {
		return platform.Hold{Button: platform.MouseButton(shorthand)}, nil
	}
	// Omitted entirely: the left button, which is what a drag means by default.
	return platform.Hold{Button: platform.ButtonLeft}, nil
}

// MouseDragOut reports the drag.
type MouseDragOut struct {
	// DX, DY and Relative are set for the relative form.
	DX       int  `json:"dx,omitempty"`
	DY       int  `json:"dy,omitempty"`
	Relative bool `json:"relative,omitempty"`
	// Hold names what was pressed during a relative drag: "right button", "ctrl".
	Hold        string `json:"hold,omitempty"`
	FromScreenX int    `json:"from_screen_x"`
	FromScreenY int    `json:"from_screen_y"`
	ToScreenX   int    `json:"to_screen_x"`
	ToScreenY   int    `json:"to_screen_y"`
	Button      string `json:"button"`
	Target      string `json:"target"`
}

// MouseDrag presses, moves and releases.
func (s *Server) MouseDrag(ctx context.Context, _ *mcp.CallToolRequest, in MouseDragIn) (*mcp.CallToolResult, MouseDragOut, error) {
	if err := s.writeGuard("mouse_drag"); err != nil {
		return nil, MouseDragOut{}, err
	}
	// Relative form: press, move by a delta, release. This is the only form a target
	// that captured the pointer can act on.
	if in.DX != nil || in.DY != nil {
		if in.FromX != 0 || in.FromY != 0 || in.ToX != 0 || in.ToY != 0 {
			return nil, MouseDragOut{}, fmt.Errorf(
				"give either from_x/from_y and to_x/to_y (absolute), or dx/dy (relative), not both")
		}
		dx, dy := 0, 0
		if in.DX != nil {
			dx = *in.DX
		}
		if in.DY != nil {
			dy = *in.DY
		}
		if dx == 0 && dy == 0 {
			return nil, MouseDragOut{}, fmt.Errorf("dx and dy are both 0, which would drag nothing")
		}
		hold, err := resolveHold(in.Hold, in.Button)
		if err != nil {
			return nil, MouseDragOut{}, err
		}
		target := s.describeTarget(ctx)
		before, _ := s.Desktop.Cursor(ctx)
		if err := s.Desktop.DragRelative(ctx, dx, dy, hold, 0); err != nil {
			return nil, MouseDragOut{}, err
		}
		after, _ := s.Desktop.Cursor(ctx)
		s.Logf("mouse_drag relative d=(%d,%d) from=(%d,%d) to=(%d,%d) hold=%s target=%q",
			dx, dy, before.X, before.Y, after.X, after.Y, hold.Describe(), target)
		return nil, MouseDragOut{
			DX: dx, DY: dy, Relative: true,
			FromScreenX: before.X, FromScreenY: before.Y,
			ToScreenX: after.X, ToScreenY: after.Y,
			Button: string(hold.Button), Hold: hold.Describe(), Target: target,
		}, nil
	}
	fx, fy, _, err := s.resolve(in.FromX, in.FromY, in.CoordSpace, in.Monitor)
	if err != nil {
		return nil, MouseDragOut{}, err
	}
	tx, ty, _, err := s.resolve(in.ToX, in.ToY, in.CoordSpace, in.Monitor)
	if err != nil {
		return nil, MouseDragOut{}, err
	}
	button := platform.MouseButton(in.Button)
	if button == "" {
		button = platform.ButtonLeft
	}
	target := s.describeTarget(ctx)
	if err := s.Desktop.DragFromTo(ctx, fx, fy, tx, ty, button, 0); err != nil {
		// The drag was accepted but the pointer did not arrive. Say what that means and
		// what to do, rather than passing the platform error through: the remedy is a
		// different call, and a caller reading "the pointer did not move" would retry the
		// same thing.
		if errors.Is(err, platform.ErrDragIgnored) {
			return nil, MouseDragOut{}, fmt.Errorf(
				"the drag was accepted but the pointer stayed put, which means the target has captured the pointer "+
					"(a 3D game does this) and ignores absolute positioning. Use the relative form instead: "+
					"mouse_drag(dx=..., dy=...) drags from wherever the pointer is now. Underlying: %w", err)
		}
		return nil, MouseDragOut{}, err
	}
	s.Logf("mouse_drag from=(%d,%d) to=(%d,%d) button=%s coords=%s target=%q",
		fx, fy, tx, ty, button, describeIn(in.CoordSpace), target)
	return nil, MouseDragOut{FromScreenX: fx, FromScreenY: fy, ToScreenX: tx, ToScreenY: ty, Button: string(button), Target: target}, nil
}

// MouseScrollIn are the parameters of mouse_scroll.
type MouseScrollIn struct {
	CaptureFrames
	X          float64 `json:"x" jsonschema:"x of the point to scroll over"`
	Y          float64 `json:"y" jsonschema:"y of the point to scroll over"`
	Delta      int     `json:"delta" jsonschema:"wheel notches; positive scrolls up (away from you), negative scrolls down"`
	CoordSpace string  `json:"coord_space,omitempty" jsonschema:"\"model\" (default) or \"screen\""`
	Monitor    *int    `json:"monitor_index,omitempty" jsonschema:"which monitor's screenshot the coordinates refer to"`
}

// MouseScrollOut reports the scroll.
type MouseScrollOut struct {
	ScreenX int    `json:"screen_x"`
	ScreenY int    `json:"screen_y"`
	Delta   int    `json:"delta"`
	Target  string `json:"target"`
}

// MouseScroll moves and turns the wheel.
func (s *Server) MouseScroll(ctx context.Context, _ *mcp.CallToolRequest, in MouseScrollIn) (*mcp.CallToolResult, MouseScrollOut, error) {
	if err := s.writeGuard("mouse_scroll"); err != nil {
		return nil, MouseScrollOut{}, err
	}
	sx, sy, _, err := s.resolve(in.X, in.Y, in.CoordSpace, in.Monitor)
	if err != nil {
		return nil, MouseScrollOut{}, err
	}
	target := s.describeTarget(ctx)
	if err := s.Desktop.ScrollAt(ctx, sx, sy, in.Delta); err != nil {
		return nil, MouseScrollOut{}, err
	}
	s.Logf("mouse_scroll screen=(%d,%d) delta=%d from=(%s) target=%q",
		sx, sy, in.Delta, describeIn(in.CoordSpace), target)
	return nil, MouseScrollOut{ScreenX: sx, ScreenY: sy, Delta: in.Delta, Target: target}, nil
}

// TypeTextIn are the parameters of type_text.
type TypeTextIn struct {
	CaptureFrames
	Text string `json:"text" jsonschema:"the string to type; any script, including Chinese and emoji"`
}

// TypeTextOut reports how much was typed.
type TypeTextOut struct {
	Chars  int    `json:"chars"`
	Chunks int    `json:"chunks"`
	Target string `json:"target"`
}

// TypeText types a string.
//
// The text is sent in chunks with the stop checked between them. That is what
// makes the plan's "a stop interrupts the operation in progress" true for typing:
// SendInput is synchronous, so the finest granularity available is between calls,
// and one call for a 5000-character string would ignore a stop for seconds.
func (s *Server) TypeText(ctx context.Context, _ *mcp.CallToolRequest, in TypeTextIn) (*mcp.CallToolResult, TypeTextOut, error) {
	if err := s.writeGuard("type_text"); err != nil {
		return nil, TypeTextOut{}, err
	}
	if in.Text == "" {
		return nil, TypeTextOut{}, fmt.Errorf("text is empty; nothing to type")
	}
	target := s.describeTarget(ctx)
	chunks := splitRunes(in.Text, MaxTextChunk)
	for i, chunk := range chunks {
		// Re-check before every chunk: this is the interruption point.
		if err := s.State.BeforeWrite("type_text"); err != nil {
			s.Logf("type_text interrupted after %d of %d chunks target=%q", i, len(chunks), target)
			return nil, TypeTextOut{}, fmt.Errorf("typing stopped after %d of %d chunks: %w", i, len(chunks), err)
		}
		if err := s.Desktop.TypeText(ctx, chunk); err != nil {
			return nil, TypeTextOut{}, err
		}
	}
	// The log records the length and the target, never the text itself.
	s.Logf("type_text chars=%d chunks=%d target=%q", len([]rune(in.Text)), len(chunks), target)
	return nil, TypeTextOut{Chars: len([]rune(in.Text)), Chunks: len(chunks), Target: target}, nil
}

// PressKeyIn are the parameters of press_key.
type PressKeyIn struct {
	CaptureFrames
	Key string `json:"key" jsonschema:"one chord, e.g. \"ctrl+shift+esc\", \"alt+f4\", \"enter\", \"win+r\"" `
}

// PressKeyOut reports the chord that was sent.
type PressKeyOut struct {
	Key    string `json:"key"`
	Target string `json:"target"`
}

// PressKey sends one chord.
//
// The chord is parsed BEFORE the stop check and then compared against the
// emergency bindings, because of a hole a RegisterHotKey design otherwise leaves
// wide open: the system delivers WM_HOTKEY for injected input exactly as it does
// for a person's fingers. Without this refusal, the AI could call
// press_key("ctrl+alt+home") and clear the stop it is not allowed to clear —
// making the whole mechanism decorative in the one scenario it exists for.
//
// The comparison is against the CURRENT bindings, read from the live config, so a
// person changing the chords moves the refusal with them.
func (s *Server) PressKey(ctx context.Context, _ *mcp.CallToolRequest, in PressKeyIn) (*mcp.CallToolResult, PressKeyOut, error) {
	if strings.TrimSpace(in.Key) == "" {
		return nil, PressKeyOut{}, fmt.Errorf("key is empty; pass one chord such as \"ctrl+shift+esc\"")
	}
	chord, err := keyspec.Parse(in.Key)
	if err != nil {
		return nil, PressKeyOut{}, err
	}
	if role, reserved := s.isReserved(chord); reserved {
		s.Logf("press_key refused: %q is the emergency %s chord", chord.Name, role)
		return nil, PressKeyOut{}, fmt.Errorf(
			"%q is the emergency %s chord and cannot be synthesised: the system delivers a global hotkey "+
				"for injected input too, so sending it would clear the stop from inside a tool. "+
				"Ask the person to press it, or to change it in the control panel if it clashes with something you need.",
			chord.Name, role)
	}
	if err := s.writeGuard("press_key"); err != nil {
		return nil, PressKeyOut{}, err
	}
	target := s.describeTarget(ctx)
	if err := s.Desktop.PressKey(ctx, in.Key); err != nil {
		return nil, PressKeyOut{}, err
	}
	s.Logf("press_key key=%q target=%q", in.Key, target)
	return nil, PressKeyOut{Key: in.Key, Target: target}, nil
}

// splitRunes splits a string into chunks of at most n runes, never breaking a
// character in half. Chunking by byte would cut a multi-byte character across two
// SendInput calls and deliver two half-characters.
func splitRunes(s string, n int) []string {
	if n <= 0 {
		return []string{s}
	}
	runes := []rune(s)
	if len(runes) <= n {
		return []string{s}
	}
	out := make([]string, 0, (len(runes)+n-1)/n)
	for start := 0; start < len(runes); start += n {
		end := start + n
		if end > len(runes) {
			end = len(runes)
		}
		out = append(out, string(runes[start:end]))
	}
	return out
}

// describeIn names the coordinate space in a log line, so a person reading it
// knows whether the numbers came from a screenshot or were given as pixels.
func describeIn(space string) string {
	if space == "screen" {
		return "screen"
	}
	return "model"
}
