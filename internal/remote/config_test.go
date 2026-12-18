package remote

import (
	"strings"
	"testing"
)

func envMap(m map[string]string) func(string) string {
	return func(name string) string { return m[name] }
}

func TestPublicRequiresTrustedProxies(t *testing.T) {
	_, err := LoadConfig(envMap(map[string]string{"MCP_PUBLIC": "true", "MCP_PUBLIC_URL": "https://mcp.example.com/mcp"}))
	if err == nil || !strings.Contains(err.Error(), "MCP_TRUSTED_PROXIES") {
		t.Fatalf("got %v", err)
	}
	if _, err := LoadConfig(envMap(map[string]string{
		"MCP_PUBLIC": "true", "MCP_PUBLIC_URL": "https://mcp.example.com/mcp", "MCP_TRUSTED_PROXIES": "10.77.0.1/32",
	})); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultsFollowListen(t *testing.T) {
	cfg, err := LoadConfig(envMap(map[string]string{"MCP_LISTEN": "127.0.0.1:9999"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicURL.String() != "http://127.0.0.1:9999/mcp" || cfg.AllowedHosts[0] != "127.0.0.1" {
		t.Fatalf("got %s %v", cfg.PublicURL, cfg.AllowedHosts)
	}
}
