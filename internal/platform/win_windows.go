//go:build windows

package platform

// Win32 bindings the capture package does not carry.
//
// Everything here is bound off golang.org/x/sys/windows' lazy DLLs rather than
// cgo, so the result still links with CGO_ENABLED=0 and depends on nothing but
// system DLLs. The capture and window-enumeration surface comes from
// go-mswin/screencapture; this file adds the input side (SendInput), the hotkey
// side (RegisterHotKey) and the pointer queries.

import (
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	// kernel32 is bound for GetTickCount only. It is the same clock GetLastInputInfo
	// reports, which is what lets a SendInput be bracketed and attributed without a
	// hook.
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	// user32.dll
	procSendInput          = user32.NewProc("SendInput")
	procGetCursorPos       = user32.NewProc("GetCursorPos")
	procRegisterHotKey     = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey   = user32.NewProc("UnregisterHotKey")
	procGetMessageW        = user32.NewProc("GetMessageW")
	procPostThreadMessageW = user32.NewProc("PostThreadMessageW")
	procGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	procGetForegroundWnd   = user32.NewProc("GetForegroundWindow")
	procGetWindowTextW     = user32.NewProc("GetWindowTextW")
	procGetWindowTextLenW  = user32.NewProc("GetWindowTextLengthW")
	procGetClassNameW      = user32.NewProc("GetClassNameW")
	procGetWindowThreadPID = user32.NewProc("GetWindowThreadProcessId")
	procMapVirtualKeyW     = user32.NewProc("MapVirtualKeyW")
	// GetLastInputInfo is the input detector's only source of "when was the last
	// input". It is a read: nothing is installed, nothing is per-process, and it
	// appears in no hook list. See internal/watch.
	procGetLastInputInfo = user32.NewProc("GetLastInputInfo")
	// GetCursorInfo reports whether the cursor is showing and whether the system has
	// suppressed it. A read: nothing installed, nothing injected.
	procGetCursorInfo = user32.NewProc("GetCursorInfo")
	// GetClipCursor reports the rectangle the pointer is confined to. It is how an
	// application that took the pointer is detected: it calls ClipCursor, and the system
	// remembers. A read: nothing installed, nothing changed.
	procGetClipCursor = user32.NewProc("GetClipCursor")
	// GetTickCount comes from kernel32, and is the clock SendInput's effects are
	// stamped with, so a send can be bracketed and attributed.
	procGetTickCount = kernel32.NewProc("GetTickCount")
)

// GetCurrentThreadId is NOT bound here.
//
// It lives in kernel32 — it is an export of the process/thread group, not of the
// window manager — and golang.org/x/sys/windows already wraps it as
// windows.GetCurrentThreadId. This file used to bind it to user32, which a
// LazyProc does not forgive: Call resolves through mustFind, which panicked with
// "Failed to find GetCurrentThreadId procedure in user32.dll" and took the whole
// process down from inside the hotkey goroutine, printing a Go stack trace instead
// of a message a person could act on.
//
// The lesson is not "call the right DLL", it is "do not hand-bind what the
// standard binding already provides". Every remaining binding in this file is a
// user32 export, because that is the part x/sys does not wrap.

// requiredProcs is every binding this file needs, with the module it must come
// from. They are resolved eagerly by [VerifyBindings] before anything is served.
//
// The table exists because a LazyProc is lazy in the worst way: a wrong module or
// a missing export is not noticed at link time, not at first use, but as a panic
// inside whatever goroutine happened to call it first. That is exactly what
// happened with GetCurrentThreadId — the process printed a Go stack trace and died
// before it could say "the hotkey could not be bound".
var requiredProcs = []struct {
	module string
	name   string
	proc   *windows.LazyProc
}{
	{"user32.dll", "SendInput", procSendInput},
	{"user32.dll", "GetCursorPos", procGetCursorPos},
	{"user32.dll", "RegisterHotKey", procRegisterHotKey},
	{"user32.dll", "UnregisterHotKey", procUnregisterHotKey},
	{"user32.dll", "GetMessageW", procGetMessageW},
	{"user32.dll", "PostThreadMessageW", procPostThreadMessageW},
	{"user32.dll", "GetSystemMetrics", procGetSystemMetrics},
	{"user32.dll", "GetForegroundWindow", procGetForegroundWnd},
	{"user32.dll", "GetWindowTextW", procGetWindowTextW},
	{"user32.dll", "GetWindowTextLengthW", procGetWindowTextLenW},
	{"user32.dll", "GetClassNameW", procGetClassNameW},
	{"user32.dll", "GetWindowThreadProcessId", procGetWindowThreadPID},
	{"user32.dll", "MapVirtualKeyW", procMapVirtualKeyW},
	{"user32.dll", "GetLastInputInfo", procGetLastInputInfo},
	{"user32.dll", "GetCursorInfo", procGetCursorInfo},
	{"user32.dll", "GetClipCursor", procGetClipCursor},
	{"kernel32.dll", "GetTickCount", procGetTickCount},
}

// VerifyBindings resolves every required export without calling it, and reports
// what is missing and from which module.
//
// Find on a LazyProc returns an error; Call panics. This is the difference between
// "user32.dll has no GetCurrentThreadId" arriving as a sentence and arriving as a
// stack trace.
func VerifyBindings() error {
	type missing struct{ module, name, why string }
	var bad []missing
	for _, r := range requiredProcs {
		if err := r.proc.Find(); err != nil {
			bad = append(bad, missing{r.module, r.name, err.Error()})
		}
	}
	if len(bad) == 0 {
		return nil
	}
	parts := make([]string, 0, len(bad))
	for _, b := range bad {
		parts = append(parts, fmt.Sprintf("%s from %s (%s)", b.name, b.module, b.why))
	}
	return fmt.Errorf("platform: these Windows functions are missing: %s. "+
		"This build needs Windows 10 or later on amd64 or arm64", strings.Join(parts, "; "))
}

const (
	// Input event types.
	inputMouse    = 0
	inputKeyboard = 1

	// Mouse flags.
	mouseMove        = 0x0001
	mouseLeftDown    = 0x0002
	mouseLeftUp      = 0x0004
	mouseRightDown   = 0x0008
	mouseRightUp     = 0x0010
	mouseMiddleDown  = 0x0020
	mouseMiddleUp    = 0x0040
	mouseWheel       = 0x0800
	mouseHWheel      = 0x1000
	mouseAbsolute    = 0x8000
	mouseVirtualDesk = 0x4000

	// Keyboard flags.
	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004
	keyScan     = 0x0008

	// Hotkey flags.
	modAlt      = 0x0001
	modCtrl     = 0x0002
	modShift    = 0x0004
	modWin      = 0x0008
	modNoRepeat = 0x4000

	// Message and system-metric constants.
	wmHotkey = 0x0312
	wmQuit   = 0x0012

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCMonitors       = 80

	wheelDelta = 120
)

// winMouseInput mirrors MOUSEINPUT.
type winMouseInput struct {
	Dx, Dy    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// winKeybdInput mirrors KEYBDINPUT.
type winKeybdInput struct {
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// winInput mirrors INPUT, whose second field is a union. The union is held as
// a raw byte block of the largest member's size (MOUSEINPUT, 32 bytes once
// ULONG_PTR alignment is applied) and filled through a pointer, which is how
// the C union is meant to be used and keeps Go from inventing its own layout.
type winInput struct {
	Type  uint32
	_     uint32
	Union [32]byte
}

func init() {
	// The struct layout is a hard ABI contract: if it is wrong, SendInput reads
	// garbage and reports success. Refuse to run rather than click the wrong
	// thing.
	if got := unsafe.Sizeof(winInput{}); got != 40 {
		panic(fmt.Sprintf("platform: INPUT is %d bytes, want 40; the SendInput layout is wrong", got))
	}
	if got := unsafe.Sizeof(winMouseInput{}); got != 32 {
		panic(fmt.Sprintf("platform: MOUSEINPUT is %d bytes, want 32", got))
	}
	if got := unsafe.Sizeof(winKeybdInput{}); got != 24 {
		panic(fmt.Sprintf("platform: KEYBDINPUT is %d bytes, want 24", got))
	}
}

// mouseInput fills the union with a mouse event.
func (in *winInput) setMouse(m winMouseInput) {
	in.Type = inputMouse
	*(*winMouseInput)(unsafe.Pointer(&in.Union[0])) = m
}

// keyInput fills the union with a keyboard event.
func (in *winInput) setKey(k winKeybdInput) {
	in.Type = inputKeyboard
	*(*winKeybdInput)(unsafe.Pointer(&in.Union[0])) = k
}

// sendInputs calls SendInput and converts "fewer events than asked" into an
// error. A zero return is what UIPI produces when the target has a higher
// integrity level; silently ignoring it would make a click that never happened
// look like one that did.
//
// It also records the tick this program sent at, which is the only thing that lets
// the input detector tell this program's actions from a person's without a hook. The
// record is the whole attribution mechanism: a sample whose input tick falls inside a
// send bracket is ours, anything else is somebody else's.
func sendInputs(events []winInput) error {
	if len(events) == 0 {
		return nil
	}
	before := tickCount()
	n, _, err := procSendInput.Call(
		uintptr(len(events)),
		uintptr(unsafe.Pointer(&events[0])),
		unsafe.Sizeof(events[0]),
	)
	// Recorded even when SendInput accepted nothing: a blocked send leaves the last
	// input tick where it was, so attributing that bracket costs nothing and a
	// partial send is still mostly ours.
	after := tickCount()
	noteSelfSend(before, after)

	if int(n) == len(events) {
		return nil
	}
	if int(n) == 0 {
		return fmt.Errorf("%w: SendInput accepted 0 of %d events (%v)", ErrInputBlocked, len(events), err)
	}
	return fmt.Errorf("%w: SendInput accepted %d of %d events", ErrInputBlocked, int(n), len(events))
}

// tickCount reads GetTickCount, the clock GetLastInputInfo reports in.
func tickCount() uint32 {
	r, _, _ := procGetTickCount.Call()
	return uint32(r)
}

// cursorPos reads the pointer's virtual-screen position.
func cursorPos() (int, int, error) {
	var p struct{ X, Y int32 }
	r, _, err := procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	if r == 0 {
		return 0, 0, fmt.Errorf("GetCursorPos failed: %v", err)
	}
	return int(p.X), int(p.Y), nil
}

// virtualScreen returns the bounding box of every monitor, in physical pixels.
func virtualScreen() (x, y, w, h int) {
	metric := func(i int) int {
		r, _, _ := procGetSystemMetrics.Call(uintptr(i))
		return int(int32(r))
	}
	return metric(smXVirtualScreen), metric(smYVirtualScreen),
		metric(smCXVirtualScreen), metric(smCYVirtualScreen)
}

// foregroundWindow returns the foreground window handle.
func foregroundWindow() uintptr {
	r, _, _ := procGetForegroundWnd.Call()
	return r
}

// windowTitle reads a window's text.
func windowTitle(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLenW.Call(hwnd)
	if int32(n) <= 0 {
		return ""
	}
	buf := make([]uint16, int(n)+1)
	procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf)
}

// windowClass reads a window's class name.
func windowClass(hwnd uintptr) string {
	var buf [256]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if int32(n) <= 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// windowPID returns the process that owns a window.
func windowPID(hwnd uintptr) uint32 {
	var pid uint32
	procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

// describeForeground names the window that would receive input now, for the
// action log. It deliberately reports the application and title only — never
// what was typed.
func describeForeground() string {
	hwnd := foregroundWindow()
	if hwnd == 0 {
		return "unknown"
	}
	title := windowTitle(hwnd)
	class := windowClass(hwnd)
	pid := windowPID(hwnd)
	app := ""
	if pid != 0 {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err == nil {
			defer windows.CloseHandle(h)
			buf := make([]uint16, 1024)
			size := uint32(len(buf))
			if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err == nil {
				full := windows.UTF16ToString(buf[:size])
				for i := len(full) - 1; i >= 0; i-- {
					if full[i] == '\\' || full[i] == '/' {
						app = full[i+1:]
						break
					}
				}
			}
		}
	}
	if title == "" {
		return fmt.Sprintf("%s [%s]", app, class)
	}
	return fmt.Sprintf("%s — %q", app, title)
}

// hotkeyBinding is one registered chord.
type hotkeyBinding struct {
	id   int32
	mods uint32
	vk   uint32
	name string
}

// registerHotKey wraps RegisterHotKey. It returns the OS error so the caller can
// tell "already taken by another program" (ERROR_HOTKEY_ALREADY_REGISTERED)
// from anything else.
func registerHotKey(hwnd uintptr, id int32, mods, vk uint32) error {
	r, _, err := procRegisterHotKey.Call(hwnd, uintptr(id), uintptr(mods), uintptr(vk))
	if r == 0 {
		return fmt.Errorf("RegisterHotKey(%d, mods=%#x, vk=%#x): %w", id, mods, vk, err)
	}
	return nil
}

func unregisterHotKey(hwnd uintptr, id int32) {
	procUnregisterHotKey.Call(hwnd, uintptr(id))
}

// msg mirrors MSG.
type msg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       struct{ X, Y int32 }
	LPrivate uint32
}

func getMessage(m *msg) int32 {
	r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(m)), 0, 0, 0)
	return int32(r)
}

func postThreadMessage(threadID uint32, message uint32) {
	procPostThreadMessageW.Call(uintptr(threadID), uintptr(message), 0, 0)
}

func currentThreadID() uint32 {
	return windows.GetCurrentThreadId()
}

// mapVirtualKey returns the scan code for a virtual key, which some
// applications (and DirectInput-era games) read instead of the key code.
func mapVirtualKey(vk uint32) uint32 {
	r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0 /* MAPVK_VK_TO_VSC */)
	return uint32(r)
}

// lockOSThread is a named alias so the hotkey file reads the way the plan
// describes it; the call is the point, not the name.
func lockOSThread() func() {
	runtime.LockOSThread()
	return runtime.UnlockOSThread
}
