//go:build !windows

package manager

import (
	"fmt"

	"winmcp/internal/platform"
	"winmcp/internal/safety"
)

func init() {
	// Off Windows there is no RegisterHotKey, so binding always fails and the
	// manager's failure path is what a Linux test exercises.
	NewBinder = func(state *safety.State, stop, resume string) (Binder, error) {
		return nil, fmt.Errorf("%w: RegisterHotKey is Windows-only", platform.ErrNoHotkeys)
	}
}
