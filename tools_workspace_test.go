package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/client"
)

func callTool(t *testing.T, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]interface{}) string {
	t.Helper()
	res, err := handler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	text := res.Content[0].(mcp.TextContent).Text
	if res.IsError {
		t.Fatalf("tool returned error: %s", text)
	}
	return text
}

func TestWorkspaceScopedTools(t *testing.T) {
	harPath := filepath.Join(t.TempDir(), "test.har")
	if err := os.WriteFile(harPath, []byte(`{"log": {"entries": []}}`), 0o600); err != nil {
		t.Fatalf("write har: %v", err)
	}
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entry := r.Method + " " + r.URL.Path + "?" + r.URL.Query().Encode()
		if r.URL.Path == "/api/v1/templates/file" {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `name="workspace_id"`) && strings.Contains(string(body), "ws_1") {
				entry += " workspace_id=ws_1"
			}
		}
		seen = append(seen, entry)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/workspaces":
			_, _ = w.Write([]byte(`{"items":[{"id":"ws_1","name":"Payments","current_user_role":"viewer","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}]}`))
		case "/api/v1/mocks/file", "/api/v1/templates/file":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"mock_id":"m1"}`))
		default:
			_, _ = w.Write([]byte(`{"items":[]}`))
		}
	}))
	defer server.Close()
	c, err := client.NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	apiClient = c

	if text := callTool(t, listWorkspacesHandler, nil); !strings.Contains(text, "Payments") || !strings.Contains(text, "viewer") {
		t.Fatalf("list workspaces: %s", text)
	}
	callTool(t, listMocksHandler, map[string]interface{}{"workspace_id": " ws_1 "})
	callTool(t, listMocksHandler, map[string]interface{}{})
	callTool(t, listTemplatesHandler, map[string]interface{}{"workspace_id": "ws_1"})
	callTool(t, createMockHandler, map[string]interface{}{"har_file_path": harPath, "workspace_id": "ws_1"})
	callTool(t, createTemplateHandler, map[string]interface{}{"har_file_path": harPath, "name": "t", "workspace_id": "ws_1"})

	want := []string{
		"GET /api/v1/workspaces?",
		"GET /api/v1/mocks?limit=20&workspace_id=ws_1",
		"GET /api/v1/mocks?limit=20",
		"GET /api/v1/templates?limit=20&workspace_id=ws_1",
		"POST /api/v1/mocks/file?ttl_seconds=3600&workspace_id=ws_1",
		"POST /api/v1/templates/file? workspace_id=ws_1",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestListWorkspacesReportsErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"unauthorized","message":"Missing token"}`))
	}))
	defer server.Close()
	c, err := client.NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	apiClient = c
	res, err := listWorkspacesHandler(context.Background(), mcp.CallToolRequest{})
	if err != nil || !res.IsError {
		t.Fatalf("expected tool error, got %+v %v", res, err)
	}
}
