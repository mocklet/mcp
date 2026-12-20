package remote

import (
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Metrics are the Prometheus metrics of the remote server (plan §7.6).
type Metrics struct {
	Registry *prometheus.Registry

	Requests       *prometheus.CounterVec
	ToolDuration   *prometheus.HistogramVec
	AuthFailures   *prometheus.CounterVec
	UpstreamErrors *prometheus.CounterVec
	Uploads        *prometheus.CounterVec
	UploadBytes    *prometheus.CounterVec
	Inflight       prometheus.Gauge
	Clients        *prometheus.CounterVec
	RateLimited    prometheus.Counter
	// AnonymousRequests counts discovery requests served without a token.
	AnonymousRequests prometheus.Counter
	LimiterErrors     prometheus.Counter

	clientsMu sync.Mutex
	clients   map[string]struct{}
}

// maxClientNames bounds the cardinality of the client_name label.
const maxClientNames = 50

// NewMetrics registers the metrics on a new registry.
func NewMetrics() *Metrics {
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mocklet_mcp_requests_total", Help: "MCP requests by JSON-RPC method, tool and result.",
		}, []string{"method", "tool", "result"}),
		ToolDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "mocklet_mcp_tool_duration_seconds", Help: "Tool call duration.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 55},
		}, []string{"tool"}),
		AuthFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mocklet_mcp_auth_failures_total", Help: "Rejected credentials by reason.",
		}, []string{"reason"}),
		UpstreamErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mocklet_mcp_upstream_errors_total", Help: "Mocklet API responses with status >= 400, or transport errors (status=\"error\").",
		}, []string{"status"}),
		Uploads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mocklet_mcp_uploads_total", Help: "HAR uploads by source and result.",
		}, []string{"source", "result"}),
		UploadBytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mocklet_mcp_uploads_bytes", Help: "Bytes of accepted HAR uploads by source.",
		}, []string{"source"}),
		Inflight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "mocklet_mcp_inflight", Help: "MCP HTTP requests in progress.",
		}),
		Clients: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mocklet_mcp_clients_total", Help: "MCP requests by client name (clientInfo.name).",
		}, []string{"client_name"}),
		RateLimited: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "mocklet_mcp_rate_limited_total", Help: "Requests answered 429.",
		}),
		LimiterErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "mocklet_mcp_rate_limiter_errors_total", Help: "Requests the Redis rate limiter could not check (limited per replica instead).",
		}),
		AnonymousRequests: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "mocklet_mcp_anonymous_requests_total", Help: "Discovery requests served without a token (MCP_ANONYMOUS_DISCOVERY).",
		}),
		clients: map[string]struct{}{},
	}
	m.Registry.MustRegister(m.Requests, m.ToolDuration, m.AuthFailures, m.UpstreamErrors, m.Uploads,
		m.UploadBytes, m.Inflight, m.Clients, m.RateLimited, m.LimiterErrors, m.AnonymousRequests,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	// Create the series that alerts watch at zero, so increase() sees their
	// first event (a series that appears with value 1 reads as no change).
	// Other statuses still appear on first use.
	for _, status := range []string{"error", "500", "502", "503", "504"} {
		m.UpstreamErrors.WithLabelValues(status)
	}
	return m
}

var clientNameRe = regexp.MustCompile(`[^a-zA-Z0-9._ -]`)

// ClientName returns a bounded label value for a client name.
func (m *Metrics) ClientName(name string) string {
	name = strings.TrimSpace(clientNameRe.ReplaceAllString(name, ""))
	if len(name) > 40 {
		name = name[:40]
	}
	if name == "" {
		return "unknown"
	}
	m.clientsMu.Lock()
	defer m.clientsMu.Unlock()
	if _, ok := m.clients[name]; ok {
		return name
	}
	if len(m.clients) >= maxClientNames {
		return "other"
	}
	m.clients[name] = struct{}{}
	return name
}

// UpstreamStatus records a Mocklet API response status.
func (m *Metrics) UpstreamStatus(status int) {
	if status >= 400 {
		m.UpstreamErrors.WithLabelValues(strconv.Itoa(status)).Inc()
	}
}
