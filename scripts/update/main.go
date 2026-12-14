// Command update replaces winmcp.exe with a newer release.
//
// # Why it is a separate program
//
// A running executable cannot overwrite itself on Windows: the file is locked for the
// lifetime of the process. So the updater cannot be a function inside winmcp — it has to
// be a different image, started after winmcp exits, which swaps the file and gets out of
// the way.
//
// # Two ways in
//
//	update.exe                       looks for winmcp.exe beside itself
//	update.exe --target <path>       updates the file at that path
//	update.exe --check               reports whether an update exists and exits
//
// The path argument exists because "beside itself" is a guess: an MCP client may launch
// the server from anywhere, and a person may keep the exe somewhere the updater was not
// copied to.
//
// # What it will not do
//
// It does not update without being asked. There is no background timer and no automatic
// check on start: an executable that replaces itself while a model is using it is a way to
// lose work, and the person running it did not ask for that.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"winmcp/internal/pever"
)

// releaseRepo is where updates come from. Not configurable on purpose: a URL that can be
// changed is a URL that can be pointed at somebody else's binary, and this program replaces
// executables.
const releaseRepo = "NickEntry/winmcp"

// httpTimeout bounds every network call. A hung request while somebody waits for an update
// is worse than a fast failure they can retry.
const httpTimeout = 60 * time.Second

// maxExeSize is the largest winmcp.exe accepted from a release zip.
const maxExeSize = 128 << 20

// replaceRetryTimeout bounds how long the swap waits for the running server to let go
// of its image. The server exits about a second after it starts the updater; a few
// seconds past that covers a slow exit and a virus scanner holding the file.
const replaceRetryTimeout = 15 * time.Second

func main() {
	var (
		target  = flag.String("target", "", "path to the winmcp.exe to update; default is beside this program")
		check   = flag.Bool("check", false, "report whether an update is available, and change nothing")
		force   = flag.Bool("force", false, "update even when the installed version is the same or newer")
		version = flag.String("version", "", "install this version instead of the latest, e.g. 1.15.1")
		restart = flag.Bool("restart", false, "start the new winmcp after updating")
		dryRun  = flag.Bool("dry-run", false, "do everything except replace the file")
	)
	flag.Parse()

	if err := runUpdate(*target, *check, *force, *version, *restart, *dryRun); err != nil {
		fmt.Fprintf(os.Stderr, "\nupdate failed: %v\n", err)
		os.Exit(1)
	}
}

// --- the real implementation -------------------------------------------------

func runUpdate(target string, checkOnly, force bool, wantVersion string, restart, dryRun bool) error {
	// 1. Find the executable to replace.
	path, err := resolveTarget(target)
	if err != nil {
		return err
	}
	fmt.Printf("target:  %s\n", path)

	// 2. What is installed now.
	//
	// The resource is read rather than running the program: the version being replaced may
	// be the broken one, and a program that cannot start cannot be asked anything.
	local, err := pever.Read(path)
	if err != nil {
		return fmt.Errorf("cannot read the version of %s, so there is no safe way to decide whether to replace it: %w", path, err)
	}
	fmt.Printf("current: %s\n", local.FileVersion)

	// 3. What is available.
	rel, err := fetchRelease(wantVersion)
	if err != nil {
		return err
	}
	fmt.Printf("latest:  %s\n", rel.Version)

	cmp := pever.Compare(local.FileVersion, rel.Version)
	switch {
	case cmp == 0 && !force:
		fmt.Println("\nalready up to date")
		return nil
	case cmp > 0 && !force:
		fmt.Printf("\ninstalled version %s is newer than %s; use --force to replace it anyway\n", local.FileVersion, rel.Version)
		return nil
	}

	if checkOnly {
		fmt.Printf("\nan update is available: %s -> %s\n", local.FileVersion, rel.Version)
		return nil
	}

	// 4. Download and verify.
	fmt.Printf("\ndownloading %s ...\n", rel.AssetName)
	zipData, err := download(rel.AssetURL)
	if err != nil {
		return err
	}
	exeData, err := extractExe(zipData)
	if err != nil {
		return err
	}
	rel.SHA256 = lastSum
	if rel.SHA256 != "" {
		sum := sha256.Sum256(exeData)
		got := hex.EncodeToString(sum[:])
		if !strings.EqualFold(got, rel.SHA256) {
			return fmt.Errorf("the downloaded executable does not match the published checksum:\n  expected %s\n  got      %s", rel.SHA256, got)
		}
		fmt.Printf("checksum ok (%s...)\n", got[:16])
	} else {
		// No checksum in the release. Say so rather than implying verification happened.
		fmt.Println("WARNING: the release carries no checksum, so the download was not verified")
	}

	if dryRun {
		fmt.Printf("\n--dry-run: would replace %s with %d bytes of %s\n", path, len(exeData), rel.Version)
		return nil
	}

	// 5. Replace, with the running-exe problem handled.
	if err := replaceExecutable(path, exeData); err != nil {
		return err
	}
	fmt.Printf("\nupdated %s to %s\n", path, rel.Version)

	if restart {
		fmt.Println("starting the new version ...")
		cmd := exec.Command(path)
		cmd.Dir = filepath.Dir(path)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("the update succeeded but the new version did not start: %w", err)
		}
	}
	return nil
}

// resolveTarget decides which file to update.
func resolveTarget(target string) (string, error) {
	if target != "" {
		abs, err := filepath.Abs(target)
		if err != nil {
			return "", err
		}
		if st, err := os.Stat(abs); err != nil {
			return "", fmt.Errorf("no file at %s: %w", abs, err)
		} else if st.IsDir() {
			return "", fmt.Errorf("%s is a directory, not an executable", abs)
		}
		return abs, nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot locate this program, so it cannot look for winmcp beside itself: %w", err)
	}
	dir := filepath.Dir(self)
	candidate := filepath.Join(dir, "winmcp.exe")
	if _, err := os.Stat(candidate); err != nil {
		return "", fmt.Errorf("no winmcp.exe beside this updater (%s); pass --target <path> to name one", dir)
	}
	return candidate, nil
}

// release is one downloadable version.
type release struct {
	Version   string
	AssetName string
	AssetURL  string
	// SHA256 is read from the winmcp.exe.sha256 inside the zip, empty when absent.
	SHA256 string
}

// fetchRelease asks GitHub for the latest release, or for a named tag.
//
// The API is used here rather than the release page's redirect, and the difference from
// update_check is deliberate: this call needs the ASSET list — a URL and a size per
// architecture — and the redirect carries only a tag. The check tool can answer from the
// redirect; the installer cannot.
//
// The cost is the unauthenticated quota, which is why this is the tool a person runs
// occasionally rather than the one a client polls.
func fetchRelease(want string) (release, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", releaseRepo)
	if want != "" {
		url = fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/v%s", releaseRepo, strings.TrimPrefix(want, "v"))
	}
	body, err := get(url)
	if err != nil {
		return release{}, fmt.Errorf("asking GitHub for the release: %w", err)
	}

	var payload struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return release{}, fmt.Errorf("the release list is not valid JSON: %w", err)
	}
	if payload.TagName == "" {
		return release{}, fmt.Errorf("the release has no tag, so there is no version to compare against")
	}

	arch := "amd64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	suffix := fmt.Sprintf("-windows-%s.zip", arch)
	var out release
	out.Version = strings.TrimPrefix(payload.TagName, "v")
	for _, a := range payload.Assets {
		if strings.HasSuffix(a.Name, suffix) {
			out.AssetName = a.Name
			out.AssetURL = a.URL
			break
		}
	}
	if out.AssetURL == "" {
		return release{}, fmt.Errorf("release %s has no %s asset; the architectures it does publish are: %s",
			out.Version, suffix, assetList(payload.Assets))
	}
	return out, nil
}

func assetList(assets []struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}) string {
	if len(assets) == 0 {
		return "(none)"
	}
	names := make([]string, 0, len(assets))
	for _, a := range assets {
		names = append(names, a.Name)
	}
	return strings.Join(names, ", ")
}

// get performs a GET with a timeout and GitHub's expected headers.
func get(url string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// GitHub rejects a request with no User-Agent.
	req.Header.Set("User-Agent", "winmcp-updater")
	req.Header.Set("Accept", "application/vnd.github+json")
	client := &http.Client{Timeout: httpTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Name the status: 404 means "no such release", 403 usually means rate limited,
		// and those need different responses from the person reading it.
		hint := ""
		switch resp.StatusCode {
		case http.StatusNotFound:
			hint = " (no such release, or the repository is private)"
		case http.StatusForbidden:
			hint = " (rate limited, or blocked; try again later)"
		}
		return nil, fmt.Errorf("HTTP %d%s", resp.StatusCode, hint)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

func download(url string) ([]byte, error) {
	return get(url)
}

// extractExe pulls winmcp.exe out of the release zip, along with its checksum if present.
func extractExe(zipData []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return nil, fmt.Errorf("the download is not a valid zip: %w", err)
	}
	var exe []byte
	var wantSum string
	for _, f := range zr.File {
		base := filepath.Base(f.Name)
		switch {
		case strings.EqualFold(base, "winmcp.exe"), strings.EqualFold(base, "winmcp-arm64.exe"):
			rc, err := f.Open()
			if err != nil {
				return nil, fmt.Errorf("opening %s in the zip: %w", f.Name, err)
			}
			// One byte past the cap: a read that stops exactly at the limit cannot
			// tell "the file is exactly this big" from "there is more". A truncated
			// exe passes only when the zip carries no checksum, so it has to be an
			// error rather than a silent cut.
			exe, err = io.ReadAll(io.LimitReader(rc, maxExeSize+1))
			rc.Close()
			if err != nil {
				return nil, fmt.Errorf("reading %s from the zip: %w", f.Name, err)
			}
			if int64(len(exe)) > maxExeSize {
				return nil, fmt.Errorf("%s in the zip is larger than %d MB; refusing to install it", f.Name, maxExeSize>>20)
			}
		case strings.EqualFold(base, "winmcp.exe.sha256"):
			rc, err := f.Open()
			if err == nil {
				sum, _ := io.ReadAll(io.LimitReader(rc, 1024))
				rc.Close()
				fields := strings.Fields(string(sum))
				if len(fields) > 0 {
					wantSum = fields[0]
				}
			}
		}
	}
	if exe == nil {
		return nil, fmt.Errorf("the zip contains no winmcp.exe; it holds: %s", zipNames(zr))
	}
	// Stash the checksum where the caller can see it.
	lastSum = wantSum
	return exe, nil
}

// lastSum carries the checksum out of extractExe. A package-level variable is ugly; the
// alternative is a return type used once, and this file is small enough that the ugliness
// is cheaper than the ceremony.
var lastSum string

func zipNames(zr *zip.Reader) string {
	names := make([]string, 0, len(zr.File))
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	return strings.Join(names, ", ")
}

// replaceExecutable swaps the file on disk.
//
// Windows locks a running executable, so the new bytes go to a sibling file first and are
// then moved into place with a rename. The old file is kept as .old until the next run:
// if the new one is broken, the person still has the previous binary sitting next to it
// rather than needing to download it again.
//
// The order matters and is not obvious:
//
//	write new to .new   (a crash here leaves the old file untouched)
//	rename old to .old  (a crash here leaves no winmcp.exe, but .old is intact)
//	rename .new to target
//
// There is a window between the last two where the target does not exist. It cannot be
// avoided without a transactional filesystem API, and it is short. What must not happen is
// overwriting the target before the replacement is known to be complete, which is why the
// bytes are written and flushed first.
func replaceExecutable(target string, data []byte) error {
	dir := filepath.Dir(target)
	base := filepath.Base(target)
	newPath := filepath.Join(dir, base+".new")
	oldPath := filepath.Join(dir, base+".old")

	// Clean up from a previous attempt so a stale .new cannot be mistaken for this one.
	//
	// Only a regular file is removed. os.Remove succeeds on an empty directory too, and a
	// directory sitting where the temporary file goes is exactly how this function's
	// failure path is tested — so removing it unconditionally would delete the obstacle
	// and then quietly do the update, which is the opposite of what a blocked write should
	// do. On a real system that directory would be a mistake by a person or by antivirus,
	// and reporting it is better than clearing it.
	if st, err := os.Lstat(newPath); err == nil && st.Mode().IsRegular() {
		os.Remove(newPath)
	}

	f, err := os.OpenFile(newPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return fmt.Errorf("creating %s: %w (is the directory writable? an update to Program Files needs an elevated updater)", newPath, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(newPath)
		return fmt.Errorf("writing the new executable: %w", err)
	}
	// Flushed before the rename: a rename that lands before the data does leaves the
	// target pointing at a file whose contents never reached the disk.
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(newPath)
		return fmt.Errorf("flushing the new executable: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(newPath)
		return fmt.Errorf("closing the new executable: %w", err)
	}

	// Move the current one aside. If this fails the target is still intact.
	//
	// A previous .old that is not a regular file is a mistake by a person or a tool,
	// and os.Remove would happily delete an empty directory there and carry on; say
	// so instead, the same way the .new obstacle above is reported.
	if st, err := os.Lstat(oldPath); err == nil {
		if !st.Mode().IsRegular() {
			os.Remove(newPath)
			return fmt.Errorf("%s exists and is not a regular file (mode %s); move it aside and retry", oldPath, st.Mode())
		}
		if err := os.Remove(oldPath); err != nil {
			os.Remove(newPath)
			return fmt.Errorf("removing the previous %s: %w", oldPath, err)
		}
	}
	// The rename may hit a sharing violation while the old process is still on its way
	// out, so it retries for a few seconds instead of failing on the first attempt.
	if err := renameWithRetry(target, oldPath, replaceRetryTimeout); err != nil {
		os.Remove(newPath)
		return fmt.Errorf("moving the current executable aside: %w (it may be running: close winmcp and try again)", err)
	}
	if err := renameWithRetry(newPath, target, replaceRetryTimeout); err != nil {
		// Put the old one back: leaving no executable at all is worse than leaving the
		// old version.
		if rerr := renameWithRetry(oldPath, target, replaceRetryTimeout); rerr != nil {
			return fmt.Errorf("the new executable could not be moved into place (%w) AND the old one could not be restored (%v); the previous version is at %s", err, rerr, oldPath)
		}
		os.Remove(newPath)
		return fmt.Errorf("moving the new executable into place: %w (the previous version was restored)", err)
	}
	return nil
}

// renameWithRetry moves src to dst, retrying until timeout has passed.
//
// Windows refuses a rename while a handle still holds the file; the server that
// started this updater exits a moment after its tool call returns, so the first
// attempts can land before that. Retrying turns the race into a short wait.
func renameWithRetry(src, dst string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := os.Rename(src, dst)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}
