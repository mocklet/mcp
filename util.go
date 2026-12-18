package main

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"

	"github.com/mark3labs/mcp-go/mcp"
)

// harSource is a HAR document a tool sends to the Mocklet API.
type harSource struct {
	// filename is sent as the multipart file name.
	filename string
	open     func() (io.ReadCloser, error)
	// onConsumed runs after the API accepted the HAR.
	onConsumed func()
}

// consumed reports that the API accepted the HAR.
func (h *harSource) consumed() {
	if h.onConsumed != nil {
		h.onConsumed()
	}
}

// multipart builds a multipart body with the HAR as "file" plus fields.
func (h *harSource) multipart(fields map[string]string) (string, io.Reader, error) {
	file, err := h.open()
	if err != nil {
		return "", nil, err
	}
	defer file.Close() //nolint:errcheck

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", h.filename)
	if err != nil {
		return "", nil, err
	}
	if _, err := io.Copy(part, file); err != nil {
		return "", nil, err
	}
	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			return "", nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return "", nil, err
	}
	return writer.FormDataContentType(), body, nil
}

// harSourceArg resolves the HAR arguments of a tool call.
func harSourceArg(_ context.Context, request mcp.CallToolRequest) (*harSource, *mcp.CallToolResult) {
	path, err := request.RequireString("har_file_path")
	if err != nil || path == "" {
		return nil, mcp.NewToolResultError("har_file_path must be a non-empty string")
	}
	return &harSource{
		filename: filepath.Base(path),
		open:     func() (io.ReadCloser, error) { return os.Open(path) }, //nolint:gosec // reading the user's file is the tool's purpose
	}, nil
}
