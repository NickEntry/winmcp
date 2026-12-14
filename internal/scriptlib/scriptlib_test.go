package scriptlib

// The library is small, but every failure mode here is quiet: a save that does not reach
// the disk, a list that reshuffles between calls, a corrupt file that silently starts
// empty. Each of those looks like working software until the person loses something.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"winmcp/internal/script"
)

func testSteps() []script.Step {
	x, y := 100.0, 200.0
	return []script.Step{
		{Op: "move", X: &x, Y: &y},
		{Op: "wait", Ms: 50},
	}
}

// Nothing is saved unless someone says so. A library that fills itself is a library
// nobody reads.
func TestNothingIsSavedImplicitly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	s := Open(path)

	list, err := s.List()
	if err != nil {
		t.Fatalf("listing an empty library: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("a fresh library has %d scripts, want 0", len(list))
	}
	// Reading must not create the file either: a person who never saved anything should
	// not find a file appear.
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("reading an empty library created the file")
	}
}

// A save must reach the disk, and a fresh Store over the same path must see it. Anything
// less means the library only exists in the process that wrote it.
func TestSaveSurvivesReopening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")

	s := Open(path)
	if _, err := s.Save("walk", "walk forward", testSteps()); err != nil {
		t.Fatalf("save: %v", err)
	}

	again := Open(path)
	list, err := again.List()
	if err != nil {
		t.Fatalf("listing after reopening: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("reopened library has %d scripts, want 1", len(list))
	}
	if list[0].Name != "walk" || list[0].Description != "walk forward" {
		t.Errorf("got %+v, want the script that was saved", list[0])
	}
	if len(list[0].Steps) != 2 {
		t.Errorf("steps = %d, want 2", len(list[0].Steps))
	}
}

// Saving the same name again replaces it and keeps the original save time and run count:
// those describe the script, not this particular edit of it.
func TestResaveKeepsIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	s := Open(path)

	first, err := s.Save("drag", "", testSteps())
	if err != nil {
		t.Fatal(err)
	}
	s.NoteRun("drag")
	s.NoteRun("drag")

	second, err := s.Save("drag", "now with a description", testSteps())
	if err != nil {
		t.Fatal(err)
	}
	if second.SavedAt != first.SavedAt {
		t.Errorf("SavedAt changed on re-save: %q -> %q", first.SavedAt, second.SavedAt)
	}
	if second.Runs != 2 {
		t.Errorf("Runs = %d, want 2: re-saving is not a new script", second.Runs)
	}
	if second.UpdatedAt == "" {
		t.Error("UpdatedAt is empty after a re-save")
	}
	if second.Description != "now with a description" {
		t.Errorf("Description = %q", second.Description)
	}
}

// A script that would not run must not be saved. The failure would otherwise appear later,
// at a moment the person has forgotten why.
func TestInvalidScriptIsNotSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	s := Open(path)

	// A move with no coordinates is invalid.
	if _, err := s.Save("broken", "", []script.Step{{Op: "move"}}); err == nil {
		t.Fatal("an invalid script was saved")
	}
	list, _ := s.List()
	if len(list) != 0 {
		t.Errorf("the invalid script reached the library: %+v", list)
	}
	// And the file must not have been created for a save that never happened.
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("a rejected save created the file")
	}
}

// An empty name must be refused: the name is the key.
func TestEmptyNameIsRefused(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "scripts.json"))
	for _, name := range []string{"", "   ", "\t"} {
		if _, err := s.Save(name, "", testSteps()); err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}
}

// Delete must remove one script and leave the rest.
func TestDeleteRemovesOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	s := Open(path)
	s.Save("a", "", testSteps())
	s.Save("b", "", testSteps())

	if err := s.Delete("a"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	list, _ := s.List()
	if len(list) != 1 || list[0].Name != "b" {
		t.Errorf("after deleting a, list = %+v, want just b", list)
	}

	// A second delete of the same name is ErrNotFound, not a silent success: a caller
	// that mistyped should find out.
	if err := s.Delete("a"); err == nil {
		t.Error("deleting a missing script reported success")
	}
}

// A corrupt file must be reported, not replaced with an empty library. Silently starting
// over looks exactly like every script having been deleted.
func TestCorruptFileIsReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(path)
	_, err := s.List()
	if err == nil {
		t.Fatal("a corrupt library read as empty")
	}
	if !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("the error does not say the file is corrupt: %v", err)
	}
	// The file must still be there, untouched.
	if data, rerr := os.ReadFile(path); rerr != nil || string(data) != "{not json" {
		t.Error("the corrupt file was modified")
	}
}

// The list must be stable: two calls with no change in between return the same order.
func TestListOrderIsStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	s := Open(path)
	// Same timestamp for all three, which is what makes a naive sort unstable.
	for _, name := range []string{"c", "a", "b"} {
		if _, err := s.Save(name, "", testSteps()); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := s.List()
	second, _ := s.List()
	if len(first) != len(second) {
		t.Fatal("list length changed between calls")
	}
	for i := range first {
		if first[i].Name != second[i].Name {
			t.Errorf("order changed between calls at %d: %q then %q", i, first[i].Name, second[i].Name)
		}
	}
}

// A failed write must leave the previous library intact, and must not leave the in-memory
// copy claiming a script that is not on disk.
//
// The failure is injected by putting a DIRECTORY where the temporary file goes: opening it
// for writing fails regardless of who is running, which a read-only directory does not —
// under a root-like user the write succeeds and the test proves nothing.
func TestFailedWriteLeavesTheLibraryIntact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scripts.json")
	s := Open(path)
	if _, err := s.Save("keep", "", testSteps()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Block the temporary path.
	if err := os.Mkdir(path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Save("second", "", testSteps()); err == nil {
		t.Fatal("the save reported success with its temporary path blocked")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the library disappeared after a failed write: %v", err)
	}
	if string(after) != string(before) {
		t.Error("a failed write changed the library on disk")
	}

	// The in-memory copy must be rolled back too: otherwise the store reports a script
	// that is not on disk, and the next successful save writes it out as if it had always
	// been there.
	if _, err := s.Get("second"); err == nil {
		t.Error("a failed save is still present in the store")
	}
}

// The file must be readable JSON with the scripts key, so a person can look at it and a
// future version can read it.
func TestFileFormatIsReadable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	s := Open(path)
	if _, err := s.Save("demo", "a demo", testSteps()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Scripts []Saved `json:"scripts"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("the file is not valid JSON: %v", err)
	}
	if len(file.Scripts) != 1 || file.Scripts[0].Name != "demo" {
		t.Errorf("file contents = %+v", file.Scripts)
	}
}

// A name at the length limit is accepted, one past it is refused: a list nobody can scan
// is not a list.
func TestNameLengthIsBounded(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "scripts.json"))
	long := strings.Repeat("x", 64)
	if _, err := s.Save(long, "", testSteps()); err != nil {
		t.Errorf("a 64-character name was refused: %v", err)
	}
	tooLong := strings.Repeat("x", 65)
	if _, err := s.Save(tooLong, "", testSteps()); err == nil {
		t.Error("a 65-character name was accepted")
	}
}

// A read failure must not mark the store as loaded. When it did, the next call
// returned an empty library and the next save wrote that empty map back — the
// person's scripts were gone with no error pointing at why.
func TestReadFailureIsRetriedNotRemembered(t *testing.T) {
	// A directory where the library file should be makes ReadFile fail in a way
	// that is not "missing".
	path := filepath.Join(t.TempDir(), "scripts.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	s := Open(path)
	if _, err := s.Get("anything"); err == nil {
		t.Fatal("a read over a directory reported success")
	}
	// The second call must still report the read failure, not ErrNotFound: the old
	// code had marked itself loaded and answered from an empty map.
	_, err := s.Get("anything")
	if err == nil {
		t.Fatal("the second read reported success")
	}
	if errors.Is(err, ErrNotFound) {
		t.Errorf("the second read said not-found instead of naming the read failure: %v", err)
	}
	if !strings.Contains(err.Error(), "reading the script library") {
		t.Errorf("the error does not name the read failure: %v", err)
	}
}

// A save that fails to reach disk must leave the previous version in memory. The old
// rollback deleted the name unconditionally, so an overwrite that failed to flush
// took the original with it in memory — and the next flush would take it on disk.
func TestFailedOverwriteKeepsPreviousInStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scripts.json")
	s := Open(path)
	if _, err := s.Save("walk", "first", testSteps()); err != nil {
		t.Fatalf("save: %v", err)
	}
	// Block the temporary path so the flush fails.
	if err := os.Mkdir(path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save("walk", "second", testSteps()); err == nil {
		t.Fatal("a save whose flush failed reported success")
	}
	got, err := s.Get("walk")
	if err != nil {
		t.Fatalf("the original vanished from the store after a failed overwrite: %v", err)
	}
	if got.Description != "first" {
		t.Errorf("description = %q, want %q", got.Description, "first")
	}
}
