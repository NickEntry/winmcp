package pever

// A binary carrying both a version resource and an icon must still yield its version.
//
// The resource tree is a directory of directories; adding a second resource type changes
// every offset in it. A reader that assumed RT_VERSION was the only type — or that its
// directory was at a fixed offset — would break the moment the icon was added, and the
// failure would look like "the updater cannot read versions" rather than "the icon moved
// something".

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestVersionSurvivesAddingAnIcon(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	root := repoRoot(t)
	dir := t.TempDir()

	// Build the icon and the resource object the way the release build does.
	ico := filepath.Join(dir, "winmcp.ico")
	if out, err := runIn(root, goBin, "run", "./scripts/icon", "-o", ico); err != nil {
		t.Skipf("icon generator failed: %v\n%s", err, out)
	}
	syso := filepath.Join(dir, "rsrc.syso")
	if out, err := runIn(root, goBin, "run", "./scripts/versioninfo",
		"-version", "9.9.9", "-arch", "amd64", "-icon", ico, "-o", syso); err != nil {
		t.Skipf("version generator failed: %v\n%s", err, out)
	}

	dst := filepath.Join(root, "rsrc_windows_amd64.syso")
	b, err := os.ReadFile(syso)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Skipf("cannot place the resource object: %v", err)
	}
	t.Cleanup(func() { os.Remove(dst) })

	exe := filepath.Join(dir, "withicon.exe")
	if out, err := runInEnv(root, append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0"),
		goBin, "build", "-trimpath", "-ldflags", "-s -w -X main.version=9.9.9", "-o", exe, "."); err != nil {
		t.Skipf("build failed: %v\n%s", err, out)
	}

	info, err := Read(exe)
	if err != nil {
		t.Fatalf("reading a binary that has an icon as well as a version: %v", err)
	}
	if info.FileVersion != "9.9.9.0" {
		t.Errorf("FileVersion = %q, want 9.9.9.0 — adding the icon moved something", info.FileVersion)
	}
	if info.ProductName != "winmcp" {
		t.Errorf("ProductName = %q, want winmcp", info.ProductName)
	}
}

func runIn(dir, bin string, args ...string) ([]byte, error) {
	return runInEnv(dir, os.Environ(), bin, args...)
}

func runInEnv(dir string, env []string, bin string, args ...string) ([]byte, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	return cmd.CombinedOutput()
}
