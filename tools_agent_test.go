package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestGetMockStatsCompactDefaults(t *testing.T) {
	var gotQuery string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"mock":{"mock_id":"m1"},"hints":[{"code":"authorization_presence","count":3,"message":"All 3 misses"}]}`))
	})

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"defaults", map[string]any{"mock_id": "m1"}, "history_limit=20&group_misses=true"},
		{"summary only drops history options", map[string]any{"mock_id": "m1", "summary_only": true, "include_body": true}, "summary_only=true"},
		{"explicit", map[string]any{"mock_id": "m1", "history_limit": float64(100), "group_misses": false, "include_body": "true"}, "history_limit=100&group_misses=false&include_body=true"},
		{"summary false keeps defaults", map[string]any{"mock_id": "m1", "summary_only": false}, "history_limit=20&group_misses=true"},
		{"cheapest call", map[string]any{"mock_id": "m1", "summary_only": true, "endpoints": "problems"}, "summary_only=true&endpoints=problems"},
		{"endpoints with history", map[string]any{"mock_id": "m1", "endpoints": "none"}, "history_limit=20&group_misses=true&endpoints=none"},
	}
	for _, c := range cases {
		text := callTool(t, getMockStatsHandler, c.args)
		if gotQuery != c.want {
			t.Errorf("%s: query = %q, want %q", c.name, gotQuery, c.want)
		}
		if !strings.Contains(text, "authorization_presence") {
			t.Errorf("%s: hints missing from %s", c.name, text)
		}
	}

	for _, args := range []map[string]any{
		{"mock_id": "m1", "history_limit": float64(0)},
		{"mock_id": "m1", "history_limit": float64(501)},
		{"mock_id": "m1", "history_limit": 2.5},
		{"mock_id": "m1", "group_misses": "yes"},
		{"mock_id": "m1", "endpoints": "some"},
		{"mock_id": "m1", "endpoints": true},
	} {
		gotQuery = "unchanged"
		if text, isErr := callToolResult(t, getMockStatsHandler, args); !isErr || gotQuery != "unchanged" {
			t.Errorf("%v: want a tool error without a request, got %q (query %q)", args, text, gotQuery)
		}
	}
}

func TestCreateMockForwardsLatencyAndRedaction(t *testing.T) {
	harPath := filepath.Join(t.TempDir(), "test.har")
	if err := os.WriteFile(harPath, []byte(`{"log":{"entries":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotQuery string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"mock_id":"m1","warnings":["entries[0]: request.queryString (a=1) does not match the query in request.url (a=2); matching uses request.queryString"],` +
			`"redaction_report":{"total":3,"entries_affected":2,"response_values":1,"fields":[{"location":"request_header","name":"Authorization","count":2}],"fields_truncated":false}}`))
	})

	text := callTool(t, createMockHandler, map[string]any{"har_file_path": harPath, "latency_emulation": true, "redact_secrets": false})
	for _, want := range []string{"latency_emulation=true", "redact_secrets=false"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q lacks %s", gotQuery, want)
		}
	}
	for _, want := range []string{"1 HAR warning in warnings", "redaction replaced 3 values in 2 entries, 1 of them in responses", `"request_header"`} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}

	callTool(t, createMockHandler, map[string]any{"har_file_path": harPath})
	if strings.Contains(gotQuery, "latency_emulation") || strings.Contains(gotQuery, "redact_secrets") {
		t.Errorf("optional params sent although not given: %q", gotQuery)
	}
}

func TestTemplateUploadsForwardRedactSecrets(t *testing.T) {
	harPath := filepath.Join(t.TempDir(), "test.har")
	if err := os.WriteFile(harPath, []byte(`{"log":{"entries":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string][2]string{}
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		got[r.URL.Path] = multipartParts(t, r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	})
	callTool(t, createTemplateHandler, map[string]any{"har_file_path": harPath, "name": "RPC", "redact_secrets": false, "default_latency_emulation": true})
	callTool(t, uploadTemplateRevisionHandler, map[string]any{"har_file_path": harPath, "template_public_id": "tpl_1", "redact_secrets": false})

	if v := got["/api/v1/templates/file"]["redact_secrets"][1]; v != "false" {
		t.Errorf("template redact_secrets = %q", v)
	}
	if v := got["/api/v1/templates/file"]["default_latency_emulation"][1]; v != "true" {
		t.Errorf("template default_latency_emulation = %q", v)
	}
	if v := got["/api/v1/templates/tpl_1/revisions/file"]["redact_secrets"][1]; v != "false" {
		t.Errorf("revision redact_secrets = %q", v)
	}

	callTool(t, uploadTemplateRevisionHandler, map[string]any{"har_file_path": harPath, "template_public_id": "tpl_1"})
	if _, ok := got["/api/v1/templates/tpl_1/revisions/file"]["redact_secrets"]; ok {
		t.Error("redact_secrets sent although not given")
	}
}

func TestSpawnMockLatencyEmulation(t *testing.T) {
	var gotBody string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"mock_id":"m1"}`))
	})
	callTool(t, spawnMockHandler, map[string]any{"template_public_id": "tpl_1", "latency_emulation": false})
	if gotBody != `{"latency_emulation":false}` {
		t.Errorf("body = %s", gotBody)
	}
	callTool(t, spawnMockHandler, map[string]any{"template_public_id": "tpl_1"})
	if gotBody != `{}` {
		t.Errorf("body without latency = %s", gotBody)
	}
}

func TestPatchTemplateEntry(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotMethod, gotPath, gotBody = r.Method, r.URL.Path, string(b)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/entries/9") {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"conflict","message":"base_version 1 is not the current version 2"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"rev_2","version":4,"secrets_redacted":true}`))
	})

	text := callTool(t, patchTemplateEntryHandler, map[string]any{
		"template_public_id": "tpl_1", "index": float64(2), "base_version": float64(3),
		"status": float64(503), "status_text": "Service Unavailable",
		"body": `{"error":"overloaded"}`, "mime_type": "application/json", "time_ms": float64(2500),
		"headers": []any{map[string]any{"name": "Retry-After", "value": "1"}},
	})
	if gotMethod != http.MethodPatch || gotPath != "/api/v1/templates/tpl_1/entries/2" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(gotBody), &body); err != nil {
		t.Fatalf("body %q: %v", gotBody, err)
	}
	want := map[string]any{
		"base_version": float64(3), "status": float64(503), "status_text": "Service Unavailable",
		"body": `{"error":"overloaded"}`, "mime_type": "application/json", "time_ms": float64(2500),
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %#v, want %#v", k, body[k], v)
		}
	}
	if h, _ := json.Marshal(body["headers"]); string(h) != `[{"name":"Retry-After","value":"1"}]` {
		t.Errorf("headers = %s", h)
	}
	if !strings.Contains(text, "spawn a new mock") || !strings.Contains(text, `"version": 4`) {
		t.Errorf("result = %s", text)
	}

	callTool(t, patchTemplateEntryHandler, map[string]any{"template_public_id": "tpl_1", "index": float64(0), "body_base64": base64.StdEncoding.EncodeToString([]byte{0xff, 0x00})})
	if gotBody != `{"body_base64":"/wA="}` {
		t.Errorf("base64 body = %s", gotBody)
	}

	if text, isErr := callToolResult(t, patchTemplateEntryHandler, map[string]any{"template_public_id": "tpl_1", "index": float64(9), "status": float64(500)}); !isErr || !strings.Contains(text, "409") {
		t.Errorf("conflict: %v %s", isErr, text)
	}

	gotPath = ""
	for name, args := range map[string]map[string]any{
		"no index":          {"template_public_id": "tpl_1", "status": float64(500)},
		"negative index":    {"template_public_id": "tpl_1", "index": float64(-1), "status": float64(500)},
		"nothing to change": {"template_public_id": "tpl_1", "index": float64(0), "base_version": float64(1)},
		"both bodies":       {"template_public_id": "tpl_1", "index": float64(0), "body": "x", "body_base64": "eA=="},
		"bad base64":        {"template_public_id": "tpl_1", "index": float64(0), "body_base64": "!!"},
		"bad status":        {"template_public_id": "tpl_1", "index": float64(0), "status": float64(42)},
		"bad header":        {"template_public_id": "tpl_1", "index": float64(0), "headers": []any{map[string]any{"name": ""}}},
		"headers not list":  {"template_public_id": "tpl_1", "index": float64(0), "headers": "Retry-After: 1"},
		"negative time":     {"template_public_id": "tpl_1", "index": float64(0), "time_ms": float64(-1)},
	} {
		if text, isErr := callToolResult(t, patchTemplateEntryHandler, args); !isErr {
			t.Errorf("%s: want a tool error, got %s", name, text)
		}
	}
	if gotPath != "" {
		t.Errorf("an invalid patch reached the API: %s", gotPath)
	}
}

func TestGetUnmatchedRequestDecodesBody(t *testing.T) {
	var gotPath string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/404") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"nope"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":42,"method":"POST","path":"/","body":"` + base64.StdEncoding.EncodeToString([]byte(`{"id":7}`)) + `",` +
			`"diff":[{"location":"body","field":"id","expected":"1","actual":"7"}]}`))
	})
	text := callTool(t, getUnmatchedRequestHandler, map[string]any{"mock_id": "m1", "unmatched_request_id": float64(42)})
	if gotPath != "/api/v1/mocks/m1/unmatched/42" {
		t.Fatalf("path = %s", gotPath)
	}
	if !strings.Contains(text, `"body_text": "{\"id\":7}"`) || strings.Contains(text, `"body":`) {
		t.Errorf("result = %s", text)
	}
	if text, isErr := callToolResult(t, getUnmatchedRequestHandler, map[string]any{"mock_id": "m1", "unmatched_request_id": float64(404)}); !isErr || !strings.Contains(text, "500 most recent") {
		t.Errorf("not found: %v %s", isErr, text)
	}
	if _, isErr := callToolResult(t, getUnmatchedRequestHandler, map[string]any{"mock_id": "m1"}); !isErr {
		t.Error("missing id accepted")
	}
}

func TestStoreResultHeadingWithoutNotes(t *testing.T) {
	if got := storeResultHeading("Mock created", map[string]any{"mock_id": "m1", "redaction_report": map[string]any{"total": 0}}); got != "Mock created" {
		t.Errorf("got %q", got)
	}
}

func TestGetMockStatsEndpointsFilter(t *testing.T) {
	body := `{"mock":{"mock_id":"m1"},"endpoints":[{"hits":1}]}`
	useTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	// An older server sends no endpoints_filter: no zero filter is made up.
	if text := callTool(t, getMockStatsHandler, map[string]any{"mock_id": "m1"}); strings.Contains(text, "endpoints_filter") {
		t.Errorf("legacy result gained endpoints_filter: %s", text)
	}
	body = `{"mock":{"mock_id":"m1"},"endpoints":[],"endpoints_filter":{"applied":"problems","total":42,"omitted":42}}`
	text := callTool(t, getMockStatsHandler, map[string]any{"mock_id": "m1", "summary_only": true, "endpoints": "problems"})
	if !strings.Contains(text, `"omitted": 42`) || !strings.Contains(text, `"applied": "problems"`) {
		t.Errorf("endpoints_filter missing from %s", text)
	}
}

func TestServerInstructionsCoverAgentTasks(t *testing.T) {
	for _, want := range []string{"mocklet_get_mock_stats", "mocklet_patch_template_entry", "mocklet_restart_mock", "summary_only", "JSON-RPC", "redaction_report", "latency_emulation"} {
		if !strings.Contains(serverInstructions, want) {
			t.Errorf("server instructions lack %q", want)
		}
	}
}

// Lab findings M07, M08, M17: body rules cover form bodies, the latency
// defaults of create and spawn differ, and stats lag by one flush.
func TestServerInstructionsStateFormRulesDefaultsAndStatsLag(t *testing.T) {
	for _, want := range []string{"application/x-www-form-urlencoded", "multipart_parameters", "default_latency_emulation is true", "up to about 5 s"} {
		if !strings.Contains(serverInstructions, want) {
			t.Errorf("server instructions lack %q", want)
		}
	}
	if strings.Contains(serverInstructions, "not form") {
		t.Error("server instructions still say body rules skip form bodies")
	}
	newMCPServer()
	tools := map[string]mcp.Tool{}
	for _, name := range []string{"mocklet_get_mock_stats", "mocklet_create_mock", "mocklet_create_template", "mocklet_spawn_mock"} {
		tools[name] = mcpServer.GetTool(name).Tool
	}
	if desc := tools["mocklet_get_mock_stats"].Description; !strings.Contains(desc, "up to about 5 s") {
		t.Errorf("stats description lacks the flush lag: %q", desc)
	}
	latency := func(tool, param string) string {
		prop, _ := tools[tool].InputSchema.Properties[param].(map[string]any)
		desc, _ := prop["description"].(string)
		return desc
	}
	if d := latency("mocklet_create_mock", "latency_emulation"); !strings.Contains(d, "Default false") {
		t.Errorf("create_mock latency_emulation: %q", d)
	}
	if d := latency("mocklet_create_template", "default_latency_emulation"); !strings.Contains(d, "default true") {
		t.Errorf("create_template default_latency_emulation: %q", d)
	}
	if d := latency("mocklet_spawn_mock", "latency_emulation"); !strings.Contains(d, "default_latency_emulation") {
		t.Errorf("spawn_mock latency_emulation: %q", d)
	}
}

func TestStoringToolsForwardRedactHeaders(t *testing.T) {
	harPath := filepath.Join(t.TempDir(), "test.har")
	if err := os.WriteFile(harPath, []byte(`{"log":{"entries":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string][2]string{}
	var gotQuery string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/mocks/file" {
			gotQuery = r.URL.RawQuery
		} else {
			got[r.URL.Path] = multipartParts(t, r)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	})
	headers := []any{"X-Grafana-Id", " X-Tenant "}
	callTool(t, createMockHandler, map[string]any{"har_file_path": harPath, "redact_headers": headers})
	callTool(t, createTemplateHandler, map[string]any{"har_file_path": harPath, "name": "T", "redact_headers": headers})
	callTool(t, uploadTemplateRevisionHandler, map[string]any{"har_file_path": harPath, "template_public_id": "tpl_1", "redact_headers": headers})

	if !strings.Contains(gotQuery, "redact_headers=X-Grafana-Id%2CX-Tenant") && !strings.Contains(gotQuery, "redact_headers=X-Grafana-Id,X-Tenant") {
		t.Errorf("mock query = %q", gotQuery)
	}
	for _, path := range []string{"/api/v1/templates/file", "/api/v1/templates/tpl_1/revisions/file"} {
		if v := got[path]["redact_headers"][1]; v != "X-Grafana-Id,X-Tenant" {
			t.Errorf("%s redact_headers = %q", path, v)
		}
	}

	gotQuery = "unset"
	callTool(t, createMockHandler, map[string]any{"har_file_path": harPath, "redact_headers": []any{}})
	callTool(t, uploadTemplateRevisionHandler, map[string]any{"har_file_path": harPath, "template_public_id": "tpl_1"})
	if strings.Contains(gotQuery, "redact_headers") {
		t.Errorf("empty redact_headers sent: %q", gotQuery)
	}
	if _, ok := got["/api/v1/templates/tpl_1/revisions/file"]["redact_headers"]; ok {
		t.Error("redact_headers sent although not given")
	}

	many := make([]any, 51)
	for index := range many {
		many[index] = "X-A"
	}
	// The parser is shared by the three tools.
	for _, bad := range []any{[]any{"X-A,X-B"}, []any{""}, "X-A", []any{1}, []any{"X A"}, []any{strings.Repeat("a", 257)}, many} {
		result, err := createTemplateHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: map[string]any{"har_file_path": harPath, "name": "T", "redact_headers": bad}}})
		if err != nil || !result.IsError {
			t.Errorf("redact_headers %#v accepted", bad)
		}
	}
	result, err := createTemplateHandler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: map[string]any{"har_file_path": harPath, "name": "T", "redact_secrets": false, "redact_headers": []any{"X-A"}}}})
	if err != nil || !result.IsError {
		t.Error("redact_headers with redact_secrets false accepted")
	}
}
