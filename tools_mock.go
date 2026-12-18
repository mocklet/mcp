package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/client"
)

func createMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	harPath, err := request.RequireString("har_file_path")
	if err != nil {
		return mcp.NewToolResultError("har_file_path must be a string"), nil
	}

	ttlSeconds := int(request.GetFloat("ttl_seconds", 3600))

	contentType, body, err := createMultipartFileWithFields(harPath, nil)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to prepare request: %v", err)), nil
	}

	sequenceMode, errResult := sequenceModeArg(request)
	if errResult != nil {
		return errResult, nil
	}

	params := &client.CreateMockFileParams{
		TtlSeconds:  ttlSeconds,
		WorkspaceId: workspaceIDArg(request),
	}
	if sequenceMode != "" {
		mode := client.CreateMockFileParamsSequenceMode(sequenceMode)
		params.SequenceMode = &mode
	}

	resp, err := apiClient.CreateMockFileWithBodyWithResponse(ctx, params, contentType, body)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}

	if resp.StatusCode() != 201 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	b, _ := json.MarshalIndent(resp.JSON201, "", "  ")
	return mcp.NewToolResultText(fmt.Sprintf("Mock created successfully:\n```json\n%s\n```", string(b))), nil
}

func listMocksHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := int(request.GetFloat("limit", 5))

	params := &client.ListMocksParams{
		Limit:       &limit,
		WorkspaceId: workspaceIDArg(request),
	}

	resp, err := apiClient.ListMocksWithResponse(ctx, params)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}

	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	b, _ := json.MarshalIndent(resp.JSON200, "", "  ")
	return mcp.NewToolResultText(fmt.Sprintf("Mocks:\n```json\n%s\n```", string(b))), nil
}

func getMockStatsHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockId, err := request.RequireString("mock_id")
	if err != nil {
		return mcp.NewToolResultError("mock_id must be a string"), nil
	}

	resp, err := apiClient.GetMockStatsWithResponse(ctx, mockId, &client.GetMockStatsParams{})
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}

	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	b, _ := json.MarshalIndent(resp.JSON200, "", "  ")
	return mcp.NewToolResultText(fmt.Sprintf("Stats:\n```json\n%s\n```", string(b))), nil
}

func deleteMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockId, err := request.RequireString("mock_id")
	if err != nil {
		return mcp.NewToolResultError("mock_id must be a string"), nil
	}

	resp, err := apiClient.DeleteMockWithResponse(ctx, mockId)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}

	if resp.StatusCode() != 204 && resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	return mcp.NewToolResultText("Mock deleted successfully"), nil
}

// TTL bounds for mocklet_extend_mock, from MockUpdateRequest.ttl_seconds in
// the OpenAPI contract.
const (
	minMockTTLSeconds = 1
	maxMockTTLSeconds = 31536000
)

func extendMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockId, err := request.RequireString("mock_id")
	if err != nil || mockId == "" {
		return mcp.NewToolResultError("mock_id must be a non-empty string"), nil
	}

	ttl, err := request.RequireFloat("ttl_seconds")
	if err != nil {
		return mcp.NewToolResultError("ttl_seconds must be a number"), nil
	}
	if ttl < minMockTTLSeconds || ttl > maxMockTTLSeconds || ttl != math.Trunc(ttl) {
		return mcp.NewToolResultError(fmt.Sprintf("ttl_seconds must be a whole number of seconds between %d and %d", minMockTTLSeconds, maxMockTTLSeconds)), nil
	}

	resp, err := apiClient.UpdateMockWithResponse(ctx, mockId, client.UpdateMockJSONRequestBody{TtlSeconds: int(ttl)})
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}

	if resp.StatusCode() == http.StatusConflict {
		var apiErr client.ErrorResponse
		if json.Unmarshal(resp.Body, &apiErr) == nil && apiErr.Code == "mock_not_active" {
			return mcp.NewToolResultError(fmt.Sprintf("mock %s is expired or deleted; create a new one", mockId)), nil
		}
	}

	if resp.StatusCode() != http.StatusOK {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	if resp.JSON200 == nil {
		return mcp.NewToolResultError(fmt.Sprintf("Unexpected API response (status 200, Content-Type %q): %s", resp.HTTPResponse.Header.Get("Content-Type"), string(resp.Body))), nil
	}

	b, _ := json.MarshalIndent(resp.JSON200, "", "  ")
	return mcp.NewToolResultText(fmt.Sprintf("Mock lifetime updated:\n```json\n%s\n```", string(b))), nil
}

// sequenceModeArg reads the optional sequence_mode argument. It returns ""
// only when the argument is absent; any supplied value other than the allowed
// strings (including non-strings, null and "") yields a tool error result.
func sequenceModeArg(request mcp.CallToolRequest) (string, *mcp.CallToolResult) {
	raw, ok := request.GetArguments()["sequence_mode"]
	if !ok {
		return "", nil
	}
	if mode, isString := raw.(string); isString && (mode == "cycle" || mode == "stick_last") {
		return mode, nil
	}
	return "", mcp.NewToolResultError(fmt.Sprintf("sequence_mode must be one of: cycle, stick_last (got %#v)", raw))
}

func restartMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockId, err := request.RequireString("mock_id")
	if err != nil {
		return mcp.NewToolResultError("mock_id must be a string"), nil
	}

	resp, err := apiClient.RestartMockWithResponse(ctx, mockId)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}

	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	b, _ := json.MarshalIndent(resp.JSON200, "", "  ")
	return mcp.NewToolResultText(fmt.Sprintf("Mock restarted:\n```json\n%s\n```", string(b))), nil
}
