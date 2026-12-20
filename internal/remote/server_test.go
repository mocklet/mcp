package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"mocklet-mcp/internal/principal"
)

const goodToken = "mst_pub1_secret"

type fixture struct {
	as       *fakeAS
	srv      *httptest.Server
	api      *httptest.Server
	apiCalls atomic.Int32
	lastIP   atomic.Value
	cfg      Config
	metrics  *Metrics
	oauth    *OAuthVerifier
}

func (f *fixture) srvAuth(*testing.T) *OAuthVerifier { return f.oauth }

func newFixture(t *testing.T, mutate func(*Config)) *fixture {
	t.Helper()
	f := &fixture{}
	f.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.apiCalls.Add(1)
		f.lastIP.Store(r.Header.Get("X-Real-IP"))
		if r.Header.Get("Authorization") != "Bearer "+goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(f.api.Close)
	f.as = newFakeAS(t)

	cfg, err := LoadConfig(func(name string) string {
		return map[string]string{
			"MOCKLET_API_URL":            f.api.URL,
			"MCP_PUBLIC_URL":             "https://mcp.example.test/mcp",
			"OAUTH_ISSUER":               "https://auth.example.test",
			"OAUTH_JWKS_URL":             f.as.srv.URL + "/.well-known/jwks.json",
			"MOCKLET_AUTH_INTERNAL_URL":  f.as.srv.URL,
			"MOCKLET_MCP_INTERNAL_TOKEN": fakeInternalToken,
			"MCP_TRUSTED_PROXIES":        "127.0.0.1/32",
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowedHosts = append(cfg.AllowedHosts, "127.0.0.1")
	if mutate != nil {
		mutate(&cfg)
	}
	f.cfg = cfg
	f.metrics = NewMetrics()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	opts := MCPServerOptions(cfg, f.metrics)
	mcpSrv := server.NewMCPServer("test", "1", append(opts, server.WithToolCapabilities(false))...)
	mcpSrv.AddTool(mcp.NewTool("whoami"), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		p := principal.From(ctx)
		return mcp.NewToolResultText(p.Key + " " + p.ClientIP), nil
	})
	mcpSrv.AddTool(mcp.NewTool("write"), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("written by " + principal.From(ctx).Key), nil
	})
	mcpSrv.AddTool(mcp.NewTool("slow"), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		<-ctx.Done()
		return nil, nil
	})
	f.oauth = NewOAuthVerifier(cfg.OAuthIssuer, cfg.PublicURL.String(), cfg.OAuthJWKSURL, cfg.AuthInternalURL, cfg.InternalToken, f.as.srv.Client())
	s := New(cfg, Deps{
		MCP: mcpSrv,
		Auth: &Authenticator{
			ServiceTokens: NewServiceTokenVerifier(f.api.URL, f.api.Client()),
			OAuth:         f.oauth,
		},
		Metrics:     f.metrics,
		Limiter:     NewLimiter(nil, "p", 1000, 1000, logger),
		IPLimiter:   NewLimiter(nil, "ip", 1000, 1000, logger),
		Logger:      logger,
		IsWriteTool: func(name string) bool { return name == "write" },
	})
	f.srv = httptest.NewServer(s.Handler())
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) post(t *testing.T, token string, body string, header map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test-client","version":"1"}}}`

func callBody(tool string) string {
	return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + tool + `","arguments":{}}}`
}

func TestUnauthorizedChallenge(t *testing.T) {
	f := newFixture(t, nil)
	resp := f.post(t, "", initBody, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
	want := `Bearer resource_metadata="https://mcp.example.test/.well-known/oauth-protected-resource/mcp", scope="mocklet:read mocklet:write"`
	if got := resp.Header.Get("WWW-Authenticate"); got != want {
		t.Fatalf("WWW-Authenticate = %q", got)
	}

	resp = f.post(t, "mst_pub1_wrong", initBody, nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("bad token: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	resp = f.post(t, "eyJhbGciOiJFUzI1NiJ9.e30.sig", initBody, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("garbage jwt: %d", resp.StatusCode)
	}
}

func TestTokenInQueryIsRejected(t *testing.T) {
	f := newFixture(t, nil)
	resp, err := http.Post(f.srv.URL+"/mcp?access_token="+goodToken, "application/json", strings.NewReader(initBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestProtectedResourceMetadata(t *testing.T) {
	f := newFixture(t, nil)
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		resp, err := http.Get(f.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&doc)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || doc["resource"] != "https://mcp.example.test/mcp" ||
			doc["authorization_servers"].([]any)[0] != "https://auth.example.test" ||
			resp.Header.Get("Cache-Control") != "public, max-age=300" {
			t.Fatalf("%s: %d %v", path, resp.StatusCode, doc)
		}
		scopes, _ := json.Marshal(doc["scopes_supported"])
		if string(scopes) != `["mocklet:read","mocklet:write","offline_access"]` || doc["resource_documentation"] == "" {
			t.Fatalf("doc %v", doc)
		}
	}
}

func TestAuthenticatedCallsForwardIdentityAndCache(t *testing.T) {
	f := newFixture(t, nil)
	if resp := f.post(t, goodToken, initBody, map[string]string{"X-Real-IP": "198.51.100.9"}); resp.StatusCode != 200 {
		t.Fatalf("initialize: %d", resp.StatusCode)
	}
	resp := f.post(t, goodToken, callBody("whoami"), map[string]string{"X-Real-IP": "198.51.100.9"})
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "token:pub1 198.51.100.9") {
		t.Fatalf("tools/call: %s", body)
	}
	if n := f.apiCalls.Load(); n != 1 {
		t.Fatalf("service token verified %d times, want 1 (cached)", n)
	}
	if ip := f.lastIP.Load(); ip != "198.51.100.9" {
		t.Fatalf("X-Real-IP to API = %v", ip)
	}
}

func TestModernProtocolDiscover(t *testing.T) {
	f := newFixture(t, nil)
	body := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"modern","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
	resp := f.post(t, goodToken, body, map[string]string{"Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "server/discover"})
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(out), "2026-07-28") {
		t.Fatalf("discover: %d %s", resp.StatusCode, out)
	}
}

func TestToolTimeout(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.ToolTimeout = 50 * time.Millisecond })
	f.post(t, goodToken, initBody, nil)
	resp := f.post(t, goodToken, callBody("slow"), nil)
	out, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(out), "did not finish in time") {
		t.Fatalf("slow tool: %s", out)
	}
}

func TestHostAndOrigin(t *testing.T) {
	f := newFixture(t, nil)
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/mcp", strings.NewReader(initBody))
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad host: %d", resp.StatusCode)
	}

	if resp := f.post(t, goodToken, initBody, map[string]string{"Origin": "https://evil.example"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin: %d", resp.StatusCode)
	}
	resp = f.post(t, "", initBody, map[string]string{"Origin": "https://claude.ai"})
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Access-Control-Allow-Origin") != "https://claude.ai" ||
		!strings.Contains(resp.Header.Get("Access-Control-Expose-Headers"), "WWW-Authenticate") {
		t.Fatalf("allowed origin: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestBodyLimit(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxBodyBytes = 1024 })
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", 4096) + `"}}`
	if resp := f.post(t, goodToken, big, nil); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestRateLimit(t *testing.T) {
	f := newFixture(t, nil)
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	for name, lim := range map[string]Limiter{
		"memory": NewLimiter(nil, "p", 1, 2, logger),
		"redis":  NewLimiter(rdb, "p", 1, 2, logger),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			for i := range 2 {
				if ok, _ := lim.Allow(ctx, "user:1"); !ok {
					t.Fatalf("request %d limited", i)
				}
			}
			ok, wait := lim.Allow(ctx, "user:1")
			if ok || wait <= 0 || wait > time.Second {
				t.Fatalf("third request: ok=%v wait=%v", ok, wait)
			}
			if ok, _ := lim.Allow(ctx, "user:2"); !ok {
				t.Fatal("other key limited")
			}
		})
	}
	_ = f
}

func TestRateLimitResponse(t *testing.T) {
	f := newFixture(t, nil)
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	s := New(f.cfg, Deps{
		MCP:       server.NewMCPServer("t", "1"),
		Auth:      &Authenticator{ServiceTokens: NewServiceTokenVerifier(f.api.URL, f.api.Client())},
		Metrics:   NewMetrics(),
		Limiter:   NewLimiter(nil, "p", 0.001, 1, logger),
		IPLimiter: NewLimiter(nil, "ip", 1000, 1000, logger),
		Logger:    logger,
	})
	h := s.Handler()
	var last *httptest.ResponseRecorder
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initBody))
		req.Host = "mcp.example.test"
		req.Header.Set("Authorization", "Bearer "+goodToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		last = httptest.NewRecorder()
		h.ServeHTTP(last, req)
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d %v", last.Code, last.Header())
	}
}

func TestHealthMetricsRobotsVerification(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.DomainVerificationPath = "/.well-known/openai-apps-challenge"
		c.DomainVerificationToken = "tok-123"
		// The fixture trusts 127.0.0.1 as a proxy; metrics refuse proxied peers.
		c.TrustedProxies = nil
	})
	f.post(t, goodToken, initBody, nil)
	get := func(path string, hdr map[string]string) (int, string, http.Header) {
		req, _ := http.NewRequest(http.MethodGet, f.srv.URL+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	if code, body, _ := get("/healthz", nil); code != 200 || !strings.Contains(body, "ok") {
		t.Fatalf("healthz %d %s", code, body)
	}
	if code, body, _ := get("/metrics", nil); code != 200 || !strings.Contains(body, `mocklet_mcp_requests_total{method="initialize",result="ok",tool=""} 1`) ||
		!strings.Contains(body, `mocklet_mcp_clients_total{client_name="test-client"} 1`) {
		t.Fatalf("metrics %d %s", code, body)
	}
	if code, _, _ := get("/metrics", map[string]string{"X-Real-IP": "1.2.3.4"}); code != 404 {
		t.Fatalf("metrics through gateway: %d", code)
	}
	if code, body, hdr := get("/robots.txt", nil); code != 200 || !strings.Contains(body, "Disallow: /\n") || hdr.Get("X-Robots-Tag") == "" {
		t.Fatalf("robots %d %s", code, body)
	}
	if code, body, _ := get("/.well-known/openai-apps-challenge", nil); code != 200 || body != "tok-123" {
		t.Fatalf("verification %d %s", code, body)
	}
}

func TestClientIP(t *testing.T) {
	s := &Server{cfg: Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}}
	cases := []struct{ remote, realIP, want string }{
		{"10.1.2.3:5555", "203.0.113.5", "203.0.113.5"},
		{"192.0.2.1:5555", "203.0.113.5", "192.0.2.1"},
		{"10.1.2.3:5555", "", "10.1.2.3"},
		{"10.1.2.3:5555", "not-an-ip", "10.1.2.3"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.remote
		if c.realIP != "" {
			r.Header.Set("X-Real-IP", c.realIP)
		}
		if got := s.clientIP(r); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

func TestKeepAliveOnStreamedResponses(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := newResponseWriter(rec)
	rw.enableKeepAlive(10 * time.Millisecond)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)
	_, _ = rw.Write([]byte("event: message\ndata: {}\n\n"))
	time.Sleep(60 * time.Millisecond)
	rw.stopKeepAlive()
	if !strings.Contains(rec.Body.String(), ": ping\n\n") {
		t.Fatalf("no keep-alive in %q", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	rw = newResponseWriter(rec)
	rw.enableKeepAlive(10 * time.Millisecond)
	rw.Header().Set("Content-Type", "application/json")
	_, _ = rw.Write([]byte(`{}`))
	time.Sleep(40 * time.Millisecond)
	rw.stopKeepAlive()
	if bytes.Contains(rec.Body.Bytes(), []byte("ping")) {
		t.Fatal("keep-alive on a JSON response")
	}
}

func TestLoadConfigErrors(t *testing.T) {
	_, err := LoadConfig(func(name string) string {
		return map[string]string{"MCP_PUBLIC_URL": "not a url", "MCP_RATE_LIMIT_RPS": "-1", "MCP_TRUSTED_PROXIES": "nope", "MCP_DOMAIN_VERIFICATION_PATH": "/x"}[name]
	})
	for _, want := range []string{"MCP_PUBLIC_URL", "MCP_RATE_LIMIT_RPS", "MCP_TRUSTED_PROXIES", "MCP_DOMAIN_VERIFICATION"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
	cfg, err := LoadConfig(func(string) string { return "" })
	if err != nil || cfg.PublicURL.String() != "http://localhost:8087/mcp" || cfg.MaxBodyBytes != 8<<20 || cfg.MaxHARBytes != 5<<20 || cfg.RateLimitRPS != 20 {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
}

func TestInternalPeer(t *testing.T) {
	s := &Server{cfg: Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.77.0.1/32")}}}
	cases := []struct {
		remote string
		header string
		want   bool
	}{
		{"127.0.0.1:1", "", true},
		{"10.77.0.2:1", "", true},
		{"[::1]:1", "", true},
		{"10.77.0.1:1", "", false}, // the gateway
		{"203.0.113.5:1", "", false},
		{"127.0.0.1:1", "1.2.3.4", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		r.RemoteAddr = c.remote
		if c.header != "" {
			r.Header.Set("X-Forwarded-For", c.header)
		}
		if got := s.internalPeer(r); got != c.want {
			t.Errorf("%s %q: got %v", c.remote, c.header, got)
		}
	}
}

func TestGetMCPNotAllowed(t *testing.T) {
	f := newFixture(t, nil)
	req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+goodToken)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close() //nolint:errcheck,gosec
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp: %d", resp.StatusCode)
	}
}

func TestIPLimitOnlyWithoutValidCredentials(t *testing.T) {
	cfg, err := LoadConfig(func(name string) string {
		return map[string]string{"MCP_PUBLIC_URL": "http://localhost:8087/mcp"}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer api.Close()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	s := New(cfg, Deps{
		MCP:       server.NewMCPServer("test", "1"),
		Auth:      &Authenticator{ServiceTokens: NewServiceTokenVerifier(api.URL, api.Client())},
		Metrics:   NewMetrics(),
		Limiter:   NewLimiter(nil, "p", 1000, 1000, logger),
		IPLimiter: NewLimiter(nil, "ip", 0.001, 2, logger),
		Logger:    logger,
	})
	h := s.Handler()
	do := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initBody))
		req.Host = "localhost:8087"
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 0; i < 5; i++ {
		if code := do(goodToken); code != http.StatusOK {
			t.Fatalf("authenticated request %d: %d", i, code)
		}
	}
	codes := []int{do(""), do("mst_wrong_x"), do("")}
	if codes[0] != http.StatusUnauthorized || codes[1] != http.StatusUnauthorized || codes[2] != http.StatusTooManyRequests {
		t.Fatalf("unauthenticated codes: %v", codes)
	}
	if code := do(goodToken); code != http.StatusOK {
		t.Fatalf("authenticated after IP limit: %d", code)
	}
}

func TestInsufficientScopeIs403(t *testing.T) {
	cfg, _ := LoadConfig(func(string) string { return "" })
	s := &Server{cfg: cfg}
	rec := httptest.NewRecorder()
	s.unauthorized(rec, &AuthError{Code: "insufficient_scope", Description: "needs write"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Header().Get("WWW-Authenticate"), `error="insufficient_scope"`) {
		t.Fatalf("got %d %v", rec.Code, rec.Header())
	}
}

func TestAuthFailureBucket(t *testing.T) {
	cfg, err := LoadConfig(func(name string) string {
		return map[string]string{"MCP_PUBLIC_URL": "http://localhost:8087/mcp"}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	var upstream atomic.Int32
	var down atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Add(1)
		switch {
		case down.Load():
			w.WriteHeader(http.StatusBadGateway)
		case r.Header.Get("Authorization") == "Bearer "+goodToken:
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	s := New(cfg, Deps{
		MCP:             server.NewMCPServer("test", "1"),
		Auth:            &Authenticator{ServiceTokens: NewServiceTokenVerifier(api.URL, api.Client())},
		Metrics:         NewMetrics(),
		Limiter:         NewLimiter(nil, "p", 1000, 1000, logger),
		IPLimiter:       NewLimiter(nil, "ip", 1000, 1000, logger),
		AuthFailLimiter: NewLimiter(nil, "authfail", 0.001, 3, logger),
		Logger:          logger,
	})
	h := s.Handler()
	do := func(token string) int {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initBody))
		req.Host = "localhost:8087"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := do(goodToken); code != http.StatusOK { // now cached
		t.Fatalf("good token: %d", code)
	}
	// Two made-up tokens and one upstream outage use up the bucket.
	codes := []int{do("mst_fake1_x"), do("mst_fake2_x")}
	down.Store(true)
	codes = append(codes, do("mst_fake3_x"))
	down.Store(false)
	if codes[0] != 401 || codes[1] != 401 || codes[2] != http.StatusServiceUnavailable {
		t.Fatalf("failures: %v", codes)
	}
	calls := upstream.Load()
	if code := do("mst_fake4_x"); code != http.StatusTooManyRequests {
		t.Fatalf("exhausted bucket: %d", code)
	}
	if upstream.Load() != calls {
		t.Fatal("a token was verified upstream while the bucket was exhausted")
	}
	// A valid cached token is not affected.
	if code := do(goodToken); code != http.StatusOK {
		t.Fatalf("cached token after failures: %d", code)
	}
}

func TestAnonymousDiscovery(t *testing.T) {
	discover := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"modern","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
	list := `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`
	ping := `{"jsonrpc":"2.0","id":4,"method":"ping"}`
	note := `{"jsonrpc":"2.0","method":"notifications/initialized"}`

	t.Run("off by default", func(t *testing.T) {
		f := newFixture(t, nil)
		if resp := f.post(t, "", list, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("tools/list without token: %d", resp.StatusCode)
		}
	})

	f := newFixture(t, func(c *Config) { c.AnonymousDiscovery = true })
	for name, body := range map[string]string{"initialize": initBody, "tools/list": list, "ping": ping} {
		resp := f.post(t, "", body, nil)
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || strings.Contains(string(out), `"error"`) {
			t.Fatalf("%s without token: %d %s", name, resp.StatusCode, out)
		}
		if name == "tools/list" && !strings.Contains(string(out), `"whoami"`) {
			t.Fatalf("tools/list: %s", out)
		}
	}
	resp := f.post(t, "", discover, map[string]string{"Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "server/discover"})
	if out, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || !strings.Contains(string(out), "2026-07-28") {
		t.Fatalf("server/discover without token: %d %s", resp.StatusCode, out)
	}
	if resp := f.post(t, "", note, nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification without token: %d", resp.StatusCode)
	}

	want := `Bearer resource_metadata="https://mcp.example.test/.well-known/oauth-protected-resource/mcp", scope="mocklet:read mocklet:write"`
	for name, body := range map[string]string{
		"tools/call":     callBody("whoami"),
		"resources/read": `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"x"}}`,
		"prompts/get":    `{"jsonrpc":"2.0","id":6,"method":"prompts/get","params":{"name":"x"}}`,
		"batch":          "[" + list + "," + callBody("whoami") + "]",
		"garbage":        `{"method":`,
	} {
		resp := f.post(t, "", body, nil)
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != want {
			t.Fatalf("%s without token: %d %q", name, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
	// A bad token is refused even for discovery, so clients refresh it.
	if resp := f.post(t, "mst_pub1_wrong", list, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tools/list with bad token: %d", resp.StatusCode)
	}
	// GET stays protected.
	req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/mcp", nil)
	getResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET without token: %d", getResp.StatusCode)
	}
	if f.apiCalls.Load() != 1 { // only the bad-token verification
		t.Fatalf("API calls = %d", f.apiCalls.Load())
	}
}

// A cancel notification must not reach mcp-go: in stateless mode the
// in-flight key is the JSON-RPC id alone, shared by all callers.
func TestCancelNotificationsAreDropped(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.AnonymousDiscovery = true })
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.srv.URL+"/mcp", strings.NewReader(callBody("slow")))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+goodToken)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}
	}()
	time.Sleep(200 * time.Millisecond)

	for _, cancel := range []string{
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2,"name":5}}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2,"name":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2,"Name":"x"}}`,
	} {
		if resp := f.post(t, "", cancel, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous cancel %s: %d", cancel, resp.StatusCode)
		}
		if resp := f.post(t, goodToken, cancel, nil); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("authenticated cancel %s: %d", cancel, resp.StatusCode)
		}
	}
	for _, bad := range []string{
		`{"jsonrpc":"2.0","method":5,"params":{"requestId":2}}`,
		`[{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}]`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":5}}`,
	} {
		if resp := f.post(t, goodToken, bad, nil); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("unparsable %s: %d", bad, resp.StatusCode)
		}
	}
	select {
	case <-done:
		t.Fatal("the slow call was cancelled by a notification")
	case <-time.After(500 * time.Millisecond):
	}
	stop()
	<-done
}

func TestAnonymousDiscoveryFailsClosed(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.AnonymousDiscovery = true })
	for name, body := range map[string]string{
		"capitalised key":    `{"jsonrpc":"2.0","id":1,"Method":"tools/call","method":"tools/list","params":{"name":"whoami"}}`,
		"response":           `{"jsonrpc":"2.0","id":1,"result":{}}`,
		"other notification": `{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`,
		"over 64 KiB":        `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"x":"` + strings.Repeat("a", 70<<10) + `"}}}`,
	} {
		if resp := f.post(t, "", body, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: %d", name, resp.StatusCode)
		}
	}
	// Anonymous initialize does not add client-name labels.
	body := strings.Replace(initBody, "test-client", "made-up-client", 1)
	if resp := f.post(t, "", body, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize: %d", resp.StatusCode)
	}
	if got := testutil.ToFloat64(f.metrics.Clients.WithLabelValues("made-up-client")); got != 0 {
		t.Fatalf("client label counted: %v", got)
	}
	if got := testutil.ToFloat64(f.metrics.AnonymousRequests); got != 1 {
		t.Fatalf("anonymous requests = %v", got)
	}
}

// Alerts use increase() on upstream errors; the watched series must exist at
// zero before the first error.
func TestNewMetricsCreatesWatchedUpstreamSeries(t *testing.T) {
	m := NewMetrics()
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == "mocklet_mcp_upstream_errors_total" {
			if n := len(family.GetMetric()); n < 5 {
				t.Fatalf("upstream error series = %d, want 5", n)
			}
			return
		}
	}
	t.Fatal("mocklet_mcp_upstream_errors_total is not exported before the first error")
}
