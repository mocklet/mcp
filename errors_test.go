package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestRequestErrorHidesTransportDetails(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "http://10.77.0.2:8080/api/v1/mocks", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}

	shown := requestError(err)
	if text := shown.Content[0].(mcp.TextContent).Text; !strings.Contains(text, "connection refused") {
		t.Fatalf("stdio message should keep details: %q", text)
	}

	hideTransportErrors = true
	defer func() { hideTransportErrors = false }()
	hidden := requestError(err)
	text := hidden.Content[0].(mcp.TextContent).Text
	if strings.Contains(text, "10.77") || strings.Contains(text, "dial") || !strings.Contains(text, "unreachable") {
		t.Fatalf("remote message leaks details: %q", text)
	}
}

func TestHARFileReadsAreCapped(t *testing.T) {
	old := maxHARBytes
	maxHARBytes = 10
	defer func() { maxHARBytes = old }()

	dir := t.TempDir()
	big := filepath.Join(dir, "big.har")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 11)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openHARFile(big); !errors.Is(err, errHARTooLarge) {
		t.Fatalf("big file: %v", err)
	}
	if _, err := openHARFile(dir); err == nil {
		t.Fatal("directory accepted")
	}
	if _, err := os.Stat("/dev/zero"); err == nil {
		if _, err := openHARFile("/dev/zero"); err == nil {
			t.Fatal("/dev/zero accepted")
		}
	}
	// A source that grows past the cap after the size check.
	h := &harSource{filename: "x.har", open: func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(strings.Repeat("y", 100))), nil
	}}
	if _, _, err := h.multipart(nil, nil); !errors.Is(err, errHARTooLarge) {
		t.Fatalf("stream: %v", err)
	}
}

func TestRemoteModeRefusesFilePaths(t *testing.T) {
	remoteMode = true
	defer func() { remoteMode = false }()
	if len(harSourceOptions()) != 0 {
		t.Fatal("har_file_path offered in remote mode")
	}
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"har_file_path": "/etc/passwd"}
	har, res := harSourceArg(context.Background(), req)
	if har != nil || res == nil || !res.IsError {
		t.Fatalf("har_file_path accepted in remote mode")
	}
}

func TestAPIHostOverride(t *testing.T) {
	var gotHost string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer ts.Close()
	t.Setenv("MOCKLET_API_HOST", "mocklet.example.com")
	c, err := newAPIClient(ts.URL, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListWorkspacesWithResponse(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotHost != "mocklet.example.com" {
		t.Fatalf("Host = %q", gotHost)
	}
}

func TestRequestErrorSeparatesUnreadableResponses(t *testing.T) {
	useTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"mock_id": 42`))
	})
	for _, remote := range []bool{false, true} {
		hideTransportErrors = remote
		text, isErr := callToolResult(t, getMockHandler, map[string]any{"mock_id": "m1"})
		if !isErr || !strings.Contains(text, "could not read") || strings.Contains(text, "unreachable") || strings.Contains(text, "Could not reach") {
			t.Errorf("remote=%v: %q", remote, text)
		}
	}
	hideTransportErrors = false

	for _, err := range []error{
		&url.Error{Op: "Get", URL: "http://x", Err: errors.New("connection refused")},
		&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")},
		io.ErrUnexpectedEOF,
	} {
		if !isTransportError(err) {
			t.Errorf("%v should be a transport error", err)
		}
	}
	for _, err := range []error{errors.New("yaml: unmarshal errors"), &json.SyntaxError{}} {
		if isTransportError(err) {
			t.Errorf("%v should not be a transport error", err)
		}
	}
}
