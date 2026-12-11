//go:build windows

package platform

import "golang.org/x/sys/windows"

// Elevated reports whether this process runs with an elevated token.
//
// It matters more than it looks. Windows' UIPI silently discards input that a
// lower-integrity process injects into a higher-integrity window — SendInput still
// reports the events as inserted, and they vanish on delivery. A game with an
// anti-cheat driver runs elevated, so a normal-user server can screenshot it and
// cannot click it. There is no error to report at the point of failure, which is why
// this has to be declared up front instead.
func Elevated() bool {
	proc, err := windows.GetCurrentProcess()
	if err != nil {
		return false
	}
	var token windows.Token
	if err := windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}
