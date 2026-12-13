//go:build windows

package platform

// Relaunching this program elevated.
//
// # Why this is not automatic
//
// Windows' UIPI silently discards input that a lower-integrity process injects into a
// higher-integrity window: SendInput reports the events as inserted, they vanish on
// delivery, and a click that did nothing looks exactly like one that worked. A game with an
// anti-cheat driver runs elevated, so a normal-user server can screenshot it and cannot
// click it — which is the single most confusing failure this program can have.
//
// # Why it asks
//
// A UAC prompt is a modal interruption the person did not necessarily expect, and this
// program is often started by an MCP client rather than by a double-click. Relaunching
// elevated without asking would put a consent dialog on screen every time a client
// reconnects. So it happens once, only when a person asked for it — see --elevate and the
// first-run notice.
//
// # How
//
// ShellExecuteEx with the "runas" verb: the shell shows the consent dialog, and the new
// process gets a full token. The original exits, because two servers driving one pointer is
// a race rather than a feature.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var shell32 = windows.NewLazySystemDLL("shell32.dll")

var procShellExecuteExW = shell32.NewProc("ShellExecuteExW")

// shellExecuteInfo mirrors SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	CbSize       uint32
	FMask        uint32
	Hwnd         uintptr
	LpVerb       *uint16
	LpFile       *uint16
	LpParameters *uint16
	LpDirectory  *uint16
	NShow        int32
	HInstApp     uintptr
	LpIDList     uintptr
	LpClass      *uint16
	HkeyClass    windows.Handle
	DwHotKey     uint32
	HIcon        windows.Handle
	HProcess     windows.Handle
}

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	swShowNormal          = 1
)

// RelaunchElevated starts a new copy of this program with the arguments given, asking the
// shell for elevation, and returns once the new process has been created.
//
// The caller is expected to exit afterwards. If it does not, two servers will be reading
// and writing the same desktop.
func RelaunchElevated(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot locate this executable: %w", err)
	}
	// The working directory is preserved: a relative config path or a script library
	// beside the exe must resolve the same way in the elevated copy.
	dir, _ := os.Getwd()

	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	// Arguments are joined into one string, which is what the shell takes. Each is quoted
	// because a path with a space would otherwise split into two arguments — and the
	// elevated copy would then see different arguments than the one that started it.
	params, err := windows.UTF16PtrFromString(quoteArgs(args))
	if err != nil {
		return err
	}
	dirPtr, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}

	var info shellExecuteInfo
	info.CbSize = uint32(unsafe.Sizeof(info))
	info.FMask = seeMaskNoCloseProcess | seeMaskNoAsync
	info.LpVerb = verb
	info.LpFile = file
	info.LpParameters = params
	info.LpDirectory = dirPtr
	info.NShow = swShowNormal

	r, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		// ERROR_CANCELLED (1223) is the person declining the UAC prompt. It is not a
		// failure to report as a bug: it is an answer, and the caller should say so plainly.
		if errno, ok := callErr.(syscall.Errno); ok && errno == 1223 {
			return ErrElevationDeclined
		}
		return fmt.Errorf("ShellExecuteEx(runas): %w", callErr)
	}
	if info.HProcess != 0 {
		windows.CloseHandle(info.HProcess)
	}
	return nil
}

// ErrElevationDeclined is returned when the person said no to the UAC prompt.
var ErrElevationDeclined = fmt.Errorf("elevation was declined")

// quoteArgs joins arguments into the single command line the shell expects.
func quoteArgs(args []string) string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"") {
			// Escape embedded quotes the way the C runtime's parser expects: backslash-
			// quote pairs, then wrap.
			escaped := strings.ReplaceAll(a, `"`, `\"`)
			out = append(out, `"`+escaped+`"`)
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// ExePath is where this program lives, for a caller that needs to name it.
func ExePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}
