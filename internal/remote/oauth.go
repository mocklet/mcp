package remote

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"mocklet-mcp/internal/principal"
)

// OAuthVerifier verifies OAuth access tokens issued by the Mocklet
// authorization server (ES256 JWT, spec §2) and exchanges them for a
// short-lived Mocklet user JWT (spec §3). The access token itself never
// reaches the Mocklet API.
type OAuthVerifier struct {
	Issuer          string
	Resource        string
	JWKSURL         string
	ExchangeURL     string
	InternalToken   string
	HTTP            *http.Client
	Leeway          time.Duration
	ExchangeTTL     time.Duration
	JWKSRefreshWait time.Duration

	now func() time.Time

	keysMu      sync.Mutex
	keys        map[string]*ecdsa.PublicKey
	keysFetched time.Time

	exMu      sync.Mutex
	exchanged map[[32]byte]exchanged
}

type exchanged struct {
	token   string
	expires time.Time
}

// NewOAuthVerifier returns a verifier with the spec defaults: 4 min user
// JWT cache, 30 s clock leeway, JWKS refetch at most every 30 s.
func NewOAuthVerifier(issuer, resource, jwksURL, authInternalURL, internalToken string, httpClient *http.Client) *OAuthVerifier {
	if jwksURL == "" {
		jwksURL = strings.TrimRight(issuer, "/") + "/.well-known/jwks.json"
	}
	return &OAuthVerifier{
		Issuer: issuer, Resource: resource, JWKSURL: jwksURL,
		ExchangeURL:     strings.TrimRight(authInternalURL, "/") + "/internal/v1/mcp/token-exchange",
		InternalToken:   internalToken,
		HTTP:            httpClient,
		Leeway:          30 * time.Second,
		ExchangeTTL:     4 * time.Minute,
		JWKSRefreshWait: 30 * time.Second,
		keys:            map[string]*ecdsa.PublicKey{},
		exchanged:       map[[32]byte]exchanged{},
	}
}

func (v *OAuthVerifier) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

// accessClaims are the claims of a Mocklet OAuth access token.
type accessClaims struct {
	jwt.RegisteredClaims
	Scope    string `json:"scope"`
	ClientID string `json:"client_id"`
	GrantID  string `json:"grant_id"`
}

// Verify implements TokenVerifier.
func (v *OAuthVerifier) Verify(ctx context.Context, token, clientIP string) (*principal.Principal, error) {
	claims := &accessClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		if typ, _ := t.Header["typ"].(string); typ != "" && !strings.EqualFold(typ, "at+jwt") && !strings.EqualFold(typ, "application/at+jwt") {
			return nil, fmt.Errorf("unexpected token type %q", typ)
		}
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("token has no kid")
		}
		return v.key(ctx, kid)
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg()}),
		jwt.WithIssuer(v.Issuer),
		jwt.WithAudience(v.Resource),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(v.Leeway),
		jwt.WithTimeFunc(v.clock),
	)
	if err != nil || !parsed.Valid {
		if errors.Is(err, ErrUpstream) {
			return nil, err
		}
		reason := "jwt_invalid"
		switch {
		case errors.Is(err, jwt.ErrTokenExpired):
			reason = "jwt_expired"
		case errors.Is(err, jwt.ErrTokenInvalidAudience):
			reason = "jwt_audience"
		case errors.Is(err, jwt.ErrTokenInvalidIssuer):
			reason = "jwt_issuer"
		case errors.Is(err, jwt.ErrTokenSignatureInvalid), errors.Is(err, jwt.ErrTokenUnverifiable):
			reason = "jwt_signature"
		}
		return nil, invalidToken(reason, "The access token is invalid or expired.")
	}
	if claims.Subject == "" {
		return nil, invalidToken("jwt_invalid", "The access token has no subject.")
	}
	scopes := strings.Fields(claims.Scope)
	if !slices.Contains(scopes, principal.ScopeRead) && !slices.Contains(scopes, principal.ScopeWrite) {
		return nil, &AuthError{Code: "insufficient_scope", Reason: "scope_missing", Description: "The access token grants no Mocklet scope."}
	}

	userJWT, err := v.exchange(ctx, token, claims.ExpiresAt.Time)
	if err != nil {
		return nil, err
	}
	return &principal.Principal{
		Kind:          principal.KindOAuth,
		Key:           "user:" + claims.Subject,
		UserID:        claims.Subject,
		ClientID:      claims.ClientID,
		Scopes:        scopes,
		UpstreamToken: userJWT,
		ClientIP:      clientIP,
	}, nil
}

// exchange trades the access token for a user JWT, cached for ExchangeTTL
// (never beyond the access token's expiry).
func (v *OAuthVerifier) exchange(ctx context.Context, token string, accessExp time.Time) (string, error) {
	sum := sha256.Sum256([]byte(token))
	now := v.clock()
	v.exMu.Lock()
	if e, ok := v.exchanged[sum]; ok && now.Before(e.expires) {
		v.exMu.Unlock()
		return e.token, nil
	}
	v.exMu.Unlock()

	body, _ := json.Marshal(map[string]string{"access_token": token})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.ExchangeURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+v.InternalToken)
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: token exchange: %v", ErrUpstream, errors.Unwrap(err))
	}
	defer resp.Body.Close() //nolint:errcheck
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return "", invalidToken("grant_revoked", "The access token was revoked or the account is disabled. Sign in again.")
	default:
		return "", fmt.Errorf("%w: token exchange answered %d", ErrUpstream, resp.StatusCode)
	}
	var out struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return "", fmt.Errorf("%w: token exchange returned no token", ErrUpstream)
	}
	ttl := v.ExchangeTTL
	if out.ExpiresIn > 0 {
		if limit := time.Duration(out.ExpiresIn)*time.Second - time.Minute; limit < ttl {
			ttl = max(limit, 0)
		}
	}
	expires := now.Add(ttl)
	if accessExp.Before(expires) {
		expires = accessExp
	}
	v.exMu.Lock()
	if len(v.exchanged) >= maxCacheEntries {
		for k, e := range v.exchanged {
			if now.After(e.expires) {
				delete(v.exchanged, k)
			}
		}
		if len(v.exchanged) >= maxCacheEntries {
			clear(v.exchanged)
		}
	}
	v.exchanged[sum] = exchanged{token: out.Token, expires: expires}
	v.exMu.Unlock()
	return out.Token, nil
}

// key returns the signing key for kid, refetching the JWKS when the kid is
// unknown (key rotation), at most once per JWKSRefreshWait.
func (v *OAuthVerifier) key(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	v.keysMu.Lock()
	defer v.keysMu.Unlock()
	if k, ok := v.keys[kid]; ok && v.clock().Sub(v.keysFetched) < time.Hour {
		return k, nil
	}
	if !v.keysFetched.IsZero() && v.clock().Sub(v.keysFetched) < v.JWKSRefreshWait {
		if k, ok := v.keys[kid]; ok {
			return k, nil
		}
		return nil, fmt.Errorf("unknown key id %q", kid)
	}
	keys, err := v.fetchJWKS(ctx)
	if err != nil {
		if k, ok := v.keys[kid]; ok {
			return k, nil // keep serving with the cached key during an outage
		}
		return nil, err
	}
	v.keys, v.keysFetched = keys, v.clock()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("unknown key id %q", kid)
}

func (v *OAuthVerifier) fetchJWKS(ctx context.Context) (map[string]*ecdsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.JWKSURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	resp, err := v.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: jwks: %v", ErrUpstream, errors.Unwrap(err))
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: jwks answered %d", ErrUpstream, resp.StatusCode)
	}
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&set); err != nil {
		return nil, fmt.Errorf("%w: jwks: %v", ErrUpstream, err)
	}
	keys := map[string]*ecdsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "EC" || k.Crv != "P-256" || k.Kid == "" || (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != "ES256") {
			continue
		}
		x, errX := base64.RawURLEncoding.DecodeString(k.X)
		y, errY := base64.RawURLEncoding.DecodeString(k.Y)
		if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
			continue
		}
		// ParseUncompressedPublicKey rejects points that are not on the curve.
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			continue
		}
		keys[k.Kid] = pub
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: jwks has no usable ES256 key", ErrUpstream)
	}
	return keys, nil
}
