package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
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
	redact, errResult := optionalBoolArg(request, "redact_secrets")
	if errResult != nil {
		return errResult, nil
	}
	redactHeaders, errResult := redactHeadersArg(request)
	if errResult != nil {
		return errResult, nil
	}
	if errResult := redactHeadersNeedRedaction(redact, redactHeaders); errResult != nil {
		return errResult, nil
	}
	defaultLatency, errResult := optionalBoolArg(request, "default_latency_emulation")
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

	fields := map[string]string{}
	if redact != nil {
		fields["redact_secrets"] = strconv.FormatBool(*redact)
	}
	if redactHeaders != nil {
		fields["redact_headers"] = strings.Join(redactHeaders, ",")
	}
	if defaultLatency != nil {
		fields["default_latency_emulation"] = strconv.FormatBool(*defaultLatency)
	}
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

	contentType, body, err := har.multipart(fields, map[string]json.RawMessage{"matching_rules": rules})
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
	return jsonResult(storeResultHeading("Template created", resp.JSON201), resp.JSON201), nil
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

	latency, errResult := optionalBoolArg(request, "latency_emulation")
	if errResult != nil {
		return errResult, nil
	}
	faults, errResult := faultRulesArg(request, false)
	if errResult != nil {
		return errResult, nil
	}

	reqBody := client.SpawnMockFromTemplateJSONRequestBody{LatencyEmulation: latency}
	if sequenceMode != "" {
		mode := client.TemplateSpawnRequestSequenceMode(sequenceMode)
		reqBody.SequenceMode = &mode
	}
	// fault_rules is sent as given, so the API can reject parameters the
	// generated types do not know instead of losing them.
	body, err := json.Marshal(reqBody)
	if err == nil && faults != nil {
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(body, &fields); err == nil {
			fields["fault_rules"] = faults
			body, err = json.Marshal(fields)
		}
	}
	if err != nil {
		return requestError(err), nil
	}

	resp, err := apiClient.SpawnMockFromTemplateWithBodyWithResponse(ctx, templateId, "application/json", bytes.NewReader(body))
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
	redact, errResult := optionalBoolArg(request, "redact_secrets")
	if errResult != nil {
		return errResult, nil
	}
	redactHeaders, errResult := redactHeadersArg(request)
	if errResult != nil {
		return errResult, nil
	}
	if errResult := redactHeadersNeedRedaction(redact, redactHeaders); errResult != nil {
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

	fields := map[string]string{}
	if redact != nil {
		fields["redact_secrets"] = strconv.FormatBool(*redact)
	}
	if redactHeaders != nil {
		fields["redact_headers"] = strings.Join(redactHeaders, ",")
	}
	contentType, body, err := har.multipart(fields, map[string]json.RawMessage{"matching_rules": rules})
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
	return jsonResult(storeResultHeading("Template revision uploaded", resp.JSON201), resp.JSON201), nil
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

func patchTemplateEntryHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	templateID, errResult := requiredID(request, "template_public_id")
	if errResult != nil {
		return errResult, nil
	}
	index, errResult := optionalIntArg(request, "index", 0, math.MaxInt32)
	if errResult != nil {
		return errResult, nil
	}
	if index == nil {
		return mcp.NewToolResultError("index is required: the zero-based position of the entry in log.entries"), nil
	}
	body, errResult := templateEntryPatchArg(request)
	if errResult != nil {
		return errResult, nil
	}

	resp, err := apiClient.PatchTemplateEntryWithResponse(ctx, templateID, *index, body)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusCreated {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	return jsonResult(patchResultHeading("Template revision created; running mocks are unchanged, spawn a new mock to use it", resp.JSON201), resp.JSON201), nil
}

// templateEntryPatchArg builds the patch body and checks what the API would
// reject, so the model gets a precise message without a round trip.
func templateEntryPatchArg(request mcp.CallToolRequest) (client.TemplateEntryPatchRequest, *mcp.CallToolResult) {
	var p client.TemplateEntryPatchRequest
	args := request.GetArguments()
	changes := 0

	var errResult *mcp.CallToolResult
	if p.BaseVersion, errResult = optionalIntArg(request, "base_version", 1, math.MaxInt32); errResult != nil {
		return p, errResult
	}
	if p.Status, errResult = optionalIntArg(request, "status", 100, 599); errResult != nil {
		return p, errResult
	}
	if p.Status != nil {
		changes++
	}
	for _, f := range []struct {
		name string
		dst  **string
	}{{"status_text", &p.StatusText}, {"body", &p.Body}, {"mime_type", &p.MimeType}} {
		raw, ok := args[f.name]
		if !ok || raw == nil {
			continue
		}
		s, isString := raw.(string)
		if !isString {
			return p, mcp.NewToolResultError(f.name + " must be a string")
		}
		*f.dst = &s
		changes++
	}
	if raw, ok := args["body_base64"]; ok && raw != nil {
		s, isString := raw.(string)
		decoded, err := base64.StdEncoding.DecodeString(s)
		if !isString || err != nil {
			return p, mcp.NewToolResultError("body_base64 must be standard base64")
		}
		p.BodyBase64 = &decoded
		changes++
	}
	if p.Body != nil && p.BodyBase64 != nil {
		return p, mcp.NewToolResultError("Give body or body_base64, not both.")
	}
	if raw, ok := args["time_ms"]; ok && raw != nil {
		f, isNumber := raw.(float64)
		if !isNumber || f < 0 {
			return p, mcp.NewToolResultError("time_ms must be a non-negative number of milliseconds")
		}
		p.TimeMs = &f
		changes++
	}
	if raw, ok := args["headers"]; ok && raw != nil {
		list, isList := raw.([]any)
		if !isList {
			return p, mcp.NewToolResultError(`headers must be an array of {"name": ..., "value": ...} objects`)
		}
		headers := make([]struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}, 0, len(list))
		for i, item := range list {
			obj, isObj := item.(map[string]any)
			name, nameOK := obj["name"].(string)
			value, valueOK := obj["value"].(string)
			if !isObj || !nameOK || !valueOK || strings.TrimSpace(name) == "" {
				return p, mcp.NewToolResultError(fmt.Sprintf(`headers[%d] must be {"name": "<non-empty string>", "value": "<string>"}`, i))
			}
			headers = append(headers, struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			}{name, value})
		}
		p.Headers = &headers
		changes++
	}
	if changes == 0 {
		return p, mcp.NewToolResultError("Nothing to change: give at least one of status, status_text, headers, body, body_base64, mime_type or time_ms.")
	}
	return p, nil
}
