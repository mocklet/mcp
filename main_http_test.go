package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mocklet-mcp/internal/fakeapi"
	"mocklet-mcp/internal/remote"
)

// TestHTTPModeEndToEnd serves the real tools over streamable HTTP against
// the fake API and checks that the caller's token, not a static one,
// reaches the API.
func TestHTTPModeEndToEnd(t *testing.T) {
	api := httptest.NewServer(fakeapi.Handler())
	t.Cleanup(api.Close)
	cfg, err := remote.LoadConfig(func(name string) string {
		return map[string]string{"MOCKLET_API_URL": api.URL, "MCP_PUBLIC_URL": "http://127.0.0.1/mcp"}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	staticToken = "mst_static_mustnotbeused"
	t.Cleanup(func() { staticToken = "" })
	c, err := newAPIClient(api.URL, api.Client())
	if err != nil {
		t.Fatal(err)
	}
	apiClient = c
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	metrics := remote.NewMetrics()
	srv := remote.New(cfg, remote.Deps{
		MCP:       newMCPServer(remote.MCPServerOptions(cfg, metrics)...),
		Auth:      &remote.Authenticator{ServiceTokens: remote.NewServiceTokenVerifier(api.URL, api.Client())},
		Metrics:   metrics,
		Limiter:   remote.NewLimiter(nil, "p", 100, 100, logger),
		IPLimiter: remote.NewLimiter(nil, "ip", 100, 100, logger),
		Logger:    logger,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	post := func(token, body string) string {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	post(fakeapi.Token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"e2e","version":"1"}}}`)
	list := post(fakeapi.Token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var resp struct {
		Result struct {
			Tools []json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(list), &resp); err != nil || len(resp.Result.Tools) != 17 {
		t.Fatalf("tools/list: %v %s", err, list)
	}
	out := post(fakeapi.Token, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"mocklet_get_mock","arguments":{"mock_id":"m_fake"}}}`)
	if !strings.Contains(out, `m-fake.mocklet.test`) || strings.Contains(out, `"isError":true`) {
		t.Fatalf("get_mock: %s", out)
	}
	out = post(fakeapi.Token, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"mocklet_whoami","arguments":{}}}`)
	if !strings.Contains(out, `\"token_id\": \"fake\"`) {
		t.Fatalf("whoami: %s", out)
	}
}
