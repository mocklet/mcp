package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"os"
	"path/filepath"
	"sort"

	"github.com/mark3labs/mcp-go/mcp"
)

// harSource is a HAR document a tool sends to the Mocklet API.
type harSource struct {
	// filename is sent as the multipart file name.
	filename string
	open     func() (io.ReadCloser, error)
	// onConsumed runs after the API accepted the HAR.
	onConsumed func()
	// onRelease runs when the call ends without consumed().
	onRelease func()
	done      bool
}

// consumed reports that the API accepted the HAR.
func (h *harSource) consumed() {
	if h.done {
		return
	}
	h.done = true
	if h.onConsumed != nil {
		h.onConsumed()
	}
}

// release gives the HAR back unless it was consumed. Handlers defer it.
func (h *harSource) release() {
	if h.done {
		return
	}
	h.done = true
	if h.onRelease != nil {
		h.onRelease()
	}
}

// maxHARBytes caps every HAR a tool reads, whatever its source. The remote
// server lowers it to MCP_MAX_HAR_BYTES.
var maxHARBytes int64 = 100 << 20

// remoteMode is set by the HTTP transport: tools then never touch the
// server's file system.
var remoteMode bool

// errHARTooLarge is returned when a HAR exceeds maxHARBytes.
var errHARTooLarge = errors.New("the HAR file is too large")

// multipart builds a multipart body with the HAR as "file" plus fields, and
// each non-nil entry of jsonParts (matching_rules, fault_rules) as an
// application/json part.
func (h *harSource) multipart(fields map[string]string, jsonParts map[string]json.RawMessage) (string, io.Reader, error) {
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
	n, err := io.Copy(part, io.LimitReader(file, maxHARBytes+1))
	if err != nil {
		return "", nil, err
	}
	if n > maxHARBytes {
		return "", nil, fmt.Errorf("%w (limit %d bytes)", errHARTooLarge, maxHARBytes)
	}
	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			return "", nil, err
		}
	}
	names := make([]string, 0, len(jsonParts))
	for name, value := range jsonParts {
		if value != nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		// The API accepts these parts only as application/json.
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"`, name))
		header.Set("Content-Type", "application/json")
		jsonPart, err := writer.CreatePart(header)
		if err != nil {
			return "", nil, err
		}
		if _, err := jsonPart.Write(jsonParts[name]); err != nil {
			return "", nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return "", nil, err
	}
	return writer.FormDataContentType(), body, nil
}

// harSourceArg resolves the HAR arguments of a tool call: a local path in
// stdio mode; inline content or an upload in HTTP mode.
func harSourceArg(ctx context.Context, request mcp.CallToolRequest) (*harSource, *mcp.CallToolResult) {
	return resolveHARSource(ctx, request, true)
}

// harSourcePeek is harSourceArg for read-only tools: an upload is read but
// stays available for a later call.
func harSourcePeek(ctx context.Context, request mcp.CallToolRequest) (*harSource, *mcp.CallToolResult) {
	return resolveHARSource(ctx, request, false)
}

func resolveHARSource(ctx context.Context, request mcp.CallToolRequest, use bool) (*harSource, *mcp.CallToolResult) {
	if remoteMode {
		if harUploads != nil {
			return remoteHARSource(ctx, request, use)
		}
		return nil, mcp.NewToolResultError("This remote server cannot read files from disk, and har_file_path is not supported. " +
			"Use the local Mocklet MCP server (stdio) for HAR files on your machine.")
	}
	path, err := request.RequireString("har_file_path")
	if err != nil || path == "" {
		return nil, mcp.NewToolResultError("har_file_path must be a non-empty string")
	}
	return &harSource{
		filename: filepath.Base(path),
		open:     func() (io.ReadCloser, error) { return openHARFile(path) },
	}, nil
}

// openHARFile opens a local HAR file. Only regular files are read, so a path
// such as /dev/zero cannot make the server read forever.
func openHARFile(path string) (io.ReadCloser, error) {
	f, err := os.Open(path) //nolint:gosec // reading the user's file is the tool's purpose (stdio only)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close() //nolint:errcheck,gosec
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close() //nolint:errcheck,gosec
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > maxHARBytes {
		f.Close() //nolint:errcheck,gosec
		return nil, fmt.Errorf("%w: %d bytes (limit %d bytes)", errHARTooLarge, info.Size(), maxHARBytes)
	}
	return f, nil
}
