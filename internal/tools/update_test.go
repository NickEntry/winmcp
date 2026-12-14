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
