//go:build !windows

package platform

import "fmt"

// HotkeyListener does not exist off Windows: there is no RegisterHotKey to bind
// to. The type is still declared so main.go compiles and reports a useful error
// instead of failing to build on the machine where the tests run.
type HotkeyListener struct {
	Stop, Resume string
}

// NewHotkeyListener reports that hotkeys need Windows.
func NewHotkeyListener(state any, stop, resume string) (*HotkeyListener, error) {
	return nil, fmt.Errorf("%w: RegisterHotKey is Windows-only, so this build has no emergency stop and refuses to serve tools", ErrNoHotkeys)
}

// Chords reports the chords it was asked for.
func (h *HotkeyListener) Chords() (stop, resume string) { return h.Stop, h.Resume }

// Start reports that hotkeys need Windows.
func (h *HotkeyListener) Start() error {
	return fmt.Errorf("%w: RegisterHotKey is Windows-only", ErrNoHotkeys)
}

// Close is a no-op.
func (h *HotkeyListener) Close() error { return nil }
