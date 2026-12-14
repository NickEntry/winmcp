// Package panel is the control panel: a small HTTP server on the loopback
// interface that lets a person stop, resume, and change the emergency chords
// without editing JSON by hand.
//
// It is deliberately tiny and deliberately local. Three properties matter:
//
//  1. Loopback only. The config refuses to bind anything else, because this panel
//     can engage the stop and rewrite the config — putting that on a network
//     interface would hand the stop button to the network.
//  2. No tool writes to it. The AI has no way to call it, which is what keeps the
//     reserved-chord rule meaningful: if a model could change the chords, it could
//     change them to something it can synthesise.
//  3. It speaks plain HTML and JSON. No framework, no build step, no external
//     assets — the whole thing is one file served from memory, so the single-exe
//     promise survives.
package panel

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"winmcp/internal/config"
	"winmcp/internal/keyspec"
	"winmcp/internal/safety"
)

//go:embed panel.html
var assets embed.FS

// Backend is what the panel needs from the rest of the process.
type Backend interface {
	// State returns the stop state.
	State() *safety.State
	// Config returns the live config.
	Config() *config.Config
	// Bindings returns the chords actually registered.
	Bindings() (stop, resume string, err error)
	// Save validates, writes and applies a config, rebinding if the chords moved.
	Save(cfg *config.Config) error
	// ScreenshotPNG captures the primary display as PNG bytes, for the preview card.
	// It runs the same code path as a tool call, so the picture a person checks is
	// the picture the model receives.
	ScreenshotPNG(ctx context.Context) ([]byte, error)
	// MCP reports the live network endpoint, so the page shows what is actually
	// listening rather than what the config says should be. The two differ whenever
	// a rebind failed, and that difference is exactly what a person needs to see.
	MCP() MCPState
	// Capabilities returns the machine-readable declaration for display.
	Capabilities() any
	// Logf receives one line per panel action.
	Logf(format string, args ...any)
}

// MCPState is the live state of the network MCP endpoint.
type MCPState struct {
	// Running reports whether a listener exists at all.
	Running bool `json:"running"`
	// Bound is the address actually listened on, e.g. "0.0.0.0:8791".
	Bound string `json:"bound,omitempty"`
	// URLs are the addresses a client can dial, most useful first.
	URLs []string `json:"urls,omitempty"`
	// LAN reports whether the endpoint can be reached from another machine.
	LAN bool `json:"lan"`
}

// Server is the panel.
type Server struct {
	backend Backend
	version string
	http    *http.Server
	ln      net.Listener
}

// New builds a panel bound to the address in the config.
func New(b Backend, version string) *Server {
	return &Server{backend: b, version: version}
}

// Start begins listening. The listener is created first so a bind failure is
// reported as a returned error rather than as a log line nobody reads.
func (s *Server) Start() error {
	addr := s.backend.Config().UI.Listen
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("the control panel could not bind %s: %w. Change ui.listen in winmcp.json, or set ui.enabled to false", addr, err)
	}
	// Report the address that was actually bound: a port of 0 in the config means
	// "any free port", and printing the requested one would be a lie.
	s.ln = ln
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/stop", s.handleStop)
	mux.HandleFunc("/api/resume", s.handleResume)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/chord", s.handleChord)
	mux.HandleFunc("/api/token", s.handleToken)
	mux.HandleFunc("/api/screenshot.png", s.handleScreenshot)
	s.http = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		// No write timeout: a state request is cheap, but a slow client must not
		// be able to hold a connection open forever either.
		WriteTimeout: 10 * time.Second,
	}
	go func() {
		if err := s.http.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.backend.Logf("control panel stopped: %v", err)
		}
	}()
	s.backend.Logf("control panel listening on http://%s", ln.Addr().String())
	return nil
}

// Addr returns the address the panel is listening on, or "" when it is not.
func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Close shuts the panel down.
func (s *Server) Close() error {
	if s.http == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.http.Shutdown(ctx)
}

// guard rejects a request that did not come from the panel's own page.
//
// A browser can be made to POST to 127.0.0.1 from any page the user visits, and
// this panel can stop the machine's input. Requiring a JSON content type forces a
// CORS preflight, which a cross-site form cannot satisfy, and the Origin check
// catches the rest. Neither is a substitute for being loopback-only; they are the
// second lock on the same door.
//
// The Host check is what closes DNS rebinding. A page on evil.example can have its
// name resolve to 127.0.0.1, and then its own origin and Host are the same string —
// the Origin check passes because nothing about the request says "evil" except the
// Host. Requiring the Host to be a loopback name means a rebinding request is
// refused before it reaches a handler.
func (s *Server) guard(w http.ResponseWriter, r *http.Request, needBody bool) bool {
	if !isLoopbackHost(r.Host) {
		http.Error(w, "refused: the Host header is not a loopback address", http.StatusForbidden)
		return false
	}
	if needBody {
		ct := r.Header.Get("Content-Type")
		if !strings.HasPrefix(ct, "application/json") {
			http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
			return false
		}
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		host := r.Host
		if !strings.HasSuffix(origin, "//"+host) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return false
		}
	}
	return true
}

// isLoopbackHost reports whether a Host header names this machine. The port is
// ignored: the panel's own page reaches it as 127.0.0.1:<port>, localhost:<port>,
// or [::1]:<port>, and those are the only spellings a person's browser uses.
func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	switch strings.ToLower(strings.Trim(host, "[]")) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := assets.ReadFile("panel.html")
	if err != nil {
		http.Error(w, "the panel page is missing from the build", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// No caching: the panel is a live view of a running process, and a stale page
	// showing "running" when the stop is engaged is worse than no page.
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}

// StateOut is the whole of what the page renders.
type StateOut struct {
	Version string `json:"version"`
	Stopped bool   `json:"stopped"`
	Since   string `json:"since,omitempty"`
	Source  string `json:"source,omitempty"`
	Stops   uint64 `json:"stops"`
	Resumes uint64 `json:"resumes"`
	// Bound is what is actually registered, which can differ from the config
	// after a failed rebind.
	BoundStop   string `json:"bound_stop"`
	BoundResume string `json:"bound_resume"`
	// BindError is set when the chords in the config are not the ones bound.
	BindError string         `json:"bind_error,omitempty"`
	Config    *config.Config `json:"config"`
	// Capabilities is passed through for the page's "what this uses" section.
	Capabilities any `json:"capabilities"`
	// MCP is what the network endpoint is actually doing.
	MCP MCPState `json:"mcp_state"`
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	st := s.backend.State()
	snap := st.Snapshot()
	stop, resume, bindErr := s.backend.Bindings()
	out := StateOut{
		Version:      s.version,
		Stopped:      snap.Stopped,
		Since:        snap.Since,
		Source:       snap.Source,
		Stops:        snap.Stops,
		Resumes:      snap.Resumes,
		BoundStop:    stop,
		BoundResume:  resume,
		Config:       s.backend.Config(),
		Capabilities: s.backend.Capabilities(),
		MCP:          s.backend.MCP(),
	}
	if bindErr != nil {
		out.BindError = bindErr.Error()
	}
	writeJSON(w, out)
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.guard(w, r, true) {
		return
	}
	s.backend.State().Stop(safety.SourcePanel)
	s.backend.Logf("emergency stop engaged from the control panel")
	s.handleState(w, r)
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.guard(w, r, true) {
		return
	}
	// This is the one other place a stop is cleared, and it is a person clicking a
	// button on their own machine — the same authority as pressing the chord. The
	// AI has no path here: it has no HTTP tool and the panel refuses to bind off
	// loopback.
	s.backend.State().ResumeByHuman()
	s.backend.Logf("emergency stop cleared from the control panel")
	s.handleState(w, r)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, r.Method == http.MethodPost) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, s.backend.Config())
	case http.MethodPost:
		var cfg config.Config
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			http.Error(w, "the request body is not a config: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.backend.Save(&cfg); err != nil {
			// The reason is the whole point of this endpoint: a chord that is
			// already taken, or an address that is not loopback, has to come back
			// with enough detail to fix it.
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.backend.Logf("config saved from the control panel")
		s.handleState(w, r)
	default:
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
	}
}

// handleToken rotates the MCP token and saves the config.
//
// Rotating from here is the same authority as editing the file: a person at this
// machine. The reason it is a button rather than a paragraph in the README is that
// a leaked token has to be revocable in one click, otherwise people keep using the
// old one.
func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.guard(w, r, true) {
		return
	}
	cfg := s.backend.Config()
	tok, err := config.GenerateToken()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg.MCP.Token = tok
	if err := s.backend.Save(cfg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Existing client sessions present the old token and will now be refused; that
	// is the point of rotating.
	s.backend.Logf("MCP token rotated from the control panel")
	s.handleState(w, r)
}

// ChordIn asks whether a chord can be parsed and used.
type ChordIn struct {
	Key string `json:"key"`
}

// ChordOut reports the canonical spelling and the virtual-key details.
type ChordOut struct {
	OK       bool   `json:"ok"`
	Name     string `json:"name,omitempty"`
	VK       string `json:"vk,omitempty"`
	Error    string `json:"error,omitempty"`
	Conflict string `json:"conflict,omitempty"`
}

// handleChord validates a chord without saving it, so the page can show "Ctrl+Alt+F12
// — usable" while the person is still typing.
func (s *Server) handleChord(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.guard(w, r, true) {
		return
	}
	var in ChordIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c, err := keyspec.Parse(in.Key)
	if err != nil {
		writeJSON(w, ChordOut{OK: false, Error: err.Error()})
		return
	}
	if keyspec.IsModifierVK(c.VK) {
		writeJSON(w, ChordOut{OK: false, Error: "only modifiers; the chord needs a key of its own"})
		return
	}
	out := ChordOut{OK: true, Name: c.Name, VK: fmt.Sprintf("VK 0x%02X", c.VK)}
	// A chord that clashes with the other emergency chord is worth saying now
	// rather than after a save.
	cfg := s.backend.Config()
	if other, err := keyspec.Parse(cfg.StopHotkey); err == nil && other.VK == c.VK && other.Mods == c.Mods {
		out.Conflict = "this is already the stop chord"
	}
	if other, err := keyspec.Parse(cfg.ResumeHotkey); err == nil && other.VK == c.VK && other.Mods == c.Mods {
		out.Conflict = "this is already the resume chord"
	}
	writeJSON(w, out)
}

// handleScreenshot serves a live capture of the primary display.
//
// A GET has no body, but it still goes through the same guard: the Host check is
// what stops a rebinding page from reading the screen, and the Origin check covers
// an <img> or fetch() hosted elsewhere. A page on the open web cannot read the
// response because it cannot read across origins — but a rebound origin is its own
// origin, so the Host check is the one that matters here.
func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !s.guard(w, r, false) {
		return
	}
	// A person looking at this card is already at the machine; a 10 second ceiling
	// keeps a wedged capture from holding the panel open.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	png, err := s.backend.ScreenshotPNG(ctx)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, "截图失败：%v", err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprint(len(png)))
	w.Write(png)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		// The header is already out; all that is left is a log line.
		log.Printf("panel: encoding the response: %v", err)
	}
}
