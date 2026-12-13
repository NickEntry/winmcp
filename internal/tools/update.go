package tools

// Checking for and applying updates, from inside the running server.
//
// # Why the check is a tool and the install is not
//
// Checking is read-only and useful at any time: a person asks "is there a newer one" and
// the answer costs a network request. Installing replaces the executable that is currently
// running this conversation — which is exactly the kind of action that must not happen
// because a model decided to be helpful. So update_check is a tool; update_apply exists
// but refuses unless the caller passes an explicit confirmation, and the refusal explains
// what will happen.
//
// # Why a separate updater binary
//
// Windows locks a running executable, so nothing can overwrite its own image. The server
// starts update.exe and exits; the updater waits for the file to be free, swaps it, and
// optionally starts the new version. The tool's job is to find that binary and hand it the
// right arguments, not to do the replacement itself.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/pever"
)

// updateCheckTimeout bounds the network request. A person waiting for "is there an update"
// should get an answer or a failure, not a hang.
const updateCheckTimeout = 20 * time.Second

// UpdateCheckIn has no parameters.
type UpdateCheckIn struct{}

// UpdateCheckOut reports what the check found.
type UpdateCheckOut struct {
	// Current is the version this process is running.
	Current string `json:"current"`
	// Latest is the newest published release, empty when the check failed.
	Latest string `json:"latest,omitempty"`
	// UpdateAvailable is true when Latest is newer than Current.
	UpdateAvailable bool `json:"update_available"`
	// ReleaseURL is where a person would download it by hand.
	ReleaseURL string `json:"release_url,omitempty"`
	// PublishedAt is the release date, so a reader can tell a fresh release from an old one.
	PublishedAt string `json:"published_at,omitempty"`
	// UpdaterFound reports whether update.exe is available to do the install.
	UpdaterFound bool `json:"updater_found"`
	// UpdaterPath is where it was found.
	UpdaterPath string `json:"updater_path,omitempty"`
	// Note explains anything a caller needs to know, including a failed check.
	Note string `json:"note,omitempty"`
}

// UpdateCheck asks GitHub for the latest release and compares it with this build.
func (s *Server) UpdateCheck(ctx context.Context, _ *mcp.CallToolRequest, _ UpdateCheckIn) (*mcp.CallToolResult, UpdateCheckOut, error) {
	out := UpdateCheckOut{Current: s.Version}

	latest, published, url, err := fetchLatestRelease(ctx)
	if err != nil {
		// A failed check is not a tool error: the answer is "could not find out", which is
		// different from "you are up to date" and the note says so.
		out.Note = fmt.Sprintf("could not check: %v. This says nothing about whether an update exists.", err)
		s.fillUpdater(&out)
		return nil, out, nil
	}
	out.Latest = latest
	out.PublishedAt = published
	out.ReleaseURL = url
	out.UpdateAvailable = pever.Compare(s.Version, latest) < 0
	s.fillUpdater(&out)

	switch {
	case out.UpdateAvailable && out.UpdaterFound:
		out.Note = fmt.Sprintf("%s -> %s. Call update_apply with confirm=true to install it, or download it yourself from the release page.", s.Version, latest)
	case out.UpdateAvailable && !out.UpdaterFound:
		out.Note = fmt.Sprintf("%s -> %s, but update.exe was not found beside the server, so the install has to be done by hand from the release page.", s.Version, latest)
	case !out.UpdateAvailable:
		out.Note = fmt.Sprintf("this build (%s) is the newest published (%s)", s.Version, latest)
	}
	return nil, out, nil
}

// fillUpdater locates update.exe.
func (s *Server) fillUpdater(out *UpdateCheckOut) {
	self, err := os.Executable()
	if err != nil {
		return
	}
	candidate := filepath.Join(filepath.Dir(self), "update.exe")
	if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
		out.UpdaterFound = true
		out.UpdaterPath = candidate
	}
}

// fetchLatestRelease asks the GitHub API for the newest tag.
func fetchLatestRelease(ctx context.Context) (version, published, url string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://api.github.com/repos/NickEntry/winmcp/releases/latest", nil)
	if err != nil {
		return "", "", "", err
	}
	// GitHub rejects a request with no User-Agent.
	req.Header.Set("User-Agent", "winmcp")
	req.Header.Set("Accept", "application/vnd.github+json")

	client := &http.Client{Timeout: updateCheckTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		hint := ""
		switch resp.StatusCode {
		case http.StatusNotFound:
			hint = " (no release found, or the repository is not public)"
		case http.StatusForbidden:
			hint = " (rate limited; try again later)"
		}
		return "", "", "", fmt.Errorf("HTTP %d%s", resp.StatusCode, hint)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", "", err
	}
	var payload struct {
		TagName     string `json:"tag_name"`
		HTMLURL     string `json:"html_url"`
		PublishedAt string `json:"published_at"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", "", "", fmt.Errorf("the response is not valid JSON: %w", err)
	}
	if payload.TagName == "" {
		return "", "", "", fmt.Errorf("the release has no tag, so there is no version to compare")
	}
	return strings.TrimPrefix(payload.TagName, "v"), payload.PublishedAt, payload.HTMLURL, nil
}

// UpdateApplyIn asks for the install to happen.
type UpdateApplyIn struct {
	// Confirm must be true. Without it the call refuses and explains — the shape of a
	// refusal that cannot happen by accident.
	Confirm bool `json:"confirm" jsonschema:"must be true. The server's own executable is replaced and the server stops; without this the call only reports what it would do"`
	// Restart starts the new version after the swap.
	Restart bool `json:"restart,omitempty" jsonschema:"start the new version once the file is replaced. The current process exits either way — Windows cannot replace a running executable"`
}

// UpdateApplyOut reports what was started.
type UpdateApplyOut struct {
	Started bool   `json:"started"`
	Command string `json:"command,omitempty"`
	Note    string `json:"note"`
}

// UpdateApply launches the updater against this executable.
func (s *Server) UpdateApply(ctx context.Context, _ *mcp.CallToolRequest, in UpdateApplyIn) (*mcp.CallToolResult, UpdateApplyOut, error) {
	if !in.Confirm {
		return nil, UpdateApplyOut{}, fmt.Errorf(
			"refusing to replace the running executable without confirm=true. " +
				"This stops the server, replaces winmcp.exe on disk, and cannot be undone from here — " +
				"the previous binary is kept as winmcp.exe.old. " +
				"Call update_check first to see what version would be installed")
	}
	if runtime.GOOS != "windows" {
		return nil, UpdateApplyOut{}, fmt.Errorf("self-update only applies on Windows")
	}

	self, err := os.Executable()
	if err != nil {
		return nil, UpdateApplyOut{}, fmt.Errorf("cannot locate this executable: %w", err)
	}
	updater := filepath.Join(filepath.Dir(self), "update.exe")
	if st, err := os.Stat(updater); err != nil || st.IsDir() {
		return nil, UpdateApplyOut{}, fmt.Errorf(
			"update.exe is not beside the server (%s), so the install has to be done by hand: "+
				"download the release zip and replace the file", filepath.Dir(self))
	}

	args := []string{"--target", self}
	if in.Restart {
		args = append(args, "--restart")
	}
	cmd := exec.Command(updater, args...)
	cmd.Dir = filepath.Dir(self)
	// Detached: this process is about to be replaced, so the updater must not be its
	// child in any way that would die with it.
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, UpdateApplyOut{}, fmt.Errorf("starting the updater: %w", err)
	}

	s.Logf("update_apply started %s %v", updater, args)
	out := UpdateApplyOut{
		Started: true,
		Command: updater + " " + strings.Join(args, " "),
		Note: "the updater is running. This server will stop so its file can be replaced; " +
			"if restart was requested the new version starts in its place. " +
			"The previous binary is kept as winmcp.exe.old until the next update.",
	}
	return nil, out, nil
}
