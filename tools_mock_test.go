package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"mocklet-mcp/client"
)

// callToolResult invokes a handler and returns its text and error flag.
func callToolResult(t *testing.T, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]interface{}) (string, bool) {
	t.Helper()
	res, err := handler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	return res.Content[0].(mcp.TextContent).Text, res.IsError
}

func useTestServer(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c, err := client.NewClientWithResponses(ts.URL)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	apiClient = c
}

func TestExtendMock(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotMethod, gotPath, gotBody = r.Method, r.URL.Path, string(body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/mocks/m_active":
			_, _ = w.Write([]byte(`{"mock_id":"m_active","expires_at":"2027-01-17T09:00:00Z","ttl_seconds":2592000,"status":"active"}`))
		case "/api/v1/mocks/m_wrong_type":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(`{"mock_id":"m_wrong_type"}`))
		case "/api/v1/mocks/m_no_type":
			w.Header()["Content-Type"] = nil // suppress Content-Type entirely (no sniffing)
			_, _ = w.Write([]byte(`{"mock_id":"m_no_type"}`))
		case "/api/v1/mocks/m_expired":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"mock_not_active","message":"Mock is not active"}`))
		case "/api/v1/mocks/m_conflict":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"something_else","message":"Other conflict"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"Mock not found"}`))
		}
	})

	t.Run("success", func(t *testing.T) {
		text, isErr := callToolResult(t, extendMockHandler, map[string]interface{}{"mock_id": "m_active", "ttl_seconds": float64(2592000)})
		if isErr {
			t.Fatalf("unexpected tool error: %s", text)
		}
		if gotMethod != http.MethodPatch || gotPath != "/api/v1/mocks/m_active" {
			t.Fatalf("request = %s %s", gotMethod, gotPath)
		}
		var body map[string]interface{}
		if err := json.Unmarshal([]byte(gotBody), &body); err != nil {
			t.Fatalf("body %q: %v", gotBody, err)
		}
		if len(body) != 1 || body["ttl_seconds"] != float64(2592000) {
			t.Fatalf("body = %s", gotBody)
		}
		if !strings.Contains(text, `"mock_id": "m_active"`) || !strings.Contains(text, `"expires_at": "2027-01-17T09:00:00Z"`) {
			t.Fatalf("result missing mock id or expires_at: %s", text)
		}
		if !strings.Contains(text, "```json") {
			t.Fatalf("result not in mock tool format: %s", text)
		}
	})

	t.Run("maximum ttl", func(t *testing.T) {
		text, isErr := callToolResult(t, extendMockHandler, map[string]interface{}{"mock_id": "m_active", "ttl_seconds": float64(31536000)})
		if isErr {
			t.Fatalf("unexpected tool error: %s", text)
		}
		if gotBody != `{"ttl_seconds":31536000}` {
			t.Fatalf("body = %s", gotBody)
		}
	})

	for _, id := range []string{"m_wrong_type", "m_no_type"} {
		t.Run("200 without JSON content type: "+id, func(t *testing.T) {
			text, isErr := callToolResult(t, extendMockHandler, map[string]interface{}{"mock_id": id, "ttl_seconds": float64(60)})
			if !isErr || strings.Contains(text, "null") || !strings.Contains(text, "Unexpected API response") {
				t.Fatalf("got isErr=%v text=%q", isErr, text)
			}
		})
	}

	t.Run("mock_not_active", func(t *testing.T) {
		text, isErr := callToolResult(t, extendMockHandler, map[string]interface{}{"mock_id": "m_expired", "ttl_seconds": float64(60)})
		if !isErr || text != "mock m_expired is expired or deleted; create a new one" {
			t.Fatalf("got isErr=%v text=%q", isErr, text)
		}
	})

	t.Run("other conflict is passed through", func(t *testing.T) {
		text, isErr := callToolResult(t, extendMockHandler, map[string]interface{}{"mock_id": "m_conflict", "ttl_seconds": float64(60)})
		if !isErr || !strings.Contains(text, "API Error 409") || !strings.Contains(text, "something_else") {
			t.Fatalf("got isErr=%v text=%q", isErr, text)
		}
	})

	t.Run("not found", func(t *testing.T) {
		text, isErr := callToolResult(t, extendMockHandler, map[string]interface{}{"mock_id": "missing", "ttl_seconds": float64(60)})
		if !isErr || !strings.Contains(text, "API Error 404") {
			t.Fatalf("got isErr=%v text=%q", isErr, text)
		}
	})

	invalid := map[string]map[string]interface{}{
		"missing mock_id":    {"ttl_seconds": float64(60)},
		"empty mock_id":      {"mock_id": "", "ttl_seconds": float64(60)},
		"missing ttl":        {"mock_id": "m_active"},
		"zero ttl":           {"mock_id": "m_active", "ttl_seconds": float64(0)},
		"negative ttl":       {"mock_id": "m_active", "ttl_seconds": float64(-5)},
		"fractional ttl":     {"mock_id": "m_active", "ttl_seconds": 1.5},
		"ttl above maximum":  {"mock_id": "m_active", "ttl_seconds": float64(31536001)},
		"huge ttl":           {"mock_id": "m_active", "ttl_seconds": 1e300},
		"non-numeric ttl":    {"mock_id": "m_active", "ttl_seconds": "soon"},
		"non-string mock_id": {"mock_id": 42, "ttl_seconds": float64(60)},
	}
	for name, args := range invalid {
		t.Run(name, func(t *testing.T) {
			gotMethod = ""
			text, isErr := callToolResult(t, extendMockHandler, args)
			if !isErr {
				t.Fatalf("expected tool error, got %q", text)
			}
			if gotMethod != "" {
				t.Fatalf("invalid input must not reach the API, got %s %s", gotMethod, gotPath)
			}
		})
	}
}

func TestSequenceMode(t *testing.T) {
	harPath := filepath.Join(t.TempDir(), "test.har")
	if err := os.WriteFile(harPath, []byte(`{"log": {"entries": []}}`), 0o600); err != nil {
		t.Fatalf("write har: %v", err)
	}
	var requests []string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		entry := r.Method + " " + r.URL.Path + "?" + r.URL.Query().Encode()
		if strings.HasPrefix(r.URL.Path, "/api/v1/templates/") {
			body, _ := io.ReadAll(r.Body)
			entry += " " + strings.TrimSpace(string(body))
		}
		requests = append(requests, entry)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"mock_id":"m1"}`))
	})

	callTool(t, createMockHandler, map[string]interface{}{"har_file_path": harPath, "sequence_mode": "stick_last"})
	callTool(t, createMockHandler, map[string]interface{}{"har_file_path": harPath})
	callTool(t, spawnMockHandler, map[string]interface{}{"template_public_id": "tmpl_1", "sequence_mode": "cycle"})
	callTool(t, spawnMockHandler, map[string]interface{}{"template_public_id": "tmpl_1"})

	want := []string{
		"POST /api/v1/mocks/file?sequence_mode=stick_last&ttl_seconds=3600",
		"POST /api/v1/mocks/file?ttl_seconds=3600",
		`POST /api/v1/templates/tmpl_1/mocks? {"sequence_mode":"cycle"}`,
		`POST /api/v1/templates/tmpl_1/mocks? {}`,
	}
	if strings.Join(requests, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(requests, "\n"), strings.Join(want, "\n"))
	}

	requests = nil
	badModes := map[string]interface{}{
		"unknown string": "random",
		"empty string":   "",
		"number":         float64(1),
		"boolean":        true,
		"null":           nil,
		"wrong case":     "Cycle",
	}
	for name, mode := range badModes {
		for _, tc := range []struct {
			tool    string
			handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)
			args    map[string]interface{}
		}{
			{"create", createMockHandler, map[string]interface{}{"har_file_path": harPath, "sequence_mode": mode}},
			{"spawn", spawnMockHandler, map[string]interface{}{"template_public_id": "tmpl_1", "sequence_mode": mode}},
		} {
			if text, isErr := callToolResult(t, tc.handler, tc.args); !isErr || !strings.Contains(text, "sequence_mode") {
				t.Fatalf("%s/%s: expected sequence_mode error, got isErr=%v text=%q", tc.tool, name, isErr, text)
			}
		}
	}
	if len(requests) != 0 {
		t.Fatalf("invalid sequence_mode must not reach the API: %v", requests)
	}
}

func TestToolRegistration(t *testing.T) {
	mcpServer = server.NewMCPServer("test", "test", server.WithToolCapabilities(true))
	registerTools()

	extend := mcpServer.GetTool("mocklet_extend_mock")
	if extend == nil {
		t.Fatal("mocklet_extend_mock is not registered")
	}
	required := strings.Join(extend.Tool.InputSchema.Required, ",")
	if required != "mock_id,ttl_seconds" {
		t.Fatalf("required = %q", required)
	}
	if extend.Tool.Description == "" {
		t.Fatal("mocklet_extend_mock has no description")
	}
	ttlProp, ok := extend.Tool.InputSchema.Properties["ttl_seconds"].(map[string]any)
	if !ok {
		t.Fatal("mocklet_extend_mock has no ttl_seconds argument")
	}
	ttlSchema, _ := json.Marshal(map[string]any{"type": ttlProp["type"], "minimum": ttlProp["minimum"], "maximum": ttlProp["maximum"]})
	if string(ttlSchema) != `{"maximum":31536000,"minimum":1,"type":"integer"}` {
		t.Fatalf("ttl_seconds schema = %s", ttlSchema)
	}

	for _, name := range []string{"mocklet_create_mock", "mocklet_spawn_mock"} {
		tool := mcpServer.GetTool(name)
		if tool == nil {
			t.Fatalf("%s is not registered", name)
		}
		prop, ok := tool.Tool.InputSchema.Properties["sequence_mode"].(map[string]any)
		if !ok {
			t.Fatalf("%s has no sequence_mode argument", name)
		}
		enum, _ := json.Marshal(prop["enum"])
		if string(enum) != `["cycle","stick_last"]` {
			t.Fatalf("%s sequence_mode enum = %s", name, enum)
		}
		for _, r := range tool.Tool.InputSchema.Required {
			if r == "sequence_mode" {
				t.Fatalf("%s: sequence_mode must be optional", name)
			}
		}
	}
}
