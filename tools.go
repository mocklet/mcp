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
	registerContractTools()
	registerDefectTools()

	mcpServer.AddTool(tool("mocklet_whoami", "Show current identity", readOnly, true,
		mcp.WithDescription("Show which Mocklet credentials this server uses, whether they can write, and the workspaces they can access. Use it when a call fails with 401/403 or to check write access."),
		mcp.WithRawOutputSchema(whoamiOutputSchema),
	), whoamiHandler)

	mcpServer.AddTool(tool("mocklet_list_workspaces", "List workspaces", readOnly, true,
		mcp.WithDescription("List the shared workspaces you belong to and your role in each (owner, editor or viewer). Pass a workspace ID as workspace_id to other tools; omit it for your personal scope."),
		mcp.WithRawOutputSchema(itemsOutputSchema),
	), listWorkspacesHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_validate_har", "Validate HAR", readOnly, true,
		append([]mcp.ToolOption{mcp.WithDescription("Check a HAR before creating anything: lists each entry's method and path in log.entries order " +
			"(the position is the zero-based index used by matching_rules and mocklet_patch_template_entry), the request fields that take part in matching, and warnings " +
			"(for example a request.url query that disagrees with queryString; matching uses queryString). Creates nothing.")}, harSourceOptions()...)...,
	)), validateHarHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_create_mock", "Create mock from HAR", additive, false,
		append([]mcp.ToolOption{
			mcp.WithDescription("Create a temporary mock server from a HAR and return its mock_id and base_url; point the client at base_url. " +
				"For a one-off replay. To reuse a recording across runs, create a template once and spawn a mock per run. " +
				"The result lists warnings (entries that may not match as expected) and redaction_report (what redaction replaced)."),
			mcp.WithInteger("ttl_seconds", mcp.Min(minMockTTLSeconds), mcp.Max(maxMockTTLSeconds), mcp.Description("Lifetime in seconds (default 3600, at most 31536000)")),
			workspaceOption(),
			sequenceModeOption(),
			latencyEmulationOption("Default false here (unlike templates, whose default_latency_emulation is true)."),
			redactSecretsOption(),
			redactHeadersOption(),
			matchingRulesOption(""),
			faultRulesBriefOption(faultRulesCreateNote),
		}, harSourceOptions()...)...,
	)), createMockHandler)

	mcpServer.AddTool(tool("mocklet_list_mocks", "List mocks", readOnly, true,
		mcp.WithDescription("List active mocks, newest first, with base URL, expiry and hit/miss counters. "+secretsRedactedNote),
		limitOption(),
		mcp.WithString("cursor", mcp.Description("next_cursor from a previous call, to get the next page")),
		workspaceOption(),
		mcp.WithRawOutputSchema(listMocksOutputSchema),
	), listMocksHandler)

	mcpServer.AddTool(tool("mocklet_get_mock", "Get mock", readOnly, true,
		mcp.WithDescription("Get one mock: base URL, expiry, settings, request counters, and its fault_rules with fault_rule_calls (calls each rule has counted) and fault_rule_fired (on how many of them it fired; 0 means the fault has not happened since the rules were set or the counters reset: check match, nth and every). For why requests miss, use mocklet_get_mock_stats. "+secretsRedactedNote),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
		mcp.WithRawOutputSchema(objectOutputSchema),
	), getMockHandler)

	mcpServer.AddTool(tool("mocklet_get_mock_stats", "Get mock statistics", readOnly, true,
		mcp.WithDescription("Debug a mock: hits and misses per endpoint, the top reasons for unmatched requests (unmatched_top), "+
			"fix suggestions (hints, for example authorization_presence or body_rules_skipped) and recent requests (history, newest first). "+
			"Read hints and unmatched_top first. "+
			fmt.Sprintf("Defaults here are compact: history_limit %d and group_misses true (the API itself defaults to 100 ungrouped entries). ", defaultStatsHistoryLimit)+
			"summary_only=true with endpoints=problems is the cheapest call: counters, unmatched_top, hints and only the endpoints with misses, faults or errors; "+
			"endpoints_filter in the result says how many endpoints were left out, so an endpoint that is not listed was not necessarily left uncalled. "+
			"A history entry's unmatched_request_id goes to mocklet_get_unmatched_request for the field-level diff. "+
			"Stats are written in batches by design: a request appears here up to about 5 s after it was answered, "+
			"so read stats about 5 s after the workload finishes (or poll) before asserting on counts."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
		mcp.WithBoolean("summary_only", mcp.Description("Return no history, only counters, unmatched_top and hints (default false)")),
		mcp.WithInteger("history_limit", mcp.Min(1), mcp.Max(maxStatsHistoryLimit),
			mcp.Description(fmt.Sprintf("Recent requests to read (default %d here, at most %d); counted before grouping", defaultStatsHistoryLimit, maxStatsHistoryLimit))),
		mcp.WithBoolean("group_misses", mcp.Description("Merge identical misses into one entry with count and first_occurred_at (default true here)")),
		mcp.WithString("endpoints", mcp.Enum(statsEndpoints...),
			mcp.Description("Which endpoints to list: all (default), problems (only endpoints with misses, faults or errors) or none. "+
				"Counters, unmatched_top and hints are always complete.")),
		mcp.WithBoolean("include_body", mcp.Description("Add request_body_snippet (first 256 bytes) to history entries, to see which request body got which response (default false). "+
			"JSON and form bodies are redacted; other text is kept only for mocks with secrets_redacted false")),
		mcp.WithRawOutputSchema(objectOutputSchema),
	), getMockStatsHandler)

	mcpServer.AddTool(tool("mocklet_get_unmatched_request", "Get unmatched request", readOnly, true,
		mcp.WithDescription("Show one request the mock could not match: its method, path, query, headers (credentials masked), body as sent (up to 64 KB) "+
			"and the field-level diff against the closest recorded entry. Take unmatched_request_id from a mocklet_get_mock_stats history entry. "+
			"Each mock keeps its 500 most recent misses."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
		mcp.WithInteger("unmatched_request_id", mcp.Required(), mcp.Min(1), mcp.Max(maxJSONInteger), mcp.Description("unmatched_request_id from a stats history entry")),
		mcp.WithRawOutputSchema(objectOutputSchema),
	), getUnmatchedRequestHandler)

	mcpServer.AddTool(tool("mocklet_delete_mock", "Delete mock", mutating, true,
		mcp.WithDescription("Stop and delete a mock when it is no longer needed. Its URL stops working immediately; this cannot be undone."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	), deleteMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_extend_mock", "Change mock lifetime", mutating, false,
		mcp.WithDescription("Set the remaining lifetime of an active mock to ttl_seconds from now, keeping its URL and behavior. "+
			"The value replaces the remaining lifetime; it is not added to it. Expired or deleted mocks cannot be extended. "+
			"For cross-domain and browser-replay groups the whole group gets the new expiry."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("ID of the active mock")),
		mcp.WithInteger("ttl_seconds", mcp.Required(), mcp.Min(minMockTTLSeconds), mcp.Max(maxMockTTLSeconds), mcp.Description("New lifetime in whole seconds counted from now (1 to 31536000 = 365 days)")),
	)), extendMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_restart_mock", "Reset mock sequences", mutating, true,
		mcp.WithDescription("Reset a mock's response sequences so every endpoint answers with its first recorded variant again, and forget which entries have answered (matching rule after); URL, rules and lifetime stay. "+
			"Call it between test runs that expect a fixed order of answers (for example 503, 503, 200, or 200 then 503 forever with sequence_mode stick_last). "+
			"Stats, request counters and fault rule counters are kept (mocklet_reset_fault_counters resets those)."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	)), restartMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_set_fault_rules", "Set network faults", mutating, true,
		mcp.WithDescription("Inject network faults into a running mock to test how a client handles retries, timeouts and broken answers. "+
			"Replaces all fault rules of the mock ([] removes them) and starts their call counters at zero. "+
			"For each request the first rule whose match selects it counts the call and fires on the calls chosen by nth or every (on every call when neither is set); later rules are not considered for that request. "+
			"Choose the phase by what the test is about: before_match = the request never reached the service (nothing processed, safe to retry; with status, a gateway that refuses the call); "+
			"on_response = the request is matched as usual and, when it matches a recording, the service counts as having processed it (the sequence advances) but the answer is lost or damaged; "+
			"this tests idempotency, for example a payment that must not be made twice on retry (check matched with fault_phase in stats: an unmatched request only gets its 404 damaged). "+
			"Through Mocklet Cloud, reset, close and hang are expected to reach the client as 502 from the edge, and hang or delay longer than about 100 s as 524; truncate, drip, stall, delay and status arrive as set (a stall silence longer than about 100 s may end the answer early). "+
			"To test a client timeout, make duration_ms longer than that timeout. "+
			tlsFaultNote+" "+
			"Limits: 50 rules; delay_ms + duration_ms at most 300000. Hybrid runners and browser replay ignore fault rules. "+
			"Examples: every 3rd call under /api/ gets 503: "+
			`{"match":{"path_prefix":"/api/","every":3},"action":{"type":"status","status":503,"headers":{"Retry-After":"1"},"body":"{\"error\":\"busy\"}"}}; `+
			"the 2nd and 3rd GET /quote get no answer for 30 s: "+
			`{"match":{"method":"GET","path":"/quote","nth":[2,3]},"action":{"type":"hang","duration_ms":30000}}; `+
			"a cut body: "+
			`{"match":{"path":"/report"},"action":{"type":"truncate","bytes":100}}; `+
			"only the Checkout operation of a GraphQL endpoint gets 503: "+
			`{"match":{"path":"/graphql","body_parameters":{"operationName":"Checkout"}},"action":{"type":"status","status":503}}; `+
			"an event stream that sends 2 events, then goes silent for 30 s and closes: "+
			`{"match":{"path":"/v1/chat/completions"},"action":{"type":"stall","after_events":2,"duration_ms":30000}}. `+
			"History entries in mocklet_get_mock_stats show fault and fault_phase."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
		faultRulesOption("Ordered fault rules; [] removes all rules", mcp.Required()),
	)), setFaultRulesHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_reset_fault_counters", "Reset fault counters", mutating, true,
		mcp.WithDescription("Set the call counters of a mock's fault rules back to zero and keep the rules, so nth: [1] fires again on the next matching request. "+
			"Call it between test runs together with mocklet_restart_mock, which resets response sequences but not these counters."),
		mcp.WithString("mock_id", mcp.Required(), mcp.Description("Mock ID")),
	)), resetFaultCountersHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_create_template", "Create template from HAR", additive, false,
		append([]mcp.ToolOption{
			mcp.WithDescription("Store a HAR as a reusable template, then spawn a fresh mock from it per test run with mocklet_spawn_mock. " +
				"Templates keep revisions; single responses can be changed later with mocklet_patch_template_entry. " +
				"The result reports redaction_report (what redaction replaced)."),
			mcp.WithString("name", mcp.Required(), mcp.Description("Template name")),
			mcp.WithString("description", mcp.Description("Template description")),
			mcp.WithInteger("default_ttl_seconds", mcp.Min(minMockTTLSeconds), mcp.Max(maxMockTTLSeconds), mcp.Description("Default lifetime in seconds of mocks spawned from the template")),
			mcp.WithBoolean("default_latency_emulation", mcp.Description("Whether mocks spawned from the template replay recorded latency by default (default true; mocklet_create_mock defaults to false)")),
			workspaceOption(),
			redactSecretsOption(),
			redactHeadersOption(),
			matchingRulesOption("The rules are stored with the template and apply to every mock spawned from it."),
		}, harSourceOptions()...)...,
	)), createTemplateHandler)

	mcpServer.AddTool(tool("mocklet_list_templates", "List templates", readOnly, true,
		mcp.WithDescription("List templates you can spawn mocks from, with their current revision version. Look here before uploading a HAR again. "+secretsRedactedNote),
		limitOption(),
		workspaceOption(),
		mcp.WithRawOutputSchema(itemsOutputSchema),
	), listTemplatesHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_spawn_mock", "Spawn mock from template", additive, false,
		mcp.WithDescription("Create a fresh mock from a template's current revision and return its mock_id and base_url. "+
			"Spawning per test run gives each run its own sequences and stats. Matching rules come from the template."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
		sequenceModeOption(),
		latencyEmulationOption("Omit to use the template's default_latency_emulation, which is true unless the template was created or updated with false."),
		faultRulesBriefOption(faultRulesCreateNote+" Templates store no fault rules."),
	)), spawnMockHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_patch_template_entry", "Patch one template response", mutating, false,
		mcp.WithDescription("Change the recorded response of one HAR entry in a template (status, headers, body, recorded time) in one call, "+
			"for example to turn a 200 into a 503, return a malformed body or make one call slow. "+
			"Creates a new template revision and carries the matching rules over; the request side of the entry and all other entries stay as they are. "+
			"Running mocks are not changed: spawn a new mock to use the revision. Omitted fields keep the recorded value. "+
			"A redacted template (secrets_redacted true) redacts the new response too and reports it in redaction_report. "+
			"Find the entry index with mocklet_validate_har on the source HAR (it is the same index as in matching_rules)."),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
		mcp.WithInteger("index", mcp.Required(), mcp.Min(0), mcp.Description("Zero-based index of the entry in log.entries of the current revision")),
		mcp.WithInteger("base_version", mcp.Min(1), mcp.Description("Current revision version (from mocklet_list_templates); when set and the template has moved on, nothing is changed and the call fails with a conflict")),
		mcp.WithInteger("status", mcp.Min(100), mcp.Max(599), mcp.Description("New HTTP status code")),
		mcp.WithString("status_text", mcp.Description("New status text, for example Service Unavailable")),
		mcp.WithArray("headers", mcp.Description("Replaces all response headers of the entry; omit to keep them. Content-Length and Content-Encoding are never replayed, so they need no update."),
			mcp.MaxItems(200),
			mcp.Items(map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "value": map[string]any{"type": "string"}}, "required": []string{"name", "value"}, "additionalProperties": false})),
		mcp.WithString("body", mcp.Description("New response body as text. Give body or body_base64, not both.")),
		mcp.WithString("body_base64", mcp.Description("New response body as standard base64, for binary or deliberately broken bytes")),
		mcp.WithString("mime_type", mcp.Description("New response MIME type; also updates an existing Content-Type header when headers is omitted")),
		mcp.WithNumber("time_ms", mcp.Min(0), mcp.Max(3600000), mcp.Description("New recorded duration in milliseconds, replayed only by mocks with latency_emulation")),
	)), patchTemplateEntryHandler)

	mcpServer.AddTool(withObjectOutput(tool("mocklet_upload_template_revision", "Upload template revision", mutating, false,
		append([]mcp.ToolOption{
			mcp.WithDescription("Replace all recorded traffic of a template with a new HAR, as a new revision. To change one response, mocklet_patch_template_entry is cheaper. " +
				"Existing mocks keep the revision they were created from. The result reports redaction_report."),
			mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
			redactSecretsOption(),
			redactHeadersOption(),
			matchingRulesOption("Rules are not carried over: omit them and the new revision has no rules, even if the previous one had."),
		}, harSourceOptions()...)...,
	)), uploadTemplateRevisionHandler)

	mcpServer.AddTool(tool("mocklet_get_template_openapi", "Get template OpenAPI", readOnly, true,
		mcp.WithDescription("Generate an OpenAPI 3.0 document describing the endpoints recorded in a template, for example to write a typed client against a mock."),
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
				"Use it for HARs too large to pass as har_content; it also keeps the HAR out of the conversation. "+
				"The link expires in 15 minutes. Pass the returned upload_id to a tool that takes a HAR.", harUploads.MaxBytes)),
			mcp.WithRawOutputSchema(json.RawMessage(`{"type":"object","properties":{"upload_id":{"type":"string"},"upload_url":{"type":"string"},"method":{"type":"string"},"max_bytes":{"type":"integer"},"expires_at":{"type":"string"},"command":{"type":"string"}},"required":["upload_id","upload_url","method","max_bytes","expires_at"]}`)),
		), createUploadURLHandler)
	}

	mcpServer.AddTool(tool("mocklet_download_template_har", "Download template HAR", readOnly, true,
		mcp.WithDescription("Download the full HAR of a template's current revision. It can be large: prefer mocklet_validate_har on a local copy, "+
			"or the original file, when only entry indexes or paths are needed. "+secretsRedactedNote),
		mcp.WithString("template_public_id", mcp.Required(), mcp.Description("Template public ID")),
	), downloadTemplateHarHandler)
}

// secretsRedactedNote explains the secrets_redacted flag of mocks and
// template revisions to the model, so it neither misses unredacted secrets
// nor treats a redacted HAR as free of personal data.
const secretsRedactedNote = "secrets_redacted: false means the HAR was stored as recorded (redact_secrets=false, or the web app or extension setting Redact secrets before upload was off) " +
	"and may contain cookies, tokens and personal data; " +
	"true means values were replaced by field name, so personal data in free-text values (names inside display strings, card digits, account IDs) can remain."

// redactSecretsOption declares the redact_secrets argument of the tools that
// store a HAR.
func redactSecretsOption() mcp.ToolOption {
	return mcp.WithBoolean("redact_secrets",
		mcp.Description("Replace credentials, cookies and personal data in the HAR with [REDACTED] before storing it (default true). "+
			"The result's redaction_report lists the replaced fields by location and name. "+
			"Response values that are public identifiers, such as on-chain addresses under an address field, are kept. "+
			"Set false only when the replayed values must stay exactly as recorded and the HAR holds no real secrets."))
}

// redactHeadersOption declares the redact_headers argument of the tools that
// take redact_secrets.
func redactHeadersOption() mcp.ToolOption {
	return mcp.WithArray("redact_headers",
		mcp.Description("More header names whose values are redacted, besides the standard credential and personal-data names "+
			"(exact names, case-insensitive, e.g. [\"X-Grafana-Id\",\"X-Tenant\"]). Values shaped like a JSON Web Token are redacted whatever the name. "+
			"Needs redact_secrets true (the default). Not kept with a template revision."),
		mcp.MaxItems(maxRedactHeaders),
		mcp.Items(map[string]any{"type": "string", "minLength": 1, "maxLength": maxRedactHeaderNameLen}))
}

// latencyEmulationOption declares the latency_emulation argument of the
// mock-creating tools.
func latencyEmulationOption(defaultNote string) mcp.ToolOption {
	return mcp.WithBoolean("latency_emulation",
		mcp.Description("Replay each response after its recorded duration (HAR entry.time). "+defaultNote))
}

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
