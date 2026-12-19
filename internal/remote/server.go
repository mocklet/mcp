package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/server"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"mocklet-mcp/internal/principal"
)

// Server is the HTTP front of the MCP server.
type Server struct {
	cfg       Config
	mcp       *server.StreamableHTTPServer
	auth      *Authenticator
	metrics   *Metrics
	limiter   Limiter
	ipLimiter Limiter
	authFail  Limiter
	logger    *slog.Logger
	mux       *http.ServeMux
	isWrite   func(string) bool
}

// Deps are the collaborators of a Server.
type Deps struct {
	MCP     *server.MCPServer
	Auth    *Authenticator
	Metrics *Metrics
	// Limiter limits authenticated callers by principal key.
	Limiter Limiter
	// IPLimiter limits requests without valid credentials by client IP.
	IPLimiter Limiter
	// AuthFailLimiter limits failed token verifications per client IP. A
	// token that is not in a positive cache is verified (an upstream call)
	// only while the caller's IP has failures left. Optional.
	AuthFailLimiter Limiter
	Logger          *slog.Logger
	// IsWriteTool reports tools that change data; OAuth callers without
	// mocklet:write get 403 insufficient_scope (step-up) for them.
	IsWriteTool func(name string) bool
}

// New builds the server and its routes.
func New(cfg Config, d Deps) *Server {
	s := &Server{
		cfg: cfg, auth: d.Auth, metrics: d.Metrics, limiter: d.Limiter, ipLimiter: d.IPLimiter, authFail: d.AuthFailLimiter,
		logger: d.Logger, mux: http.NewServeMux(), isWrite: d.IsWriteTool,
	}
	s.mcp = server.NewStreamableHTTPServer(d.MCP,
		server.WithStateLess(true),
		// Stateless: no standalone GET stream, which would stay open forever.
		server.WithDisableStreaming(true),
		server.WithEndpointPath(cfg.PublicURL.Path),
		server.WithMaxRequestBodyBytes(cfg.MaxBodyBytes),
		// Host validation is done by hostAndOrigin for every route.
		server.WithDisableLocalhostProtection(true),
		server.WithStreamableHTTPLogger(d.Logger),
		server.WithHTTPContextFunc(func(ctx context.Context, r *http.Request) context.Context {
			if p := principal.From(r.Context()); p != nil {
				return principal.With(ctx, p)
			}
			return ctx
		}),
	)

	mcpPath := cfg.PublicURL.Path
	s.mux.Handle(mcpPath, s.Protect(s.mcp, true))
	prm := http.HandlerFunc(s.serveResourceMetadata)
	s.mux.Handle("GET "+resourceMetadataPath(mcpPath), prm)
	s.mux.Handle("GET /.well-known/oauth-protected-resource", prm)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	s.mux.HandleFunc("GET /robots.txt", s.serveRobots)
	if cfg.MetricsListen == "" {
		s.mux.Handle("GET /metrics", s.internalOnly(s.metricsHandler()))
	}
	if cfg.DomainVerificationPath != "" {
		token := cfg.DomainVerificationToken
		s.mux.HandleFunc("GET "+cfg.DomainVerificationPath, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(token))
		})
	}
	return s
}

// Handle registers an extra route. When protected, the route requires a
// valid bearer token like /mcp.
func (s *Server) Handle(pattern string, h http.Handler, protected bool) {
	if protected {
		h = s.Protect(h, false)
	}
	s.mux.Handle(pattern, h)
}

// Handler returns the root handler with the common middleware.
func (s *Server) Handler() http.Handler {
	return s.common(s.mux)
}

func (s *Server) metricsHandler() http.Handler {
	return promhttp.HandlerFor(s.metrics.Registry, promhttp.HandlerOpts{})
}

// Run serves until ctx is cancelled, then shuts down gracefully.
func (s *Server) Run(ctx context.Context) error {
	// Requests derive from baseCtx, so in-flight tool calls are cancelled when
	// the shutdown grace period runs out.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	srv := &http.Server{
		Addr:              s.cfg.Listen,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      s.cfg.ToolTimeout + time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(s.logger.Handler(), slog.LevelWarn),
	}
	servers := []*http.Server{srv}
	if s.cfg.MetricsListen != "" {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", s.metricsHandler())
		servers = append(servers, &http.Server{Addr: s.cfg.MetricsListen, Handler: mux, ReadHeaderTimeout: 10 * time.Second})
	}

	errc := make(chan error, len(servers))
	for _, hs := range servers {
		s.logger.Info("listening", "addr", hs.Addr)
		go func(hs *http.Server) {
			if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}(hs)
	}
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	s.logger.Info("shutting down", "grace", DefaultShutdownGrace.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), DefaultShutdownGrace)
	defer cancel()
	var errs []error
	for _, hs := range servers {
		err := hs.Shutdown(shutdownCtx)
		if errors.Is(err, context.DeadlineExceeded) {
			// Grace period over: cancel what is still running and close.
			s.logger.Warn("shutdown grace period over, closing remaining connections")
			cancelBase()
			err = hs.Close()
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// common wraps every route: client IP, access log, host and origin checks,
// CORS and the robots header.
func (s *Server) common(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ip := s.clientIP(r)
		rw := newResponseWriter(w)
		r = r.WithContext(withClientIP(r.Context(), ip))

		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic", "panic", fmt.Sprint(rec), "path", r.URL.Path)
				if !rw.wroteHeader {
					http.Error(rw, "internal error", http.StatusInternalServerError)
				}
			}
			s.logger.Info("request",
				"method", r.Method,
				"path", r.URL.Path, // never the query: it may hold signatures
				"status", rw.status,
				"bytes", rw.bytes,
				"duration_ms", time.Since(start).Milliseconds(),
				"client_ip", ip,
				"principal", principalLabel(rw.principal),
				"mcp_method", r.Header.Get("Mcp-Method"),
				"user_agent", truncateString(r.UserAgent(), 120),
			)
		}()

		if !s.cfg.Public {
			rw.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
			next.ServeHTTP(rw, r)
			return
		}
		if !s.hostAllowed(r.Host) {
			writeJSONError(rw, http.StatusForbidden, "forbidden_host", "Host not allowed.")
			return
		}
		origin := r.Header.Get("Origin")
		if origin != "" {
			localDev := isLoopbackHost(r.Host) && isLoopbackOrigin(origin)
			if !localDev && !s.originAllowed(origin) {
				writeJSONError(rw, http.StatusForbidden, "forbidden_origin", "Origin not allowed.")
				return
			}
			h := rw.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id, Mcp-Protocol-Version, Retry-After")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Session-Id, Mcp-Protocol-Version, Mcp-Method, Mcp-Name, Last-Event-ID")
				h.Set("Access-Control-Max-Age", "600")
				rw.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(rw, r)
	})
}

// Protect requires a valid bearer token and applies the per-caller limits.
// keepAlive enables SSE keep-alive comments on streamed responses.
func (s *Server) Protect(next http.Handler, keepAlive bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw, _ := w.(*responseWriter)
		ip := clientIPFrom(r.Context())
		if hasQueryToken(r) {
			s.metrics.AuthFailures.WithLabelValues("token_in_query").Inc()
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "Send the access token in the Authorization header, not in the URL.")
			return
		}
		// Callers without valid credentials are limited by client IP. Valid
		// callers are limited by principal only: many users share the egress
		// IPs of hosted clients (claude.ai, ChatGPT).
		ipLimited := func() bool {
			if ok, wait := s.ipLimiter.Allow(r.Context(), "ip:"+ip); !ok {
				s.tooManyRequests(w, wait)
				return true
			}
			return false
		}
		token, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok && r.Header.Get("Authorization") == "" && s.cfg.DevAnonymousToken != "" {
			token, ok = s.cfg.DevAnonymousToken, true
		}
		if !ok {
			// keepAlive is set only for the MCP endpoint, the one route
			// where discovery applies.
			if ipLimited() {
				return
			}
			if keepAlive && s.cfg.AnonymousDiscovery && r.Header.Get("Authorization") == "" &&
				r.Method == http.MethodPost && anonymousRequest(s.peekMethod(r, anonymousBodyLimit)) {
				s.metrics.AnonymousRequests.Inc()
				next.ServeHTTP(w, r)
				return
			}
			s.metrics.AuthFailures.WithLabelValues("missing").Inc()
			s.unauthorized(w, nil)
			return
		}
		// Verifications that cost an upstream call (a service token that is
		// not cached, an OAuth token exchange after local JWT validation) are
		// refused while this IP is out of failures, and charged when they
		// fail, 503 included. Local rejections and cached tokens never touch
		// the bucket, so clients sharing an egress IP are not locked out by
		// made-up JWTs. Peek-then-charge lets a burst of concurrent failures
		// overshoot by the number of in-flight requests; that is accepted.
		gate := &upstreamGate{}
		if s.authFail != nil {
			gate.check = func() (bool, time.Duration) { return s.authFail.Peek(r.Context(), "authfail:"+ip) }
		}
		p, err := s.auth.Authenticate(withUpstreamGate(r.Context(), gate), token, ip)
		var limited *RateLimitedError
		if errors.As(err, &limited) {
			s.metrics.AuthFailures.WithLabelValues("too_many_failures").Inc()
			s.tooManyRequests(w, limited.Wait)
			return
		}
		if err != nil && gate.used && s.authFail != nil {
			_, _ = s.authFail.Allow(r.Context(), "authfail:"+ip)
		}
		if err != nil {
			var authErr *AuthError
			if errors.As(err, &authErr) {
				s.metrics.AuthFailures.WithLabelValues(authErr.Reason).Inc()
				if ipLimited() {
					return
				}
				s.unauthorized(w, authErr)
				return
			}
			s.logger.Warn("token verification failed", "error", err)
			w.Header().Set("Retry-After", "5")
			writeJSONError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Could not verify the access token. Try again shortly.")
			return
		}
		p.ClientIP = ip
		if rw != nil {
			rw.principal = p
		}
		if ok, wait := s.limiter.Allow(r.Context(), p.Key); !ok {
			s.tooManyRequests(w, wait)
			return
		}
		if keepAlive && r.Method == http.MethodPost {
			msg := s.peekMethod(r, s.cfg.MaxBodyBytes)
			if msg.TooLarge {
				writeRPCError(w, http.StatusRequestEntityTooLarge, -32600, "The request body is too large.")
				return
			}
			if !msg.Parsed {
				// Fail closed: the checks below need the method. mcp-go
				// would reject such a body too.
				writeRPCError(w, http.StatusBadRequest, -32600, "Send one JSON-RPC request object.")
				return
			}
			// The server is stateless, so mcp-go keys in-flight requests by
			// the JSON-RPC id alone, shared by every caller on the replica.
			// A forwarded cancel could stop another user's call; a client
			// cancels its own call by closing the HTTP request instead.
			if msg.Method == "notifications/cancelled" {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			if msg.Method == "tools/call" && !p.CanWrite() && s.isWrite != nil && s.isWrite(msg.Tool) {
				s.metrics.AuthFailures.WithLabelValues("insufficient_scope").Inc()
				s.unauthorized(w, &AuthError{Code: "insufficient_scope", Reason: "insufficient_scope",
					Description: "This tool changes data and needs the mocklet:write scope."})
				return
			}
		}
		if keepAlive && rw != nil {
			s.metrics.Inflight.Inc()
			defer s.metrics.Inflight.Dec()
			rw.enableKeepAlive(s.cfg.KeepAlive)
			defer rw.stopKeepAlive()
		}
		next.ServeHTTP(w, r.WithContext(principal.With(r.Context(), p)))
	})
}

// unauthorized answers 401 (403 for insufficient_scope) with the RFC 9728
// challenge the MCP authorization spec requires.
func (s *Server) unauthorized(w http.ResponseWriter, authErr *AuthError) {
	w.Header().Set("WWW-Authenticate", s.challenge(authErr))
	if authErr == nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid_token", "Authorization required. Sign in with OAuth or send a Mocklet service token as a Bearer token.")
		return
	}
	status := http.StatusUnauthorized
	if authErr.Code == "insufficient_scope" {
		status = http.StatusForbidden
	}
	writeJSONError(w, status, authErr.Code, authErr.Description)
}

// anonymousBodyLimit bounds the body read for a request without a token:
// discovery requests are small.
const anonymousBodyLimit = 64 << 10

// anonymousRequest reports whether a JSON-RPC request may run without a token
// when AnonymousDiscovery is on. Batches and unparsable bodies never match.
// Of the notifications only notifications/initialized is allowed: others,
// such as notifications/cancelled, act on in-flight requests.
func anonymousRequest(msg rpcRequest) bool {
	if !msg.Parsed {
		return false
	}
	switch msg.Method {
	case "server/discover", "initialize", "notifications/initialized", "ping", "tools/list", "prompts/list":
		return true
	}
	return false
}

// rpcRequest is what Protect needs to know about a JSON-RPC request.
type rpcRequest struct {
	Method string
	Tool   string // params.name of a tools/call
	// Parsed is false when the body is over the limit or is not a single
	// JSON-RPC object whose method (and, for tools/call, params.name) is a
	// string under its canonical key. Callers must fail closed on it.
	Parsed bool
	// TooLarge is set when the body is over the limit.
	TooLarge bool
}

// peekMethod decodes the JSON-RPC request, reading the body and putting it
// back for the MCP handler. Only the keys Protect relies on are decoded, each
// on its own, so an odd value elsewhere cannot hide the method.
func (s *Server) peekMethod(r *http.Request, limit int64) rpcRequest {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
	if err != nil {
		return rpcRequest{}
	}
	if int64(len(body)) > limit {
		return rpcRequest{TooLarge: true}
	}
	top, ok := objectKeys(body, "method", "params")
	if !ok {
		return rpcRequest{}
	}
	var msg rpcRequest
	if raw, has := top["method"]; has && json.Unmarshal(raw, &msg.Method) != nil {
		return rpcRequest{}
	}
	if msg.Method == "tools/call" {
		params, ok := objectKeys(top["params"], "name")
		if !ok || json.Unmarshal(params["name"], &msg.Tool) != nil {
			return rpcRequest{}
		}
	}
	msg.Parsed = true
	return msg
}

// objectKeys decodes a JSON object's members. It fails when the value is not
// an object or when a key matches one of names case-insensitively without
// being spelled exactly so: encoding/json matches struct fields
// case-insensitively, so {"Method": …} could otherwise be read differently
// here and in mcp-go.
func objectKeys(obj json.RawMessage, names ...string) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(obj, &m) != nil || m == nil {
		return nil, false
	}
	for k := range m {
		for _, n := range names {
			if k != n && strings.EqualFold(k, n) {
				return nil, false
			}
		}
	}
	return m, true
}

func (s *Server) challenge(authErr *AuthError) string {
	parts := []string{fmt.Sprintf(`resource_metadata=%q`, s.cfg.ResourceMetadataURL())}
	scope := principal.ScopeRead + " " + principal.ScopeWrite
	if authErr != nil {
		parts = append(parts, fmt.Sprintf(`error=%q`, authErr.Code))
		// Step-up asks for mocklet:write; a token without any Mocklet scope
		// needs both.
		if authErr.Code == "insufficient_scope" && authErr.Reason != "scope_missing" {
			scope = principal.ScopeWrite
		}
		parts = append(parts, fmt.Sprintf(`error_description=%q`, strings.ReplaceAll(authErr.Description, `"`, `'`)))
	}
	parts = append(parts, fmt.Sprintf(`scope=%q`, scope))
	return "Bearer " + strings.Join(parts, ", ")
}

func (s *Server) tooManyRequests(w http.ResponseWriter, wait time.Duration) {
	s.metrics.RateLimited.Inc()
	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
	writeJSONError(w, http.StatusTooManyRequests, "rate_limited", "Too many requests. Retry after the time in Retry-After.")
}

// resourceMetadata is the RFC 9728 document for the MCP endpoint.
type resourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers,omitempty"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
	ResourceName           string   `json:"resource_name"`
	ResourceDocumentation  string   `json:"resource_documentation,omitempty"`
}

func (s *Server) serveResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	doc := resourceMetadata{
		Resource:               s.cfg.PublicURL.String(),
		ScopesSupported:        []string{principal.ScopeRead, principal.ScopeWrite, "offline_access"},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Mocklet",
		ResourceDocumentation:  s.cfg.DocumentationURL,
	}
	if s.cfg.OAuthIssuer != "" {
		doc.AuthorizationServers = []string{s.cfg.OAuthIssuer}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(doc)
}

func (s *Server) serveRobots(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if s.cfg.Public {
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /mcp\nDisallow: /uploads/\nDisallow: /downloads/\n"))
		return
	}
	_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n"))
}

func (s *Server) hostAllowed(host string) bool {
	if len(s.cfg.AllowedHosts) == 0 {
		return true
	}
	if isLoopbackHost(host) {
		return true
	}
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	for _, allowed := range s.cfg.AllowedHosts {
		if strings.EqualFold(allowed, h) || strings.EqualFold(allowed, host) {
			return true
		}
	}
	return false
}

// isLoopbackHost reports a Host header naming this machine; local
// development servers accept browser tools served from localhost.
func isLoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && isLoopbackHost(u.Host)
}

func (s *Server) originAllowed(origin string) bool {
	origin = strings.TrimRight(origin, "/")
	if strings.EqualFold(origin, s.cfg.origin()) {
		return true
	}
	for _, allowed := range s.cfg.AllowedOrigins {
		if allowed == "*" || strings.EqualFold(strings.TrimRight(allowed, "/"), origin) {
			return true
		}
	}
	return false
}

// clientIP returns the end-client address: X-Real-IP when the peer is a
// trusted proxy, the peer address otherwise.
func (s *Server) clientIP(r *http.Request) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil {
		return peer
	}
	addr = addr.Unmap()
	for _, prefix := range s.cfg.TrustedProxies {
		if prefix.Contains(addr) {
			if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
				if realAddr, err := netip.ParseAddr(real); err == nil {
					return realAddr.Unmap().String()
				}
			}
			break
		}
	}
	return addr.String()
}

type clientIPKey struct{}

func withClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}

func clientIPFrom(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPKey{}).(string)
	return ip
}

// hasQueryToken reports a credential in the URL, which RFC 6750 §2.3
// discourages and the MCP spec forbids.
func hasQueryToken(r *http.Request) bool {
	q := r.URL.Query()
	for _, name := range []string{"access_token", "token", "authorization", "api_key"} {
		if q.Has(name) {
			return true
		}
	}
	return false
}

// internalOnly serves a handler only to direct peers on loopback or private
// addresses. Requests through a trusted proxy (the public gateway) or with
// forwarding headers are refused.
func (s *Server) internalOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.internalPeer(r) {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) internalPeer(r *http.Request) bool {
	if r.Header.Get("X-Real-IP") != "" || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsLoopback() && !addr.IsPrivate() {
		return false
	}
	for _, prefix := range s.cfg.TrustedProxies {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// writeRPCError answers with a JSON-RPC error without an id, as mcp-go does
// for bodies it cannot read.
func writeRPCError(w http.ResponseWriter, status, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0", "id": nil,
		"error": map[string]any{"code": code, "message": message},
	})
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": message})
}

func principalLabel(p *principal.Principal) string {
	if p == nil {
		return ""
	}
	return p.Key
}

func truncateString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
