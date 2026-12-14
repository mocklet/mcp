package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

func listWorkspacesHandler(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	resp, err := apiClient.ListWorkspacesWithResponse(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}
	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	b, _ := json.MarshalIndent(resp.JSON200, "", "  ")
	return mcp.NewToolResultText(fmt.Sprintf("Workspaces (omit workspace_id for your personal scope):\n```json\n%s\n```", string(b))), nil
}

// workspaceIDArg returns the optional workspace_id argument, or nil for the personal scope.
func workspaceIDArg(request mcp.CallToolRequest) *string {
	value := strings.TrimSpace(request.GetString("workspace_id", ""))
	if value == "" {
		return nil
	}
	return &value
}
