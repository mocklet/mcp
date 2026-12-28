package main

import (
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const templateOpenAPIYAML = `openapi: 3.0.3
info:
  title: Checkout API
  version: "1"
paths:
  /users/{id}:
    get:
      responses:
        "200":
          description: OK
`

func TestGetTemplateOpenAPIReturnsYAML(t *testing.T) {
	var gotQuery string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/templates/tpl_1/openapi.yaml" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotQuery = r.URL.RawQuery
		if r.URL.Query().Get("format") == "json" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"openapi":"3.0.3","info":{"title":"Checkout API","version":"1"},"paths":{}}`))
			return
		}
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.Header().Set("X-Spec-Warnings", "structural-errors")
		w.Header().Set("X-Spec-Completeness", "partial")
		_, _ = w.Write([]byte(templateOpenAPIYAML))
	})

	for _, remote := range []bool{false, true} {
		hideTransportErrors = remote
		text, isErr := callToolResult(t, getTemplateOpenApiHandler, map[string]any{"template_public_id": "tpl_1"})
		if isErr {
			t.Fatalf("remote=%v: yaml call failed: %s", remote, text)
		}
		for _, want := range []string{"Warnings: structural-errors", "Completeness: partial", "```yaml\nopenapi: 3.0.3", "/users/{id}:", "description: OK\n```"} {
			if !strings.Contains(text, want) {
				t.Errorf("remote=%v: %q missing from:\n%s", remote, want, text)
			}
		}
		if gotQuery != "format=yaml" {
			t.Errorf("query = %q", gotQuery)
		}
	}
	hideTransportErrors = false

	text, isErr := callToolResult(t, getTemplateOpenApiHandler, map[string]any{"template_public_id": "tpl_1", "format": "json"})
	if isErr || !strings.Contains(text, "```json\n{\"openapi\":\"3.0.3\"") || strings.Contains(text, "Warnings") {
		t.Fatalf("json call: %v %s", isErr, text)
	}

	text, isErr = callToolResult(t, getTemplateOpenApiHandler, map[string]any{"template_public_id": "tpl_missing"})
	if !isErr || !strings.Contains(text, "404") {
		t.Fatalf("missing template: %v %s", isErr, text)
	}
}

func TestDownloadTemplateHARKeepsTheDocument(t *testing.T) {
	const har = `{"log":{"version":"1.2","creator":{"name":"Firefox","version":"133"},"browser":{"name":"Firefox","version":"133"},` +
		`"pages":[{"id":"page_1","title":"Checkout"}],"entries":[{"pageref":"page_1","request":{"method":"GET","url":"https://api.example.com/users/1"},"response":{"status":200}}]}}`
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/templates/tpl_1/har" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"Template not found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(har))
	})

	text, isErr := callToolResult(t, downloadTemplateHarHandler, map[string]any{"template_public_id": "tpl_1"})
	if isErr {
		t.Fatalf("download failed: %s", text)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(text, "Template HAR:\n```json\n"), "\n```")
	var got, want any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("result is not the HAR JSON: %v\n%s", err, text)
	}
	_ = json.Unmarshal([]byte(har), &want)
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("HAR changed:\n got %s\nwant %s", gotJSON, wantJSON)
	}

	text, isErr = callToolResult(t, downloadTemplateHarHandler, map[string]any{"template_public_id": "tpl_x"})
	if !isErr || !strings.Contains(text, "Template not found") {
		t.Fatalf("missing template: %v %s", isErr, text)
	}
}

func TestDeleteTemplate(t *testing.T) {
	var requests []string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/templates/tpl_1":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/templates/tpl_ro":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"forbidden","message":"Viewers cannot delete templates"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"Template not found"}`))
		}
	})

	text, isErr := callToolResult(t, deleteTemplateHandler, map[string]any{"template_public_id": " tpl_1 "})
	if isErr || text != "Template tpl_1 deleted." {
		t.Fatalf("delete: %v %q", isErr, text)
	}
	text, isErr = callToolResult(t, deleteTemplateHandler, map[string]any{"template_public_id": "tpl_gone"})
	if !isErr || !strings.Contains(text, "tpl_gone was not found") || !strings.Contains(text, "already be deleted") {
		t.Fatalf("404: %v %q", isErr, text)
	}
	text, isErr = callToolResult(t, deleteTemplateHandler, map[string]any{"template_public_id": "tpl_ro"})
	if !isErr || !strings.Contains(text, "403") || !strings.Contains(text, "Viewers cannot delete templates") {
		t.Fatalf("403: %v %q", isErr, text)
	}
	if _, isErr := callToolResult(t, deleteTemplateHandler, map[string]any{}); !isErr {
		t.Fatal("missing template_public_id must fail")
	}
	want := "DELETE /api/v1/templates/tpl_1,DELETE /api/v1/templates/tpl_gone,DELETE /api/v1/templates/tpl_ro"
	if got := strings.Join(requests, ","); got != want {
		t.Fatalf("requests = %s", got)
	}
}

// multipartParts reads the parts of a multipart request: name → content
// type and body.
func multipartParts(t *testing.T, r *http.Request) map[string][2]string {
	t.Helper()
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		t.Errorf("content type: %v", err)
		return nil
	}
	parts := map[string][2]string{}
	reader := multipart.NewReader(r.Body, params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return parts
		}
		if err != nil {
			t.Errorf("multipart: %v", err)
			return parts
		}
		b, _ := io.ReadAll(part)
		parts[part.FormName()] = [2]string{part.Header.Get("Content-Type"), string(b)}
	}
}

func TestMatchingRulesAreSentAsJSONPart(t *testing.T) {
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

	rules := map[string]any{"ignore": map[string]any{
		"0": map[string]any{"query_parameters": []any{"_ts"}, "headers": []any{"X-Request-Id"}},
		"3": map[string]any{"body_parameters": []any{"nonce"}, "body_paths": []any{"items[].id"}, "path_pattern": "/orders/*"},
		"4": map[string]any{"exact_body": true, "query": true},
		"5": map[string]any{"match_on": []any{"json.order.country", "query.page"}},
		"6": map[string]any{"after": float64(0)},
		"7": map[string]any{"when": "request.json.amount > 1000", "body": true},
		"8": map[string]any{"set": map[string]any{"data[0].id": "stableId(request.path)", "at": "now"}},
	}}
	const wantRules = `{"ignore":{"0":{"headers":["X-Request-Id"],"query_parameters":["_ts"]},"3":{"body_parameters":["nonce"],"body_paths":["items[].id"],"path_pattern":"/orders/*"},"4":{"exact_body":true,"query":true},"5":{"match_on":["json.order.country","query.page"]},"6":{"after":0},"7":{"body":true,"when":"request.json.amount \u003e 1000"},"8":{"set":{"at":"now","data[0].id":"stableId(request.path)"}}}}`

	callTool(t, createMockHandler, map[string]any{"har_file_path": harPath, "matching_rules": rules})
	callTool(t, createTemplateHandler, map[string]any{"har_file_path": harPath, "name": "Checkout", "matching_rules": rules})
	// Some clients send objects as JSON text.
	callTool(t, uploadTemplateRevisionHandler, map[string]any{"har_file_path": harPath, "template_public_id": "tpl_1", "matching_rules": wantRules})

	for _, path := range []string{"/api/v1/mocks/file", "/api/v1/templates/file", "/api/v1/templates/tpl_1/revisions/file"} {
		part, ok := got[path]["matching_rules"]
		if !ok {
			t.Errorf("%s: no matching_rules part (parts %v)", path, got[path])
			continue
		}
		if part[0] != "application/json" || part[1] != wantRules {
			t.Errorf("%s: matching_rules = %q %s", path, part[0], part[1])
		}
		if _, ok := got[path]["file"]; !ok {
			t.Errorf("%s: no file part", path)
		}
	}

	// Without the argument no part is sent.
	callTool(t, createMockHandler, map[string]any{"har_file_path": harPath})
	if _, ok := got["/api/v1/mocks/file"]["matching_rules"]; ok {
		t.Error("matching_rules sent although not given")
	}
}

func TestMatchingRulesValidation(t *testing.T) {
	var requests int
	useTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusCreated)
	})
	harPath := filepath.Join(t.TempDir(), "test.har")
	if err := os.WriteFile(harPath, []byte(`{"log":{"entries":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]any{
		"not an object":      []any{"x"},
		"bad JSON text":      `{"ignore":`,
		"unknown top field":  map[string]any{"ignore": map[string]any{}, "match": map[string]any{}},
		"no ignore":          map[string]any{},
		"index not number":   map[string]any{"ignore": map[string]any{"first": map[string]any{}}},
		"negative index":     map[string]any{"ignore": map[string]any{"-1": map[string]any{}}},
		"unknown kind":       map[string]any{"ignore": map[string]any{"0": map[string]any{"cookies": []any{"a"}}}},
		"names not array":    map[string]any{"ignore": map[string]any{"0": map[string]any{"headers": "X-Id"}}},
		"exact not bool":     map[string]any{"ignore": map[string]any{"0": map[string]any{"exact_body": "yes"}}},
		"match_on not array": map[string]any{"ignore": map[string]any{"0": map[string]any{"match_on": "json.a"}}},
		"match_on empty":     map[string]any{"ignore": map[string]any{"0": map[string]any{"match_on": []any{}}}},
		"paths not array":    map[string]any{"ignore": map[string]any{"0": map[string]any{"body_paths": "a.b"}}},
		"pattern a list":     map[string]any{"ignore": map[string]any{"0": map[string]any{"path_pattern": []any{"/a/*"}}}},
		"pattern no star":    map[string]any{"ignore": map[string]any{"0": map[string]any{"path_pattern": "/a/1"}}},
		"pattern no slash":   map[string]any{"ignore": map[string]any{"0": map[string]any{"path_pattern": "a/*"}}},
		"after negative":     map[string]any{"ignore": map[string]any{"0": map[string]any{"after": float64(-1)}}},
		"after a fraction":   map[string]any{"ignore": map[string]any{"0": map[string]any{"after": 1.5}}},
		"after a string":     map[string]any{"ignore": map[string]any{"0": map[string]any{"after": "1"}}},
		"when empty":         map[string]any{"ignore": map[string]any{"0": map[string]any{"when": ""}}},
		"when a list":        map[string]any{"ignore": map[string]any{"0": map[string]any{"when": []any{"true"}}}},
		"when too long":      map[string]any{"ignore": map[string]any{"0": map[string]any{"when": strings.Repeat("a", 1025)}}},
		"set empty":          map[string]any{"ignore": map[string]any{"0": map[string]any{"set": map[string]any{}}}},
		"set a string":       map[string]any{"ignore": map[string]any{"0": map[string]any{"set": "now"}}},
		"set a number":       map[string]any{"ignore": map[string]any{"0": map[string]any{"set": map[string]any{"id": float64(1)}}}},
		"set too long":       map[string]any{"ignore": map[string]any{"0": map[string]any{"set": map[string]any{"id": strings.Repeat("a", 1025)}}}},
		"after itself":       map[string]any{"ignore": map[string]any{"1": map[string]any{"after": float64(1)}}},
		"name not string":    map[string]any{"ignore": map[string]any{"0": map[string]any{"headers": []any{float64(1)}}}},
	}
	for name, rules := range cases {
		text, isErr := callToolResult(t, createMockHandler, map[string]any{"har_file_path": harPath, "matching_rules": rules})
		if !isErr || !strings.HasPrefix(text, "matching_rules is invalid") {
			t.Errorf("%s: %v %q", name, isErr, text)
		}
	}
	if requests != 0 {
		t.Fatalf("invalid matching_rules reached the API %d times", requests)
	}
}

func TestMatchingRulesSchema(t *testing.T) {
	newMCPServer()
	for _, name := range []string{"mocklet_create_mock", "mocklet_create_template", "mocklet_upload_template_revision"} {
		tool := mcpServer.GetTool(name).Tool
		prop, ok := tool.InputSchema.Properties["matching_rules"].(map[string]any)
		if !ok || prop["type"] != "object" {
			t.Fatalf("%s: matching_rules = %#v", name, tool.InputSchema.Properties["matching_rules"])
		}
		if desc, _ := prop["description"].(string); !strings.Contains(desc, "timestamps") || !strings.Contains(desc, "HAR entry index") {
			t.Errorf("%s: description %q", name, desc)
		}
		for _, r := range tool.InputSchema.Required {
			if r == "matching_rules" {
				t.Errorf("%s: matching_rules must be optional", name)
			}
		}
	}
}
