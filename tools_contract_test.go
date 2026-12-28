package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mocklet-mcp/internal/uploads"
)

const (
	testContract = `{"id":"c1","workspace_id":null,"name":"Payments","source_format":"empty","visibility":"internal","min_approvals":2,"version":3,
	"document":"openapi: 3.0.3\n","access":{"role":"approver","can_comment":true,"can_manage":true},"open_patch":null,
	"created_by":{"display_name":"Ada","email":"ada@example.com"},"created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-02T10:00:00Z"}`
	testProposal = `{"id":"p1","contract_id":"c1","base_version":3,"status":"draft","min_approvals":2,"approvals":[],"breaking_status":"breaking",
	"violations":[{"id":"response-property-removed","level":3,"message":"removed total"}],"unified_diff":"the whole diff","document":"the whole document",
	"changes":[{"id":"x","json_pointer":"/paths","operation":"replace","decision":"pending","summary":"GET /orders"}],
	"proposed_by":{"display_name":"Ada","email":"ada@example.com"},"created_at":"2026-12-02T10:00:00Z"}`
)

// contractAPI answers one request pattern and keeps what was sent.
func contractAPI(t *testing.T, pattern string, status int, answer string, seen func(r *http.Request)) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			seen(r)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	})
	useTestServer(t, mux.ServeHTTP)
}

func TestReadContracts(t *testing.T) {
	contractAPI(t, "GET /api/v1/contracts", http.StatusOK, `{"items":[`+testContract+`]}`, nil)
	if text := callTool(t, listContractsHandler, nil); !strings.Contains(text, `"name": "Payments"`) || strings.Contains(text, "@example.com") {
		t.Errorf("list: %s", text)
	}
	contractAPI(t, "GET /api/v1/contracts", http.StatusOK, `{"items":null}`, nil)
	if text := callTool(t, listContractsHandler, nil); !strings.Contains(text, `"items": []`) {
		t.Errorf("empty list: %s", text)
	}
	contractAPI(t, "GET /api/v1/contracts/c1/patches/p1", http.StatusOK, testProposal, nil)
	if text := callTool(t, getContractHandler, map[string]any{"contract_id": "c1", "patch_id": "p1"}); !strings.Contains(text, "the whole document") || strings.Contains(text, "the whole diff") || !strings.Contains(text, "Ada") {
		t.Errorf("proposal: %s", text)
	}
	if text, isError := callToolResult(t, getContractHandler, map[string]any{"contract_id": "c1", "patch_id": "p1", "version": float64(2)}); !isError {
		t.Errorf("version together with patch_id: %s", text)
	}
	contractAPI(t, "GET /api/v1/contracts/c1", http.StatusOK, testContract, nil)
	if text := callTool(t, getContractHandler, map[string]any{"contract_id": "c1"}); !strings.Contains(text, "3.0.3") {
		t.Errorf("get: %s", text)
	}
	if text := callTool(t, getContractHandler, map[string]any{"contract_id": "c1", "include_document": false}); strings.Contains(text, "document\"") || !strings.Contains(text, "Payments") {
		t.Errorf("get without the document: %s", text)
	}
	contractAPI(t, "GET /api/v1/contracts/c1/versions/2", http.StatusOK, `{"version":2,"document":"openapi: 3.0.2"}`, nil)
	if text := callTool(t, getContractHandler, map[string]any{"contract_id": "c1", "version": float64(2)}); !strings.Contains(text, "3.0.2") {
		t.Errorf("get version: %s", text)
	}
	if text, isError := callToolResult(t, getContractHandler, map[string]any{"contract_id": "other"}); !isError || !strings.Contains(text, "404") {
		t.Errorf("unknown contract: %s", text)
	}
}

func TestListContractComments(t *testing.T) {
	state := ""
	contractAPI(t, "GET /api/v1/contracts/c1/comments", http.StatusOK, `{"items":[{"id":"t1"},{"id":"t2"},{"id":"t3"}]}`, func(r *http.Request) { state = r.URL.Query().Get("state") })
	callTool(t, listContractCommentsHandler, map[string]any{"contract_id": "c1"})
	if state != "open" {
		t.Errorf("default state %q", state)
	}
	for offset, want := range map[float64]string{0: `{"items":[{"id":"t1"},{"id":"t2"}],"total":3}`, 2: `{"items":[{"id":"t3"}],"total":3}`, 9: `{"items":[],"total":3}`} {
		text := callTool(t, listContractCommentsHandler, map[string]any{"contract_id": "c1", "limit": float64(2), "offset": offset})
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(text)); err != nil || compact.String() != want {
			t.Errorf("offset %v: %s, want %s", offset, text, want)
		}
	}
	contractAPI(t, "GET /api/v1/contracts/c1/comments", http.StatusOK, `{"items":[`+strings.Repeat(`{"id":"t"},`, 60)+`{"id":"t"}]}`, nil)
	if text := callTool(t, listContractCommentsHandler, map[string]any{"contract_id": "c1"}); strings.Count(text, `"id"`) != 50 || !strings.Contains(text, `"total": 61`) {
		t.Errorf("without a limit: %d threads", strings.Count(text, `"id"`))
	}
	if _, isError := callToolResult(t, listContractCommentsHandler, map[string]any{"contract_id": "c1", "state": "closed"}); !isError {
		t.Error("an unknown state was accepted")
	}
}

func TestCreateContract(t *testing.T) {
	dir := t.TempDir()
	path := func(name, content string) string {
		full := filepath.Join(dir, name)
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return full
	}
	har, document := path("one.har", `{"log":{"entries":[]}}`), path("api.yaml", "openapi: 3.0.3\n")
	for name, test := range map[string]struct {
		args map[string]any
		want map[string]string
		file string
	}{
		"yaml":     {map[string]any{"source": "openapi", "document": "openapi: 3.0.3\n", "workspace_id": "w1"}, map[string]string{"source": "openapi_yaml", "workspace_id": "w1"}, "openapi: 3.0.3\n"},
		"json":     {map[string]any{"source": "openapi", "document": `{"openapi":"3.0.3"}`}, map[string]string{"source": "openapi_json"}, `{"openapi":"3.0.3"}`},
		"file":     {map[string]any{"source": "openapi", "document_file_path": document}, map[string]string{"source": "openapi_yaml"}, "openapi: 3.0.3\n"},
		"har":      {map[string]any{"source": "har", "har_file_path": har}, map[string]string{"source": "har"}, `{"log":{"entries":[]}}`},
		"template": {map[string]any{"source": "template", "template_public_id": "t1"}, map[string]string{"source": "template", "template_id": "t1"}, ""},
		"empty":    {map[string]any{"source": "empty"}, map[string]string{"source": "empty"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, file := map[string]string{}, ""
			contractAPI(t, "POST /api/v1/contracts", http.StatusCreated, testContract, func(r *http.Request) { got, file = contractParts(t, r) })
			test.args["name"], test.want["name"] = "Payments", "Payments"
			if text := callTool(t, createContractHandler, test.args); !strings.Contains(text, `"id": "c1"`) || strings.Contains(text, "3.0.3") || strings.Contains(text, "@example.com") {
				t.Errorf("answer: %s", text)
			}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(test.want)
			if string(gotJSON) != string(wantJSON) || file != test.file {
				t.Errorf("sent %s with %q, want %s with %q", gotJSON, file, wantJSON, test.file)
			}
		})
	}
	contractAPI(t, "POST /api/v1/contracts", http.StatusCreated, testContract, func(*http.Request) { t.Error("a wrong call reached the API") })
	for _, args := range []map[string]any{
		{"source": "empty"},
		{"name": "n"},
		{"name": "n", "source": "openapi"},
		{"name": "n", "source": "template"},
		{"name": "n", "source": "empty", "document": "openapi: 3.0.3"},
		{"name": "n", "source": "empty", "document": map[string]any{"openapi": "3.0.3"}},
		{"name": "n", "source": "openapi", "document": map[string]any{"openapi": "3.0.3"}},
		{"name": "n", "source": "openapi", "document": strings.Repeat("a", maxContractBytes+1)},
		{"name": "n", "source": "openapi", "document_file_path": path("large.yaml", strings.Repeat("a", maxContractBytes+1))},
		{"name": "n", "source": "openapi", "document": "x", "document_file_path": document},
		{"name": "n", "source": "openapi", "document_file_path": dir},
	} {
		if text, isError := callToolResult(t, createContractHandler, args); !isError {
			t.Errorf("%v was accepted: %s", args, text)
		}
	}
	remoteMode = true
	t.Cleanup(func() { remoteMode = false })
	if text, isError := callToolResult(t, createContractHandler, map[string]any{"name": "n", "source": "openapi", "document_file_path": document}); !isError || !strings.Contains(text, "remote server") {
		t.Errorf("the remote server read a file: %s", text)
	}
}

func contractParts(t *testing.T, r *http.Request) (map[string]string, string) {
	t.Helper()
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{}
	for name, values := range r.MultipartForm.Value {
		fields[name] = values[0]
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		return fields, ""
	}
	content, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return fields, string(content)
}

func TestProposeContractChange(t *testing.T) {
	sent := ""
	keep := func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
	}
	contractAPI(t, "POST /api/v1/contracts/c1/patches", http.StatusCreated, testProposal, keep)
	text := callTool(t, proposeContractChangeHandler, map[string]any{"contract_id": "c1", "base_version": float64(3), "document": "openapi: 3.0.3", "supersedes": "p0", "title": "Rename"})
	if want := `{"apply_when_approved":true,"base_version":3,"document":"openapi: 3.0.3","supersedes":"p0","title":"Rename"}`; sent != want {
		t.Errorf("sent %s, want %s", sent, want)
	}
	for _, want := range []string{"waits for the approval", "removed total", "GET /orders"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %s", want, text)
		}
	}
	if strings.Contains(text, "the whole d") || strings.Contains(text, "@example.com") {
		t.Errorf("the document or an address came back: %s", text)
	}
	sent = ""
	if text, isError := callToolResult(t, proposeContractChangeHandler, map[string]any{"contract_id": "c1", "base_version": float64(3), "document": map[string]any{"openapi": "3.0.3"}}); !isError || sent != "" || !strings.Contains(text, "document must be text") {
		t.Errorf("a document that is not text: %s", text)
	}
	if _, isError := callToolResult(t, proposeContractChangeHandler, map[string]any{"contract_id": "c1", "document": "openapi: 3.0.3"}); !isError || sent != "" {
		t.Error("a proposal without base_version was sent")
	}
	contractAPI(t, "POST /api/v1/contracts/c1/patches", http.StatusCreated, strings.Replace(testProposal, `"status":"draft"`, `"status":"applied","applied_version":4`, 1), nil)
	if text := callTool(t, proposeContractChangeHandler, map[string]any{"contract_id": "c1", "base_version": float64(3), "document": "x"}); !strings.HasPrefix(text, "Change applied as version 4") {
		t.Errorf("applied: %s", text)
	}
	contractAPI(t, "POST /api/v1/contracts/c1/patches", http.StatusConflict, `{"code":"open_patch_exists","message":"There is an open proposal"}`, nil)
	if text, isError := callToolResult(t, proposeContractChangeHandler, map[string]any{"contract_id": "c1", "base_version": float64(3), "document": "x"}); !isError || !strings.Contains(text, "Read the open proposal first") {
		t.Errorf("conflict: %s", text)
	}
}

func TestSpawnContractMock(t *testing.T) {
	const mock = `{"mock_id":"m1","base_url":"https://m1.mocklet.io","expires_at":"2026-12-02T10:00:00Z","ttl_seconds":60,"validation":"strict","contract_id":"c1"}`
	sent := ""
	contractAPI(t, "POST /api/v1/contracts/c1/mocks", http.StatusCreated, mock, func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
	})
	for _, test := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{}, `{"validation":"strict"}`},
		{map[string]any{"version": float64(2), "validation": "lenient", "ttl_seconds": float64(60)}, `{"ttl_seconds":60,"validation":"lenient","version":2}`},
		{map[string]any{"patch_id": "p1"}, `{"patch_id":"p1","validation":"strict"}`},
	} {
		test.args["contract_id"] = "c1"
		if text := callTool(t, spawnContractMockHandler, test.args); !strings.Contains(text, "https://m1.mocklet.io") || sent != test.want {
			t.Errorf("sent %s, want %s; answer %s", sent, test.want, text)
		}
	}
	for _, args := range []map[string]any{
		{"contract_id": "c1", "version": float64(2), "patch_id": "p1"},
		{"contract_id": "c1", "validation": "none"},
		{"version": float64(2)},
	} {
		if _, isError := callToolResult(t, spawnContractMockHandler, args); !isError {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestCreateContractFromUpload(t *testing.T) {
	status := http.StatusUnprocessableEntity
	useTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, testContract)
	})
	svc := useRemoteHAR(t)
	properties := mcpServer.GetTool("mocklet_create_contract").Tool.InputSchema.Properties
	if _, ok := properties["document_file_path"]; ok || properties["upload_id"] == nil {
		t.Fatalf("remote schema: %v", properties)
	}
	ctx := asUser("token:a")
	up := svc.NewUpload("token:a")
	if err := svc.Store.Create(ctx, "u/"+strings.TrimPrefix(up.UploadID, "upl_")+".har", []byte(`{"log":{"entries":[]}}`), uploads.Meta{Owner: svc.OwnerTag("token:a")}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"name": "n", "source": "har", "upload_id": up.UploadID}
	if text, isError := call(ctx, t, "mocklet_create_contract", args); !isError {
		t.Fatalf("a refusal was not reported: %s", text)
	}
	status = http.StatusCreated
	if text, isError := call(ctx, t, "mocklet_create_contract", args); isError {
		t.Fatalf("the upload was lost with the refusal: %s", text)
	}
	if text, isError := call(ctx, t, "mocklet_create_contract", args); !isError || !strings.Contains(text, "upload_id") {
		t.Fatalf("the upload was used twice: %s", text)
	}
}

func TestMatchingRulesSchemaHasQuery(t *testing.T) {
	newMCPServer()
	schema, err := json.Marshal(mcpServer.GetTool("mocklet_create_mock").Tool.InputSchema.Properties["matching_rules"])
	if err != nil || !strings.Contains(string(schema), `"query":{"type":"boolean"}`) {
		t.Errorf("%v: %s", err, schema)
	}
}

func TestProposeDescriptionKeepsOtherChanges(t *testing.T) {
	newMCPServer()
	description := mcpServer.GetTool("mocklet_propose_contract_change").Tool.Description
	for _, want := range []string{"start from its document (mocklet_get_contract with patch_id)", "make the change again in that document"} {
		if !strings.Contains(description, want) {
			t.Errorf("no %q in %s", want, description)
		}
	}
}
