package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("the default config does not validate: %v", err)
	}
}

func TestParseAppliesDefaults(t *testing.T) {
	c, err := Parse([]byte(`{"stop_hotkey":"ctrl+alt+f12"}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.StopHotkey != "ctrl+alt+f12" {
		t.Errorf("stop = %q", c.StopHotkey)
	}
	// Everything else must come from the defaults, so a person can write one line
	// and still get a working server.
	if c.ResumeHotkey != DefaultResumeHotkey {
		t.Errorf("resume = %q, want the default", c.ResumeHotkey)
	}
	// The default now lives in Scale, not Downscale: a fraction is exact and a pixel
	// count is not, so a config that says nothing gets the fraction.
	if c.Screenshot.Scale != DefaultScale {
		t.Errorf("scale = %q, want the default %q", c.Screenshot.Scale, DefaultScale)
	}
	if c.UI.Listen != DefaultListen {
		t.Errorf("listen = %q, want the default", c.UI.Listen)
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	// A typo must be an error, not a silently ignored line: "resume_hotkey" spelled
	// wrong would otherwise leave the old chord in place with no indication.
	if _, err := Parse([]byte(`{"resume_hotky":"ctrl+alt+f11"}`)); err == nil {
		t.Fatal("a misspelled field was accepted")
	}
}

func TestValidateChords(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Config)
		wantSub string
	}{
		{"empty stop", func(c *Config) { c.StopHotkey = "" }, "stop_hotkey is empty"},
		{"empty resume", func(c *Config) { c.ResumeHotkey = "" }, "resume_hotkey is empty"},
		{"same chord", func(c *Config) { c.ResumeHotkey = c.StopHotkey }, "both"},
		{"unknown key", func(c *Config) { c.StopHotkey = "ctrl+alt+nope" }, "unknown key"},
		{"modifiers only", func(c *Config) { c.StopHotkey = "ctrl+alt" }, "only modifiers"},
		{"negative downscale", func(c *Config) { c.Screenshot.Downscale = -1 }, "downscale"},
		{"bad backend", func(c *Config) { c.Screenshot.Backend = "wgx" }, "backend"},
	}
	for _, tc := range cases {
		c := Default()
		tc.mutate(c)
		err := c.Validate()
		if err == nil {
			t.Errorf("%s: validated without error", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: error %q does not mention %q", tc.name, err, tc.wantSub)
		}
	}
}

// The panel binds loopback only. Every one of these would put the stop button on
// the network.
func TestValidateRejectsNonLoopback(t *testing.T) {
	for _, listen := range []string{
		"0.0.0.0:8790",
		":8790",
		"192.168.1.10:8790",
		"example.com:8790",
		"",
	} {
		c := Default()
		c.UI.Listen = listen
		if err := c.Validate(); err == nil {
			t.Errorf("listen %q was accepted", listen)
		}
	}
	for _, listen := range []string{"127.0.0.1:8790", "localhost:8790", "[::1]:8790", "::1:8790"} {
		c := Default()
		c.UI.Listen = listen
		if err := c.Validate(); err != nil {
			t.Errorf("listen %q was rejected: %v", listen, err)
		}
	}
}

func TestDisabledUISkipsListenCheck(t *testing.T) {
	c := Default()
	c.UI.Enabled = false
	c.UI.Listen = "0.0.0.0:1"
	if err := c.Validate(); err != nil {
		t.Errorf("a disabled panel still validated its address: %v", err)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	f := &File{Path: filepath.Join(dir, "winmcp.json")}
	c := Default()
	c.StopHotkey = "ctrl+alt+f12"
	c.Screenshot.Downscale = 1600
	if err := f.Save(c); err != nil {
		t.Fatal(err)
	}
	got, err := f.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.StopHotkey != "ctrl+alt+f12" || got.Screenshot.Downscale != 1600 {
		t.Errorf("round trip lost data: %+v", got)
	}
}

// A missing file must produce the defaults and a file to edit, not an error.
func TestLoadMissingWritesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "winmcp.json")
	f := &File{Path: path}
	c, err := f.Load()
	if err != nil {
		t.Fatalf("loading a missing file: %v", err)
	}
	if c.StopHotkey != DefaultStopHotkey {
		t.Errorf("defaults not returned: %+v", c)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("no config file was written: %v", err)
	}
}

func TestSaveRefusesInvalid(t *testing.T) {
	dir := t.TempDir()
	f := &File{Path: filepath.Join(dir, "winmcp.json")}
	c := Default()
	c.StopHotkey = ""
	if err := f.Save(c); err == nil {
		t.Fatal("an invalid config was saved")
	}
	// And nothing was left behind: no temp file, no half-written target.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("directory not clean after a refused save: %v", names)
	}
}

func TestSaveIsAtomicOverExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "winmcp.json")
	f := &File{Path: path}
	if err := f.Save(Default()); err != nil {
		t.Fatal(err)
	}
	c := Default()
	c.ResumeHotkey = "ctrl+alt+f11"
	if err := f.Save(c); err != nil {
		t.Fatal(err)
	}
	got, err := f.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.ResumeHotkey != "ctrl+alt+f11" {
		t.Errorf("resume = %q after the second save", got.ResumeHotkey)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %d entries", len(entries))
	}
}

func TestSignatureChanges(t *testing.T) {
	dir := t.TempDir()
	f := &File{Path: filepath.Join(dir, "winmcp.json")}
	if err := f.Save(Default()); err != nil {
		t.Fatal(err)
	}
	first, err := f.Signature()
	if err != nil {
		t.Fatal(err)
	}
	c := Default()
	// Change the size so the fingerprint differs even on a filesystem with coarse
	// timestamps.
	c.StopHotkey = "ctrl+alt+f12"
	if err := f.Save(c); err != nil {
		t.Fatal(err)
	}
	second, err := f.Signature()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Errorf("signature did not change: %q", first)
	}
}

func TestSignatureMissing(t *testing.T) {
	f := &File{Path: filepath.Join(t.TempDir(), "nope.json")}
	sig, err := f.Signature()
	if err != nil {
		t.Fatal(err)
	}
	if sig != "missing" {
		t.Errorf("signature = %q, want \"missing\"", sig)
	}
}

func TestMarshalIsIndented(t *testing.T) {
	data, err := Default().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\n  \"") {
		t.Errorf("config is not indented:\n%s", data)
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Error("config does not end with a newline")
	}
}
