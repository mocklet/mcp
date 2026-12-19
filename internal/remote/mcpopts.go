package remote

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"mocklet-mcp/internal/principal"
)

// MCPServerOptions returns the MCP server options of HTTP mode: a tool
// timeout and the request metrics.
func MCPServerOptions(cfg Config, m *Metrics) []server.ServerOption {
	hooks := &server.Hooks{}
	hooks.AddOnSuccess(func(ctx context.Context, _ any, method mcp.MCPMethod, message any, result any) {
		tool := ""
		outcome := "ok"
		if req, ok := message.(*mcp.CallToolRequest); ok {
			tool = req.Params.Name
			if res, ok := result.(*mcp.CallToolResult); ok && res.IsError {
				outcome = "tool_error"
			}
		}
		m.Requests.WithLabelValues(string(method), tool, outcome).Inc()
		// Anonymous discovery requests do not count: made-up client names
		// would fill the bounded label set.
		if principal.From(ctx) != nil {
			m.Clients.WithLabelValues(m.ClientName(clientName(ctx, message))).Inc()
		}
	})
	hooks.AddOnError(func(ctx context.Context, _ any, method mcp.MCPMethod, message any, _ error) {
		tool := ""
		if req, ok := message.(*mcp.CallToolRequest); ok {
			tool = req.Params.Name
		}
		m.Requests.WithLabelValues(string(method), tool, "error").Inc()
	})

	timeout := cfg.ToolTimeout
	toolMiddleware := func(next server.ToolHandlerFunc) server.ToolHandlerFunc {
		return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			start := time.Now()
			res, err := next(ctx, req)
			m.ToolDuration.WithLabelValues(req.Params.Name).Observe(time.Since(start).Seconds())
			if err == nil && res == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return mcp.NewToolResultError("The tool did not finish in time."), nil
			}
			return res, err
		}
	}
	return []server.ServerOption{
		server.WithHooks(hooks),
		server.WithToolHandlerMiddleware(toolMiddleware),
	}
}

// clientName returns clientInfo.name from the session (initialize) or from
// the request _meta (protocol 2026-07-28).
func clientName(ctx context.Context, message any) string {
	if s, ok := server.ClientSessionFromContext(ctx).(server.SessionWithClientInfo); ok {
		if name := s.GetClientInfo().Name; name != "" {
			return name
		}
	}
	if req, ok := message.(*mcp.InitializeRequest); ok {
		return req.Params.ClientInfo.Name
	}
	return ""
}

// InstrumentTransport counts Mocklet API errors.
func InstrumentTransport(base http.RoundTripper, m *Metrics) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(r)
		if err != nil {
			m.UpstreamErrors.WithLabelValues("error").Inc()
			return nil, err
		}
		m.UpstreamStatus(resp.StatusCode)
		return resp, nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
