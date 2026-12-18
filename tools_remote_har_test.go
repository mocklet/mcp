package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/internal/principal"
	"mocklet-mcp/internal/uploads"
)

func useRemoteHAR(t *testing.T) *uploads.Service {
	t.Helper()
	svc := &uploads.Service{
		Store: uploads.NewMemoryStore(), Key: []byte(strings.Repeat("k", 32)), BaseURL: "https://mcp.example.test",
		MaxBytes: 1 << 20, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
	harUploads = svc
	remoteMode = true
	t.Cleanup(func() { harUploads = nil; remoteMode = false; newMCPServer() })
	newMCPServer()
	return svc
}

func asUser(key string) context.Context {
	return principal.With(context.Background(), &principal.Principal{Kind: principal.KindServiceToken, Key: key, UpstreamToken: "t"})
}

func call(ctx context.Context, t *testing.T, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := mcpServer.GetTool(name).Handler(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: name, Arguments: args}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(mcp.TextContent).Text, res.IsError
}

func TestRemoteHARSources(t *testing.T) {
	var uploaded []string
	status := http.StatusCreated
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		if f, _, err := r.FormFile("file"); err == nil {
			b, _ := io.ReadAll(f)
			uploaded = append(uploaded, string(b))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"mock_id":"m1"}`))
	})
	svc := useRemoteHAR(t)
	ctx := asUser("token:a")

	tool := mcpServer.GetTool("mocklet_create_mock").Tool
	if _, ok := tool.InputSchema.Properties["har_file_path"]; ok || len(tool.InputSchema.Required) != 0 {
		t.Fatalf("remote schema: %+v", tool.InputSchema)
	}
	if mcpServer.GetTool("mocklet_create_upload_url") == nil {
		t.Fatal("mocklet_create_upload_url not registered in HTTP mode")
	}

	if text, isErr := call(ctx, t, "mocklet_create_mock", map[string]any{"har_content": `{"log":{"entries":[]}}`}); isErr {
		t.Fatalf("inline: %s", text)
	}
	for name, args := range map[string]map[string]any{
		"both":      {"har_content": "{}", "upload_id": "upl_x"},
		"neither":   {},
		"path":      {"har_file_path": "/etc/passwd"},
		"too large": {"har_content": strings.Repeat("a", 2<<20)},
		"unknown":   {"upload_id": "upl_" + strings.Repeat("0", 32)},
	} {
		if text, isErr := call(ctx, t, "mocklet_validate_har", args); !isErr {
			t.Errorf("%s: accepted: %s", name, text)
		}
	}

	up := svc.NewUpload("token:a")
	if err := svc.Store.Create(context.Background(), "u/"+strings.TrimPrefix(up.UploadID, "upl_")+".har", []byte(`{"log":{"uploaded":true}}`), uploads.Meta{Owner: svc.OwnerTag("token:a")}); err != nil {
		t.Fatal(err)
	}
	if _, isErr := call(asUser("token:b"), t, "mocklet_create_mock", map[string]any{"upload_id": up.UploadID}); !isErr {
		t.Fatal("upload used by other credentials")
	}
	status = http.StatusBadRequest
	if _, isErr := call(ctx, t, "mocklet_create_mock", map[string]any{"upload_id": up.UploadID}); !isErr {
		t.Fatal("API failure reported as success")
	}
	status = http.StatusCreated
	if text, isErr := call(ctx, t, "mocklet_create_mock", map[string]any{"upload_id": up.UploadID}); isErr {
		t.Fatalf("upload kept after a failed hand-off must still work: %s", text)
	}
	if _, isErr := call(ctx, t, "mocklet_create_mock", map[string]any{"upload_id": up.UploadID}); !isErr {
		t.Fatal("upload not deleted after a successful hand-off")
	}
	want := []string{`{"log":{"entries":[]}}`, `{"log":{"uploaded":true}}`, `{"log":{"uploaded":true}}`}
	if strings.Join(uploaded, "|") != strings.Join(want, "|") {
		t.Fatalf("uploaded %v", uploaded)
	}

	text, isErr := call(ctx, t, "mocklet_create_upload_url", nil)
	if isErr || !strings.Contains(text, "https://mcp.example.test/uploads/") {
		t.Fatalf("create_upload_url: %s", text)
	}
	readOnly := principal.With(context.Background(), &principal.Principal{Kind: principal.KindOAuth, Key: "user:1", Scopes: []string{principal.ScopeRead}})
	if _, isErr := call(readOnly, t, "mocklet_create_upload_url", nil); !isErr {
		t.Fatal("read-only principal got an upload link")
	}
}

func TestLargeTemplateDownloadReturnsLink(t *testing.T) {
	big := `{"log":{"entries":[],"pad":"` + strings.Repeat("a", 2<<20) + `"}}`
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/small/har") {
			_, _ = w.Write([]byte(`{"log":{"entries":[]}}`))
			return
		}
		_, _ = w.Write([]byte(big))
	})
	useRemoteHAR(t)
	text, isErr := call(asUser("token:a"), t, "mocklet_download_template_har", map[string]any{"template_public_id": "big"})
	if isErr || !strings.Contains(text, "https://mcp.example.test/downloads/") || strings.Contains(text, "aaaa") {
		t.Fatalf("large: %.300s", text)
	}
	text, isErr = call(asUser("token:a"), t, "mocklet_download_template_har", map[string]any{"template_public_id": "small"})
	if isErr || !strings.Contains(text, `"entries"`) {
		t.Fatalf("small: %s", text)
	}
}
