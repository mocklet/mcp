package remote

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"golang.org/x/sync/singleflight"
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

	keysMu sync.Mutex
	keys   map[string]*ecdsa.PublicKey
	// keysFetched is the last successful fetch, keysTried the last attempt.
	keysFetched time.Time
	keysTried   time.Time

	exMu      sync.Mutex
	exchanged map[[32]byte]exchanged

	// flight deduplicates JWKS fetches and token exchanges.
	flight singleflight.Group
}

// upstreamTimeout bounds JWKS fetches and token exchanges. They run detached
// from the request (singleflight shares them), so they get their own timeout.
const upstreamTimeout = 10 * time.Second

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
		// RFC 9068 §4: access tokens must be typed, so an ID token or another
		// JWT signed by the same key is never accepted.
		if typ, _ := t.Header["typ"].(string); !strings.EqualFold(typ, "at+jwt") && !strings.EqualFold(typ, "application/at+jwt") {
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

	// The token passed local validation; the exchange costs an upstream call.
	if err := passUpstreamGate(ctx); err != nil {
		return "", err
	}

	// Concurrent requests with the same token share one exchange.
	res, err, _ := v.flight.Do("exchange:"+hex.EncodeToString(sum[:]), func() (any, error) {
		// A flight that finished between the cache check above and this
		// call has already cached the result.
		v.exMu.Lock()
		e, ok := v.exchanged[sum]
		v.exMu.Unlock()
		if ok && v.clock().Before(e.expires) {
			return e.token, nil
		}
		return v.doExchange(ctx, token, sum, accessExp)
	})
	if err != nil {
		return "", err
	}
	return res.(string), nil
}

func (v *OAuthVerifier) doExchange(ctx context.Context, token string, sum [32]byte, accessExp time.Time) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamTimeout)
	defer cancel()
	now := v.clock()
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

// key returns the signing key for kid. Keys are refreshed hourly in the
// background (cached keys keep serving meanwhile) and refetched when a kid
// is unknown (key rotation). Fetches are shared and attempted at most once
// per JWKSRefreshWait, whatever their outcome.
func (v *OAuthVerifier) key(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	v.keysMu.Lock()
	k, ok := v.keys[kid]
	stale := v.clock().Sub(v.keysFetched) >= time.Hour
	v.keysMu.Unlock()

	if ok {
		if stale {
			go v.refreshJWKS(ctx) //nolint:errcheck // failures keep the cached keys
		}
		return k, nil
	}
	err := v.refreshJWKS(ctx)
	v.keysMu.Lock()
	k, ok = v.keys[kid]
	haveKeys := len(v.keys) > 0
	v.keysMu.Unlock()
	switch {
	case ok:
		return k, nil
	case err != nil && !errors.Is(err, errJWKSThrottled):
		// The kid may be a new key we cannot load yet: retryable (503).
		return nil, err
	case !haveKeys:
		return nil, fmt.Errorf("%w: jwks unavailable", ErrUpstream)
	}
	return nil, fmt.Errorf("unknown key id %q", kid)
}

var errJWKSThrottled = errors.New("jwks fetched recently")

// refreshJWKS fetches the key set once for all concurrent callers, without
// holding keysMu during the fetch. Attempts are spaced by JWKSRefreshWait,
// whatever their outcome.
func (v *OAuthVerifier) refreshJWKS(ctx context.Context) error {
	_, err, _ := v.flight.Do("jwks", func() (any, error) {
		v.keysMu.Lock()
		now := v.clock()
		if !v.keysTried.IsZero() && now.Sub(v.keysTried) < v.JWKSRefreshWait {
			v.keysMu.Unlock()
			return nil, errJWKSThrottled
		}
		v.keysTried = now
		v.keysMu.Unlock()
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamTimeout)
		defer cancel()
		keys, err := v.fetchJWKS(fetchCtx)
		if err != nil {
			return nil, err
		}
		v.keysMu.Lock()
		v.keys, v.keysFetched = keys, v.clock()
		v.keysMu.Unlock()
		return nil, nil
	})
	return err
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
