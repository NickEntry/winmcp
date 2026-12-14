package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"winmcp/internal/config"
	"winmcp/internal/safety"
)

// fakeBackend is a panel backend with no process behind it.
type fakeBackend struct {
	state *safety.State
	cfg   *config.Config
	// bound is what Bindings reports; it starts equal to the config's chords.
	boundStop, boundResume string
	bindErr                string
	saveErr                error

	mu    sync.Mutex
	saves []*config.Config
	logs  []string

	shot    []byte
	shotErr error
}

func newFake() *fakeBackend {
	cfg := config.Default()
	return &fakeBackend{
		state:       safety.New(),
		cfg:         cfg,
		boundStop:   "Ctrl+Alt+Pause",
		boundResume: "Ctrl+Alt+Home",
	}
}

func (f *fakeBackend) State() *safety.State   { return f.state }
func (f *fakeBackend) Config() *config.Config { return f.cfg }
func (f *fakeBackend) Bindings() (string, string, error) {
	if f.bindErr != "" {
		return f.boundStop, f.boundResume, fmt.Errorf("%s", f.bindErr)
	}
	return f.boundStop, f.boundResume, nil
}
func (f *fakeBackend) Save(cfg *config.Config) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	f.cfg = cfg
	// Mirror the manager: the chords follow the config.
	f.boundStop, f.boundResume = cfg.StopHotkey, cfg.ResumeHotkey
	f.saves = append(f.saves, cfg)
	return nil
}
func (f *fakeBackend) Capabilities() any {
	return map[string]any{"capture": map[string]any{"backend": "dxgi"}}
}

func (f *fakeBackend) ScreenshotPNG(ctx context.Context) ([]byte, error) {
	if f.shotErr != nil {
		return nil, f.shotErr
	}
	return f.shot, nil
}

func (f *fakeBackend) MCP() MCPState {
	return MCPState{
		Running: true,
		Bound:   f.cfg.MCP.Listen,
		URLs:    []string{"http://" + f.cfg.MCP.Listen + f.cfg.MCP.Path},
		LAN:     !strings.HasPrefix(f.cfg.MCP.Listen, "127."),
	}
}
func (f *fakeBackend) Logf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

func (f *fakeBackend) saveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saves)
}

// newTestPanel starts a real HTTP server on a random loopback port, so the tests
// exercise the routing and the guards rather than the handlers in isolation.
func newTestPanel(t *testing.T) (*fakeBackend, *httptest.Server) {
	t.Helper()
	be := newFake()
	p := New(be, "test")
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.handleIndex)
	mux.HandleFunc("/api/state", p.handleState)
	mux.HandleFunc("/api/stop", p.handleStop)
	mux.HandleFunc("/api/resume", p.handleResume)
	mux.HandleFunc("/api/config", p.handleConfig)
	mux.HandleFunc("/api/chord", p.handleChord)
	mux.HandleFunc("/api/token", p.handleToken)
	mux.HandleFunc("/api/screenshot.png", p.handleScreenshot)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return be, ts
}

func post(t *testing.T, ts *httptest.Server, path, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(data)
}

func get(t *testing.T, ts *httptest.Server, path string) (int, string) {
	t.Helper()
	res, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res.StatusCode, string(data)
}

func TestIndexServesThePage(t *testing.T) {
	_, ts := newTestPanel(t)
	code, body := get(t, ts, "/")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	for _, want := range []string{"急停", "解除急停", "保存并生效", "stopChord", "resumeChord"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
}

func TestStateReportsEverything(t *testing.T) {
	be, ts := newTestPanel(t)
	be.state.Stop(safety.SourceHotkey)
	code, body := get(t, ts, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("status = %d: %s", code, body)
	}
	var out StateOut
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Stopped {
		t.Error("stopped = false")
	}
	if out.BoundStop != "Ctrl+Alt+Pause" {
		t.Errorf("bound_stop = %q", out.BoundStop)
	}
	if out.Config == nil || out.Config.ResumeHotkey == "" {
		t.Error("config missing from the state")
	}
	if out.Version != "test" {
		t.Errorf("version = %q", out.Version)
	}
}

// The Stop button must engage the stop, and it must be recorded as coming from
// the panel so the log distinguishes a person clicking from a person pressing the
// chord.
func TestStopButtonEngages(t *testing.T) {
	be, ts := newTestPanel(t)
	res, body := post(t, ts, "/api/stop", "{}")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	if !be.state.Stopped() {
		t.Fatal("the stop did not engage")
	}
	if got := be.state.Snapshot().Source; got != string(safety.SourcePanel) {
		t.Errorf("source = %q, want %q", got, safety.SourcePanel)
	}
}

func TestResumeButtonClears(t *testing.T) {
	be, ts := newTestPanel(t)
	be.state.Stop(safety.SourceHotkey)
	res, body := post(t, ts, "/api/resume", "{}")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	if be.state.Stopped() {
		t.Fatal("the stop was not cleared")
	}
}

// A cross-site form can POST to 127.0.0.1 from any page the user visits, and this
// panel can stop the machine's input. The content-type and Origin checks are what
// make that hard; without them the loopback bind is the only lock.
func TestGuardsRejectCrossSitePosts(t *testing.T) {
	be, ts := newTestPanel(t)

	// A plain form post has no JSON content type.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/stop", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post status = %d, want 415", res.StatusCode)
	}
	if be.state.Stopped() {
		t.Fatal("a cross-site form post engaged the stop")
	}

	// A JSON post with a foreign Origin is refused.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/stop", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign-origin status = %d, want 403", res.StatusCode)
	}
	if be.state.Stopped() {
		t.Fatal("a foreign-origin post engaged the stop")
	}
}

func TestGuardsAllowSameOrigin(t *testing.T) {
	be, ts := newTestPanel(t)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/stop", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+strings.TrimPrefix(ts.URL, "http://"))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("same-origin status = %d", res.StatusCode)
	}
	if !be.state.Stopped() {
		t.Fatal("a same-origin post did not engage the stop")
	}
}

func TestConfigSaveAppliesChords(t *testing.T) {
	be, ts := newTestPanel(t)
	cfg := *be.cfg
	cfg.StopHotkey = "ctrl+alt+f12"
	cfg.ResumeHotkey = "ctrl+alt+f11"
	body, _ := json.Marshal(cfg)

	res, respBody := post(t, ts, "/api/config", string(body))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, respBody)
	}
	if be.saveCount() != 1 {
		t.Fatalf("saves = %d, want 1", be.saveCount())
	}
	stop, resume, _ := be.Bindings()
	if stop != "ctrl+alt+f12" || resume != "ctrl+alt+f11" {
		t.Errorf("bound %q / %q after the save", stop, resume)
	}
}

// A refused save must come back with the reason, so the page can show it.
func TestConfigSaveReportsTheReason(t *testing.T) {
	be, ts := newTestPanel(t)
	be.saveErr = fmt.Errorf("stop_hotkey and resume_hotkey are both \"Ctrl+Alt+Pause\"")
	cfg := *be.cfg
	body, _ := json.Marshal(cfg)
	res, respBody := post(t, ts, "/api/config", string(body))
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", res.StatusCode)
	}
	if !strings.Contains(respBody, "both") {
		t.Errorf("the reason was not passed through: %q", respBody)
	}
}

// A non-loopback listen address must be refused at save time, not silently
// accepted and then bound.
func TestConfigSaveRejectsNonLoopback(t *testing.T) {
	be, ts := newTestPanel(t)
	cfg := *be.cfg
	cfg.UI.Listen = "0.0.0.0:8790"
	body, _ := json.Marshal(cfg)
	res, respBody := post(t, ts, "/api/config", string(body))
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", res.StatusCode, respBody)
	}
	if be.saveCount() != 0 {
		t.Error("a non-loopback address was saved")
	}
}

func TestConfigSaveRejectsUnknownFields(t *testing.T) {
	be, ts := newTestPanel(t)
	res, respBody := post(t, ts, "/api/config", `{"stop_hotky":"ctrl+alt+f12"}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", res.StatusCode, respBody)
	}
	if be.saveCount() != 0 {
		t.Error("a misspelled field was saved")
	}
}

func TestChordCheckValid(t *testing.T) {
	_, ts := newTestPanel(t)
	_, body := post(t, ts, "/api/chord", `{"key":"ctrl+alt+f12"}`)
	var out ChordOut
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK {
		t.Fatalf("valid chord rejected: %+v", out)
	}
	if out.Name != "Ctrl+Alt+F12" {
		t.Errorf("name = %q", out.Name)
	}
}

func TestChordCheckConflict(t *testing.T) {
	_, ts := newTestPanel(t)
	_, body := post(t, ts, "/api/chord", `{"key":"ctrl+alt+pause"}`)
	var out ChordOut
	json.Unmarshal([]byte(body), &out)
	if out.OK && out.Conflict == "" {
		t.Errorf("the current stop chord was reported clean: %+v", out)
	}
	if !strings.Contains(out.Conflict, "stop") {
		t.Errorf("conflict = %q", out.Conflict)
	}
}

func TestChordCheckInvalid(t *testing.T) {
	_, ts := newTestPanel(t)
	for _, key := range []string{"ctrl+nonsense", "", "ctrl+alt"} {
		_, body := post(t, ts, "/api/chord", fmt.Sprintf(`{"key":%q}`, key))
		var out ChordOut
		json.Unmarshal([]byte(body), &out)
		if out.OK {
			t.Errorf("%q was reported usable: %+v", key, out)
		}
		if out.Error == "" {
			t.Errorf("%q was rejected without a reason", key)
		}
	}
}

// The bind error has to reach the page: after a failed rebind the bound chords
// differ from the config, and showing only the config would be a lie.
func TestStateSurfacesBindError(t *testing.T) {
	be, ts := newTestPanel(t)
	be.bindErr = "RegisterHotKey(Ctrl+Alt+F12): the hotkey is already registered"
	_, body := get(t, ts, "/api/state")
	if !strings.Contains(body, "already registered") {
		t.Errorf("the bind error is missing from the state: %s", body)
	}
}

func TestMethodsAreRestricted(t *testing.T) {
	_, ts := newTestPanel(t)
	for _, path := range []string{"/api/stop", "/api/resume", "/api/chord"} {
		code, _ := get(t, ts, path)
		if code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s = %d, want 405", path, code)
		}
	}
}

// Rotating the token has to actually change what is saved, or a leaked credential
// stays valid forever.
func TestTokenRotation(t *testing.T) {
	be, ts := newTestPanel(t)
	before := be.cfg.MCP.Token

	res, body := post(t, ts, "/api/token", "{}")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	after := be.cfg.MCP.Token
	if after == before {
		t.Fatal("the token did not change")
	}
	if len(after) != 32 {
		t.Errorf("new token length = %d, want 32", len(after))
	}
	if be.saveCount() != 1 {
		t.Errorf("saves = %d, want 1 (the rotation must be persisted)", be.saveCount())
	}
	// The new token has to be in the state the page renders, so it can be copied.
	if !strings.Contains(body, after) {
		t.Error("the response does not contain the new token")
	}
}

func TestTokenRotationIsPostOnly(t *testing.T) {
	be, ts := newTestPanel(t)
	before := be.cfg.MCP.Token
	code, _ := get(t, ts, "/api/token")
	if code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/token = %d, want 405", code)
	}
	if be.cfg.MCP.Token != before {
		t.Error("a GET rotated the token")
	}
}

// The rotation endpoint is as sensitive as the config endpoint: it changes a
// credential, so the same cross-site guards apply.
func TestTokenRotationGuardsCrossSite(t *testing.T) {
	be, ts := newTestPanel(t)
	before := be.cfg.MCP.Token

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/token", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post = %d, want 415", res.StatusCode)
	}
	if be.cfg.MCP.Token != before {
		t.Error("a cross-site post rotated the token")
	}
}

// A LAN bind with no token must be refused when saved from the page too, not only
// when the file is read at startup.
func TestPanelRejectsLANWithoutToken(t *testing.T) {
	be, ts := newTestPanel(t)
	cfg := *be.cfg
	cfg.MCP.Enabled = true
	cfg.MCP.Listen = "0.0.0.0:8791"
	cfg.MCP.Token = ""
	body, _ := json.Marshal(cfg)
	res, respBody := post(t, ts, "/api/config", string(body))
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", res.StatusCode, respBody)
	}
	if !strings.Contains(respBody, "token") {
		t.Errorf("the refusal does not mention the token: %q", respBody)
	}
}

// The preview endpoint has to serve the bytes as image/png, or the browser treats it
// as text and shows nothing.
func TestScreenshotEndpointServesPNG(t *testing.T) {
	be, ts := newTestPanel(t)
	be.shot = []byte("\x89PNG\r\n\x1a\nfakepngdata")

	res, err := http.Get(ts.URL + "/api/screenshot.png")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("content type = %q, want image/png", ct)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache control = %q; a stale preview would be worse than none", got)
	}
	body, _ := io.ReadAll(res.Body)
	if !bytes.Equal(body, be.shot) {
		t.Error("the body is not the captured bytes")
	}
}

// A capture failure must come back as readable text, not as a broken image the
// person has to guess about.
func TestScreenshotEndpointReportsFailure(t *testing.T) {
	be, ts := newTestPanel(t)
	be.shotErr = fmt.Errorf("no capturable display")
	res, err := http.Get(ts.URL + "/api/screenshot.png")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "no capturable display") {
		t.Errorf("the reason was not passed through: %q", body)
	}
}

func TestScreenshotEndpointIsGetOnly(t *testing.T) {
	be, ts := newTestPanel(t)
	be.shot = []byte("x")
	res, body := post(t, ts, "/api/screenshot.png", "{}")
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405: %s", res.StatusCode, body)
	}
}

// The page has to contain the preview card, or the endpoint is unreachable from the
// UI — the exact defect the plan calls "a tool with no entry point".
func TestPageHasPreviewCard(t *testing.T) {
	_, ts := newTestPanel(t)
	_, body := get(t, ts, "/")
	for _, want := range []string{"屏幕预览", "btnShot", "/api/screenshot.png"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
}

// A rebinding page reaches the panel with its own name in Host, and its origin
// equals that Host — so the Origin check alone lets it through. The Host check is
// what refuses it, on every endpoint including the screenshot.
func TestGuardsRejectForeignHost(t *testing.T) {
	be, ts := newTestPanel(t)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/state", nil)
	req.Host = "evil.example:8790"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host on /api/state = %d, want 403", res.StatusCode)
	}

	// Same Host, but the Origin also claims to be the same name: the exact shape a
	// DNS-rebound page sends. Must still be refused.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/resume", strings.NewReader("{}"))
	req.Host = "evil.example:8790"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example:8790")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("rebound-origin post = %d, want 403", res.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/screenshot.png", nil)
	req.Host = "evil.example:8790"
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host on the screenshot = %d, want 403", res.StatusCode)
	}
	if be.state.Stopped() {
		t.Error("a foreign-host request engaged the stop")
	}
}

// The panel's own spellings — 127.0.0.1, localhost, [::1] — must still pass.
func TestGuardsAcceptLoopbackHostSpellings(t *testing.T) {
	for _, host := range []string{"127.0.0.1:8790", "localhost:8790", "[::1]:8790"} {
		if !isLoopbackHost(host) {
			t.Errorf("isLoopbackHost(%q) = false, want true", host)
		}
	}
	for _, host := range []string{"evil.example", "192.168.1.10:8790", "", "127.0.0.2:8790"} {
		if isLoopbackHost(host) {
			t.Errorf("isLoopbackHost(%q) = true, want false", host)
		}
	}
}
