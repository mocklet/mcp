// Package remote serves the Mocklet MCP server over streamable HTTP: the
// /mcp endpoint, OAuth protected resource metadata, health and metrics, with
// per-request authentication, rate limits and request hygiene.
package remote

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Defaults from the remote MCP plan (§0.1, §5.3).
const (
	DefaultListen        = ":8087"
	DefaultMaxBodyBytes  = 8 << 20
	DefaultMaxHARBytes   = 5 << 20
	DefaultRateLimitRPS  = 20
	DefaultToolTimeout   = 55 * time.Second
	DefaultKeepAlive     = 25 * time.Second
	DefaultShutdownGrace = 55 * time.Second
	defaultResourcePath  = "/mcp"
)

// DefaultAllowedOrigins are the browser origins allowed to call /mcp.
var DefaultAllowedOrigins = []string{"https://claude.ai", "https://claude.com", "https://chatgpt.com"}

// Config is the HTTP-mode configuration, read from the environment.
type Config struct {
	// APIURL is the Mocklet management API base URL.
	APIURL string
	// Listen is the address of the public listener.
	Listen string
	// MetricsListen, when set, serves /metrics on a separate listener only.
	MetricsListen string
	// PublicURL is the MCP endpoint URL clients use; it is the OAuth
	// resource identifier.
	PublicURL *url.URL
	// OAuthIssuer is the authorization server issuer, announced in the
	// protected resource metadata. Empty disables OAuth.
	OAuthIssuer string
	// OAuthJWKSURL overrides {issuer}/.well-known/jwks.json.
	OAuthJWKSURL string
	// AuthInternalURL is the auth role's internal listener (token exchange).
	AuthInternalURL string
	// InternalToken authenticates MCP to the auth internal listener.
	InternalToken string
	// DocumentationURL is announced as resource_documentation.
	DocumentationURL string

	MaxBodyBytes int64
	MaxHARBytes  int64
	RateLimitRPS int
	ToolTimeout  time.Duration
	KeepAlive    time.Duration

	AllowedOrigins []string
	AllowedHosts   []string
	TrustedProxies []netip.Prefix

	// Public reports whether the server is announced. When false, responses
	// carry X-Robots-Tag: noindex and robots.txt disallows everything.
	Public bool

	DomainVerificationPath  string
	DomainVerificationToken string

	// AnonymousDiscovery lets requests without an Authorization header run
	// the discovery methods (server/discover, initialize, ping, tools/list,
	// prompts/list and notifications), so directories and clients can list
	// the tools before sign-in. Every other method still answers 401 with the
	// RFC 9728 challenge. A request with a bad token is always refused.
	AnonymousDiscovery bool

	// DevAnonymousToken, for local testing and the CI conformance job only,
	// is used as the bearer token of requests that carry none. It is refused
	// together with MCP_PUBLIC=true.
	DevAnonymousToken string

	RedisAddr     string
	RedisPassword string

	// Upload storage (used by the HAR upload endpoints).
	UploadStorage string
	UploadDir     string
	UploadPrefix  string
	UploadTTL     time.Duration
	UploadHMACKey []byte
	S3            S3Config
}

// S3Config uses the same variable names as the Mocklet server.
type S3Config struct {
	Endpoint, Bucket, Region, AccessKeyID, SecretAccessKey string
}

// LoadConfig reads the configuration with getenv.
func LoadConfig(getenv func(string) string) (Config, error) {
	var errs []error
	env := func(name, def string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return def
	}
	intEnv := func(name string, def int64) int64 {
		raw := env(name, "")
		if raw == "" {
			return def
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Errorf("%s must be a positive integer", name))
			return def
		}
		return n
	}
	durEnv := func(name string, def time.Duration) time.Duration {
		raw := env(name, "")
		if raw == "" {
			return def
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be a positive duration such as 55s", name))
			return def
		}
		return d
	}
	boolEnv := func(name string, def bool) bool {
		raw := env(name, "")
		if raw == "" {
			return def
		}
		b, err := strconv.ParseBool(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s must be true or false", name))
			return def
		}
		return b
	}

	cfg := Config{
		APIURL:                  strings.TrimRight(env("MOCKLET_API_URL", "https://mocklet.io"), "/"),
		Listen:                  env("MCP_LISTEN", DefaultListen),
		MetricsListen:           env("MCP_METRICS_LISTEN", ""),
		OAuthIssuer:             strings.TrimRight(env("OAUTH_ISSUER", ""), "/"),
		OAuthJWKSURL:            env("OAUTH_JWKS_URL", ""),
		AuthInternalURL:         strings.TrimRight(env("MOCKLET_AUTH_INTERNAL_URL", ""), "/"),
		InternalToken:           env("MOCKLET_MCP_INTERNAL_TOKEN", ""),
		DocumentationURL:        env("MCP_DOCUMENTATION_URL", "https://docs.mocklet.io/integrations/mcp"),
		MaxBodyBytes:            intEnv("MCP_MAX_BODY_BYTES", DefaultMaxBodyBytes),
		MaxHARBytes:             intEnv("MCP_MAX_HAR_BYTES", DefaultMaxHARBytes),
		RateLimitRPS:            int(intEnv("MCP_RATE_LIMIT_RPS", DefaultRateLimitRPS)),
		ToolTimeout:             durEnv("MCP_TOOL_TIMEOUT", DefaultToolTimeout),
		KeepAlive:               durEnv("MCP_SSE_KEEPALIVE", DefaultKeepAlive),
		AllowedOrigins:          splitList(env("MCP_ALLOWED_ORIGINS", strings.Join(DefaultAllowedOrigins, ","))),
		Public:                  boolEnv("MCP_PUBLIC", false),
		AnonymousDiscovery:      boolEnv("MCP_ANONYMOUS_DISCOVERY", false),
		DomainVerificationPath:  env("MCP_DOMAIN_VERIFICATION_PATH", ""),
		DomainVerificationToken: env("MCP_DOMAIN_VERIFICATION_TOKEN", ""),
		DevAnonymousToken:       env("MCP_DEV_ANONYMOUS_SERVICE_TOKEN", ""),
		RedisAddr:               env("REDIS_ADDR", ""),
		RedisPassword:           env("REDIS_PASSWORD", ""),
		UploadStorage:           env("MCP_UPLOAD_STORAGE", "memory"),
		UploadDir:               env("MCP_UPLOAD_DIR", "/data/uploads"),
		UploadPrefix:            env("MCP_UPLOAD_PREFIX", "mcp-uploads/"),
		UploadTTL:               durEnv("MCP_UPLOAD_TTL", 24*time.Hour),
		UploadHMACKey:           []byte(env("MCP_UPLOAD_HMAC_KEY", "")),
		S3: S3Config{
			Endpoint:        env("S3_ENDPOINT", ""),
			Bucket:          env("S3_BUCKET", ""),
			Region:          env("S3_REGION", ""),
			AccessKeyID:     env("S3_ACCESS_KEY_ID", ""),
			SecretAccessKey: env("S3_SECRET_ACCESS_KEY", ""),
		},
	}

	publicURL := env("MCP_PUBLIC_URL", "")
	if publicURL == "" {
		host := cfg.Listen
		if strings.HasPrefix(host, ":") {
			host = "localhost" + host
		}
		publicURL = "http://" + host + defaultResourcePath
	}
	u, err := url.Parse(publicURL)
	switch {
	case err != nil || u.Scheme == "" || u.Host == "":
		errs = append(errs, fmt.Errorf("MCP_PUBLIC_URL must be an absolute URL such as https://mcp.mocklet.io/mcp"))
	case u.RawQuery != "" || u.Fragment != "":
		errs = append(errs, fmt.Errorf("MCP_PUBLIC_URL must not have a query or fragment"))
	default:
		if u.Path == "" || u.Path == "/" {
			u.Path = defaultResourcePath
		}
		cfg.PublicURL = u
	}

	hosts := env("MCP_ALLOWED_HOSTS", "")
	if hosts != "" {
		cfg.AllowedHosts = splitList(hosts)
	} else if cfg.PublicURL != nil {
		cfg.AllowedHosts = []string{cfg.PublicURL.Hostname()}
	}
	for _, raw := range splitList(env("MCP_TRUSTED_PROXIES", "")) {
		prefix, err := parsePrefix(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("MCP_TRUSTED_PROXIES: %w", err))
			continue
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, prefix)
	}
	if (cfg.DomainVerificationPath == "") != (cfg.DomainVerificationToken == "") {
		errs = append(errs, errors.New("set both MCP_DOMAIN_VERIFICATION_PATH and MCP_DOMAIN_VERIFICATION_TOKEN, or neither"))
	}
	if cfg.DomainVerificationPath != "" && !strings.HasPrefix(cfg.DomainVerificationPath, "/") {
		cfg.DomainVerificationPath = "/" + cfg.DomainVerificationPath
	}
	if cfg.OAuthIssuer != "" {
		if !strings.HasPrefix(cfg.OAuthIssuer, "https://") && !strings.HasPrefix(cfg.OAuthIssuer, "http://localhost") && !strings.HasPrefix(cfg.OAuthIssuer, "http://127.0.0.1") {
			errs = append(errs, errors.New("OAUTH_ISSUER must be an https URL"))
		}
		if cfg.AuthInternalURL == "" || cfg.InternalToken == "" {
			errs = append(errs, errors.New("OAUTH_ISSUER needs MOCKLET_AUTH_INTERNAL_URL and MOCKLET_MCP_INTERNAL_TOKEN for the token exchange"))
		}
	}
	if cfg.DevAnonymousToken != "" && cfg.Public {
		errs = append(errs, errors.New("MCP_DEV_ANONYMOUS_SERVICE_TOKEN must not be set with MCP_PUBLIC=true"))
	}
	if cfg.Public && len(cfg.TrustedProxies) == 0 {
		// Behind the gateway every request would share the gateway's address,
		// so per-IP limits would throttle everyone at once.
		errs = append(errs, errors.New("MCP_PUBLIC=true requires MCP_TRUSTED_PROXIES (the gateway addresses)"))
	}
	if cfg.MaxHARBytes > cfg.MaxBodyBytes {
		cfg.MaxBodyBytes = cfg.MaxHARBytes + cfg.MaxHARBytes/2
	}
	return cfg, errors.Join(errs...)
}

// ResourceMetadataURL is the URL of the protected resource metadata for
// the MCP endpoint (RFC 9728 §3.1).
func (c Config) ResourceMetadataURL() string {
	return c.origin() + resourceMetadataPath(c.PublicURL.Path)
}

// origin returns scheme://host of the public URL.
func (c Config) origin() string {
	return c.PublicURL.Scheme + "://" + c.PublicURL.Host
}

func resourceMetadataPath(resourcePath string) string {
	p := strings.TrimRight(resourcePath, "/")
	return "/.well-known/oauth-protected-resource" + p
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func parsePrefix(raw string) (netip.Prefix, error) {
	if strings.Contains(raw, "/") {
		return netip.ParsePrefix(raw)
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not an IP or CIDR", raw)
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}
