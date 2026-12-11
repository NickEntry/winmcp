//go:build !windows

package platform

// Console reports whether stdin is an interactive console. Off Windows there is no
// desktop to serve, so no caller acts on it; reporting false keeps the launch-mode
// decision out of the way and leaves the error paths a Linux test exercises intact.
func Console() bool { return false }

// PauseForEnter does nothing: there is no console prompt to hold open here.
func PauseForEnter(string) {}
