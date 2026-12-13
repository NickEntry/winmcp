package tools

// Asking GitHub what the latest release is, without spending an API quota.
//
// # Two routes, and why the cheap one is first
//
// GitHub's REST API allows 60 requests an hour from an unauthenticated address, shared by
// everything on that address. On a real machine that quota was already gone — the check
// came back "HTTP 403 (rate limited)" while the release page loaded fine in a browser,
// which is the worst kind of failure: the tool looks broken and the network is fine.
//
// The release page does not have that limit. `GET /releases/latest` answers with a 302 whose
// Location header names the tag:
//
//	location: https://github.com/<owner>/<repo>/releases/tag/v1.16.0
//
// One request, no API, no quota, and it is the same URL a person would open. So that is the
// primary route. The API is the fallback, because the redirect gives only the tag — no
// assets, no checksum, no publish date — and something has to be available when the
// redirect is blocked by a proxy that rewrites Location headers.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// releaseRepo is where updates come from. Not configurable: a URL that can be changed is a
// URL that can be pointed at somebody else's binary, and this program replaces executables.
const releaseRepo = "NickEntry/winmcp"

// latestRelease is what a check found.
type latestRelease struct {
	Version string
	// PageURL is the release page, for a person who wants to read it.
	PageURL string
	// PublishedAt is empty when the cheap route answered: the redirect does not carry it.
	PublishedAt string
	// Via names which route answered, so a failure can be explained.
	Via string
}

// fetchLatestRelease asks for the newest release, cheap route first.
func fetchLatestRelease(ctx context.Context) (latestRelease, error) {
	// Route 1: the redirect. No quota, and the answer is in a header.
	if rel, err := latestFromRedirect(ctx); err == nil {
		return rel, nil
	} else {
		redirectErr := err

		// Route 2: the API. Slower to fail when rate limited, but it carries the publish
		// date and it is what works when a proxy eats the Location header.
		rel, apiErr := latestFromAPI(ctx)
		if apiErr == nil {
			rel.Via = "api"
			return rel, nil
		}
		// Both failed. Report both, because they fail for different reasons and the person
		// reading it needs to know which one to fix.
		return latestRelease{}, fmt.Errorf("both routes failed — the release page said %v; the API said %v", redirectErr, apiErr)
	}
}

// latestFromRedirect reads the tag out of the Location header.
func latestFromRedirect(ctx context.Context) (latestRelease, error) {
	u := fmt.Sprintf("https://github.com/%s/releases/latest", releaseRepo)

	// Redirects are NOT followed: the answer is the redirect itself, and following it would
	// download a whole HTML page to learn one string.
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return latestRelease{}, err
	}
	req.Header.Set("User-Agent", "winmcp")

	resp, err := client.Do(req)
	if err != nil {
		return latestRelease{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return latestRelease{}, fmt.Errorf("expected a redirect from the release page, got HTTP %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return latestRelease{}, fmt.Errorf("the release page redirected without a Location header")
	}
	// Location ends in /releases/tag/vX.Y.Z. Parsing the URL rather than splitting on "/"
	// keeps a query string or a trailing slash from becoming part of the version.
	parsed, err := url.Parse(loc)
	if err != nil {
		return latestRelease{}, fmt.Errorf("the Location header is not a URL: %w", err)
	}
	seg := parsed.Path
	if i := strings.LastIndex(seg, "/tag/"); i >= 0 {
		seg = seg[i+len("/tag/"):]
	} else {
		return latestRelease{}, fmt.Errorf("the redirect does not point at a tag: %s", loc)
	}
	tag := strings.TrimSuffix(seg, "/")
	if tag == "" {
		return latestRelease{}, fmt.Errorf("the redirect names an empty tag")
	}
	return latestRelease{
		Version: strings.TrimPrefix(tag, "v"),
		PageURL: loc,
		Via:     "redirect",
	}, nil
}

// latestFromAPI asks the REST API. It carries the publish date, and it is the fallback.
func latestFromAPI(ctx context.Context) (latestRelease, error) {
	u := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", releaseRepo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return latestRelease{}, err
	}
	// GitHub rejects a request with no User-Agent.
	req.Header.Set("User-Agent", "winmcp")
	req.Header.Set("Accept", "application/vnd.github+json")

	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return latestRelease{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 403 is the quota, and it is the one worth naming: "try again later" is wrong
		// advice when the limit resets in an hour and the redirect route exists.
		if resp.StatusCode == http.StatusForbidden {
			return latestRelease{}, fmt.Errorf("HTTP 403, which is usually the unauthenticated quota (60 requests an hour, shared by every program on this address)")
		}
		return latestRelease{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return latestRelease{}, err
	}
	var payload struct {
		TagName     string `json:"tag_name"`
		HTMLURL     string `json:"html_url"`
		PublishedAt string `json:"published_at"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return latestRelease{}, fmt.Errorf("the response is not valid JSON: %w", err)
	}
	if payload.TagName == "" {
		return latestRelease{}, fmt.Errorf("the release has no tag")
	}
	return latestRelease{
		Version:     strings.TrimPrefix(payload.TagName, "v"),
		PageURL:     payload.HTMLURL,
		PublishedAt: payload.PublishedAt,
	}, nil
}
