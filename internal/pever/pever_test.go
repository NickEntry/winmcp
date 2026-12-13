package pever

// The reader is tested against a real executable built by this project, not against a
// hand-made buffer: the format has three separate padding rules that each broke once while
// the writer was being written, and a fixture built by the same misunderstanding would
// have agreed with it.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// buildFixture produces an exe with a version resource, using the project's own generator.
//
// It is skipped where the Go toolchain or the generator is unavailable, and the skip says
// so — a test that quietly passes without testing anything is worse than one that fails.
func buildFixture(t *testing.T, version string) string {
	t.Helper()
	if runtime.GOOS == "" {
		t.Skip("no platform")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH, so no fixture can be built")
	}
	dir := t.TempDir()
	syso := filepath.Join(dir, "rsrc_windows_amd64.syso")
	gen := exec.Command(goBin, "run", "./scripts/versioninfo",
		"-version", version, "-arch", "amd64", "-o", syso)
	gen.Dir = repoRoot(t)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("the version generator did not run: %v\n%s", err, out)
	}
	// Put the object where the linker will find it, build, then clean up.
	dst := filepath.Join(repoRoot(t), "rsrc_windows_amd64.syso")
	if err := copyFile(syso, dst); err != nil {
		t.Skipf("cannot place the resource object: %v", err)
	}
	t.Cleanup(func() { os.Remove(dst) })

	out := filepath.Join(dir, "fixture.exe")
	build := exec.Command(goBin, "build", "-trimpath",
		"-ldflags", "-s -w -X main.version="+version, "-o", out, ".")
	build.Dir = repoRoot(t)
	build.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if o, err := build.CombinedOutput(); err != nil {
		t.Skipf("the fixture did not build: %v\n%s", err, o)
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// internal/pever -> repository root
	return filepath.Dir(filepath.Dir(dir))
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

// The whole point: read the version out of a file that is not running.
func TestReadsVersionFromARealExecutable(t *testing.T) {
	exe := buildFixture(t, "1.15.1")

	info, err := Read(exe)
	if err != nil {
		t.Fatalf("reading the fixture: %v", err)
	}
	if info.FileVersion != "1.15.1.0" {
		t.Errorf("FileVersion = %q, want 1.15.1.0 (the fourth component is added because VS_FIXEDFILEINFO requires four)", info.FileVersion)
	}
	if info.ProductVersion != "1.15.1.0" {
		t.Errorf("ProductVersion = %q", info.ProductVersion)
	}
}

// The display strings are what Explorer shows, and what a person reads before deciding to
// trust a download.
func TestReadsTheDisplayStrings(t *testing.T) {
	exe := buildFixture(t, "2.3.4")
	info, err := Read(exe)
	if err != nil {
		t.Fatalf("reading the fixture: %v", err)
	}
	for _, c := range []struct{ name, got, want string }{
		{"ProductName", info.ProductName, "winmcp"},
		{"CompanyName", info.CompanyName, "NickEntry"},
		{"LegalCopyright", info.LegalCopyright, "MIT License"},
		{"OriginalName", info.OriginalName, "winmcp.exe"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if info.FileDescription == "" {
		t.Error("FileDescription is empty; Explorer would show nothing there")
	}
	// A string that picked up a neighbouring node's header would contain control bytes.
	for _, s := range []string{info.FileDescription, info.ProductName, info.LegalCopyright} {
		for _, r := range s {
			if r < 32 {
				t.Errorf("a version string contains a control character (%q); the padding is wrong", s)
				break
			}
		}
	}
}

// A file with no resource section must say so, not return a zero version that looks like
// "version 0.0.0.0" and would be treated as older than everything.
func TestMissingResourceIsAnError(t *testing.T) {
	dir := t.TempDir()
	// A minimal file that is not a PE at all.
	p := filepath.Join(dir, "notpe.exe")
	if err := os.WriteFile(p, []byte("MZ not really"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(p); err == nil {
		t.Error("a non-executable was read as having a version")
	}
	if _, err := Read(filepath.Join(dir, "missing.exe")); err == nil {
		t.Error("a missing file was read as having a version")
	}
}

// Version comparison is what decides whether to update, so it has to be numeric rather
// than lexical: 1.10 is newer than 1.9, and string comparison says the opposite.
func TestCompareIsNumeric(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.15.1", "1.15.0", 1},
		{"1.9", "1.10", -1},
		{"1.15.1", "1.15.1", 0},
		{"1.15", "1.15.0.0", 0},
		{"2.0.0", "1.99.99", 1},
		{"1.15.1-rc1", "1.15.1", 0}, // a prerelease suffix is dropped
		{"1.15.1.0", "1.15.1", 0},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
