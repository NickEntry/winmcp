//go:build windows

package manager

import (
	"winmcp/internal/platform"
	"winmcp/internal/safety"
)

func init() {
	// The real binder is RegisterHotKey on a dedicated message thread. It is
	// installed here rather than imported directly so this package's rebinding
	// logic is testable without a desktop.
	NewBinder = func(state *safety.State, stop, resume string) (Binder, error) {
		return platform.NewHotkeyListener(state, stop, resume)
	}
}
