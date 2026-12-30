package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"mocklet-mcp/internal/principal"
)

var readOnlyTools = []string{
	"mocklet_download_template_har",
	"mocklet_export_defect",
	"mocklet_get_contract",
	"mocklet_get_defect",
	"mocklet_get_mock",
	"mocklet_get_mock_stats",
	"mocklet_get_template_openapi",
	"mocklet_get_unmatched_request",
	"mocklet_list_contract_comments",
	"mocklet_list_contracts",
	"mocklet_list_defects",
	"mocklet_list_mocks",
	"mocklet_list_templates",
	"mocklet_list_workspaces",
	"mocklet_validate_har",
	"mocklet_whoami",
}

// additiveTools create new data and change nothing that exists, so they are
// writes without destructiveHint (ChatGPT asks to confirm destructive calls).
var additiveTools = []string{
	"mocklet_create_contract",
	"mocklet_create_defect",
	"mocklet_create_mock",
	"mocklet_create_template",
	"mocklet_create_upload_url",
	"mocklet_spawn_contract_mock",
	"mocklet_spawn_mock",
}

func listedTools(t *testing.T) []mcp.Tool {
	t.Helper()
	newMCPServer()
	raw := mcpServer.HandleMessage(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct {
			Tools []mcp.Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatalf("decode tools/list: %v\n%s", err, b)
	}
	return resp.Result.Tools
}

func TestToolAnnotations(t *testing.T) {
	tools := listedTools(t)
	if len(tools) != 34 {
		t.Fatalf("got %d tools", len(tools))
	}
	for _, tool := range tools {
		a := tool.Annotations
		if a.Title == "" {
			t.Errorf("%s: no title", tool.Name)
		}
		if tool.Title != a.Title {
			t.Errorf("%s: top-level title %q differs from annotations.title %q", tool.Name, tool.Title, a.Title)
		}
		if a.ReadOnlyHint == nil || a.DestructiveHint == nil || a.IdempotentHint == nil || a.OpenWorldHint == nil {
			t.Errorf("%s: missing hints %+v", tool.Name, a)
			continue
		}
		wantRO := slices.Contains(readOnlyTools, tool.Name)
		wantDestructive := !wantRO && !slices.Contains(additiveTools, tool.Name)
		if *a.ReadOnlyHint != wantRO || *a.DestructiveHint != wantDestructive {
			t.Errorf("%s: readOnly=%v destructive=%v, want readOnly=%v destructive=%v",
				tool.Name, *a.ReadOnlyHint, *a.DestructiveHint, wantRO, wantDestructive)
		}
		if *a.OpenWorldHint {
			t.Errorf("%s: openWorldHint must be false", tool.Name)
		}
		if len(tool.Name) > 64 {
			t.Errorf("%s: name longer than 64", tool.Name)
		}
		if tool.Description == "" || strings.Contains(strings.ToLower(tool.Description), "you must") {
			t.Errorf("%s: description %q", tool.Name, tool.Description)
		}
	}
}

func TestToolsListOrderIsDeterministic(t *testing.T) {
	first := listedTools(t)
	names := make([]string, len(first))
	for i, tool := range first {
		names[i] = tool.Name
	}
	if !sort.StringsAreSorted(names) {
		t.Fatalf("tools/list not sorted: %v", names)
	}
	for range 5 {
		again := listedTools(t)
		for i := range again {
			if again[i].Name != names[i] {
				t.Fatalf("order changed: %v", again)
			}
		}
	}
}

// TestStructuredOutputMatchesSchema calls each tool with an output schema
// against a fake API and validates structuredContent against the schema.
func TestStructuredOutputMatchesSchema(t *testing.T) {
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/workspaces":
			_, _ = w.Write([]byte(`{"items":[{"id":"ws_1","name":"Payments","current_user_role":"viewer","member_count":2,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}]}`))
		case "/api/v1/mocks":
			_, _ = w.Write([]byte(`{"items":[{"mock_id":"m1","base_url":"https://m1.mocklet.io"}],"next_cursor":"c2"}`))
		case "/api/v1/mocks/m1":
			_, _ = w.Write([]byte(`{"mock_id":"m1","base_url":"https://m1.mocklet.io","parent_mock_id":null}`))
		case "/api/v1/mocks/m1/stats":
			_, _ = w.Write([]byte(`{"mock":{"mock_id":"m1"},"endpoints":[]}`))
		case "/api/v1/templates":
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"nope"}`))
		}
	})
	newMCPServer()
	calls := map[string]map[string]any{
		"mocklet_whoami":          nil,
		"mocklet_list_workspaces": nil,
		"mocklet_list_mocks":      {"limit": float64(500)},
		"mocklet_get_mock":        {"mock_id": "m1"},
		"mocklet_get_mock_stats":  {"mock_id": "m1"},
		"mocklet_list_templates":  nil,
	}
	for name, args := range calls {
		t.Run(name, func(t *testing.T) {
			tool := mcpServer.GetTool(name).Tool
			if tool.RawOutputSchema == nil {
				t.Fatalf("%s has no output schema", name)
			}
			res, err := mcpServer.GetTool(name).Handler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Name: name, Arguments: args}})
			if err != nil || res.IsError {
				t.Fatalf("call failed: %v %+v", err, res)
			}
			got, _ := json.Marshal(res.StructuredContent)
			validate(t, tool.RawOutputSchema, got)
			if text := res.Content[0].(mcp.TextContent).Text; !json.Valid([]byte(text)) {
				t.Fatalf("text fallback is not JSON: %s", text)
			}
		})
	}
}

// TestObjectResultToolsDeclareOutputSchema: the tools that answer with
// jsonResult send structured content, so they must declare an output schema.
func TestObjectResultToolsDeclareOutputSchema(t *testing.T) {
	newMCPServer()
	for _, name := range []string{
		"mocklet_validate_har", "mocklet_create_mock", "mocklet_extend_mock", "mocklet_restart_mock",
		"mocklet_create_template", "mocklet_spawn_mock", "mocklet_upload_template_revision", "mocklet_update_template",
		"mocklet_create_contract", "mocklet_propose_contract_change", "mocklet_spawn_contract_mock",
		"mocklet_create_defect", "mocklet_update_defect", "mocklet_spawn_defect_mocks",
	} {
		tool := mcpServer.GetTool(name)
		if tool == nil || tool.Tool.RawOutputSchema == nil {
			t.Errorf("%s has no output schema", name)
		}
	}
}

// TestJSONResultWithoutBodyStaysAnObject: an undecodable success body leaves
// the value nil; the result must still be a non-error object.
func TestJSONResultWithoutBodyStaysAnObject(t *testing.T) {
	var missing *struct{}
	res := jsonResult("Mock created", missing)
	if res.IsError {
		t.Fatalf("expected a successful result")
	}
	got, _ := json.Marshal(res.StructuredContent)
	validate(t, objectOutputSchema, got)
	if !bytes.Contains(got, []byte("could not be read")) {
		t.Fatalf("expected a note, got %s", got)
	}
}

func validate(t *testing.T, schema, doc []byte) {
	t.Helper()
	c := jsonschema.NewCompiler()
	s, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource("schema.json", s); err != nil {
		t.Fatal(err)
	}
	compiled, err := c.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := compiled.Validate(v); err != nil {
		t.Fatalf("%s does not match schema: %v", doc, err)
	}
}

func TestListLimitAndCursor(t *testing.T) {
	var queries []string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Encode())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	callTool(t, listMocksHandler, map[string]any{"limit": float64(1000), "cursor": "abc"})
	callTool(t, listMocksHandler, map[string]any{"limit": float64(0)})
	callTool(t, listTemplatesHandler, map[string]any{"limit": float64(7)})
	want := "cursor=abc&limit=100\nlimit=20\nlimit=7"
	if got := strings.Join(queries, "\n"); got != want {
		t.Fatalf("queries:\n%s\nwant:\n%s", got, want)
	}
}

func TestWhoami(t *testing.T) {
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer user-jwt" || r.Header.Get("X-Real-IP") != "203.0.113.7" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"ws_1","name":"Payments","current_user_role":"editor","member_count":2,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}]}`))
	})
	ctx := principal.With(context.Background(), &principal.Principal{
		Kind: principal.KindOAuth, Key: "user:42", UserID: "42", ClientID: "https://claude.ai/cimd",
		Scopes: []string{principal.ScopeRead}, UpstreamToken: "user-jwt", ClientIP: "203.0.113.7",
	})
	res, err := whoamiHandler(ctx, mcp.CallToolRequest{})
	if err != nil || res.IsError {
		t.Fatalf("whoami: %v %+v", err, res)
	}
	out := res.StructuredContent.(whoamiOutput)
	if out.Auth != "oauth" || out.UserID != "42" || out.CanWrite || len(out.Workspaces) != 1 || out.Workspaces[0].Role != "editor" {
		t.Fatalf("whoami = %+v", out)
	}

	staticToken = "mst_pub123_secret"
	t.Cleanup(func() { staticToken = "" })
	p := currentPrincipal(context.Background())
	if p.Kind != principal.KindServiceToken || p.TokenID != "pub123" || !p.CanWrite() {
		t.Fatalf("static principal = %+v", p)
	}
}

func TestFriendlyErrors(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   []string
	}{
		{403, `{"code":"insufficient_scope","message":"This token is read-only (scope mocklet:read)."}`, []string{"403", "insufficient_scope", "read-only", "Reconnect"}},
		{400, `{"code":"invalid_har","message":"HAR is invalid","details":[{"path":"log.entries[0]","issue":"missing request"}]}`, []string{"400", "invalid_har", "log.entries[0]: missing request"}},
		{502, `<html>bad gateway</html>`, []string{"502", "bad gateway", "Try again later"}},
		{429, ``, []string{"429", "Too Many Requests", "Wait a few seconds"}},
		{413, `{"code":"payload_too_large","message":"too big"}`, []string{"too large"}},
	}
	for _, c := range cases {
		got := describeAPIError(c.status, []byte(c.body))
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("status %d: %q missing %q", c.status, got, w)
			}
		}
	}
}

func TestRequestErrorHidesURL(t *testing.T) {
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {})
	c, err := newAPIClient("http://127.0.0.1:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	apiClient = c
	text, isErr := callToolResult(t, getMockHandler, map[string]any{"mock_id": "m1"})
	if !isErr || strings.Contains(text, "127.0.0.1:1/api") || !strings.Contains(text, "Could not reach the Mocklet API") {
		t.Fatalf("got %q", text)
	}
}

func TestDeleteTemplateIsDestructiveWrite(t *testing.T) {
	remoteMode = true
	t.Cleanup(func() { remoteMode = false; newMCPServer() })
	tool := newMCPServer().GetTool("mocklet_delete_template")
	if tool == nil {
		t.Fatal("mocklet_delete_template is not registered")
	}
	a := tool.Tool.Annotations
	if *a.ReadOnlyHint || !*a.DestructiveHint || !*a.IdempotentHint || a.Title != "Delete template" {
		t.Fatalf("annotations = %+v", a)
	}
	b, _ := json.Marshal(tool.Tool.Meta)
	if !strings.Contains(string(b), "mocklet:write") {
		t.Fatalf("no write scope: %s", b)
	}
	if strings.Join(tool.Tool.InputSchema.Required, ",") != "template_public_id" {
		t.Fatalf("required = %v", tool.Tool.InputSchema.Required)
	}
}

func TestSecretsRedactedIsDescribed(t *testing.T) {
	newMCPServer()
	for _, name := range []string{"mocklet_list_templates", "mocklet_download_template_har", "mocklet_list_mocks", "mocklet_get_mock"} {
		desc := mcpServer.GetTool(name).Tool.Description
		for _, want := range []string{"secrets_redacted: false", "Redact secrets before upload", "free-text values"} {
			if !strings.Contains(desc, want) {
				t.Errorf("%s: description lacks %q", name, want)
			}
		}
	}
	if !strings.Contains(serverInstructions, "secrets_redacted") {
		t.Error("server instructions do not mention secrets_redacted")
	}
}
