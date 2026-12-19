package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/client"
)

func createTemplateHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name := request.GetString("name", "")
	description := request.GetString("description", "")
	if strings.TrimSpace(name) == "" {
		return mcp.NewToolResultError("name must be a non-empty string"), nil
	}
	rules, errResult := matchingRulesArg(request)
	if errResult != nil {
		return errResult, nil
	}
	har, errResult := harSourceArg(ctx, request)
	if errResult != nil {
		return errResult, nil
	}
	defer har.release()

	fields := map[string]string{}
	if name != "" {
		fields["name"] = name
	}
	if description != "" {
		fields["description"] = description
	}
	if workspaceID := workspaceIDArg(request); workspaceID != nil {
		fields["workspace_id"] = *workspaceID
	}
	ttlVal := request.GetFloat("default_ttl_seconds", 0)
	if ttlVal > 0 {
		fields["default_ttl_seconds"] = strconv.Itoa(int(ttlVal))
	}

	contentType, body, err := har.multipart(fields, rules)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Could not read the HAR file: %v", err)), nil
	}

	resp, err := apiClient.CreateTemplateFileWithBodyWithResponse(ctx, contentType, body)
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() != 201 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	har.consumed()
	return jsonResult("Template created", resp.JSON201), nil
}

func listTemplatesHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := limitArg(request)

	params := &client.ListTemplatesParams{
		Limit:       &limit,
		WorkspaceId: workspaceIDArg(request),
	}

	resp, err := apiClient.ListTemplatesWithResponse(ctx, params)
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() != 200 || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	out := templateListOutput{Items: []client.Template{}}
	if resp.JSON200.Items != nil {
		out.Items = *resp.JSON200.Items
	}
	return structuredResult(out), nil
}

func getTemplateOpenApiHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	templateID, errResult := requiredID(request, "template_public_id")
	if errResult != nil {
		return errResult, nil
	}
	format := request.GetString("format", "yaml")
	if format != "yaml" && format != "json" {
		return mcp.NewToolResultError("format must be yaml or json"), nil
	}

	params := &client.GetTemplateOpenAPIParams{
		Format: &format,
	}

	// The generated WithResponse parser decodes a YAML body into a string and
	// fails on every real document, so the raw response is read here.
	resp, err := apiClient.GetTemplateOpenAPI(ctx, templateID, params)
	if err != nil {
		return requestError(err), nil
	}
	body, err := readBody(resp)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode != http.StatusOK {
		return formatError(resp.StatusCode, body), nil
	}

	formatLabel := format
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case strings.Contains(mediaType, "json"):
		formatLabel = "json"
	case strings.Contains(mediaType, "yaml"):
		formatLabel = "yaml"
	}

	msg := "OpenAPI Spec:\n"
	if warnings := resp.Header.Get("X-Spec-Warnings"); warnings != "" {
		msg += fmt.Sprintf("Warnings: %s\n", warnings)
	}
	if completeness := resp.Header.Get("X-Spec-Completeness"); completeness != "" {
		msg += fmt.Sprintf("Completeness: %s\n", completeness)
	}

	msg += fmt.Sprintf("```%s\n%s\n```", formatLabel, strings.TrimRight(string(body), "\n"))
	return mcp.NewToolResultText(msg), nil
}

func spawnMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	templateId, errResult := requiredID(request, "template_public_id")
	if errResult != nil {
		return errResult, nil
	}

	sequenceMode, errResult := sequenceModeArg(request)
	if errResult != nil {
		return errResult, nil
	}

	reqBody := client.SpawnMockFromTemplateJSONRequestBody{}
	if sequenceMode != "" {
		mode := client.TemplateSpawnRequestSequenceMode(sequenceMode)
		reqBody.SequenceMode = &mode
	}

	resp, err := apiClient.SpawnMockFromTemplateWithResponse(ctx, templateId, reqBody)
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() != 201 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	return jsonResult("Mock spawned", resp.JSON201), nil
}

func uploadTemplateRevisionHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	templateId, errResult := requiredID(request, "template_public_id")
	if errResult != nil {
		return errResult, nil
	}
	rules, errResult := matchingRulesArg(request)
	if errResult != nil {
		return errResult, nil
	}
	har, errResult := harSourceArg(ctx, request)
	if errResult != nil {
		return errResult, nil
	}
	defer har.release()

	contentType, body, err := har.multipart(nil, rules)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Could not read the HAR file: %v", err)), nil
	}

	resp, err := apiClient.UploadTemplateRevisionFileWithBodyWithResponse(ctx, templateId, contentType, body)
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() != 201 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	har.consumed()
	return jsonResult("Template revision uploaded", resp.JSON201), nil
}

func updateTemplateHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	templateID, errResult := requiredID(request, "template_public_id")
	if errResult != nil {
		return errResult, nil
	}

	reqBody := client.TemplateUpdateRequest{}

	name := request.GetString("name", "")
	if name != "" {
		reqBody.Name = &name
	}
	desc := request.GetString("description", "")
	if desc != "" {
		reqBody.Description = &desc
	}

	resp, err := apiClient.UpdateTemplateWithResponse(ctx, templateID, reqBody)
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	return jsonResult("Template details updated", resp.JSON200), nil
}

func downloadTemplateHarHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	templateID, errResult := requiredID(request, "template_public_id")
	if errResult != nil {
		return errResult, nil
	}

	// The raw body is returned as stored: decoding it into the generated
	// HarDocument type would drop log fields it does not declare (pages,
	// browser, comment).
	resp, err := apiClient.DownloadTemplateHar(ctx, templateID)
	if err != nil {
		return requestError(err), nil
	}
	body, err := readBody(resp)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode != http.StatusOK {
		return formatError(resp.StatusCode, body), nil
	}

	if harUploads != nil && len(body) > inlineDownloadLimit {
		return largeDownloadResult(ctx, templateID, body), nil
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, body, "", "  "); err != nil {
		return requestError(fmt.Errorf("template HAR is not valid JSON: %w", err)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Template HAR:\n```json\n%s\n```", pretty.String())), nil
}

func deleteTemplateHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	templateID, errResult := requiredID(request, "template_public_id")
	if errResult != nil {
		return errResult, nil
	}
	resp, err := apiClient.DeleteTemplateWithResponse(ctx, templateID)
	if err != nil {
		return requestError(err), nil
	}
	switch resp.StatusCode() {
	case http.StatusNoContent, http.StatusOK:
		return mcp.NewToolResultText(fmt.Sprintf("Template %s deleted.", templateID)), nil
	case http.StatusNotFound:
		return mcp.NewToolResultError(fmt.Sprintf("Template %s was not found: it may already be deleted, or belong to a workspace you cannot access. "+
			"mocklet_list_templates shows the templates you can see.", templateID)), nil
	}
	return formatError(resp.StatusCode(), resp.Body), nil
}

// readBody reads and closes an API response body.
// maxResponseBytes bounds API response bodies read whole (HAR downloads,
// OpenAPI documents); the API caps stored HARs well below it.
const maxResponseBytes = 256 << 20

func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err == nil && len(body) > maxResponseBytes {
		return nil, fmt.Errorf("response larger than %d bytes", maxResponseBytes)
	}
	return body, err
}

// templateListOutput is the structured result of mocklet_list_templates.
type templateListOutput struct {
	Items []client.Template `json:"items"`
}
