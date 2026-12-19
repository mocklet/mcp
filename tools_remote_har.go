package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/internal/uploads"
)

// harUploads serves HAR uploads and large downloads in HTTP mode; nil in
// stdio mode, where tools read HAR files from the local disk.
var harUploads *uploads.Service

// inlineDownloadLimit is the largest HAR returned inline by
// mocklet_download_template_har in HTTP mode; larger ones get a link.
const inlineDownloadLimit = 1 << 20

func remoteHAROptions() []mcp.ToolOption {
	return []mcp.ToolOption{
		mcp.WithString("har_content", mcp.Description(fmt.Sprintf("The HAR document as a JSON string (at most %d bytes). Give either har_content or upload_id.", harUploads.MaxBytes))),
		mcp.WithString("upload_id", mcp.Description("upload_id of a HAR uploaded through mocklet_create_upload_url. Give either har_content or upload_id.")),
	}
}

// remoteHARSource resolves har_content or upload_id. With use, an upload is
// claimed for this call and used up once the API accepted it.
func remoteHARSource(ctx context.Context, request mcp.CallToolRequest, use bool) (*harSource, *mcp.CallToolResult) {
	args := request.GetArguments()
	content, hasContent := args["har_content"]
	uploadID, hasUpload := args["upload_id"]
	if _, hasPath := args["har_file_path"]; hasPath && !hasContent && !hasUpload {
		return nil, mcp.NewToolResultError("har_file_path is not available on the remote server: pass the HAR as har_content, or upload it with mocklet_create_upload_url and pass upload_id.")
	}
	if hasContent == hasUpload {
		return nil, mcp.NewToolResultError("Give exactly one of har_content or upload_id.")
	}
	p := currentPrincipal(ctx)

	if hasContent {
		text, ok := content.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return nil, mcp.NewToolResultError("har_content must be a non-empty string with the HAR JSON.")
		}
		if int64(len(text)) > harUploads.MaxBytes {
			observeUpload("inline", "too_large", 0)
			return nil, mcp.NewToolResultError(fmt.Sprintf("har_content is %d bytes; the remote server accepts at most %d. Remove unneeded entries or large response bodies.", len(text), harUploads.MaxBytes))
		}
		observeUpload("inline", "ok", len(text))
		return &harSource{
			filename: "recording.har",
			open:     func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil },
		}, nil
	}

	id, ok := uploadID.(string)
	if !ok || id == "" {
		return nil, mcp.NewToolResultError("upload_id must be a non-empty string.")
	}
	id = strings.TrimSpace(id)
	var data []byte
	var claim string
	var err error
	if use {
		data, claim, err = harUploads.Claim(ctx, id, p.Key)
	} else {
		data, err = harUploads.Take(ctx, id, p.Key)
	}
	switch {
	case errors.Is(err, uploads.ErrUploadInUse):
		return nil, mcp.NewToolResultError("This upload is already being imported by another tool call. An upload can be imported only once: wait for that call to finish, or create a new upload link with mocklet_create_upload_url.")
	case errors.Is(err, uploads.ErrUnknownUpload):
		return nil, mcp.NewToolResultError("Unknown upload_id: it does not exist, expired, was already used, or belongs to other credentials. Create a new link with mocklet_create_upload_url.")
	case errors.Is(err, uploads.ErrTooLarge):
		return nil, mcp.NewToolResultError(fmt.Sprintf("The uploaded HAR is larger than %d bytes.", harUploads.MaxBytes))
	case err != nil:
		return nil, mcp.NewToolResultError("Could not read the upload; try again.")
	}
	src := &harSource{
		filename: "recording.har",
		open:     func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(string(data))), nil },
	}
	if use {
		src.onConsumed = func() { harUploads.Consume(ctx, id, claim) }
		src.onRelease = func() { harUploads.Release(ctx, id, claim) }
	}
	return src, nil
}

func observeUpload(source, result string, n int) {
	if harUploads != nil && harUploads.Observe != nil {
		harUploads.Observe(source, result, n)
	}
}

func createUploadURLHandler(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	p := currentPrincipal(ctx)
	if !p.CanWrite() {
		return mcp.NewToolResultError("This connection is read-only (scope mocklet:read)."), nil
	}
	return structuredResult(harUploads.NewUpload(p.Key)), nil
}

// largeDownloadResult stores a large HAR and returns a link to it.
func largeDownloadResult(ctx context.Context, templateID string, body []byte) *mcp.CallToolResult {
	url, exp, err := harUploads.NewDownload(ctx, body, currentPrincipal(ctx).Key)
	if err != nil {
		return mcp.NewToolResultError("The HAR is too large to return inline and could not be stored for download; try again.")
	}
	return mcp.NewToolResultText(fmt.Sprintf("The HAR of template %s is %d bytes, too large to return inline. Download it (valid until %s): %s",
		templateID, len(body), exp.Format("2006-01-02T15:04:05Z"), url))
}
