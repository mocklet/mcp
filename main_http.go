package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"mocklet-mcp/internal/remote"
	"mocklet-mcp/internal/uploads"
)

// runHTTP serves the streamable HTTP transport. Each request carries its
// own credentials; MOCKLET_SERVICE_TOKEN is ignored.
func runHTTP(listen string) error {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	// --listen overrides MCP_LISTEN before the defaults derived from it
	// (public URL, allowed hosts) are computed.
	getenv := func(name string) string {
		if name == "MCP_LISTEN" && listen != "" {
			return listen
		}
		return os.Getenv(name)
	}
	cfg, err := remote.LoadConfig(getenv)
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	staticToken = ""
	remoteMode = true
	hideTransportErrors = true
	maxHARBytes = cfg.MaxHARBytes

	metrics := remote.NewMetrics()
	httpClient := &http.Client{
		Timeout:   cfg.ToolTimeout,
		Transport: remote.InstrumentTransport(http.DefaultTransport, metrics),
	}
	c, err := newAPIClient(cfg.APIURL, httpClient)
	if err != nil {
		return fmt.Errorf("API client: %w", err)
	}
	apiClient = c

	var rdb redis.UniversalClient
	if cfg.RedisAddr != "" {
		rdb = redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword, DialTimeout: 2 * time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second})
		defer rdb.Close() //nolint:errcheck
	}

	harUploads, err = newUploadService(cfg, rdb, metrics, logger)
	if err != nil {
		return err
	}

	mcp := newMCPServer(remote.MCPServerOptions(cfg, metrics)...)
	serviceTokens := remote.NewServiceTokenVerifier(cfg.APIURL, &http.Client{Timeout: 10 * time.Second})
	serviceTokens.Host = apiHost()
	auth := &remote.Authenticator{ServiceTokens: serviceTokens}
	if cfg.OAuthIssuer != "" {
		auth.OAuth = remote.NewOAuthVerifier(cfg.OAuthIssuer, cfg.PublicURL.String(), cfg.OAuthJWKSURL,
			cfg.AuthInternalURL, cfg.InternalToken, &http.Client{Timeout: 5 * time.Second})
	}
	srv := remote.New(cfg, remote.Deps{
		MCP:       mcp,
		Auth:      auth,
		Metrics:   metrics,
		Limiter:   remote.NewLimiter(rdb, "principal", float64(cfg.RateLimitRPS), 2*cfg.RateLimitRPS, logger, remote.WithErrorCounter(metrics.LimiterErrors)),
		IPLimiter: remote.NewLimiter(rdb, "ip", float64(5*cfg.RateLimitRPS), 10*cfg.RateLimitRPS, logger, remote.WithErrorCounter(metrics.LimiterErrors)),
		// Failed verifications per IP: hosted clients share egress IPs, so
		// this is generous; it only stops floods of made-up tokens.
		AuthFailLimiter: remote.NewLimiter(rdb, "authfail", float64(cfg.RateLimitRPS), 2*cfg.RateLimitRPS, logger, remote.WithErrorCounter(metrics.LimiterErrors)),
		Logger:          logger,
		IsWriteTool: func(name string) bool {
			t := mcp.GetTool(name)
			return t != nil && (t.Tool.Annotations.ReadOnlyHint == nil || !*t.Tool.Annotations.ReadOnlyHint)
		},
	})

	if cfg.DevAnonymousToken != "" {
		logger.Warn("MCP_DEV_ANONYMOUS_SERVICE_TOKEN is set: requests without credentials act as that token. Never use this in production.")
	}

	srv.Handle("PUT /uploads/{id}", http.HandlerFunc(harUploads.HandlePut), false)
	srv.Handle("GET /downloads/{id}", http.HandlerFunc(harUploads.HandleGet), false)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go harUploads.RunSweeper(ctx, cfg.UploadTTL, uploads.DefaultSweepInterval)
	logger.Info("starting Mocklet MCP server", "version", version, "transport", "http",
		"resource", cfg.PublicURL.String(), "api", cfg.APIURL, "public", cfg.Public, "redis", cfg.RedisAddr != "",
		"oauth_issuer", cfg.OAuthIssuer, "upload_storage", cfg.UploadStorage)
	return srv.Run(ctx)
}

// newUploadService builds the HAR upload storage selected by
// MCP_UPLOAD_STORAGE.
func newUploadService(cfg remote.Config, rdb redis.UniversalClient, metrics *remote.Metrics, logger *slog.Logger) (*uploads.Service, error) {
	if cfg.UploadTTL < uploads.DefaultLinkTTL {
		// The sweeper must not delete "used" markers while their links still work.
		return nil, fmt.Errorf("MCP_UPLOAD_TTL must be at least the upload link lifetime (%s)", uploads.DefaultLinkTTL)
	}
	var store uploads.Store
	switch cfg.UploadStorage {
	case "s3":
		s3, err := uploads.NewS3Store(uploads.S3Config{
			Endpoint: cfg.S3.Endpoint, Bucket: cfg.S3.Bucket, Region: cfg.S3.Region,
			AccessKeyID: cfg.S3.AccessKeyID, SecretAccessKey: cfg.S3.SecretAccessKey, Prefix: cfg.UploadPrefix,
		})
		if err != nil {
			return nil, err
		}
		store = s3
	case "filesystem":
		fsStore, err := uploads.NewFileStore(cfg.UploadDir)
		if err != nil {
			return nil, err
		}
		store = fsStore
	case "memory":
		logger.Warn("MCP_UPLOAD_STORAGE=memory: uploads live in this process only; use s3 or filesystem in production")
		store = uploads.NewMemoryStore()
	default:
		return nil, fmt.Errorf("MCP_UPLOAD_STORAGE must be s3, filesystem or memory, not %q", cfg.UploadStorage)
	}

	key := cfg.UploadHMACKey
	switch {
	case len(key) == 0:
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		logger.Warn("MCP_UPLOAD_HMAC_KEY is not set: using a random key, so upload links work only on this replica and until restart")
	case len(key) < 32:
		return nil, fmt.Errorf("MCP_UPLOAD_HMAC_KEY must be at least 32 bytes")
	}

	limiter := remote.NewLimiter(rdb, "upload", 10.0/60, 10, logger)
	var markers uploads.Markers
	if rdb != nil {
		// Atomic SET NX shared by every replica; bytes stay in the store.
		markers = uploads.RedisMarkers{RDB: rdb, Prefix: "mcp:upl:"}
	}
	return &uploads.Service{
		Store:    store,
		Markers:  markers,
		Key:      key,
		BaseURL:  strings.TrimSuffix(cfg.PublicURL.Scheme+"://"+cfg.PublicURL.Host, "/"),
		MaxBytes: cfg.MaxHARBytes,
		LinkTTL:  uploads.DefaultLinkTTL,
		// A claim outlives the longest tool call; a dead call's claim is taken over.
		ClaimTTL: cfg.ToolTimeout + time.Minute,
		UsedTTL:  cfg.UploadTTL,
		Allow:    limiter.Allow,
		Observe: func(source, result string, n int) {
			metrics.Uploads.WithLabelValues(source, result).Inc()
			if n > 0 && result == "ok" {
				metrics.UploadBytes.WithLabelValues(source).Add(float64(n))
			}
		},
		Logger: logger,
	}, nil
}
