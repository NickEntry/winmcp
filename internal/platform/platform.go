// Package platform is the seam between the tool layer and the operating
// system.
//
// Everything above it (MCP plumbing, tool schemas, coordinate mapping, the
// emergency-stop rules) is portable and tested on any machine; everything below
// it is Win32. The interface exists so the portable half can be exercised
// without a desktop, and so a tool that forgot to check the stop is caught by a
// test rather than by a person watching the cursor move.
package platform

import (
	"context"
	"errors"
	"image"

	"winmcp/internal/coord"
	"winmcp/internal/watch"
)

// Errors the tool layer turns into specific messages.
var (
	// ErrUnsupported is reported on a platform with no desktop backend.
	ErrUnsupported = errors.New("platform: no desktop backend on this platform")
	// ErrNoHotkeys is reported when the platform cannot bind global hotkeys at
	// all. It is separate from ErrUnsupported because the remedy is different:
	// one means "wrong operating system", the other means "this chord is taken".
	ErrNoHotkeys = errors.New("platform: this build cannot bind global hotkeys")
	// ErrNoPlan is reported when a coordinate was given in model space before
	// any screenshot established what model space is.
	ErrNoPlan = errors.New("platform: no screenshot yet, so model coordinates have no meaning")
	// ErrDragIgnored is reported when a drag completed but the pointer did not end up
	// where it was asked to go, which is what happens when the target has captured the
	// pointer: it ignores absolute positioning, accepts the press and release, and
	// leaves the gesture as a click. The remedy is the relative form.
	ErrDragIgnored = errors.New("platform: the drag was accepted but the pointer did not move to the target")
	// ErrInputBlocked is reported when SendInput reported fewer events than it
	// was given, which is what UIPI does when the target has a higher
	// integrity level. It is an error rather than a silent no-op because a
	// click that did not happen must not look like one that did.
	ErrInputBlocked = errors.New("platform: the system accepted fewer input events than were sent (the target window likely runs at a higher integrity level)")
)

// Monitor describes one display.
type Monitor struct {
	Index       int     `json:"index"`
	Name        string  `json:"name"`
	X           int     `json:"x"`
	Y           int     `json:"y"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	PixelWidth  int     `json:"pixel_width"`
	PixelHeight int     `json:"pixel_height"`
	DPI         int     `json:"dpi"`
	Scale       float64 `json:"scale"`
	Primary     bool    `json:"primary"`
	WorkX       int     `json:"work_x"`
	WorkY       int     `json:"work_y"`
	WorkWidth   int     `json:"work_width"`
	WorkHeight  int     `json:"work_height"`
	Rotation    string  `json:"rotation,omitempty"`
}

// Window is one top-level window that can be captured on its own.
//
// Capturing a window instead of a display is what makes a screenshot usable when the
// thing of interest is one window among several: no cropping by hand, no guessing which
// part of the screen it occupies, and the picture does not change when another window is
// dragged over it.
type Window struct {
	// ID is the handle. It is only valid while the window lives, so it is meant to be
	// used immediately after being listed, not stored.
	ID        uint64 `json:"id"`
	Title     string `json:"title"`
	ClassName string `json:"class_name"`
	AppName   string `json:"app_name,omitempty"`
	PID       int32  `json:"pid"`
	// X, Y, W, H are the window's visible frame, in physical pixels on the virtual
	// screen.
	X, Y, W, H int
	Active     bool `json:"active"`
	Minimized  bool `json:"minimized"`
	// Cloaked is set when DWM is hiding the window — a background UWP app, or a window
	// on another virtual desktop. Such a window usually captures as blank, which looks
	// identical to a failed capture unless it is reported.
	Cloaked bool `json:"cloaked,omitempty"`
}

// Backend names a capture route as reported to the model.
type Backend string

const (
	BackendDuplication Backend = "dxgi"
	BackendGDI         Backend = "gdi"
	BackendNone        Backend = "none"
)

// CaptureRequest is everything a capture is asked for.
//
// It is a struct rather than a parameter list because the list had already grown to
// five positional booleans-and-ints, where a caller swapping two of them gets a
// plausible-looking wrong answer instead of a compile error.
type CaptureRequest struct {
	// MonitorIndex selects the display; -1 means the primary.
	MonitorIndex int
	// MaxEdge is the longest edge of the returned image; 0 keeps native size.
	MaxEdge int
	// Backend is "auto", "dxgi" or "gdi".
	Backend string
	// ShowCursor draws the pointer into the image. It forces GDI.
	ShowCursor bool
	// Grid overlays a labelled coordinate grid, so coordinates can be read off the
	// image instead of estimated.
	Grid bool
	// CursorMark draws a crosshair at the pointer's position. It does NOT force GDI:
	// the position is read separately and the mark is drawn on top, so the capture
	// keeps whichever backend it would have used anyway.
	CursorMark bool
	// CursorZoomRadius is the half-size, in source pixels, of a magnified inset
	// centred on the pointer. 0 disables it.
	CursorZoomRadius int
	// CursorZoomScale multiplies the inset. Defaults to 2 when the radius is set.
	CursorZoomScale int
	// CursorInsetCorner places the inset: "br", "bl", "tr", "tl", "none", or
	// "separate" to return the zoom as its own image instead of pasting it.
	CursorInsetCorner string
	// TileLimit splits the picture into pieces no longer than this on either edge, so
	// a client that shrinks large images cannot destroy the detail. 0 means no split.
	TileLimit int
	// Frame places the picture inside a margin that carries the rulers, the pointer
	// position and a status line, so nothing is drawn over the screen itself.
	Frame bool
}

// Hold is what is pressed for the duration of a drag.
//
// It exists because "drag" is not always a mouse button. Holding the right button and
// moving turns a camera in Genshin's editor; so does holding the middle button, where it
// pans instead. A keyboard chord is the same shape of gesture, and modelling only buttons
// would mean a second tool for the keyboard case.
//
// At most one of Button and Keys is set. Both empty is refused: a drag with nothing held
// is a pointer movement, and mouse_move_relative already does that.
type Hold struct {
	// Button is "left", "right" or "middle".
	Button MouseButton
	// Keys is a chord to hold, e.g. "ctrl" or "shift+alt".
	Keys string
}

// Empty reports whether the hold names nothing.
func (h Hold) Empty() bool { return h.Button == "" && h.Keys == "" }

// Describe renders the hold for a log or a reply.
func (h Hold) Describe() string {
	if h.Button != "" {
		return string(h.Button) + " button"
	}
	if h.Keys != "" {
		return h.Keys
	}
	return "nothing"
}

// WindowCaptureRequest is a capture of one window.
type WindowCaptureRequest struct {
	// ID is the window handle, from [Window.ID].
	ID uint64
	// MaxEdge is the longest edge of the returned image; 0 keeps native size.
	MaxEdge int
}

// Shot is one captured frame.
type Shot struct {
	// Image is the pixels, already composited to opaque RGBA and scaled to the
	// size reported in Width/Height.
	Image image.Image
	// Width and Height are the image's size, which is the model's coordinate
	// space.
	Width, Height int
	// MonitorIndex, MonitorName and Bounds describe what was captured.
	MonitorIndex int
	MonitorName  string
	Bounds       [4]int // x, y, w, h in physical pixels
	// NativeWidth/NativeHeight are the display's size in physical pixels.
	NativeWidth, NativeHeight int
	// Backend is the route that actually ran, and Note explains a fallback.
	Backend Backend
	Note    string
	// Uniform is set when every pixel of the captured frame was identical,
	// which on a real desktop means the capture failed silently.
	Uniform bool
	// CapturedAt is the frame's timestamp, in RFC3339.
	CapturedAt string
	// Plan is the coordinate mapping this image establishes: model pixels in,
	// physical screen pixels out.
	Plan coord.Plan
	// Cursor is the pointer as it was when the mark was drawn, nil when no mark was
	// requested. It is reported separately so a caller gets the exact numbers even
	// when the picture is hard to read.
	Cursor *Cursor
	// Zoom is the magnified view around the pointer, when the caller asked for it as a
	// separate image. Nil otherwise.
	Zoom image.Image
	// Tiles are the pieces the picture was cut into, when a tile limit was given and
	// the picture exceeded it. Empty means the picture was delivered whole.
	Tiles []Tile
}

// MouseButton names a button.
type MouseButton string

const (
	ButtonLeft   MouseButton = "left"
	ButtonRight  MouseButton = "right"
	ButtonMiddle MouseButton = "middle"
)

// Cursor is the pointer's position on the virtual screen.
// Cursor is the pointer's position and what the system says about it.
type Cursor struct {
	X, Y int
	// Visible is whether CURSORINFO reports the cursor as showing. A game that hides
	// the system pointer and draws its own crosshair is indistinguishable from a
	// capture that lost the cursor, unless this is reported.
	Visible bool
	// Suppressed is CURSOR_SUPPRESSED: the pointer is not merely hidden by the
	// application but withheld by the system (a touch session, or a desktop that has
	// no pointer at all). It is separate from Visible because the two mean different
	// things to a reader trying to work out why they cannot see it.
	Suppressed bool
	// Clipped reports that the pointer is confined to a smaller rectangle than the
	// desktop — GetClipCursor's answer, which is a fact rather than an inference.
	//
	// This is the reliable signal that an application has taken the pointer: it calls
	// ClipCursor to stop the pointer leaving its window, and the system records that.
	// A game that pins the pointer to the centre does this; a game that reads raw
	// deltas without clipping does not, and its pointer moves freely.
	Clipped bool
	// ClipX, ClipY, ClipW, ClipH describe the confinement when Clipped is set.
	ClipX, ClipY, ClipW, ClipH int
	// Centred reports that the pointer sits on a monitor's centre pixel, which is where
	// a pointer-pinning application parks it.
	//
	// This is only a hint and it is kept separate from Clipped on purpose: the two
	// answer different questions. A pointer at the centre with no clip is a hand resting
	// there; a pointer anywhere with a clip is an application holding it. Reporting one
	// number for both is how the previous version said "not captured" for a pointer that
	// was visibly pinned.
	Centred bool
}

// Desktop is the OS surface the tools drive.
//
// Every method that moves the pointer or types is a write, and the tool layer
// gates all of them behind the emergency stop before calling. The backend does
// not re-check: one gate, in one place, so there is no second copy of the rule
// to drift.
type Desktop interface {
	// Monitors lists the displays, primary first.
	Monitors(ctx context.Context) ([]Monitor, error)
	// Windows lists the top-level windows that can be captured on their own.
	Windows(ctx context.Context) ([]Window, error)
	// CaptureWindow grabs one window. The result's Plan maps its pixels, so a
	// coordinate read off the picture can be turned into a screen pixel.
	CaptureWindow(ctx context.Context, req WindowCaptureRequest) (*Shot, error)
	// Capture grabs one monitor. It also records the plan that later coordinate
	// conversion uses, so a mouse call can be given image coordinates.
	Capture(ctx context.Context, req CaptureRequest) (*Shot, error)
	// Cursor reads the pointer's virtual-screen position.
	Cursor(ctx context.Context) (Cursor, error)
	// MoveTo moves the pointer to a virtual-screen pixel.
	MoveTo(ctx context.Context, x, y int) error
	// MoveRelative moves the pointer by a delta, the way a hand moves a mouse.
	//
	// This is the only motion that means anything to an application which has taken the
	// pointer: a fullscreen game reads relative movement as "turn the camera", and has no
	// idea where the OS cursor is because it asked the system to stop telling it.
	MoveRelative(ctx context.Context, dx, dy int, steps int) error
	// MouseDown presses a button without moving the pointer.
	MouseDown(ctx context.Context, button MouseButton) error
	// MouseUp releases a button without moving the pointer.
	MouseUp(ctx context.Context, button MouseButton) error
	// ClickAt moves and clicks. count of 0 means 1.
	ClickAt(ctx context.Context, x, y int, button MouseButton, count int) error
	// DragFromTo presses at one point, moves in steps, and releases.
	//
	// It positions the pointer absolutely, so an application that has captured the
	// pointer ignores it entirely: the press and release still arrive and the gesture
	// becomes a click where the pointer already was. It reports ErrDragIgnored when the
	// pointer did not end up at the target.
	DragFromTo(ctx context.Context, fromX, fromY, toX, toY int, button MouseButton, steps int) error
	// DragRelative holds something down, moves by a delta, and releases it.
	//
	// What is held is a Hold, not just a mouse button: a camera drag is a mouse button in
	// one editor and a keyboard chord in another, and both are "press, move, release".
	DragRelative(ctx context.Context, dx, dy int, hold Hold, steps int) error
	// ScrollAt moves to a point and turns the wheel. A positive delta scrolls
	// up (away from the user), matching the tool's documented sign.
	ScrollAt(ctx context.Context, x, y, delta int) error
	// TypeText sends text as Unicode key events.
	TypeText(ctx context.Context, text string) error
	// PressKey sends one chord, e.g. "ctrl+shift+esc": down and up in one batch.
	PressKey(ctx context.Context, chord string) error
	// KeyDown holds a chord down: the modifiers and the key, without the release.
	KeyDown(ctx context.Context, chord string) error
	// KeyUp releases a chord previously held with KeyDown.
	KeyUp(ctx context.Context, chord string) error

	// Foreground names the window that would receive input right now. The tool
	// layer reports it alongside an action so a person reading the log knows
	// where the input went — never what was typed.
	Foreground(ctx context.Context) (string, error)
	// SampleInput reads the last-input tick and the cursor position, for the
	// detector that tells a person's actions from this program's.
	//
	// It is called twice per tool call and never on a timer. See internal/watch for
	// why there is no hook and no polling loop.
	SampleInput(label string) watch.Sample
	// Close releases anything held (capture streams).
	Close() error
}
