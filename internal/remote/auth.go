package remote

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"mocklet-mcp/internal/principal"
)

// AuthError is an authentication failure answered with 401 (or 403 for
// insufficient scope) and a WWW-Authenticate challenge.
type AuthError struct {
	// Code is the RFC 6750 error code: invalid_token or insufficient_scope.
	Code string
	// Reason is a short metric label.
	Reason string
	// Description is safe to show to the client.
	Description string
}

func (e *AuthError) Error() string { return e.Code + ": " + e.Description }

// ErrUpstream marks a failure to verify a token because a dependency did
// not answer; the request is answered 503, not 401.
var ErrUpstream = errors.New("token verification unavailable")

func invalidToken(reason, description string) *AuthError {
	return &AuthError{Code: "invalid_token", Reason: reason, Description: description}
}

// TokenVerifier turns a bearer token into a principal.
type TokenVerifier interface {
	Verify(ctx context.Context, token, clientIP string) (*principal.Principal, error)
}

// Authenticator dispatches a bearer token to the verifier for its kind:
// Mocklet service tokens (mst_…) or OAuth access tokens.
type Authenticator struct {
	ServiceTokens TokenVerifier
	// OAuth verifies OAuth access tokens; nil when OAuth is not configured.
	OAuth TokenVerifier
}

// upstreamGate guards verifications that cost an upstream call (service
// token check, OAuth token exchange). The server puts one in the request
// context; verifiers pass it right before calling upstream, after every
// cheap local check.
type upstreamGate struct {
	check func() (bool, time.Duration)
	used  bool
}

type upstreamGateKey struct{}

func withUpstreamGate(ctx context.Context, g *upstreamGate) context.Context {
	return context.WithValue(ctx, upstreamGateKey{}, g)
}

// RateLimitedError refuses an upstream verification while the caller's IP
// has no failed verifications left.
type RateLimitedError struct{ Wait time.Duration }

func (e *RateLimitedError) Error() string { return "too many failed verifications" }

// passUpstreamGate records that the request needs an upstream call and
// refuses it when the caller's failure bucket is empty.
func passUpstreamGate(ctx context.Context) error {
	g, _ := ctx.Value(upstreamGateKey{}).(*upstreamGate)
	if g == nil {
		return nil
	}
	g.used = true
	if g.check == nil {
		return nil
	}
	if ok, wait := g.check(); !ok {
		return &RateLimitedError{Wait: wait}
	}
	return nil
}

// Authenticate verifies token.
func (a *Authenticator) Authenticate(ctx context.Context, token, clientIP string) (*principal.Principal, error) {
	if _, ok := principal.ServiceTokenID(token); ok {
		return a.ServiceTokens.Verify(ctx, token, clientIP)
	}
	if a.OAuth == nil {
		return nil, invalidToken("unsupported_token", "Use a Mocklet service token (mst_…) as the bearer token.")
	}
	return a.OAuth.Verify(ctx, token, clientIP)
}

// ServiceTokenVerifier checks Mocklet service tokens against the Mocklet API
// and caches positive answers. The token itself is forwarded to the API on
// every tool call, so the API stays the authority; the cache only spares a
// round trip per MCP request.
type ServiceTokenVerifier struct {
	APIURL string
	// Host overrides the Host header (MOCKLET_API_HOST).
	Host string
	HTTP *http.Client
	TTL  time.Duration

	mu    sync.Mutex
	cache map[[32]byte]time.Time
}

// maxCacheEntries bounds the verification caches.
const maxCacheEntries = 10000

// NewServiceTokenVerifier returns a verifier with a 60 s cache.
func NewServiceTokenVerifier(apiURL string, httpClient *http.Client) *ServiceTokenVerifier {
	return &ServiceTokenVerifier{APIURL: apiURL, HTTP: httpClient, TTL: 60 * time.Second, cache: map[[32]byte]time.Time{}}
}

// Verify implements TokenVerifier.
func (v *ServiceTokenVerifier) Verify(ctx context.Context, token, clientIP string) (*principal.Principal, error) {
	id, ok := principal.ServiceTokenID(token)
	if !ok {
		return nil, invalidToken("malformed", "Malformed service token.")
	}
	p := &principal.Principal{Kind: principal.KindServiceToken, Key: "token:" + id, TokenID: id, UpstreamToken: token, ClientIP: clientIP}
	sum := sha256.Sum256([]byte(token))
	now := time.Now()
	v.mu.Lock()
	exp, hit := v.cache[sum]
	v.mu.Unlock()
	if hit && now.Before(exp) {
		return p, nil
	}
	if err := passUpstreamGate(ctx); err != nil {
		return nil, err
	}

	// GET /api/v1/workspaces works for every principal and is cheap. The
	// auth role's /api/v1/auth/me accepts only user JWTs.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.APIURL+"/api/v1/workspaces", nil)
	if err == nil && v.Host != "" {
		req.Host = v.Host
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if clientIP != "" {
		req.Header.Set("X-Real-IP", clientIP)
	}
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, errors.Unwrap(err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		v.mu.Lock()
		if len(v.cache) >= maxCacheEntries {
			for k, e := range v.cache {
				if now.After(e) {
					delete(v.cache, k)
				}
			}
			if len(v.cache) >= maxCacheEntries {
				clear(v.cache)
			}
		}
		v.cache[sum] = now.Add(v.TTL)
		v.mu.Unlock()
		return p, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, invalidToken("service_token_rejected", "The service token is invalid, expired or revoked.")
	case http.StatusTooManyRequests:
		return nil, fmt.Errorf("%w: Mocklet API rate limit", ErrUpstream)
	default:
		return nil, fmt.Errorf("%w: Mocklet API answered %d", ErrUpstream, resp.StatusCode)
	}
}

// bearerToken extracts the token of an "Authorization: Bearer" header.
func bearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}
