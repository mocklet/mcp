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

	cfg, err := remote.LoadConfig(os.Getenv)
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	if listen != "" {
		cfg.Listen = listen
	}
	staticToken = ""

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
	auth := &remote.Authenticator{ServiceTokens: remote.NewServiceTokenVerifier(cfg.APIURL, &http.Client{Timeout: 10 * time.Second})}
	srv := remote.New(cfg, remote.Deps{
		MCP:       mcp,
		Auth:      auth,
		Metrics:   metrics,
		Limiter:   remote.NewLimiter(rdb, "principal", float64(cfg.RateLimitRPS), 2*cfg.RateLimitRPS, logger),
		IPLimiter: remote.NewLimiter(rdb, "ip", float64(5*cfg.RateLimitRPS), 10*cfg.RateLimitRPS, logger),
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
