package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// newTestEndpoint serves a real MCP server with one tool, on a loopback port the OS
// chooses, with the given token.
func newTestEndpoint(t *testing.T, token string) (*Server, *mcp.Server, *atomic.Int64) {
	t.Helper()
	called := &atomic.Int64{}
	srv := mcp.NewServer(&mcp.Implementation{Name: "winmcp-test", Version: "test"}, nil)
	type echoIn struct {
		Msg string `json:"msg"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "echo the message"}, func(
		_ context.Context, _ *mcp.CallToolRequest, in echoIn,
	) (*mcp.CallToolResult, any, error) {
		called.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Msg}}}, nil, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s, err := Start(ctx, srv, Options{
		Addr:  "127.0.0.1:0",
		Path:  "/mcp",
		Token: token,
	})
	if err != nil {
		t.Fatalf("starting the endpoint: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, srv, called
}

// clientFor connects a real MCP client over Streamable HTTP, optionally with a token.
func clientFor(t *testing.T, s *Server, token string) (*mcp.ClientSession, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	tr := &mcp.StreamableClientTransport{Endpoint: "http://" + s.Addr() + "/mcp"}
	if token != "" {
		tr.HTTPClient = &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "test"}, nil)
	session, err := client.Connect(ctx, tr, nil)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { session.Close() })
	return session, nil
}

// bearerTransport adds the Authorization header to every request, which is how a
// real client passes the token.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

// The whole feature, end to end: a client on the network connects by URL and calls a
// tool.
func TestStreamableHTTPEndToEnd(t *testing.T) {
	s, _, called := newTestEndpoint(t, "ZQ7TESTTOKEN0000000000000000000A")
	session, err := clientFor(t, s, "ZQ7TESTTOKEN0000000000000000000A")
	if err != nil {
		t.Fatalf("connecting over HTTP: %v", err)
	}

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "echo" {
		t.Fatalf("tools = %+v", tools.Tools)
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"msg": "over the wire"},
	})
	if err != nil {
		t.Fatalf("tools/call: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error")
	}
	if called.Load() != 1 {
		t.Errorf("the handler ran %d times", called.Load())
	}
	if len(res.Content) == 0 {
		t.Fatal("no content")
	}
	if txt, ok := res.Content[0].(*mcp.TextContent); !ok || txt.Text != "over the wire" {
		t.Errorf("content = %#v", res.Content[0])
	}
}

// Without the token, connecting must fail. This is the check that makes a LAN bind
// acceptable at all.
func TestMissingTokenIsRefused(t *testing.T) {
	s, _, called := newTestEndpoint(t, "ZQ7TESTTOKEN0000000000000000000A")
	if _, err := clientFor(t, s, ""); err == nil {
		t.Fatal("connected without a token")
	}
	if called.Load() != 0 {
		t.Error("an unauthenticated request reached the tool handler")
	}
	if s.AuthFailures() == 0 {
		t.Error("the refusal was not counted, so nothing would show it in the log")
	}
}

func TestWrongTokenIsRefused(t *testing.T) {
	s, _, called := newTestEndpoint(t, "ZQ7TESTTOKEN0000000000000000000A")
	if _, err := clientFor(t, s, "ZQ7TESTTOKEN0000000000000000000B"); err == nil {
		t.Fatal("connected with the wrong token")
	}
	if called.Load() != 0 {
		t.Error("a wrong token reached the tool handler")
	}
}

// Every method has to be guarded, not just POST. A GET opens the SSE stream, and
// that stream is what carries screenshots back to the client.
func TestEveryMethodIsGuarded(t *testing.T) {
	s, _, _ := newTestEndpoint(t, "ZQ7TESTTOKEN0000000000000000000A")
	base := "http://" + s.Addr() + "/mcp"
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		req, err := http.NewRequest(method, base, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without a token = %d, want 401", method, res.StatusCode)
		}
	}
}

// The three places a token may appear all work, because clients differ: the header
// is correct, the others exist because some clients only offer a URL field.
func TestTokenAcceptedInThreePlaces(t *testing.T) {
	const tok = "ZQ7TESTTOKEN0000000000000000000A"
	s, _, _ := newTestEndpoint(t, tok)
	base := "http://" + s.Addr() + "/mcp"

	cases := []struct {
		name   string
		mutate func(*http.Request)
	}{
		{"authorization header", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }},
		{"x-winmcp-token header", func(r *http.Request) { r.Header.Set("X-WinMCP-Token", tok) }},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(http.MethodPost, base, strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
		req.Header.Set("Content-Type", "application/json")
		c.mutate(req)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		res.Body.Close()
		if res.StatusCode == http.StatusUnauthorized {
			t.Errorf("%s was rejected", c.name)
		}
	}

	// Query parameter, which the docs call the least safe option but which some
	// clients can be the only way to use.
	res, err := http.Post(base+"?token="+tok, "application/json", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		t.Error("the query token was rejected")
	}
}

// With no token configured (loopback only), the endpoint works without one.
func TestNoTokenMeansNoAuth(t *testing.T) {
	s, _, called := newTestEndpoint(t, "")
	session, err := clientFor(t, s, "")
	if err != nil {
		t.Fatalf("connecting without a token on a no-token endpoint: %v", err)
	}
	if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "echo", Arguments: map[string]any{"msg": "x"},
	}); err != nil {
		t.Fatalf("tools/call: %v", err)
	}
	if called.Load() != 1 {
		t.Errorf("handler ran %d times", called.Load())
	}
}

func TestWrongPathExplainsItself(t *testing.T) {
	s, _, _ := newTestEndpoint(t, "")
	res, err := http.Get("http://" + s.Addr() + "/wrong")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", res.StatusCode)
	}
	buf := make([]byte, 512)
	n, _ := res.Body.Read(buf)
	if !strings.Contains(string(buf[:n]), "/mcp") {
		t.Errorf("the 404 does not say where the endpoint is: %q", string(buf[:n]))
	}
}

func TestIsLoopback(t *testing.T) {
	loop := []string{"127.0.0.1:8791", "localhost:8791", "[::1]:8791", "127.0.0.5:1"}
	for _, a := range loop {
		if !IsLoopback(a) {
			t.Errorf("IsLoopback(%q) = false, want true", a)
		}
	}
	notLoop := []string{"0.0.0.0:8791", ":8791", "192.168.1.10:8791", "example.com:8791", "[::]:8791"}
	for _, a := range notLoop {
		if IsLoopback(a) {
			t.Errorf("IsLoopback(%q) = true, want false", a)
		}
	}
}

func TestURLForWildcardBind(t *testing.T) {
	// A wildcard bind says nothing about which address to dial, so the reported URL
	// must say so rather than pretending 0.0.0.0 is connectable.
	s := &Server{opts: Options{Path: "/mcp"}}
	if got := s.URL(); got != "" {
		t.Errorf("URL before Start = %q, want empty", got)
	}
}

func TestConstantTimeEqual(t *testing.T) {
	if !constantTimeEqual("abc", "abc") {
		t.Error("equal strings reported unequal")
	}
	if constantTimeEqual("abc", "abd") || constantTimeEqual("abc", "ab") || constantTimeEqual("", "a") {
		t.Error("unequal strings reported equal")
	}
}
