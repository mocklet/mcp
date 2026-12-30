package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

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
	latency, errResult := optionalBoolArg(request, "latency_emulation")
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
	faults, errResult := faultRulesArg(request, false)
	if errResult != nil {
		return errResult, nil
	}
	har, errResult := harSourceArg(ctx, request)
	if errResult != nil {
		return errResult, nil
	}
	defer har.release()

	contentType, body, err := har.multipart(nil, map[string]json.RawMessage{"matching_rules": rules, "fault_rules": faults})
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Could not read the HAR file: %v", err)), nil
	}

	params := &client.CreateMockFileParams{
		TtlSeconds:       int(ttl),
		WorkspaceId:      workspaceIDArg(request),
		LatencyEmulation: latency,
		RedactSecrets:    redact,
	}
	if redactHeaders != nil {
		params.RedactHeaders = &redactHeaders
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
	return jsonResult(storeResultHeading("Mock created", resp.JSON201), resp.JSON201), nil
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
	params, errResult := statsParamsArg(request)
	if errResult != nil {
		return errResult, nil
	}
	resp, err := apiClient.GetMockStatsWithResponse(ctx, mockID, params)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	if resp.JSON200.EndpointsFilter.Applied == "" {
		// A server without the endpoints filter sends no endpoints_filter; pass
		// its answer on as sent instead of a zero filter that misstates the total.
		var raw map[string]any
		if err := json.Unmarshal(resp.Body, &raw); err == nil {
			return structuredResult(raw), nil
		}
	}
	return structuredResult(resp.JSON200), nil
}

// maxJSONInteger is the largest integer a JSON number carries exactly.
const maxJSONInteger = 1<<53 - 1

// Stats defaults of this server. They are smaller than the API's (100
// ungrouped history entries) because a model reads every byte of the result.
const (
	defaultStatsHistoryLimit = 20
	maxStatsHistoryLimit     = 500
)

// statsParamsArg reads the stats arguments and applies the compact defaults.
func statsParamsArg(request mcp.CallToolRequest) (*client.GetMockStatsParams, *mcp.CallToolResult) {
	summaryOnly, errResult := optionalBoolArg(request, "summary_only")
	if errResult != nil {
		return nil, errResult
	}
	limit, errResult := optionalIntArg(request, "history_limit", 1, maxStatsHistoryLimit)
	if errResult != nil {
		return nil, errResult
	}
	group, errResult := optionalBoolArg(request, "group_misses")
	if errResult != nil {
		return nil, errResult
	}
	includeBody, errResult := optionalBoolArg(request, "include_body")
	if errResult != nil {
		return nil, errResult
	}
	if limit == nil {
		n := defaultStatsHistoryLimit
		limit = &n
	}
	if group == nil {
		t := true
		group = &t
	}
	endpoints, errResult := statsEndpointsArg(request)
	if errResult != nil {
		return nil, errResult
	}
	params := &client.GetMockStatsParams{HistoryLimit: limit, GroupMisses: group, IncludeBody: includeBody, Endpoints: endpoints}
	if summaryOnly != nil && *summaryOnly {
		// History is not read at all; the other history options would only
		// add query parameters.
		params = &client.GetMockStatsParams{SummaryOnly: summaryOnly, Endpoints: endpoints}
	}
	return params, nil
}

// statsEndpoints are the values of the stats endpoints filter.
var statsEndpoints = []string{"none", "problems", "all"}

// statsEndpointsArg reads the optional endpoints filter; nil leaves the API
// default (all).
func statsEndpointsArg(request mcp.CallToolRequest) (*client.GetMockStatsParamsEndpoints, *mcp.CallToolResult) {
	raw, ok := request.GetArguments()["endpoints"]
	if !ok || raw == nil {
		return nil, nil
	}
	if value, isString := raw.(string); isString && slices.Contains(statsEndpoints, value) {
		filter := client.GetMockStatsParamsEndpoints(value)
		return &filter, nil
	}
	return nil, mcp.NewToolResultError(fmt.Sprintf("endpoints must be one of: none, problems, all (got %#v)", raw))
}

func getUnmatchedRequestHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}
	id, errResult := optionalIntArg(request, "unmatched_request_id", 1, maxJSONInteger)
	if errResult != nil {
		return errResult, nil
	}
	if id == nil {
		return mcp.NewToolResultError("unmatched_request_id is required: take it from a mocklet_get_mock_stats history entry"), nil
	}
	resp, err := apiClient.GetMockUnmatchedRequestWithResponse(ctx, mockID, int64(*id))
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() == http.StatusNotFound {
		return mcp.NewToolResultError(fmt.Sprintf("Unmatched request %d of mock %s was not found: each mock keeps only its 500 most recent misses, "+
			"and they are removed with the mock. Call mocklet_get_mock_stats for current IDs.", *id, mockID)), nil
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	return structuredResult(unmatchedRequestOutput(resp.JSON200)), nil
}

// unmatchedRequestOutput adds body_text, the request body decoded as UTF-8,
// so the model does not have to decode base64 itself.
func unmatchedRequestOutput(u *client.UnmatchedRequest) any {
	b, err := json.Marshal(u)
	if err != nil {
		return u
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return u
	}
	if u.Body != nil && len(*u.Body) > 0 && utf8.Valid(*u.Body) {
		out["body_text"] = string(*u.Body)
		delete(out, "body")
	}
	return out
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

	seconds := int(ttl)
	resp, err := apiClient.UpdateMockWithResponse(ctx, mockID, client.UpdateMockJSONRequestBody{TtlSeconds: &seconds})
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
