package main

import (
	"context"
	"fmt"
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

	contentType, body, err := har.multipart(fields)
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

	resp, err := apiClient.GetTemplateOpenAPIWithResponse(ctx, templateID, params)
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	contentType := resp.ContentType()
	if contentType == "" {
		contentType = "text/yaml"
	}

	formatLabel := format
	switch contentType {
	case "application/json":
		formatLabel = "json"
	case "application/yaml", "text/yaml":
		formatLabel = "yaml"
	}

	msg := "OpenAPI Spec:\n"
	if resp.Headers200 != nil {
		if resp.Headers200.XSpecWarnings != nil && *resp.Headers200.XSpecWarnings != "" {
			msg += fmt.Sprintf("Warnings: %s\n", *resp.Headers200.XSpecWarnings)
		}
		if resp.Headers200.XSpecCompleteness != nil && *resp.Headers200.XSpecCompleteness != "" {
			msg += fmt.Sprintf("Completeness: %s\n", *resp.Headers200.XSpecCompleteness)
		}
	}

	msg += fmt.Sprintf("```%s\n%s\n```", formatLabel, string(resp.Body))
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
	har, errResult := harSourceArg(ctx, request)
	if errResult != nil {
		return errResult, nil
	}
	defer har.release()

	contentType, body, err := har.multipart(nil)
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

	resp, err := apiClient.DownloadTemplateHarWithResponse(ctx, templateID)
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	if harUploads != nil && len(resp.Body) > inlineDownloadLimit {
		return largeDownloadResult(ctx, templateID, resp.Body), nil
	}
	return jsonResult("Template HAR", resp.JSON200), nil
}

// templateListOutput is the structured result of mocklet_list_templates.
type templateListOutput struct {
	Items []client.Template `json:"items"`
}
