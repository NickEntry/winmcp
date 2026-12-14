// Package mcpserver serves the MCP protocol over Streamable HTTP, so a client on
// another machine on the LAN can connect by URL instead of by launching a process.
//
// It is a separate listener from the control panel on purpose. The two have
// different blast radii: the panel can engage and clear the emergency stop and
// rewrite the configuration, so it stays loopback-only and has no exceptions. The
// MCP endpoint can read the screen and drive the pointer, which is what a client
// is for, so it may bind a LAN address — but only with a token, because "anyone
// on the network can move your mouse" is not a default anyone should get by
// accident.
package mcpserver

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Options configures the HTTP MCP listener.
type Options struct {
	// Addr is the listen address, e.g. "127.0.0.1:8791" or "0.0.0.0:8791".
	Addr string
	// Path is the endpoint path, e.g. "/mcp".
	Path string
	// Token, when non-empty, is required on every request. It is mandatory for a
	// non-loopback address and optional for a loopback one.
	Token string
	// SessionTimeout reaps abandoned sessions; zero means never.
	SessionTimeout time.Duration
	// Logf receives diagnostics.
	Logf func(format string, args ...any)
}

// Server is a running HTTP MCP listener.
type Server struct {
	http *http.Server
	ln   net.Listener
	opts Options

	// authFailures counts rejected requests, so a person can see that something is
	// knocking. Atomic because the handler goroutines bump it while a reader asks
	// for the count from another goroutine.
	authFailures atomic.Int64
}

// Handler wraps an MCP server in the auth check and the Streamable HTTP handler.
//
// The token check runs first and covers every method: GET opens an SSE stream, POST
// carries the JSON-RPC messages, DELETE ends a session. Guarding only POST would
// leave the SSE stream open to anyone who guessed the URL, and that stream carries
// screenshots.
func Handler(srv *mcp.Server, token string, onAuthFailure func()) http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{
			// Reap sessions nobody is using; otherwise a client that vanishes leaves
			// a server-side session alive for the life of the process.
			SessionTimeout: 30 * time.Minute,
			// DNS-rebinding protection stays on: the SDK rejects a request that
			// arrives on a loopback socket with a foreign Host header. Disabling it
			// would let a web page reach this server through the user's browser.
			Logger: slog.New(slog.NewTextHandler(logWriter{}, nil)),
		},
	)
	if token == "" {
		return streamable
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkToken(r, token) {
			if onAuthFailure != nil {
				onAuthFailure()
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="winmcp"`)
			http.Error(w, "missing or wrong token", http.StatusUnauthorized)
			return
		}
		streamable.ServeHTTP(w, r)
	})
}

// logWriter routes the SDK's own logging into the server's log function, so a
// protocol-level complaint lands in the same place as everything else instead of on
// stderr, where a piped client might not look.
type logWriter struct{}

func (logWriter) Write(p []byte) (int, error) {
	logf("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// logf is set by Start for the duration of the process; the SDK logger is built
// once, so it reads this variable rather than capturing a value.
var logf = func(string, ...any) {}

// checkToken accepts the token in the three places a client might put it.
//
// The Authorization header is the right one. The other two exist because plenty of
// MCP clients offer only a URL field, and a LAN connection with no way to pass a
// header would otherwise be impossible — but the query parameter ends up in logs
// and browser history, so the header is what the docs recommend.
func checkToken(r *http.Request, token string) bool {
	if h := r.Header.Get("Authorization"); h != "" {
		if after, ok := strings.CutPrefix(h, "Bearer "); ok {
			if constantTimeEqual(after, token) {
				return true
			}
		}
	}
	if constantTimeEqual(r.Header.Get("X-WinMCP-Token"), token) {
		return true
	}
	if q := r.URL.Query().Get("token"); q != "" && constantTimeEqual(q, token) {
		return true
	}
	return false
}

// constantTimeEqual compares without leaking the position of the first difference,
// so a token cannot be guessed a character at a time from response timing.
func constantTimeEqual(got, want string) bool {
	if len(got) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// Start binds the listener and serves until Shutdown.
func Start(ctx context.Context, srv *mcp.Server, opts Options) (*Server, error) {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	logf = opts.Logf
	if opts.Path == "" {
		opts.Path = "/mcp"
	}
	if !strings.HasPrefix(opts.Path, "/") {
		opts.Path = "/" + opts.Path
	}

	s := &Server{opts: opts}
	mux := http.NewServeMux()
	mux.Handle(opts.Path, Handler(srv, opts.Token, func() {
		s.authFailures.Add(1)
		opts.Logf("an MCP request was refused: missing or wrong token")
	}))
	// Anything else on this port is a wrong URL, not a wrong token; say so rather
	// than letting a client conclude the server is broken.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, fmt.Sprintf("this is the WinMCP MCP endpoint; the protocol lives at %s", opts.Path), http.StatusNotFound)
	})

	ln, err := net.Listen("tcp", opts.Addr)
	if err != nil {
		return nil, fmt.Errorf("the MCP endpoint could not bind %s: %w. Change mcp.listen in winmcp.json, or set mcp.enabled to false", opts.Addr, err)
	}
	s.ln = ln
	s.http = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: an SSE stream is a long-lived response by design, and a
		// write deadline would cut it at an arbitrary moment.
	}

	go func() {
		if err := s.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			opts.Logf("the MCP endpoint stopped: %v", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.http.Shutdown(shutdownCtx)
	}()

	return s, nil
}

// Addr reports the address actually bound, which for a port of 0 is the port the
// OS chose.
func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// URLs lists the addresses a client can actually dial, most useful first.
//
// A wildcard bind says nothing about which address to use, so the addresses are
// enumerated from the machine's own interfaces. A placeholder like
// "http://<this-machine-ip>:8791/mcp" reads as a working URL and is not one; the
// point of this function is that whatever it returns can be pasted into a client
// unchanged.
func (s *Server) URLs() []string {
	if s.ln == nil {
		return nil
	}
	host, port, err := net.SplitHostPort(s.ln.Addr().String())
	if err != nil {
		return []string{"http://" + s.ln.Addr().String() + s.opts.Path}
	}
	if !isWildcardHost(host) {
		return []string{"http://" + net.JoinHostPort(host, port) + s.opts.Path}
	}

	type candidate struct {
		url  string
		rank int
	}
	var cands []candidate
	addrs, err := net.InterfaceAddrs()
	if err == nil {
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.IsLoopback() {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil {
				// IPv6 link-local and global addresses are rarely what someone means
				// by "the LAN address"; they are omitted rather than guessed at.
				continue
			}
			rank, ok := rankIPv4(ip4)
			if !ok {
				continue
			}
			cands = append(cands, candidate{
				url:  "http://" + net.JoinHostPort(ip4.String(), port) + s.opts.Path,
				rank: rank,
			})
		}
	}
	// Sort by how likely the address is to be the one someone means. The order is not
	// cosmetic: this list's first entry is what the panel prints and what the startup
	// banner shows, and the wrong first entry sends people to an address that will
	// never answer.
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].rank < cands[j].rank })
	out := make([]string, 0, len(cands)+1)
	for _, c := range cands {
		out = append(out, c.url)
	}
	return append(out, "http://"+net.JoinHostPort("127.0.0.1", port)+s.opts.Path)
}

// rankIPv4 scores an address by how likely it is to be the machine's real LAN
// address, lower being better. It reports false for addresses that are never it.
//
// 169.254.0.0/16 is APIPA: Windows assigns it when DHCP failed, and it is the
// address a disconnected or virtual adapter ends up with. It is reachable from
// nowhere and it sorts first on a machine that has both it and a real LAN address —
// which is exactly what happened on the machine this was tested against: the panel
// advertised 169.254.98.202 while the address that actually answered was
// 192.168.1.10.
func rankIPv4(ip net.IP) (int, bool) {
	ip4 := ip.To4()
	if ip4 == nil {
		return 0, false
	}
	switch {
	case ip4[0] == 169 && ip4[1] == 254:
		// Link-local / APIPA. Never the answer.
		return 0, false
	case ip4.IsUnspecified(), ip4.IsMulticast(), ip4.Equal(net.IPv4bcast):
		return 0, false
	case ip4[0] == 192 && ip4[1] == 168:
		return 0, true // the common home/office case
	case ip4[0] == 10:
		return 1, true
	case ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31:
		return 2, true
	default:
		// A public address, or a CGNAT 100.64/10, or something exotic: usable, just
		// less likely to be the intended one.
		return 3, true
	}
}

// isWildcardHost reports whether a bind host means "every interface".
func isWildcardHost(host string) bool {
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		return true
	}
	return false
}

// URL is the first address a client should be given.
func (s *Server) URL() string {
	urls := s.URLs()
	if len(urls) == 0 {
		return ""
	}
	return urls[0]
}

// LANReachable reports whether the endpoint is bound somewhere other than loopback,
// which is what decides whether a token is mandatory.
func (s *Server) LANReachable() bool {
	if s.ln == nil {
		return false
	}
	host, _, err := net.SplitHostPort(s.ln.Addr().String())
	if err != nil {
		return false
	}
	return isWildcardHost(host) || !IsLoopback(s.ln.Addr().String())
}

// Close stops the listener.
func (s *Server) Close() error {
	if s.http == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.http.Shutdown(ctx)
}

// AuthFailures reports how many requests were refused for a bad token.
func (s *Server) AuthFailures() int { return int(s.authFailures.Load()) }

// IsLoopback reports whether an address binds only this machine.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	switch host {
	case "localhost":
		return true
	case "":
		return false
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
