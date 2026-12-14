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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/pever"
)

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
	// CheckedVia names the route that answered: "redirect" (the release page, no quota) or
	// "api". It is reported because the two have different failure modes, and knowing
	// which one ran makes a future failure explainable.
	CheckedVia string `json:"checked_via,omitempty"`
	// Note explains anything a caller needs to know, including a failed check.
	Note string `json:"note,omitempty"`
}

// UpdateCheck asks GitHub for the latest release and compares it with this build.
func (s *Server) UpdateCheck(ctx context.Context, _ *mcp.CallToolRequest, _ UpdateCheckIn) (*mcp.CallToolResult, UpdateCheckOut, error) {
	out := UpdateCheckOut{Current: s.Version}

	rel, err := fetchLatestRelease(ctx)
	if err != nil {
		// A failed check is not a tool error: the answer is "could not find out", which is
		// different from "you are up to date" and the note says so.
		out.Note = fmt.Sprintf("could not check: %v. This says nothing about whether an update exists.", err)
		s.fillUpdater(&out)
		return nil, out, nil
	}
	out.Latest = rel.Version
	out.PublishedAt = rel.PublishedAt
	out.ReleaseURL = rel.PageURL
	out.CheckedVia = rel.Via
	out.UpdateAvailable = pever.Compare(s.Version, rel.Version) < 0
	s.fillUpdater(&out)

	switch {
	case out.UpdateAvailable && out.UpdaterFound:
		out.Note = fmt.Sprintf("%s -> %s. Call update_apply with confirm=true to install it, or download it yourself from the release page.", s.Version, rel.Version)
	case out.UpdateAvailable && !out.UpdaterFound:
		out.Note = fmt.Sprintf("%s -> %s, but update.exe was not found beside the server, so the install has to be done by hand from the release page.", s.Version, rel.Version)
	case !out.UpdateAvailable:
		out.Note = fmt.Sprintf("this build (%s) is the newest published (%s)", s.Version, rel.Version)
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
//
// The stop check comes first: replacing the binary ends this process, and a process
// that ends takes its in-memory stop state with it. While the stop is engaged the AI
// has no business restarting the server.
func (s *Server) UpdateApply(ctx context.Context, _ *mcp.CallToolRequest, in UpdateApplyIn) (*mcp.CallToolResult, UpdateApplyOut, error) {
	if err := s.writeGuard("update_apply"); err != nil {
		return nil, UpdateApplyOut{}, err
	}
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

	// A build that is already at the newest release has nothing to install. The
	// updater would compare, print "already up to date" and exit without touching
	// the file — but the shutdown hook below would still end the server (and start
	// a new copy if restart was asked). So the comparison happens first, with the
	// same answer update_check gives, and nothing is started when there is nothing
	// to do.
	//
	// An empty Version means this process was not told what it is (tests, embedded
	// use); there is nothing to compare against, so the updater's own check decides.
	if s.Version != "" {
		rel, err := fetchLatestRelease(ctx)
		if err != nil {
			return nil, UpdateApplyOut{}, fmt.Errorf(
				"could not check which version is published, so the updater was not started "+
					"(it needs the same answer, and its output cannot be seen from here): %w", err)
		}
		if install, why := shouldInstall(s.Version, rel.Version); !install {
			s.Logf("update_apply: nothing to install: %s", why)
			return nil, UpdateApplyOut{Started: false, Note: why}, nil
		}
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

	// The updater cannot replace the running image until this process is gone, so the
	// server has to actually exit — the tool description promises it, and without it
	// the swap waits forever and restart=true starts a second copy that cannot bind
	// the hotkeys the first one still holds. The response is sent first: the delay
	// gives the client a moment to receive the result before the transport closes.
	// A process that has no shutdown hook (a test server, an embedded use) is told so
	// rather than left believing something will happen.
	note := "the updater is running. This server will stop so its file can be replaced; " +
		"if restart was requested the new version starts in its place. " +
		"The previous binary is kept as winmcp.exe.old until the next update."
	if s.RequestShutdown != nil {
		go func() {
			time.Sleep(750 * time.Millisecond)
			s.RequestShutdown("update_apply")
		}()
	} else {
		note = "the updater is running, but this process has no shutdown hook, so it will keep " +
			"holding winmcp.exe. The updater retries the swap for a short while; quit the server " +
			"to let it finish. The previous binary is kept as winmcp.exe.old until the next update."
	}

	out := UpdateApplyOut{
		Started: true,
		Command: updater + " " + strings.Join(args, " "),
		Note:    note,
	}
	return nil, out, nil
}

// shouldInstall compares the running build with the published release and reports
// whether the updater has anything to do. When it does not, the second return is the
// sentence the caller hands back.
//
// The comparison is pever.Compare — the same one update_check uses and the same one
// the updater itself runs on the file's version resource — so the three cannot
// disagree about what "newest" means.
func shouldInstall(current, latest string) (bool, string) {
	switch cmp := pever.Compare(current, latest); {
	case latest == "":
		return false, fmt.Sprintf("the release page named no version, so nothing was started; this build (%s) is unchanged", current)
	case cmp == 0:
		return false, fmt.Sprintf("this build (%s) is already the newest published release — nothing to install, and the server keeps running", current)
	case cmp > 0:
		return false, fmt.Sprintf("this build (%s) is newer than the newest published release (%s) — nothing to install, and the server keeps running", current, latest)
	}
	return true, ""
}
