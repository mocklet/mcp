// Package principal describes who a tool call acts for and carries that
// identity through the request context.
package principal

import (
	"context"
	"slices"
	"strings"
)

// Kinds of credentials a caller can present.
const (
	KindServiceToken = "service_token"
	KindOAuth        = "oauth"
	KindNone         = "none"
)

// Scopes of the Mocklet OAuth authorization server.
const (
	ScopeRead  = "mocklet:read"
	ScopeWrite = "mocklet:write"
)

// Principal is the authenticated caller of a request.
type Principal struct {
	// Kind is KindServiceToken, KindOAuth or KindNone.
	Kind string
	// Key identifies the caller for rate limiting and upload binding:
	// "token:<public id>" for service tokens, "user:<id>" for OAuth users.
	Key string
	// TokenID is the public id of a service token.
	TokenID string
	// UserID is the Mocklet user id when known (OAuth).
	UserID string
	// ClientID is the OAuth client id.
	ClientID string
	// Scopes granted to the caller. Service tokens carry no scopes and are
	// not scope-restricted.
	Scopes []string
	// UpstreamToken is the bearer credential sent to the Mocklet API. It
	// must never be logged.
	UpstreamToken string
	// ClientIP is the end-client address forwarded to the API as X-Real-IP.
	ClientIP string
}

// CanWrite reports whether the caller may call tools that change data.
func (p *Principal) CanWrite() bool {
	if p == nil {
		return false
	}
	if p.Kind != KindOAuth {
		return true
	}
	return slices.Contains(p.Scopes, ScopeWrite)
}

// String returns a log-safe description of the caller.
func (p *Principal) String() string {
	if p == nil {
		return "anonymous"
	}
	return p.Key
}

type ctxKey struct{}

// With returns a context carrying p.
func With(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// From returns the principal stored in ctx, or nil.
func From(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}

// ServiceTokenID returns the public id of a Mocklet service token
// ("mst_<public id>_<secret>") and whether token has that shape.
func ServiceTokenID(token string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(token), "_", 3)
	if len(parts) != 3 || parts[0] != "mst" || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	return parts[1], true
}
