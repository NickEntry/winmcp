package config

import (
	"strings"
	"testing"
)

func TestGenerateTokenShape(t *testing.T) {
	tok, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 32 {
		t.Errorf("token length = %d, want 32", len(tok))
	}
	for _, r := range tok {
		// Base32: A-Z and 2-7. Anything else would need URL escaping, and some
		// clients can only take the token in a query parameter.
		if !((r >= 'A' && r <= 'Z') || (r >= '2' && r <= '7')) {
			t.Errorf("token contains %q, which is outside the base32 alphabet", r)
		}
	}
	if strings.ToUpper(tok) != tok {
		t.Error("token is not upper case")
	}
}

func TestGenerateTokenIsRandom(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		tok, err := GenerateToken()
		if err != nil {
			t.Fatal(err)
		}
		if seen[tok] {
			t.Fatalf("token %q repeated after %d draws", tok, i)
		}
		seen[tok] = true
	}
}

// A network-reachable endpoint without a token must be refused, not warned about.
// Anything on the LAN that can reach it can read the screen and move the pointer.
func TestNonLoopbackRequiresToken(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:8791", ":8791", "192.168.1.10:8791", "[::]:8791"} {
		c := Default()
		c.MCP.Listen = listen
		err := c.Validate()
		if err == nil {
			t.Errorf("listen %q validated with no token", listen)
			continue
		}
		if !strings.Contains(err.Error(), "mcp.token") {
			t.Errorf("listen %q: error %q does not name the missing token", listen, err)
		}
		if !strings.Contains(err.Error(), "-new-token") {
			t.Errorf("listen %q: error does not say how to make one: %q", listen, err)
		}
	}
}

func TestLoopbackNeedsNoToken(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:8791", "localhost:8791", "[::1]:8791", "127.0.0.5:1"} {
		c := Default()
		c.MCP.Listen = listen
		c.MCP.Token = ""
		if err := c.Validate(); err != nil {
			t.Errorf("loopback listen %q was rejected: %v", listen, err)
		}
	}
}

func TestShortTokenRejected(t *testing.T) {
	c := Default()
	c.MCP.Listen = "0.0.0.0:8791"
	c.MCP.Token = "short"
	err := c.Validate()
	if err == nil {
		t.Fatal("a 5-character token was accepted for a LAN bind")
	}
	if !strings.Contains(err.Error(), "at least") {
		t.Errorf("error %q does not state the minimum", err)
	}
}

func TestLongEnoughTokenAccepted(t *testing.T) {
	c := Default()
	c.MCP.Listen = "0.0.0.0:8791"
	c.MCP.Token = strings.Repeat("A", MinTokenLength)
	if err := c.Validate(); err != nil {
		t.Fatalf("a %d-character token was rejected: %v", MinTokenLength, err)
	}
}

func TestDisabledMCPIgnoresListen(t *testing.T) {
	c := Default()
	c.MCP.Enabled = false
	c.MCP.Listen = "0.0.0.0:8791" // would need a token if enabled
	if err := c.Validate(); err != nil {
		t.Errorf("a disabled endpoint still validated its address: %v", err)
	}
}

func TestNeedsToken(t *testing.T) {
	c := Default()
	if !c.NeedsToken() {
		t.Error("default config (enabled, no token) does not report a missing token")
	}
	c.MCP.Token = "X"
	if c.NeedsToken() {
		t.Error("reports a missing token when one is set")
	}
	c.MCP.Enabled = false
	c.MCP.Token = ""
	if c.NeedsToken() {
		t.Error("reports a missing token for a disabled endpoint")
	}
}

func TestMCPPathMustBeAbsolute(t *testing.T) {
	c := Default()
	c.MCP.Path = "mcp"
	if err := c.Validate(); err == nil {
		t.Fatal("a relative path was accepted")
	}
}

// The default config must validate, or a first run refuses to start.
func TestDefaultValidatesWithMCP(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("the default config does not validate: %v", err)
	}
}
