package main

import (
	"errors"
	"net"
	"net/url"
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
