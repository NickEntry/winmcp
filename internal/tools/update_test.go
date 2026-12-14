package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"winmcp/internal/safety"
)

// update_apply replaces the binary and the process exits, which takes the in-memory
// stop state with it. While the stop is engaged it must be refused like every other
// write — otherwise the AI could end the process the stop lives in.
func TestUpdateApplyRefusedWhileStopped(t *testing.T) {
	s, _, st := newTestServer(t)
	st.Stop(safety.SourceHotkey)
	_, _, err := s.UpdateApply(context.Background(), nil, UpdateApplyIn{Confirm: true})
	if !errors.Is(err, safety.ErrStopped) {
		t.Fatalf("update_apply while stopped returned %v, want ErrStopped", err)
	}
}

// Without confirm it refuses before reaching any OS call, so this holds on Linux too.
func TestUpdateApplyRequiresConfirm(t *testing.T) {
	s, _, _ := newTestServer(t)
	_, _, err := s.UpdateApply(context.Background(), nil, UpdateApplyIn{})
	if err == nil || !strings.Contains(err.Error(), "confirm=true") {
		t.Fatalf("update_apply without confirm returned %v", err)
	}
}

// A build already at (or past) the newest release must not hand over to the
// updater: the updater would do nothing, but the shutdown hook would still end
// the server.
func TestShouldInstallComparesVersions(t *testing.T) {
	if install, _ := shouldInstall("1.16.2", "1.16.2"); install {
		t.Error("the newest version wants to install itself")
	}
	if install, _ := shouldInstall("1.17.0", "1.16.2"); install {
		t.Error("a newer build wants to install an older release")
	}
	if install, _ := shouldInstall("1.16.1", "1.16.2"); !install {
		t.Error("an older build does not want to install the newer release")
	}
	if install, _ := shouldInstall("1.16.2", ""); install {
		t.Error("an empty latest version wants to install")
	}
	// A build with no version resource reads as "dev", which compares as older than
	// any numbered release: it can still install.
	if install, _ := shouldInstall("dev", "1.16.2"); !install {
		t.Error("a dev build does not want to install a release")
	}
}
