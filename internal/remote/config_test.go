package remote

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func TestServiceTokenVerifierHost(t *testing.T) {
	var got string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Host
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer api.Close()
	v := NewServiceTokenVerifier(api.URL, api.Client())
	v.Host = "mocklet.example.com"
	if _, err := v.Verify(context.Background(), "mst_pub1_secret", ""); err != nil {
		t.Fatal(err)
	}
	if got != "mocklet.example.com" {
		t.Fatalf("Host = %q", got)
	}
}
