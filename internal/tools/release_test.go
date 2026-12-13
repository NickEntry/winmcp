package tools

// How the update check finds the latest version.
//
// The first implementation asked the REST API, and on the real machine it came back
// "HTTP 403 (rate limited)" while the release page loaded fine in a browser — the tool
// looked broken and the network was healthy. The release page redirects to the newest tag
// and has no quota, so that is the primary route now.

import (
	"context"
	"strings"
	"testing"
)

// The redirect route must produce a version, and must not be affected by the API quota.
//
// This is a live check: it hits github.com. It is skipped when the network is unavailable,
// and it asserts only that a version came back — not which version, because that changes
// with every release.
func TestLatestReleaseFromRedirect(t *testing.T) {
	if testing.Short() {
		t.Skip("network test")
	}
	rel, err := latestFromRedirect(context.Background())
	if err != nil {
		t.Skipf("the release page is not reachable from here: %v", err)
	}
	if rel.Version == "" {
		t.Fatal("no version came back from the redirect")
	}
	// A version, not a tag with the v still on it, and not a path fragment.
	if strings.HasPrefix(rel.Version, "v") {
		t.Errorf("version = %q; the leading v should be stripped", rel.Version)
	}
	if strings.ContainsAny(rel.Version, "/?#") {
		t.Errorf("version = %q, which looks like a URL fragment rather than a version", rel.Version)
	}
	if rel.Via != "redirect" {
		t.Errorf("Via = %q, want redirect", rel.Via)
	}
	if !strings.Contains(rel.PageURL, "/releases/tag/") {
		t.Errorf("PageURL = %q, which is not a release page", rel.PageURL)
	}
}

// The combined fetch must report which route answered, so a future failure is explainable.
func TestFetchLatestReleaseNamesItsRoute(t *testing.T) {
	if testing.Short() {
		t.Skip("network test")
	}
	rel, err := fetchLatestRelease(context.Background())
	if err != nil {
		t.Skipf("no network: %v", err)
	}
	if rel.Via == "" {
		t.Error("Via is empty, so a failure could not be attributed to a route")
	}
	if rel.Via != "redirect" && rel.Via != "api" {
		t.Errorf("Via = %q, want redirect or api", rel.Via)
	}
}
