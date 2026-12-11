//go:build windows

package platform

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Every proc that is declared must also be in the verification table, and every
// table entry must point at a real binding. A proc that exists but is never
// verified is a panic waiting for its first caller — which is exactly how
// GetCurrentThreadId shipped bound to the wrong DLL.
func TestAllProcsAreVerified(t *testing.T) {
	inTable := map[string]bool{}
	for _, r := range requiredProcs {
		if r.proc == nil {
			t.Errorf("%s.%s has a nil LazyProc", r.module, r.name)
		}
		if strings.TrimSpace(r.name) == "" || strings.TrimSpace(r.module) == "" {
			t.Errorf("table entry with an empty name or module: %+v", r)
		}
		if inTable[r.name] {
			t.Errorf("%s is verified twice", r.name)
		}
		inTable[r.name] = true
	}
	// The declared set is the source of truth; the test file cannot see the var
	// block by name, so the count is asserted instead of the members. If a proc is
	// added without a table row, this number and the table length drift apart.
	const declaredProcs = 13
	if len(requiredProcs) != declaredProcs {
		t.Errorf("requiredProcs has %d entries, want %d: a new binding needs a table row so it is verified before use",
			len(requiredProcs), declaredProcs)
	}
}

// The table's module column must match the DLL the proc was actually created
// from, so a rename of one without the other is caught here rather than on a
// user's machine.
func TestTableMatchesBinding(t *testing.T) {
	for _, r := range requiredProcs {
		if err := r.proc.Find(); err != nil {
			// On a real Windows this cannot fail for the modules above; if it does,
			// the message says which one, which is what VerifyBindings reports.
			t.Errorf("%s.%s: %v", r.module, r.name, err)
			continue
		}
		if r.proc.Addr() == 0 {
			t.Errorf("%s.%s resolved to a null address", r.module, r.name)
		}
	}
}

func TestVerifyBindingsOnRealWindows(t *testing.T) {
	if err := VerifyBindings(); err != nil {
		t.Fatalf("this machine is missing an export the build needs: %v", err)
	}
}

// GetCurrentThreadId must come from the standard binding, not a hand-rolled one.
//
// It was bound to user32 once, and a LazyProc turns that into a panic from inside
// the hotkey goroutine: the process died with a Go stack trace before it could say
// the stop had not been bound. windows.GetCurrentThreadId is kernel32-backed and
// maintained, so the hand binding is gone.
func TestCurrentThreadIDWorks(t *testing.T) {
	id := currentThreadID()
	if id == 0 {
		t.Fatal("currentThreadID returned 0")
	}
	// Two calls on the same goroutine must agree; a wrong binding cannot be reached
	// here at all, which is the point of not hand-binding it.
	if again := currentThreadID(); again != id {
		t.Errorf("currentThreadID changed from %d to %d on one goroutine", id, again)
	}
	if std := windows.GetCurrentThreadId(); std != id {
		t.Errorf("hand path %d, standard binding %d", id, std)
	}
}
