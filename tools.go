package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
)

func registerTools() {
	mcpServer.AddTool(mcp.NewTool("mocklet_list_workspaces",
		mcp.WithDescription("List the shared workspaces you belong to and your role in each (owner, editor or viewer). Pass a workspace id as workspace_id to other tools to work in that workspace."),
	), listWorkspacesHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_validate_har",
		mcp.WithDescription("Pre-flight validation of a generated HAR file before attempting to deploy it."),
		mcp.WithString("har_file_path", mcp.Required(), mcp.Description("Absolute path to the local HAR file")),
	), validateHarHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_create_mock",
		mcp.WithDescription("Create a one-off ephemeral mock server directly from a HAR file."),
		mcp.WithString("har_file_path", mcp.Required(), mcp.Description("Absolute path to the local HAR file")),
		mcp.WithNumber("ttl_seconds", mcp.Description("Time-to-live in seconds")),
		mcp.WithString("workspace_id", mcp.Description("Workspace ID from mocklet_list_workspaces. Omit for your personal scope.")),
		sequenceModeOption(),
	), createMockHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_list_mocks",
		mcp.WithDescription("Retrieve a paginated list of currently active ephemeral mocks."),
		mcp.WithString("search_query", mcp.Description("Search query")),
		mcp.WithNumber("limit", mcp.Description("Max results (default 5)")),
		mcp.WithString("workspace_id", mcp.Description("Workspace ID from mocklet_list_workspaces. Omit for your personal scope.")),
	), listMocksHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_get_mock_stats",
		mcp.WithDescription("Retrieve hit/miss statistics for a specific mock."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	), getMockStatsHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_delete_mock",
		mcp.WithDescription("Stop and delete an active mock server."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	), deleteMockHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_extend_mock",
		mcp.WithDescription("Extend (or shorten) the lifetime of an active mock without changing its URL or behavior. "+
			"The new expiry is now + ttl_seconds: the value replaces the remaining lifetime and is NOT added to it, so repeated calls do not accumulate time. "+
			"Use this to keep a mock alive instead of recreating it. Expired or deleted mocks cannot be revived; create a new mock instead. "+
			"For cross-domain or browser-replay groups the whole group gets the new expiry. Returns the mock summary including mock_id and the new expires_at."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("ID of the active mock to extend")),
		mcp.WithInteger("ttl_seconds", mcp.Required(), mcp.Min(minMockTTLSeconds), mcp.Max(maxMockTTLSeconds), mcp.Description("New lifetime in whole seconds counted from now (1 to 31536000 = 365 days)")),
	), extendMockHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_create_template",
		mcp.WithDescription("Upload a HAR file once to create a reusable persistent template."),
		mcp.WithString("name", mcp.Required(), mcp.Description("Template name")),
		mcp.WithString("description", mcp.Description("Description")),
		mcp.WithString("har_file_path", mcp.Required(), mcp.Description("Absolute path to the local HAR file")),
		mcp.WithNumber("default_ttl_seconds", mcp.Description("Default TTL")),
		mcp.WithString("workspace_id", mcp.Description("Workspace ID from mocklet_list_workspaces. Omit for your personal scope.")),
	), createTemplateHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_list_templates",
		mcp.WithDescription("Find existing templates available for reuse."),
		mcp.WithString("search_query", mcp.Description("Search query")),
		mcp.WithNumber("limit", mcp.Description("Max results (default 5)")),
		mcp.WithString("workspace_id", mcp.Description("Workspace ID from mocklet_list_workspaces. Omit for your personal scope.")),
	), listTemplatesHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_spawn_mock",
		mcp.WithDescription("Rapidly spin up an ephemeral mock from an existing template."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template Public ID")),
		sequenceModeOption(),
	), spawnMockHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_upload_template_revision",
		mcp.WithDescription("Update an existing template's behavior with a new HAR file."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template Public ID")),
		mcp.WithString("har_file_path", mcp.Required(), mcp.Description("Absolute path to the local HAR file")),
	), uploadTemplateRevisionHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_get_template_openapi",
		mcp.WithDescription("Generate and download an OpenAPI 3.0 document for a template."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template Public ID")),
		mcp.WithString("format", mcp.Description("Format: yaml (default) or json")),
	), getTemplateOpenApiHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_update_template",
		mcp.WithDescription("Update template metadata (name, description, etc)."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template Public ID")),
		mcp.WithString("name", mcp.Description("New name")),
		mcp.WithString("description", mcp.Description("New description")),
	), updateTemplateHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_download_template_har",
		mcp.WithDescription("Download the original HAR document of a template."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template Public ID")),
	), downloadTemplateHarHandler)

	mcpServer.AddTool(mcp.NewTool("mocklet_restart_mock",
		mcp.WithDescription("Restart a mock to reset its sequence states."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	), restartMockHandler)
}

// sequenceModeOption declares the optional sequence_mode argument shared by
// mock-creating tools.
func sequenceModeOption() mcp.ToolOption {
	return mcp.WithString("sequence_mode",
		mcp.Enum("cycle", "stick_last"),
		mcp.Description("How repeated identical requests walk through recorded response variants: "+
			"'cycle' starts again from the first variant after the last one; 'stick_last' keeps returning the last variant once reached. "+
			"Omit to use the server default."),
	)
}

func formatError(status int, body []byte) *mcp.CallToolResult {
	return mcp.NewToolResultError(fmt.Sprintf("API Error %d: %s", status, string(body)))
}

func validateHarHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	harPath, err := request.RequireString("har_file_path")
	if err != nil {
		return mcp.NewToolResultError("har_file_path must be a string"), nil
	}

	contentType, body, err := createMultipartFileWithFields(harPath, nil)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to read file: %v", err)), nil
	}

	resp, err := apiClient.ValidateHarFileWithBodyWithResponse(ctx, contentType, body)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Request failed: %v", err)), nil
	}

	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}

	b, _ := json.MarshalIndent(resp.JSON200, "", "  ")
	return mcp.NewToolResultText(fmt.Sprintf("HAR Validation Success:\n```json\n%s\n```", string(b))), nil
}
