package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"mocklet-mcp/internal/remote"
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

	mcp := newMCPServer(remote.MCPServerOptions(cfg, metrics)...)
	serviceTokens := remote.NewServiceTokenVerifier(cfg.APIURL, &http.Client{Timeout: 10 * time.Second})
	serviceTokens.Host = apiHost()
	auth := &remote.Authenticator{ServiceTokens: serviceTokens}
	srv := remote.New(cfg, remote.Deps{
		MCP:       mcp,
		Auth:      auth,
		Metrics:   metrics,
		Limiter:   remote.NewLimiter(rdb, "principal", float64(cfg.RateLimitRPS), 2*cfg.RateLimitRPS, logger, remote.WithErrorCounter(metrics.LimiterErrors)),
		IPLimiter: remote.NewLimiter(rdb, "ip", float64(5*cfg.RateLimitRPS), 10*cfg.RateLimitRPS, logger, remote.WithErrorCounter(metrics.LimiterErrors)),
		Logger:    logger,
	})

	if cfg.DevAnonymousToken != "" {
		logger.Warn("MCP_DEV_ANONYMOUS_SERVICE_TOKEN is set: requests without credentials act as that token. Never use this in production.")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger.Info("starting Mocklet MCP server", "version", version, "transport", "http",
		"resource", cfg.PublicURL.String(), "api", cfg.APIURL, "public", cfg.Public, "redis", cfg.RedisAddr != "",
		"oauth_issuer", cfg.OAuthIssuer)
	return srv.Run(ctx)
}
