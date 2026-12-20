package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
)

// List size bounds shared by the list tools.
const (
	defaultListLimit = 20
	maxListLimit     = 100
)

// toolKind sets the annotations the Claude and ChatGPT directories check:
// every tool has a title and explicit read-only and destructive hints.
type toolKind int

const (
	readOnly toolKind = iota
	// additive tools create new Mocklet data and do not modify or delete
	// existing user data, so they are writes but not destructive.
	additive
	// mutating tools change, replace or delete existing Mocklet data.
	mutating
)

func annotations(title string, kind toolKind, idempotent bool) []mcp.ToolOption {
	return []mcp.ToolOption{
		// The top-level title is what most clients (ChatGPT included) show;
		// annotations.title is kept for older clients and directory checks.
		mcp.WithToolTitle(title),
		mcp.WithTitleAnnotation(title),
		mcp.WithReadOnlyHintAnnotation(kind == readOnly),
		mcp.WithDestructiveHintAnnotation(kind == mutating),
		mcp.WithIdempotentHintAnnotation(idempotent),
		mcp.WithOpenWorldHintAnnotation(false),
	}
}

func tool(name, title string, kind toolKind, idempotent bool, opts ...mcp.ToolOption) mcp.Tool {
	t := mcp.NewTool(name, append(annotations(title, kind, idempotent), opts...)...)
	if remoteMode {
		t.Meta = mcp.NewMetaFromMap(map[string]any{"securitySchemes": securitySchemes(kind)})
	}
	return t
}

// securitySchemes declares per tool that it needs OAuth (the ChatGPT Apps
// SDK reads it from _meta). The remote server lists tools without a token
// when MCP_ANONYMOUS_DISCOVERY is on, but runs none of them without one.
func securitySchemes(kind toolKind) []map[string]any {
	scopes := []string{"mocklet:read"}
	if kind != readOnly {
		scopes = append(scopes, "mocklet:write")
	}
	return []map[string]any{{"type": "oauth2", "scopes": scopes}}
}

func workspaceOption() mcp.ToolOption {
	return mcp.WithString("workspace_id", mcp.Description("Workspace ID from mocklet_list_workspaces. Omit for your personal scope."))
}

func limitOption() mcp.ToolOption {
	return mcp.WithInteger("limit", mcp.Min(1), mcp.Max(maxListLimit),
		mcp.Description(fmt.Sprintf("Maximum number of results (default %d, maximum %d)", defaultListLimit, maxListLimit)))
}

func registerTools() {
	mcpServer.AddTool(tool("mocklet_whoami", "Show current identity", readOnly, true,
		mcp.WithDescription("Show which Mocklet credentials this server uses and the workspaces they can access."),
		mcp.WithRawOutputSchema(whoamiOutputSchema),
	), whoamiHandler)

	mcpServer.AddTool(tool("mocklet_list_workspaces", "List workspaces", readOnly, true,
		mcp.WithDescription("List the shared workspaces you belong to and your role in each (owner, editor or viewer). Workspace IDs are accepted as workspace_id by other tools."),
		mcp.WithRawOutputSchema(itemsOutputSchema),
	), listWorkspacesHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_validate_har", "Validate HAR", readOnly, true,
		append([]mcp.ToolOption{mcp.WithDescription("Check that a HAR file can be turned into a mock and report problems. Creates nothing.")}, harSourceOptions()...)...,
	)), validateHarHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_create_mock", "Create mock from HAR", additive, false,
		append([]mcp.ToolOption{
			mcp.WithDescription("Create a temporary mock server from a HAR file. Returns the mock ID and its base URL."),
			mcp.WithInteger("ttl_seconds", mcp.Min(minMockTTLSeconds), mcp.Max(maxMockTTLSeconds), mcp.Description("Lifetime in seconds (default 3600)")),
			workspaceOption(),
			sequenceModeOption(),
			matchingRulesOption(""),
		}, harSourceOptions()...)...,
	)), createMockHandler)

	mcpServer.AddTool(tool("mocklet_list_mocks", "List mocks", readOnly, true,
		mcp.WithDescription("List active mocks, newest first. "+secretsRedactedNote),
		limitOption(),
		mcp.WithString("cursor", mcp.Description("next_cursor from a previous call, to get the next page")),
		workspaceOption(),
		mcp.WithRawOutputSchema(listMocksOutputSchema),
	), listMocksHandler)

	mcpServer.AddTool(tool("mocklet_get_mock", "Get mock", readOnly, true,
		mcp.WithDescription("Get one mock: base URL, expiry, settings and request counters. "+secretsRedactedNote),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
		mcp.WithRawOutputSchema(objectOutputSchema),
	), getMockHandler)

	mcpServer.AddTool(tool("mocklet_get_mock_stats", "Get mock statistics", readOnly, true,
		mcp.WithDescription("Get request statistics for a mock: hits and misses per endpoint, recent requests and the most common reasons for unmatched requests."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
		mcp.WithRawOutputSchema(objectOutputSchema),
	), getMockStatsHandler)

	mcpServer.AddTool(tool("mocklet_delete_mock", "Delete mock", mutating, true,
		mcp.WithDescription("Stop and delete a mock. Its URL stops working immediately; this cannot be undone."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	), deleteMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_extend_mock", "Change mock lifetime", mutating, false,
		mcp.WithDescription("Set the remaining lifetime of an active mock to ttl_seconds from now, keeping its URL and behavior. "+
			"The value replaces the remaining lifetime; it is not added to it. Expired or deleted mocks cannot be extended. "+
			"For cross-domain and browser-replay groups the whole group gets the new expiry."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("ID of the active mock")),
		mcp.WithInteger("ttl_seconds", mcp.Required(), mcp.Min(minMockTTLSeconds), mcp.Max(maxMockTTLSeconds), mcp.Description("New lifetime in whole seconds counted from now (1 to 31536000 = 365 days)")),
	)), extendMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_restart_mock", "Restart mock", mutating, true,
		mcp.WithDescription("Restart a mock: reset its response sequences to the first recorded variant."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	)), restartMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_create_template", "Create template from HAR", additive, false,
		append([]mcp.ToolOption{
			mcp.WithDescription("Create a reusable template from a HAR file. Mocks can then be spawned from it with mocklet_spawn_mock."),
			mcp.WithString("name", mcp.Required(), mcp.Description("Template name")),
			mcp.WithString("description", mcp.Description("Template description")),
			mcp.WithInteger("default_ttl_seconds", mcp.Min(minMockTTLSeconds), mcp.Max(maxMockTTLSeconds), mcp.Description("Default lifetime in seconds of mocks spawned from the template")),
			workspaceOption(),
			matchingRulesOption("The rules are stored with the template and apply to every mock spawned from it."),
		}, harSourceOptions()...)...,
	)), createTemplateHandler)

	mcpServer.AddTool(tool("mocklet_list_templates", "List templates", readOnly, true,
		mcp.WithDescription("List templates you can spawn mocks from. Each template's current_revision.secrets_redacted tells how its HAR was stored. "+secretsRedactedNote),
		limitOption(),
		workspaceOption(),
		mcp.WithRawOutputSchema(itemsOutputSchema),
	), listTemplatesHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_spawn_mock", "Spawn mock from template", additive, false,
		mcp.WithDescription("Create a temporary mock from an existing template. Returns the mock ID and its base URL."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
		sequenceModeOption(),
	)), spawnMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_upload_template_revision", "Upload template revision", mutating, false,
		append([]mcp.ToolOption{
			mcp.WithDescription("Replace the recorded behavior of a template with a new HAR file, as a new revision. Existing mocks keep the revision they were created from."),
			mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
			matchingRulesOption("Rules are not carried over: omit them and the new revision has no rules, even if the previous one had."),
		}, harSourceOptions()...)...,
	)), uploadTemplateRevisionHandler)

	mcpServer.AddTool(tool("mocklet_get_template_openapi", "Get template OpenAPI", readOnly, true,
		mcp.WithDescription("Generate an OpenAPI 3.0 document describing the endpoints recorded in a template."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
		mcp.WithString("format", mcp.Enum("yaml", "json"), mcp.Description("Document format (default yaml)")),
	), getTemplateOpenApiHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_update_template", "Update template details", mutating, true,
		mcp.WithDescription("Change the name or description of a template. Its recorded behavior is not changed."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
		mcp.WithString("name", mcp.Description("New name")),
		mcp.WithString("description", mcp.Description("New description")),
	)), updateTemplateHandler)

	mcpServer.AddTool(tool("mocklet_delete_template", "Delete template", mutating, true,
		mcp.WithDescription("Delete a template with all its revisions. It disappears from template lists and no new mocks can be spawned from it; this cannot be undone. "+
			"Deleting a workspace template requires the owner or editor role."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
	), deleteTemplateHandler)

	if harUploads != nil {
		mcpServer.AddTool(tool("mocklet_create_upload_url", "Create HAR upload link", additive, false,
			mcp.WithDescription(fmt.Sprintf("Create a single-use link for uploading a HAR file (at most %d bytes) with an HTTP PUT, for example with curl. "+
				"The link expires in 15 minutes. Pass the returned upload_id to a tool that takes a HAR.", harUploads.MaxBytes)),
			mcp.WithRawOutputSchema(json.RawMessage(`{"type":"object","properties":{"upload_id":{"type":"string"},"upload_url":{"type":"string"},"method":{"type":"string"},"max_bytes":{"type":"integer"},"expires_at":{"type":"string"},"command":{"type":"string"}},"required":["upload_id","upload_url","method","max_bytes","expires_at"]}`)),
		), createUploadURLHandler)
	}

	mcpServer.AddTool(tool("mocklet_download_template_har", "Download template HAR", readOnly, true,
		mcp.WithDescription("Download the HAR document of a template's current revision. "+
			"mocklet_list_templates shows whether it was redacted (current_revision.secrets_redacted). "+secretsRedactedNote),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
	), downloadTemplateHarHandler)
}

// secretsRedactedNote explains the secrets_redacted flag of mocks and
// template revisions to the model, so it neither misses unredacted secrets
// nor treats a redacted HAR as free of personal data.
const secretsRedactedNote = "secrets_redacted: false means the HAR was stored as recorded and may contain cookies, tokens and personal data. " +
	"HARs uploaded through the web app or the browser extension are redacted only when Settings → Privacy → Redact secrets before upload is on; " +
	"uploads through this MCP server are always redacted; the API and the CLI redact unless told not to (redact_secrets=false, or mocklet import). " +
	"Redaction matches field names, so personal data in free-text values (names inside display strings, card digits, account IDs) can remain even when it is true."

// harSourceOptions declares where HAR-consuming tools read the HAR from.
func harSourceOptions() []mcp.ToolOption {
	if remoteMode {
		// The remote server never reads its own file system.
		if harUploads != nil {
			return remoteHAROptions()
		}
		return nil
	}
	return []mcp.ToolOption{
		mcp.WithString("har_file_path", mcp.Required(), mcp.Description("Path to the HAR file on the machine running this MCP server")),
	}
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

// Output schemas are deliberately loose: they promise the envelope clients
// rely on and leave the API objects open, so a new API field never makes a
// result fail validation.
var (
	objectOutputSchema    = json.RawMessage(`{"type":"object"}`)
	itemsOutputSchema     = json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object"}}},"required":["items"]}`)
	listMocksOutputSchema = json.RawMessage(`{"type":"object","properties":{` +
		`"items":{"type":"array","items":{"type":"object"}},` +
		`"next_cursor":{"type":"string"},` +
		`"totals":{"type":"object"}},"required":["items"]}`)
	whoamiOutputSchema = json.RawMessage(`{"type":"object","properties":{` +
		`"auth":{"type":"string","enum":["service_token","oauth","none"]},` +
		`"token_id":{"type":"string"},` +
		`"user_id":{"type":"string"},` +
		`"client_id":{"type":"string"},` +
		`"scopes":{"type":"array","items":{"type":"string"}},` +
		`"can_write":{"type":"boolean"},` +
		`"workspaces":{"type":"array","items":{"type":"object"}}},"required":["auth","can_write","workspaces"]}`)
)

// structuredResult returns v as structured content plus the same JSON as
// text for clients that do not read structured content.
func structuredResult(v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Could not encode the result: %v", err))
	}
	return mcp.NewToolResultStructured(v, string(b))
}

// jsonResult returns v as structured content, and as a JSON code block after
// a short heading for clients that read only text. The tools that return it
// declare an object output schema (withObjectOutput).
func jsonResult(heading string, v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Could not encode the result: %v", err))
	}
	text := fmt.Sprintf("%s:\n```json\n%s\n```", heading, string(b))
	if len(b) == 0 || b[0] != '{' {
		// A body the client could not decode leaves v nil. The call still
		// succeeded, so this is not an error (a retry could create a second
		// mock), and structured content must still be an object.
		note := heading + ", but the API response could not be read. Check with a list or get tool before retrying."
		return mcp.NewToolResultStructured(map[string]string{"note": note}, note)
	}
	return mcp.NewToolResultStructured(v, text)
}

// withObjectOutput declares that a tool returns a JSON object as structured
// content (jsonResult).
func withObjectOutput(t mcp.Tool) mcp.Tool {
	t.RawOutputSchema = objectOutputSchema
	return t
}

// limitArg reads the optional limit argument, clamped to 1..maxListLimit.
func limitArg(request mcp.CallToolRequest) int {
	limit := int(request.GetFloat("limit", defaultListLimit))
	if limit < 1 {
		return defaultListLimit
	}
	if limit > maxListLimit {
		return maxListLimit
	}
	return limit
}

func validateHarHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	// Validation is read-only: an upload stays available for create calls.
	har, errResult := harSourcePeek(ctx, request)
	if errResult != nil {
		return errResult, nil
	}

	contentType, body, err := har.multipart(nil, nil)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Could not read the HAR file: %v", err)), nil
	}

	resp, err := apiClient.ValidateHarFileWithBodyWithResponse(ctx, contentType, body)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != 200 {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	return jsonResult("HAR validation result", resp.JSON200), nil
}
