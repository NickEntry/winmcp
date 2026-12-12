//go:build !windows

package platform

import (
	"context"

	"winmcp/internal/watch"
)

// unsupported is the backend on every non-Windows platform. It reports the
// sentinel rather than pretending, so `go test ./...` on Linux exercises the
// tool layer's error paths instead of its Win32 paths.
type unsupported struct{}

// New returns the platform backend.
func New() (Desktop, error) { return unsupported{}, nil }

func (unsupported) Monitors(context.Context) ([]Monitor, error) { return nil, ErrUnsupported }
func (unsupported) Windows(context.Context) ([]Window, error)   { return nil, ErrUnsupported }
func (unsupported) CaptureWindow(context.Context, WindowCaptureRequest) (*Shot, error) {
	return nil, ErrUnsupported
}
func (unsupported) Capture(context.Context, CaptureRequest) (*Shot, error) {
	return nil, ErrUnsupported
}
func (unsupported) Cursor(context.Context) (Cursor, error) { return Cursor{}, ErrUnsupported }
func (unsupported) MoveTo(context.Context, int, int) error { return ErrUnsupported }
func (unsupported) ClickAt(context.Context, int, int, MouseButton, int) error {
	return ErrUnsupported
}
func (unsupported) DragFromTo(context.Context, int, int, int, int, MouseButton, int) error {
	return ErrUnsupported
}
func (unsupported) DragRelative(context.Context, int, int, MouseButton, int) error {
	return ErrUnsupported
}
func (unsupported) ScrollAt(context.Context, int, int, int) error { return ErrUnsupported }
func (unsupported) TypeText(context.Context, string) error        { return ErrUnsupported }
func (unsupported) PressKey(context.Context, string) error        { return ErrUnsupported }
func (unsupported) KeyDown(context.Context, string) error         { return ErrUnsupported }
func (unsupported) KeyUp(context.Context, string) error           { return ErrUnsupported }
func (unsupported) Foreground(context.Context) (string, error)    { return "", ErrUnsupported }
func (unsupported) Close() error                                  { return nil }

// SampleInput has no source outside Windows, so it reports nothing rather than
// inventing activity. A detector that cannot read must say "no data", not "all clear":
// the second would teach a model that the absence of a note means nobody touched the
// machine, when it means nothing was watching.
func (unsupported) SampleInput(string) watch.Sample { return watch.Sample{} }

func (unsupported) MoveRelative(context.Context, int, int, int) error { return ErrUnsupported }
func (unsupported) MouseDown(context.Context, MouseButton) error      { return ErrUnsupported }
func (unsupported) MouseUp(context.Context, MouseButton) error        { return ErrUnsupported }
