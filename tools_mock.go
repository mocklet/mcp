package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/client"
)

// TTL bounds for mocks, from MockUpdateRequest.ttl_seconds in the OpenAPI
// contract.
const (
	minMockTTLSeconds = 1
	maxMockTTLSeconds = 31536000
)

func createMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	ttl := request.GetFloat("ttl_seconds", 3600)
	if ttl < minMockTTLSeconds || ttl > maxMockTTLSeconds || ttl != math.Trunc(ttl) {
		return mcp.NewToolResultError(fmt.Sprintf("ttl_seconds must be a whole number of seconds between %d and %d", minMockTTLSeconds, maxMockTTLSeconds)), nil
	}
	sequenceMode, errResult := sequenceModeArg(request)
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

	params := &client.CreateMockFileParams{
		TtlSeconds:  int(ttl),
		WorkspaceId: workspaceIDArg(request),
	}
	if sequenceMode != "" {
		mode := client.CreateMockFileParamsSequenceMode(sequenceMode)
		params.SequenceMode = &mode
	}

	resp, err := apiClient.CreateMockFileWithBodyWithResponse(ctx, params, contentType, body)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusCreated {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	har.consumed()
	return jsonResult("Mock created", resp.JSON201), nil
}

// listMocksOutput is the structured result of mocklet_list_mocks.
type listMocksOutput struct {
	Items      []client.MockSummary `json:"items"`
	NextCursor *string              `json:"next_cursor,omitempty"`
	Totals     *client.UserTotals   `json:"totals,omitempty"`
}

func listMocksHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := limitArg(request)
	params := &client.ListMocksParams{
		Limit:       &limit,
		WorkspaceId: workspaceIDArg(request),
	}
	if cursor := strings.TrimSpace(request.GetString("cursor", "")); cursor != "" {
		params.Cursor = &cursor
	}

	resp, err := apiClient.ListMocksWithResponse(ctx, params)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	out := listMocksOutput{Items: []client.MockSummary{}, NextCursor: resp.JSON200.NextCursor, Totals: resp.JSON200.Totals}
	if resp.JSON200.Items != nil {
		out.Items = *resp.JSON200.Items
	}
	return structuredResult(out), nil
}

func getMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}
	resp, err := apiClient.GetMockWithResponse(ctx, mockID)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	return structuredResult(resp.JSON200), nil
}

func getMockStatsHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}
	resp, err := apiClient.GetMockStatsWithResponse(ctx, mockID, &client.GetMockStatsParams{})
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	return structuredResult(resp.JSON200), nil
}

func deleteMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}
	resp, err := apiClient.DeleteMockWithResponse(ctx, mockID)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusNoContent && resp.StatusCode() != http.StatusOK {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Mock %s deleted.", mockID)), nil
}

func extendMockHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}

	ttl, err := request.RequireFloat("ttl_seconds")
	if err != nil {
		return mcp.NewToolResultError("ttl_seconds must be a number"), nil
	}
	if ttl < minMockTTLSeconds || ttl > maxMockTTLSeconds || ttl != math.Trunc(ttl) {
		return mcp.NewToolResultError(fmt.Sprintf("ttl_seconds must be a whole number of seconds between %d and %d", minMockTTLSeconds, maxMockTTLSeconds)), nil
	}

	resp, err := apiClient.UpdateMockWithResponse(ctx, mockID, client.UpdateMockJSONRequestBody{TtlSeconds: int(ttl)})
	if err != nil {
		return requestError(err), nil
	}

	if resp.StatusCode() == http.StatusConflict {
		var apiErr client.ErrorResponse
		if json.Unmarshal(resp.Body, &apiErr) == nil && apiErr.Code == "mock_not_active" {
			return mcp.NewToolResultError(fmt.Sprintf("mock %s is expired or deleted; create a new one", mockID)), nil
		}
	}
	if resp.StatusCode() != http.StatusOK {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	if resp.JSON200 == nil {
		return mcp.NewToolResultError(fmt.Sprintf("Unexpected API response (status 200, Content-Type %q)", resp.HTTPResponse.Header.Get("Content-Type"))), nil
	}
	return jsonResult("Mock lifetime updated", resp.JSON200), nil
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
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}
	resp, err := apiClient.RestartMockWithResponse(ctx, mockID)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusOK {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	return jsonResult("Mock restarted", resp.JSON200), nil
}

// requiredID reads a required, non-empty string ID argument.
func requiredID(request mcp.CallToolRequest, name string) (string, *mcp.CallToolResult) {
	value, err := request.RequireString(name)
	value = strings.TrimSpace(value)
	if err != nil || value == "" {
		return "", mcp.NewToolResultError(name + " must be a non-empty string")
	}
	return value, nil
}
