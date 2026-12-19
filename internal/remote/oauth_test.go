package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const fakeInternalToken = "internal-secret-for-tests"

// fakeAS is an in-process authorization server: JWKS plus the internal
// token exchange endpoint (spec §2-3).
type fakeAS struct {
	srv       *httptest.Server
	mu        sync.Mutex
	keys      map[string]*ecdsa.PrivateKey
	revoked   map[string]bool
	jwksDown  atomic.Bool
	jwksCalls atomic.Int32
	exchanges atomic.Int32
}

func newFakeAS(t *testing.T) *fakeAS {
	t.Helper()
	as := &fakeAS{keys: map[string]*ecdsa.PrivateKey{}, revoked: map[string]bool{}}
	as.addKey(t, "k1")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		as.jwksCalls.Add(1)
		if as.jwksDown.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		as.mu.Lock()
		defer as.mu.Unlock()
		var keys []map[string]string
		for kid, k := range as.keys {
			raw, _ := k.PublicKey.Bytes() // 0x04 || X || Y
			keys = append(keys, map[string]string{
				"kty": "EC", "crv": "P-256", "kid": kid, "use": "sig", "alg": "ES256",
				"x": base64.RawURLEncoding.EncodeToString(raw[1:33]),
				"y": base64.RawURLEncoding.EncodeToString(raw[33:]),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	mux.HandleFunc("POST /internal/v1/mcp/token-exchange", func(w http.ResponseWriter, r *http.Request) {
		as.exchanges.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+fakeInternalToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var in struct {
			AccessToken string `json:"access_token"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		claims := jwt.MapClaims{}
		_, _, _ = jwt.NewParser().ParseUnverified(in.AccessToken, claims)
		as.mu.Lock()
		revoked := as.revoked[claims["grant_id"].(string)]
		as.mu.Unlock()
		if revoked {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_token"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "user-jwt-" + claims["sub"].(string), "expires_in": 300, "user_id": 42, "scope": claims["scope"]})
	})
	as.srv = httptest.NewServer(mux)
	t.Cleanup(as.srv.Close)
	return as
}

func (as *fakeAS) addKey(t *testing.T, kid string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	as.mu.Lock()
	as.keys[kid] = k
	as.mu.Unlock()
}

type tokenOpts struct {
	kid, iss, aud, scope, typ, grant string
	exp                              time.Duration
	alg                              jwt.SigningMethod
}

func (as *fakeAS) token(t *testing.T, o tokenOpts) string {
	t.Helper()
	if o.kid == "" {
		o.kid = "k1"
	}
	if o.iss == "" {
		o.iss = "https://auth.example.test"
	}
	if o.aud == "" {
		o.aud = "https://mcp.example.test/mcp"
	}
	if o.scope == "" {
		o.scope = "mocklet:read mocklet:write"
	}
	if o.typ == "" {
		o.typ = "at+jwt"
	}
	if o.typ == "-" {
		o.typ = ""
	}
	if o.grant == "" {
		o.grant = "7"
	}
	if o.exp == 0 {
		o.exp = time.Hour
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": o.iss, "sub": "42", "aud": o.aud, "exp": now.Add(o.exp).Unix(), "iat": now.Unix(), "nbf": now.Unix(),
		"jti": "j1", "scope": o.scope, "client_id": "https://claude.ai/oauth/mcp-client.json", "grant_id": o.grant,
	}
	if o.alg == jwt.SigningMethodHS256 {
		tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		tok.Header["kid"] = o.kid
		s, _ := tok.SignedString([]byte("x"))
		return s
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	tok.Header["kid"] = o.kid
	if o.typ == "" {
		delete(tok.Header, "typ")
	} else {
		tok.Header["typ"] = o.typ
	}
	as.mu.Lock()
	key := as.keys[o.kid]
	as.mu.Unlock()
	if key == nil {
		other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		key = other
	}
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestOAuthAccessTokens(t *testing.T) {
	f := newFixture(t, nil)
	good := f.as.token(t, tokenOpts{})

	resp := f.post(t, good, callBody("whoami"), map[string]string{"X-Real-IP": "203.0.113.4"})
	if out := readAll(t, resp); resp.StatusCode != 200 || !strings.Contains(out, "user:42 203.0.113.4") {
		t.Fatalf("valid token: %d %s", resp.StatusCode, out)
	}
	f.post(t, good, callBody("whoami"), nil)
	if n := f.as.exchanges.Load(); n != 1 {
		t.Fatalf("token exchanged %d times, want 1 (cached)", n)
	}
	if f.lastIP.Load() != nil {
		t.Fatal("the OAuth access token reached the Mocklet API")
	}

	bad := map[string]string{
		"expired":       f.as.token(t, tokenOpts{exp: -time.Hour}),
		"wrong aud":     f.as.token(t, tokenOpts{aud: "https://other.example/mcp"}),
		"wrong iss":     f.as.token(t, tokenOpts{iss: "https://evil.example"}),
		"unknown key":   f.as.token(t, tokenOpts{kid: "nope"}),
		"hs256":         f.as.token(t, tokenOpts{alg: jwt.SigningMethodHS256}),
		"wrong typ":     f.as.token(t, tokenOpts{typ: "JWT+id"}),
		"no typ":        f.as.token(t, tokenOpts{typ: "-"}),
		"tampered":      good[:len(good)-4] + "AAAA",
		"no mcp scopes": f.as.token(t, tokenOpts{scope: "openid"}),
	}
	for name, tok := range bad {
		resp := f.post(t, tok, callBody("whoami"), nil)
		want := http.StatusUnauthorized
		if name == "no mcp scopes" {
			want = http.StatusForbidden
		}
		if resp.StatusCode != want || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "resource_metadata=") {
			t.Errorf("%s: %d %q", name, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
		if name == "no mcp scopes" && !strings.Contains(resp.Header.Get("WWW-Authenticate"), `scope="mocklet:read mocklet:write"`) {
			t.Errorf("no mcp scopes challenge: %q", resp.Header.Get("WWW-Authenticate"))
		}
	}
}

func TestOAuthScopeStepUp(t *testing.T) {
	f := newFixture(t, nil)
	readOnly := f.as.token(t, tokenOpts{scope: "mocklet:read"})
	if resp := f.post(t, readOnly, callBody("whoami"), nil); resp.StatusCode != 200 {
		t.Fatalf("read tool: %d", resp.StatusCode)
	}
	resp := f.post(t, readOnly, callBody("write"), nil)
	want := `Bearer resource_metadata="https://mcp.example.test/.well-known/oauth-protected-resource/mcp", error="insufficient_scope", error_description="This tool changes data and needs the mocklet:write scope.", scope="mocklet:write"`
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("WWW-Authenticate") != want {
		t.Fatalf("write tool with read scope: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	if resp := f.post(t, f.as.token(t, tokenOpts{}), callBody("write"), nil); resp.StatusCode != 200 || !strings.Contains(readAll(t, resp), "written by user:42") {
		t.Fatalf("write tool with write scope: %d", resp.StatusCode)
	}
	// Service tokens are not scope-restricted.
	if resp := f.post(t, goodToken, callBody("write"), nil); resp.StatusCode != 200 {
		t.Fatalf("service token: %d", resp.StatusCode)
	}
}

func TestOAuthRevokedGrantAndRotation(t *testing.T) {
	f := newFixture(t, nil)
	f.as.mu.Lock()
	f.as.revoked["9"] = true
	f.as.mu.Unlock()
	resp := f.post(t, f.as.token(t, tokenOpts{grant: "9"}), callBody("whoami"), nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(readAll(t, resp), "revoked") {
		t.Fatalf("revoked grant: %d", resp.StatusCode)
	}

	// A new signing key is picked up from the JWKS on first sight of its kid.
	f.as.addKey(t, "k2")
	time.Sleep(10 * time.Millisecond)
	oauth := f.srvAuth(t)
	oauth.JWKSRefreshWait = 0
	if resp := f.post(t, f.as.token(t, tokenOpts{kid: "k2"}), callBody("whoami"), nil); resp.StatusCode != 200 {
		t.Fatalf("rotated key: %d %s", resp.StatusCode, readAll(t, resp))
	}

	// JWKS outage with an unknown key: 503, not 401.
	f.as.jwksDown.Store(true)
	f.as.addKey(t, "k3")
	resp = f.post(t, f.as.token(t, tokenOpts{kid: "k3"}), callBody("whoami"), nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("jwks outage: %d", resp.StatusCode)
	}
	// Known keys keep working during the outage.
	if resp := f.post(t, f.as.token(t, tokenOpts{kid: "k1", grant: "8"}), callBody("whoami"), nil); resp.StatusCode != 200 {
		t.Fatalf("cached key during outage: %d", resp.StatusCode)
	}
}

func TestOAuthConcurrentRequestsShareFetches(t *testing.T) {
	f := newFixture(t, nil)
	tok := f.as.token(t, tokenOpts{grant: "11"})
	before := f.as.jwksCalls.Load()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := f.post(t, tok, callBody("whoami"), nil)
			resp.Body.Close() //nolint:errcheck,gosec
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	if n := f.as.jwksCalls.Load() - before; n > 1 {
		t.Errorf("JWKS fetched %d times, want at most 1", n)
	}
	if n := f.as.exchanges.Load(); n != 1 {
		t.Errorf("token exchanged %d times, want 1", n)
	}
}

func TestUpstreamGateOnlyForUpstreamVerifications(t *testing.T) {
	f := newFixture(t, nil)
	v := f.srvAuth(t)
	closed := func() *upstreamGate {
		return &upstreamGate{check: func() (bool, time.Duration) { return false, time.Second }}
	}

	// Local JWT rejections never reach the gate.
	for name, tok := range map[string]string{
		"expired":   f.as.token(t, tokenOpts{exp: -time.Hour, grant: "31"}),
		"wrong aud": f.as.token(t, tokenOpts{aud: "https://other.example/mcp", grant: "32"}),
		"no typ":    f.as.token(t, tokenOpts{typ: "-", grant: "33"}),
	} {
		g := closed()
		_, err := v.Verify(withUpstreamGate(context.Background(), g), tok, "")
		var authErr *AuthError
		if g.used || !errors.As(err, &authErr) {
			t.Errorf("%s: used=%v err=%v", name, g.used, err)
		}
	}

	// A locally valid token needs the exchange: refused while the bucket is empty.
	good := f.as.token(t, tokenOpts{grant: "34"})
	g := closed()
	_, err := v.Verify(withUpstreamGate(context.Background(), g), good, "")
	var limited *RateLimitedError
	if !g.used || !errors.As(err, &limited) {
		t.Fatalf("exchange: used=%v err=%v", g.used, err)
	}
	// Once exchanged, the cached token does not touch the gate.
	if _, err := v.Verify(context.Background(), good, ""); err != nil {
		t.Fatal(err)
	}
	g = closed()
	if _, err := v.Verify(withUpstreamGate(context.Background(), g), good, ""); err != nil || g.used {
		t.Fatalf("cached: used=%v err=%v", g.used, err)
	}
}
