// Package config holds the on-disk settings: the two emergency chords, the
// screenshot defaults and the control panel's listen address.
//
// The file is meant to be edited by a person — through the control panel, or in
// a text editor — and reloaded while the server runs. Nothing the AI can do
// through its tools writes to it: there is no tool that saves config, which is
// what keeps the reserved-chord rule meaningful. The tool layer refuses to
// synthesise whatever the CURRENT chords are, so a person changing them changes
// the refusal too, and the AI still cannot type its way out of a stop.
package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"winmcp/internal/keyspec"
	"winmcp/internal/platform"
)

// Defaults.
const (
	DefaultStopHotkey   = "ctrl+alt+pause"
	DefaultResumeHotkey = "ctrl+alt+home"
	// DefaultScale is half: exact on every common resolution, and enough to judge a
	// layout without paying for pixels a model does not read.
	DefaultScale = "1/2"
	// DefaultDownscale is the pixel count that corresponds to DefaultScale on a
	// 1920-wide screen. Only used to fill in a config written before Scale existed.
	DefaultDownscale = 960
	DefaultListen    = "127.0.0.1:8790"
	DefaultMCPListen = "127.0.0.1:8791"
	DefaultMCPPath   = "/mcp"
	// MinTokenLength is the shortest token accepted for a non-loopback bind. Short
	// enough to type, long enough that guessing it over the network is not a plan.
	MinTokenLength = 16
)

// Screenshot holds the defaults the screenshot tool applies when a call omits a
// field.
type Screenshot struct {
	// Scale is the fraction of native resolution kept: "1", "1/2" or "1/4".
	//
	// A fraction rather than a pixel count because a fraction is exact. At 1/2 one
	// model pixel covers exactly 2x2 physical pixels on any screen, so a coordinate
	// read off the picture maps to one physical pixel with no rounding — which is the
	// difference between a click that lands and a click that is one pixel off.
	//
	// Downscale (a longest-edge pixel count) is still read for compatibility with a
	// config written before this existed; Scale wins when both are present.
	Scale string `json:"scale,omitempty"`
	// Downscale is the longest edge of the returned image; 0 keeps native size.
	//
	// Deprecated: use Scale. Kept so an older config keeps working.
	Downscale int `json:"downscale,omitempty"`
	// Backend is "auto", "dxgi" or "gdi".
	Backend string `json:"backend"`
	// MonitorIndex is the display captured when a call omits one; -1 is the
	// primary.
	MonitorIndex int `json:"monitor_index"`
}

// MCP holds the network MCP endpoint's settings.
//
// This listener is separate from the control panel because the trust levels
// differ: the panel can stop the machine's input and rewrite this file, so it
// never leaves loopback. The MCP endpoint exists to be talked to, so it may bind a
// LAN address — but only with a token, because reachability without a credential
// means anyone on the network can read the screen and move the pointer.
type MCP struct {
	// Enabled starts the endpoint with the server.
	Enabled bool `json:"enabled"`
	// Listen is the address to bind. Loopback keeps it local; 0.0.0.0 makes it
	// reachable from the LAN and then Token is mandatory.
	Listen string `json:"listen"`
	// Path is the endpoint path; clients append nothing to it.
	Path string `json:"path"`
	// Token is required on every request when set, and required when Listen is not
	// loopback.
	Token string `json:"token"`
}

// UI holds the control panel's settings.
type UI struct {
	// Enabled starts the panel with the server.
	Enabled bool `json:"enabled"`
	// Listen is the address the panel binds. It must be a loopback address:
	// the panel can engage the emergency stop and rewrite this file, and
	// exposing that on a network interface would hand it to the network.
	Listen string `json:"listen"`
}

// Config is the whole file.
type Config struct {
	StopHotkey   string     `json:"stop_hotkey"`
	ResumeHotkey string     `json:"resume_hotkey"`
	Screenshot   Screenshot `json:"screenshot"`
	MCP          MCP        `json:"mcp"`
	UI           UI         `json:"ui"`
	// LogFile is where the action log goes; empty disables the log file.
	LogFile string `json:"log_file"`

	// generatedToken records that Parse filled an empty token. The caller saves the
	// file when this is set, so the credential exists on disk before it is used.
	generatedToken bool
}

// TokenWasGenerated reports whether Parse supplied the token, meaning the file on
// disk does not have it yet and the caller should write it back.
func (c *Config) TokenWasGenerated() bool { return c.generatedToken }

// Default returns the config a fresh install uses.
func Default() *Config {
	return &Config{
		StopHotkey:   DefaultStopHotkey,
		ResumeHotkey: DefaultResumeHotkey,
		Screenshot: Screenshot{
			Scale:        DefaultScale,
			Backend:      "auto",
			MonitorIndex: -1,
		},
		MCP: MCP{
			Enabled: true,
			Listen:  DefaultMCPListen,
			Path:    DefaultMCPPath,
		},
		UI: UI{
			Enabled: true,
			Listen:  DefaultListen,
		},
	}
}

// Parse builds a Config from JSON, applying defaults to any field the document
// leaves out. A missing field is not an error — a person editing the file by hand
// should not have to write all of it — but a WRONG field is.
func Parse(data []byte) (*Config, error) {
	c := Default()
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("parsing the config: %w", err)
	}

	// A missing token is filled HERE, before validation, because otherwise the
	// validation that forbids a network endpoint without a credential would reject
	// the very file a person is trying to repair. The ordering matters: -new-token on
	// a config that says "0.0.0.0, no token" has to be able to load it, generate, and
	// save — that is the exact case it exists for.
	if c.NeedsToken() {
		tok, err := GenerateToken()
		if err != nil {
			return nil, fmt.Errorf("generating a token for the MCP endpoint: %w", err)
		}
		c.MCP.Token = tok
		c.generatedToken = true
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate checks everything that can be checked without touching the system.
//
// Chord conflicts are NOT checked here: whether a chord is already owned by
// another program is only knowable by trying to register it, and that happens in
// the manager. What is checked is whether the two chords collide with each other,
// which is a property of the document.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.StopHotkey) == "" {
		return fmt.Errorf("stop_hotkey is empty; the stop must always be bound")
	}
	if strings.TrimSpace(c.ResumeHotkey) == "" {
		return fmt.Errorf("resume_hotkey is empty; a stop that cannot be cleared is worse than no stop")
	}
	stop, err := keyspec.Parse(c.StopHotkey)
	if err != nil {
		return fmt.Errorf("stop_hotkey: %w", err)
	}
	resume, err := keyspec.Parse(c.ResumeHotkey)
	if err != nil {
		return fmt.Errorf("resume_hotkey: %w", err)
	}
	if keyspec.IsModifierVK(stop.VK) {
		return fmt.Errorf("stop_hotkey %q is only modifiers; it needs a key of its own, e.g. ctrl+alt+pause", c.StopHotkey)
	}
	if keyspec.IsModifierVK(resume.VK) {
		return fmt.Errorf("resume_hotkey %q is only modifiers; it needs a key of its own, e.g. ctrl+alt+home", c.ResumeHotkey)
	}
	if stop.VK == resume.VK && stop.Mods == resume.Mods {
		return fmt.Errorf("stop_hotkey and resume_hotkey are both %q; pressing it would stop and clear at once", stop.Name)
	}
	if c.Screenshot.Scale != "" {
		if _, err := platform.ParseScale(c.Screenshot.Scale); err != nil {
			return fmt.Errorf("screenshot.scale: %w", err)
		}
	}
	if c.Screenshot.Downscale < 0 {
		return fmt.Errorf("screenshot.downscale = %d; use 0 for native size or a positive longest edge", c.Screenshot.Downscale)
	}
	switch c.Screenshot.Backend {
	case "", "auto", "dxgi", "duplication", "gdi":
	default:
		return fmt.Errorf("screenshot.backend = %q; use \"auto\", \"dxgi\" or \"gdi\"", c.Screenshot.Backend)
	}
	if c.UI.Enabled {
		if err := validateLoopback(c.UI.Listen); err != nil {
			return err
		}
	}
	return c.validateMCP()
}

// validateMCP enforces the rule that makes a network endpoint acceptable: if it is
// reachable from anywhere but this machine, it needs a token.
//
// The refusal is a refusal, not a warning. A server that quietly serves the
// desktop to a whole LAN because nobody typed a token is the failure this check
// exists to prevent, and a warning in a log nobody reads is not a control.
func (c *Config) validateMCP() error {
	if !c.MCP.Enabled {
		return nil
	}
	if strings.TrimSpace(c.MCP.Listen) == "" {
		return fmt.Errorf("mcp.listen is empty; use %s for this machine only, or \"0.0.0.0:8791\" plus a token for the LAN", DefaultMCPListen)
	}
	if !strings.HasPrefix(c.MCP.Path, "/") {
		return fmt.Errorf("mcp.path = %q must start with \"/\", e.g. %q", c.MCP.Path, DefaultMCPPath)
	}
	if c.MCP.Token != "" {
		if len(c.MCP.Token) < MinTokenLength {
			return fmt.Errorf("mcp.token is %d characters; use at least %d so it cannot be guessed over the network", len(c.MCP.Token), MinTokenLength)
		}
		return nil
	}
	if isLoopbackAddr(c.MCP.Listen) {
		// Local only, no credential needed: the OS already keeps everything else out.
		return nil
	}
	return fmt.Errorf("mcp.listen = %q is reachable from the network, so mcp.token must be set (at least %d characters). "+
		"Anyone who can reach this endpoint can read the screen and move the pointer. "+
		"Generate one with: winmcp.exe -new-token",
		c.MCP.Listen, MinTokenLength)
}

// isLoopbackAddr reports whether an address binds only this machine.
func isLoopbackAddr(addr string) bool {
	host, _, err := splitHostPort(addr)
	if err != nil {
		return false
	}
	switch host {
	case "localhost":
		return true
	case "", "[::]":
		return false
	}
	host = strings.Trim(host, "[]")
	switch host {
	case "127.0.0.1", "::1":
		return true
	}
	// 127.0.0.0/8 is all loopback.
	if strings.HasPrefix(host, "127.") {
		return true
	}
	return false
}

// validateLoopback refuses any listen address that is not loopback.
//
// The panel can engage the stop and rewrite this file, so binding it to a network
// interface would put both on the network. 0.0.0.0 and an empty host are refused
// for exactly that reason, and the error says so rather than leaving the reader to
// wonder which part was unacceptable.
func validateLoopback(listen string) error {
	if strings.TrimSpace(listen) == "" {
		return fmt.Errorf("ui.listen is empty; use %s", DefaultListen)
	}
	host, port, err := splitHostPort(listen)
	if err != nil {
		return fmt.Errorf("ui.listen %q: %w", listen, err)
	}
	if port == "" {
		return fmt.Errorf("ui.listen %q has no port; use %s", listen, DefaultListen)
	}
	switch host {
	case "127.0.0.1", "localhost", "::1", "[::1]":
		return nil
	case "":
		return fmt.Errorf("ui.listen %q has no host, which would bind every interface; use %s so the panel stays on this machine", listen, DefaultListen)
	}
	return fmt.Errorf("ui.listen %q is not a loopback address; the control panel can engage the emergency stop and rewrite the config, so it must bind 127.0.0.1 (or ::1), not %s", listen, host)
}

// splitHostPort splits "host:port" without pulling in net, so this package stays
// dependency-free and the check is the same on every platform.
func splitHostPort(s string) (host, port string, err error) {
	// Bracketed IPv6.
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return "", "", fmt.Errorf("missing ']'")
		}
		host = s[:end+1]
		rest := s[end+1:]
		if rest == "" {
			return host, "", nil
		}
		if !strings.HasPrefix(rest, ":") {
			return "", "", fmt.Errorf("expected ':' after the address")
		}
		return host, rest[1:], nil
	}
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return s, "", nil
	}
	return s[:i], s[i+1:], nil
}

// Marshal renders the config as indented JSON with a trailing newline, so a
// person editing it by hand sees one field per line.
func (c *Config) Marshal() ([]byte, error) {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// File is the config file on disk.
type File struct {
	Path string
}

// DefaultPath returns the config path to use when none was given: next to the
// executable, which keeps a portable single-file install truly single-file.
func DefaultPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locating the executable: %w", err)
	}
	return filepath.Join(filepath.Dir(exe), "winmcp.json"), nil
}

// Load reads the file. A missing file is not an error: the defaults are written
// out so the person has something to edit.
func (f *File) Load() (*Config, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		if os.IsNotExist(err) {
			c := Default()
			if serr := f.Save(c); serr != nil {
				// Being unable to write the default is worth knowing about, but it
				// must not stop the server: the defaults are still usable.
				return c, fmt.Errorf("config file %s does not exist and could not be created (%v); running on defaults", f.Path, serr)
			}
			return c, nil
		}
		return nil, fmt.Errorf("reading %s: %w", f.Path, err)
	}
	return Parse(data)
}

// Save writes the config atomically: a temp file in the same directory, then a
// rename over the target. A half-written config would be read by the watcher and
// rejected, leaving the running server on the old chords while the file says
// something else.
func (f *File) Save(c *Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := c.Marshal()
	if err != nil {
		return fmt.Errorf("rendering the config: %w", err)
	}
	dir := filepath.Dir(f.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".winmcp-*.json")
	if err != nil {
		return fmt.Errorf("creating a temporary file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() {
		// If the rename happened this is already gone; if it did not, leaving a
		// stray temp file behind is worse than the extra call.
		os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("writing %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("flushing %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, f.Path); err != nil {
		return fmt.Errorf("replacing %s: %w", f.Path, err)
	}
	return nil
}

// GenerateToken returns a fresh MCP token: 20 random bytes rendered as base32, which
// is 32 characters of A-Z and 2-7.
//
// Base32 rather than hex because it is shorter for the same entropy and survives
// being typed off a screen; the alphabet is also safe unescaped in a URL, which
// matters because some MCP clients can only take the token as a query parameter.
// 160 bits is far past the point where guessing matters, and the reason to have a
// token at all is that a wrong guess must be hopeless rather than merely unlikely.
func GenerateToken() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating a token: %w", err)
	}
	return strings.ToUpper(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf)), nil
}

// NeedsToken reports whether the config has a network-reachable MCP endpoint with no
// credential. It is the condition under which the caller should generate one.
func (c *Config) NeedsToken() bool {
	return c.MCP.Enabled && c.MCP.Token == ""
}

// Signature returns a fingerprint of the file's contents, used to notice an edit
// made outside the panel.
//
// It is a content hash, not size-plus-mtime. The cheaper fingerprint looks right
// until a hand edit keeps the file the same length and lands in the same
// timestamp tick — which is exactly what happens when someone changes one chord
// for another of the same spelling length, and the result is a config edit that is
// silently never picked up. The file is a few hundred bytes, read once a second;
// hashing it costs nothing next to being wrong.
func (f *File) Signature() (string, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return "missing", nil
		}
		return "", err
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%d/%x", len(data), sum[:8]), nil
}
