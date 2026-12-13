package tools

// The script library's tools.
//
// Two properties matter more than the rest:
//
//   - nothing is saved unless someone asks, because a library that fills itself is a
//     library nobody reads;
//   - replacing a name requires saying so, because a name collision is far more likely to
//     be a typo than an intention, and the loss is silent.

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"winmcp/internal/script"
	"winmcp/internal/scriptlib"
)

// withLibrary gives a server a temporary library.
func withLibrary(t *testing.T, s *Server) *scriptlib.Store {
	t.Helper()
	lib := scriptlib.Open(filepath.Join(t.TempDir(), "scripts.json"))
	s.Scripts = lib
	return lib
}

func dragSteps() []script.Step {
	x, y := 10.0, 20.0
	return []script.Step{{Op: "move", X: &x, Y: &y}, {Op: "wait", Ms: 10}}
}

// Running a script must not put anything in the library. The whole design depends on this:
// a library that collects every call is unusable after one session.
func TestRunningAScriptDoesNotSaveIt(t *testing.T) {
	s, _, _ := newTestServer(t)
	lib := withLibrary(t, s)

	runScriptAndWait(t, s, dragSteps())

	list, err := lib.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Errorf("running a script saved %d of them; only script_save should write", len(list))
	}
}

// A save must be visible through list and get, and must survive a fresh store.
func TestScriptSaveListGetRoundTrip(t *testing.T) {
	s, _, _ := newTestServer(t)
	lib := withLibrary(t, s)

	if _, _, err := s.ScriptSave(context.Background(), nil, ScriptSaveIn{
		Name: "walk", Description: "walk forward", Steps: dragSteps(),
	}); err != nil {
		t.Fatalf("save: %v", err)
	}

	_, list, err := s.ScriptList(context.Background(), nil, ScriptListIn{})
	if err != nil {
		t.Fatal(err)
	}
	if list.Count != 1 || list.Scripts[0].Name != "walk" {
		t.Fatalf("list = %+v", list.Scripts)
	}
	// The list must not carry the steps: twenty scripts with their steps is a wall.
	if list.Scripts[0].Steps != 2 {
		t.Errorf("step count = %d, want 2", list.Scripts[0].Steps)
	}

	_, got, err := s.ScriptGet(context.Background(), nil, ScriptGetIn{Name: "walk"})
	if err != nil {
		t.Fatal(err)
	}
	if got.StepCount != 2 || len(got.Steps) != 2 {
		t.Errorf("get returned %d steps, want 2", got.StepCount)
	}

	// A fresh store over the same file must see it: the save has to be on disk.
	reopened := scriptlib.Open(lib.Path())
	all, err := reopened.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Errorf("reopened library has %d scripts, want 1", len(all))
	}
}

// Replacing a name without saying so must be refused, and the refusal must say how.
func TestOverwritingRequiresOptIn(t *testing.T) {
	s, _, _ := newTestServer(t)
	withLibrary(t, s)
	ctx := context.Background()

	if _, _, err := s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "a", Steps: dragSteps()}); err != nil {
		t.Fatal(err)
	}

	_, _, err := s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "a", Steps: dragSteps()})
	if err == nil {
		t.Fatal("a name collision was accepted without overwrite=true")
	}
	if !strings.Contains(err.Error(), "overwrite=true") {
		t.Errorf("the refusal does not say how to proceed: %v", err)
	}

	// With the flag it goes through.
	if _, _, err := s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "a", Steps: dragSteps(), Overwrite: true}); err != nil {
		t.Errorf("overwrite=true was refused: %v", err)
	}
}

// A script that could not run must be refused at save time, not stored broken.
func TestSavingAnInvalidScriptIsRefused(t *testing.T) {
	s, _, _ := newTestServer(t)
	withLibrary(t, s)

	_, _, err := s.ScriptSave(context.Background(), nil, ScriptSaveIn{
		Name: "broken", Steps: []script.Step{{Op: "move"}}, // no coordinates
	})
	if err == nil {
		t.Fatal("an invalid script was saved")
	}
	if !strings.Contains(err.Error(), "would not run") {
		t.Errorf("the refusal does not explain why: %v", err)
	}
}

// Deleting must report how many are left, so a caller can tell "one gone" from "empty".
func TestScriptDeleteReportsWhatRemains(t *testing.T) {
	s, _, _ := newTestServer(t)
	withLibrary(t, s)
	ctx := context.Background()

	s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "a", Steps: dragSteps()})
	s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "b", Steps: dragSteps()})

	_, out, err := s.ScriptDelete(ctx, nil, ScriptDeleteIn{Name: "a"})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !out.Deleted || out.Remaining != 1 {
		t.Errorf("delete reported %+v, want deleted with 1 remaining", out)
	}

	// A missing name must be an error, not a silent success.
	if _, _, err := s.ScriptDelete(ctx, nil, ScriptDeleteIn{Name: "a"}); err == nil {
		t.Error("deleting a missing script reported success")
	}
}

// An empty library and an unmatched query look the same in the count, so the note has to
// tell them apart.
func TestScriptListDistinguishesEmptyFromUnmatched(t *testing.T) {
	s, _, _ := newTestServer(t)
	withLibrary(t, s)
	ctx := context.Background()

	_, out, err := s.ScriptList(ctx, nil, ScriptListIn{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Note, "empty") {
		t.Errorf("an empty library is not described as empty: %q", out.Note)
	}

	s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "walk", Steps: dragSteps()})
	_, out, err = s.ScriptList(ctx, nil, ScriptListIn{Query: "zzz"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 0 {
		t.Fatalf("count = %d, want 0", out.Count)
	}
	if !strings.Contains(out.Note, "none matched") {
		t.Errorf("an unmatched query is not distinguished from an empty library: %q", out.Note)
	}
}

// Without a library the tools must say so rather than panicking on a nil store.
func TestScriptToolsWithoutALibrary(t *testing.T) {
	s, _, _ := newTestServer(t)
	ctx := context.Background()

	if _, _, err := s.ScriptList(ctx, nil, ScriptListIn{}); err == nil {
		t.Error("script_list worked without a library")
	}
	if _, _, err := s.ScriptSave(ctx, nil, ScriptSaveIn{Name: "x", Steps: dragSteps()}); err == nil {
		t.Error("script_save worked without a library")
	}
	if _, _, err := s.ScriptGet(ctx, nil, ScriptGetIn{Name: "x"}); err == nil {
		t.Error("script_get worked without a library")
	}
	if _, _, err := s.ScriptDelete(ctx, nil, ScriptDeleteIn{Name: "x"}); err == nil {
		t.Error("script_delete worked without a library")
	}
}

// The library path must sit beside the config, and a config path with no directory must
// still produce something usable rather than a bare filename in the current directory.
func TestScriptLibraryPath(t *testing.T) {
	cases := map[string]string{
		// The separator of the config path is kept: a Windows path must stay Windows.
		// Hard-coding "/" produced "C:\\Users\\x/winmcp-scripts.json", which Windows
		// accepts but which breaks wherever a path is not normalised.
		`C:\Users\x\winmcp.json`: `C:\Users\x\winmcp-scripts.json`,
		`/etc/winmcp.json`:       `/etc/winmcp-scripts.json`,
		`/winmcp.json`:           `/winmcp-scripts.json`,
		`winmcp.json`:            `winmcp-scripts.json`,
		``:                       ``,
	}
	for in, want := range cases {
		if got := ScriptLibraryPathFor(in); got != want {
			t.Errorf("ScriptLibraryPathFor(%q) = %q, want %q", in, got, want)
		}
	}
}
