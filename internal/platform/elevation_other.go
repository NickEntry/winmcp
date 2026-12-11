//go:build !windows

package platform

// Elevated reports whether this process runs elevated. Off Windows there is no UAC
// and no UIPI, so the answer that keeps callers honest is false.
func Elevated() bool { return false }
