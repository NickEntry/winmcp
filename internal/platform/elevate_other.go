//go:build !windows

package platform

import "errors"

// ErrElevationDeclined mirrors the Windows sentinel so a caller can test for it on any
// platform. Off Windows there is no UAC to decline, and it is never returned.
var ErrElevationDeclined = errors.New("elevation was declined")

// RelaunchElevated reports that there is nothing to relaunch into.
//
// NeedsElevationPrompt and MarkElevationAsked live in elevate.go with no build tag: the
// decision logic is portable, and only the Win32 call is not.
func RelaunchElevated(args []string) error {
	return errors.New("platform: elevation only applies on Windows")
}

// ExePath is where this program lives.
func ExePath() string { return "" }
