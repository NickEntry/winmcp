package main

// The replacement logic is the part of the updater that can destroy somebody's install, so
// it is tested directly rather than through the network path.

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// The happy path: the target ends up holding the new bytes, and the old one is kept.
func TestReplaceSwapsTheFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "winmcp.exe")
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := replaceExecutable(target, []byte("NEW")); err != nil {
		t.Fatalf("replace: %v", err)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "NEW" {
		t.Errorf("target holds %q, want NEW", got)
	}
	// The previous version must still be recoverable: a broken update should not force a
	// download to undo.
	old, err := os.ReadFile(target + ".old")
	if err != nil {
		t.Fatalf("the previous version is not beside the new one: %v", err)
	}
	if string(old) != "OLD" {
		t.Errorf(".old holds %q, want OLD", old)
	}
	// And no temporary file is left behind.
	if _, err := os.Stat(target + ".new"); !os.IsNotExist(err) {
		t.Error("a .new file was left behind")
	}
}

// A failure before the target is touched must leave the target alone.
func TestReplaceLeavesTargetIntactWhenItCannotWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "winmcp.exe")
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Block the temporary path by putting a directory where it goes. A read-only
	// directory does not fail under a root-like user, so it would prove nothing.
	if err := os.Mkdir(target+".new", 0o755); err != nil {
		t.Fatal(err)
	}

	if err := replaceExecutable(target, []byte("NEW")); err == nil {
		t.Fatal("the replacement reported success with its temporary path blocked")
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("the target disappeared after a failed replace: %v", err)
	}
	if string(got) != "OLD" {
		t.Errorf("a failed replace changed the target: %q", got)
	}
}

// Running twice must be safe: a second update replaces the first one's .old rather than
// failing on it.
func TestReplaceIsRepeatable(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "winmcp.exe")
	if err := os.WriteFile(target, []byte("V1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceExecutable(target, []byte("V2")); err != nil {
		t.Fatalf("first replace: %v", err)
	}
	if err := replaceExecutable(target, []byte("V3")); err != nil {
		t.Fatalf("second replace: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "V3" {
		t.Errorf("target holds %q, want V3", got)
	}
	old, _ := os.ReadFile(target + ".old")
	if string(old) != "V2" {
		t.Errorf(".old holds %q, want V2 (the immediately previous version)", old)
	}
}

// A stale .new from an interrupted run must not be reused or confuse the next attempt.
func TestStaleNewFileIsReplaced(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "winmcp.exe")
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A leftover from a crash.
	if err := os.WriteFile(target+".new", []byte("STALE"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceExecutable(target, []byte("NEW")); err != nil {
		t.Fatalf("replace with a stale .new: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "NEW" {
		t.Errorf("target holds %q, want NEW", got)
	}
}

// The zip extraction must find the exe among the other files and pick up the checksum.
func TestExtractExeAndChecksum(t *testing.T) {
	// Build a zip in memory with the same layout the release uses.
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "rel.zip")
	makeReleaseZip(t, zipPath, []byte("EXEBYTES"), "abc123  winmcp.exe")

	data, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := extractExe(data)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if string(exe) != "EXEBYTES" {
		t.Errorf("extracted %q, want EXEBYTES", exe)
	}
	if lastSum != "abc123" {
		t.Errorf("checksum = %q, want abc123", lastSum)
	}
}

// A zip without the exe must say what it does contain, because "no winmcp.exe" alone gives
// the reader nothing to act on.
func TestExtractRejectsAZipWithoutTheExe(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "rel.zip")
	makeReleaseZip(t, zipPath, nil, "")
	data, _ := os.ReadFile(zipPath)

	_, err := extractExe(data)
	if err == nil {
		t.Fatal("a zip without the executable was accepted")
	}
	if !contains(err.Error(), "README.md") {
		t.Errorf("the error does not list what the zip holds: %v", err)
	}
}

// resolveTarget must refuse a directory and a missing file rather than trying to write to
// them.
func TestResolveTargetRefusesNonFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := resolveTarget(dir); err == nil {
		t.Error("a directory was accepted as a target")
	}
	if _, err := resolveTarget(filepath.Join(dir, "nope.exe")); err == nil {
		t.Error("a missing file was accepted as a target")
	}
	f := filepath.Join(dir, "real.exe")
	os.WriteFile(f, []byte("x"), 0o755)
	got, err := resolveTarget(f)
	if err != nil {
		t.Fatalf("a real file was refused: %v", err)
	}
	if got != f {
		t.Errorf("resolved to %q, want %q", got, f)
	}
}

// makeReleaseZip writes a zip with the same layout the release uses: a directory, the
// exe inside it, and the checksum file beside it.
func makeReleaseZip(t *testing.T, path string, exe []byte, sumLine string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	defer zw.Close()

	add := func(name string, body []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(body)
	}
	add("winmcp-1.0.0-windows-amd64/README.md", []byte("readme"))
	if exe != nil {
		add("winmcp-1.0.0-windows-amd64/winmcp.exe", exe)
	}
	if sumLine != "" {
		add("winmcp-1.0.0-windows-amd64/winmcp.exe.sha256", []byte(sumLine))
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		(len(s) > 0 && indexOf(s, sub) >= 0))
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// A .old that is a directory must stop the update, not be removed. os.Remove
// succeeds on an empty directory, and the old code silently cleared the obstacle
// and carried on with the swap.
func TestReplaceRefusesNonRegularOld(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "winmcp.exe")
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target+".old", 0o755); err != nil {
		t.Fatal(err)
	}

	if err := replaceExecutable(target, []byte("NEW")); err == nil {
		t.Fatal("the replacement reported success with a directory at the .old path")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("the target disappeared after the refusal: %v", err)
	}
	if string(got) != "OLD" {
		t.Errorf("a refused replace changed the target: %q", got)
	}
	if _, err := os.Stat(target + ".old"); err != nil {
		t.Errorf("the directory at the .old path was removed: %v", err)
	}
}
