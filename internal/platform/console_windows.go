//go:build windows

package platform

import (
	"bufio"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// Console handle and file-type constants.
const (
	stdInputHandle = ^uintptr(9) // -10, STD_INPUT_HANDLE
)

// Console reports whether this process has an interactive console on stdin.
//
// It exists to tell the two launch paths apart, because they need opposite
// behaviour:
//
//   - An MCP client starts the server with stdin as a PIPE. The protocol runs
//     over that pipe, and the process lives until the client closes it.
//   - A person double-clicking the exe gets a console (FILE_TYPE_CHAR). There is
//     no client, so the JSON-RPC stream is a person's keyboard: serving MCP there
//     is meaningless, and the process used to exit the moment stdin was read,
//     which looked like "it generated the config and died".
//
// GetConsoleMode rather than GetFileType: a console and a NUL device both report
// FILE_TYPE_CHAR, so the file-type check would call a client that redirects stdin
// from NUL "interactive". GetConsoleMode succeeds only on a real console screen
// buffer, which is the actual question.
func Console() bool {
	h, err := windows.GetStdHandle(windows.STD_INPUT_HANDLE)
	if err != nil || h == windows.InvalidHandle {
		return false
	}
	var mode uint32
	return windows.GetConsoleMode(h, &mode) == nil
}

// consoleMu serialises the prompt so two goroutines cannot interleave reads.
var consoleMu chan struct{}

func init() { consoleMu = make(chan struct{}, 1) }

// PauseForEnter prints a prompt and waits for a line of input, so an error that
// would otherwise vanish with a double-clicked window stays on screen long
// enough to read.
func PauseForEnter(prompt string) {
	if !Console() {
		return
	}
	select {
	case consoleMu <- struct{}{}:
	default:
		// Another prompt is already waiting; do not queue a second.
		return
	}
	defer func() { <-consoleMu }()
	fmt.Fprint(os.Stderr, prompt)
	// A read error here means the console went away, which is not worth
	// reporting: the process is about to exit anyway.
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}
