package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/client"
)

// maxFaultRules is the most rules one mock takes (FaultRules in the contract).
const maxFaultRules = 50

// faultActionTypes are the actions the cloud accepts. tls_handshake_fail is
// in the contract too but always rejected there, so it is answered locally.
var faultActionTypes = []string{"reset", "close", "truncate", "drip", "stall", "hang", "delay", "status"}

// tlsFaultNote is the one place that explains where TLS handshake faults work.
const tlsFaultNote = "tls_handshake_fail is not available on Mocklet Cloud mocks: TLS ends at the edge before the mock runtime. " +
	"Use the local mocklet CLI (next release after 0.12.0) with the same rules in a file: mocklet mock serve HAR --tls --fault-rules-file FILE, or mocklet replay HAR --fault-rules-file FILE -- COMMAND (or --listen ADDR); " +
	"locally, socket faults are real (TCP reset, no 502). See https://docs.mocklet.io/guides/testing/network-faults#tls-handshake-failures."

// faultCallSchema is one member of match.nth.
var faultCallSchema = map[string]any{"anyOf": []any{
	map[string]any{"type": "integer", "minimum": 1},
	map[string]any{"type": "object", "additionalProperties": false, "required": []string{"from"},
		"properties": map[string]any{"from": map[string]any{"type": "integer", "minimum": 1}, "to": map[string]any{"type": "integer", "minimum": 1}}},
}}

// faultRuleItemSchema is the JSON Schema of one rule, with the parameters
// each action takes, so a model can build rules without reading the docs.
var faultRuleItemSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"description":          "Exactly one of action and actions.",
	"properties": map[string]any{
		"match": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"description":          "Which requests the rule counts; omitted fields match any request, and every field that is set must match. At most one of path, path_prefix, path_glob; nth or every, not both.",
			"properties": map[string]any{
				"method":      map[string]any{"type": "string", "description": "HTTP method, case-insensitive"},
				"path":        map[string]any{"type": "string", "description": "Exact path without query, starting with / (also path_prefix and path_glob), for example /api/pay"},
				"path_prefix": map[string]any{"type": "string", "description": "Path prefix, for example /api/"},
				"path_glob":   map[string]any{"type": "string", "description": "Path pattern; * matches within one segment, for example /api/*/tx"},
				"query":       map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Query parameters that must all be present with these values"},
				"entry_index": map[string]any{"type": "integer", "minimum": 0, "maximum": 1000000, "description": "Zero-based HAR entry index, as in matching_rules and mocklet_validate_har: selects requests that match the request key recorded at this entry (every call of that key, whichever variant it gets; a miss never). For several operations on one path (GraphQL, JSON-RPC). Mocks created before entry indexes were stored refuse it: create the mock again"},
				"body_parameters": map[string]any{"type": "object", "maxProperties": 20, "additionalProperties": map[string]any{"type": "string"}, "propertyNames": map[string]any{"minLength": 1},
					"description": `Top-level body fields that must all have these values. A form body (application/x-www-form-urlencoded) is compared by field (any value of a repeated field may match); any other body must be a JSON object, whose members compare as a string by its value, a number/true/false/null by its JSON text ({"id":"1"} matches 1 and "1"); object and array members never match. Multipart, empty and over 10 MiB bodies never match. Example: {"operationName":"Checkout"}`},
				"headers": map[string]any{"type": "object", "maxProperties": 20, "description": `Request headers that must all match: the exact value (case-sensitive; any value of a repeated header may match), or {"absent": true} for requests without the header. Names are case-insensitive; Host and connection headers are refused. mocklet_get_mock returns the values: use test credentials. Example: {"Authorization":"Bearer revoked-token"}`,
					"additionalProperties": map[string]any{"anyOf": []any{
						map[string]any{"type": "string"},
						map[string]any{"type": "object", "additionalProperties": false, "required": []string{"absent"}, "properties": map[string]any{"absent": map[string]any{"const": true}}},
					}}},
				"nth":   map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "items": faultCallSchema, "description": `1-based calls (counted by this rule) on which it fires: numbers and ranges, for example [1], [2,3], [{"from":9}] (from the 9th call on) or [{"from":9,"to":500}]`},
				"every": map[string]any{"type": "integer", "minimum": 1, "description": "Fire on every Nth counted call: 3 fires on calls 3, 6, 9"},
			},
		},
		"actions": map[string]any{
			"type": "array", "minItems": 1, "maxItems": 100,
			"items":       map[string]any{"type": "object", "required": []string{"type"}, "properties": map[string]any{"type": map[string]any{"type": "string", "enum": faultActionTypes}}},
			"description": `Instead of action: the faults of successive calls, each with the fields of action (phase included). The first call that nth or every selects (any counted call without them) gets the first one, and so on; after the last one the rule no longer fires, but it still counts and hides later rules. Example, 503, then 429, then normal answers: [{"type":"status","status":503},{"type":"status","status":429}]`,
		},
		"action": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"type"},
			"description":          "Parameters not listed for the action type are rejected.",
			"properties": map[string]any{
				"type": map[string]any{"type": "string", "enum": faultActionTypes,
					"description": "reset/close: drop the connection. hang: send nothing (duration_ms, default until the 300 s cap). truncate: cut the body (bytes, declare_full_length). " +
						"drip: send the body slowly (duration_ms default 10000, chunk_bytes default 1; the first chunk comes after duration_ms divided by the number of chunks, not at once). " +
						"stall: send status, headers and the first bytes (bytes, default 0) or the first Server-Sent Events (after_events) at once, then nothing for duration_ms (default until the 300 s cap), then close (default) or continue with the rest (then). " +
						"delay: answer late (duration_ms required). status: answer with status, headers, body instead of the recording."},
				"phase": map[string]any{"type": "string", "enum": []string{"before_match", "on_response"},
					"description": "before_match: the request never reaches the service (no response chosen, sequence not advanced). on_response: the request is matched as usual (when it matches a recording, the sequence advances and it counts as a hit; a miss keeps its 404), then the answer is lost or damaged. " +
						"Default before_match for reset, close, hang; on_response for the others. status takes both: with before_match the service refuses the call without processing it (a 503 that is safe to retry); truncate, drip, stall and delay allow only on_response."},
				"delay_ms":            map[string]any{"type": "integer", "minimum": 0, "maximum": 300000, "description": "Wait before the action; delay_ms + duration_ms at most 300000"},
				"duration_ms":         map[string]any{"type": "integer", "minimum": 0, "maximum": 300000, "description": "hang, drip, delay; stall: length of the silence. To test a client timeout, make it longer than that timeout"},
				"bytes":               map[string]any{"type": "integer", "minimum": 0, "description": "truncate: body bytes sent before closing (default half). stall: body bytes sent before the silence (default 0). Never the whole body: at most all but the last byte"},
				"declare_full_length": map[string]any{"type": "boolean", "description": "truncate: send the full Content-Length (default) or false for chunked"},
				"after_events":        map[string]any{"type": "integer", "minimum": 1, "maximum": 10000, "description": "stall, instead of bytes: send the body up to the end of this Server-Sent Event (a blank line ends an event), then go silent. Pick fewer events than recorded: the last byte of the body is always held back"},
				"then":                map[string]any{"type": "string", "enum": []string{"close", "continue"}, "description": "stall: after the silence close the connection (default; the body stays short) or continue with the rest of the body"},
				"chunk_bytes":         map[string]any{"type": "integer", "minimum": 1, "maximum": 65536, "description": "drip: bytes per write"},
				"status":              map[string]any{"type": "integer", "minimum": 200, "maximum": 599, "description": "status: the status code (required)"},
				"headers":             map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "status: the only headers sent"},
				"body":                map[string]any{"type": "string", "description": "status: response body, at most 65536 bytes after decoding; sent verbatim and never redacted"},
				"body_from":           map[string]any{"type": "string", "enum": []string{"literal", "base64"}, "description": "status: how body is encoded (default literal)"},
			},
		},
	},
}

// faultRuleBriefSchema is the item schema on the create and spawn tools. The
// full schema is on mocklet_set_fault_rules only, to keep tools/list small.
var faultRuleBriefSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"match":   map[string]any{"type": "object"},
		"actions": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
		"action":  map[string]any{"type": "object", "required": []string{"type"}, "properties": map[string]any{"type": map[string]any{"type": "string", "enum": faultActionTypes}}},
	},
}

// faultRulesOption declares the fault_rules argument with the full item
// schema; faultRulesBriefOption with the short one.
func faultRulesOption(desc string, extra ...mcp.PropertyOption) mcp.ToolOption {
	return mcp.WithArray("fault_rules", append([]mcp.PropertyOption{mcp.Description(desc), mcp.MaxItems(maxFaultRules), mcp.Items(faultRuleItemSchema)}, extra...)...)
}

func faultRulesBriefOption(desc string) mcp.ToolOption {
	return mcp.WithArray("fault_rules", mcp.Description(desc), mcp.MaxItems(maxFaultRules), mcp.Items(faultRuleBriefSchema))
}

// faultRulesSummary is the compact result of the fault rule tools: rule
// bodies can be large and the caller sent them, so only counts come back.
type faultRulesSummary struct {
	MockID string  `json:"mock_id"`
	Rules  int     `json:"rules"`
	Calls  []int64 `json:"calls"`
	// Fired is absent when the server does not report it.
	Fired []int64 `json:"fired,omitempty"`
}

func summarizeFaultRules(mockID string, r *client.MockFaultRules) any {
	if r == nil {
		return nil
	}
	calls := r.Calls
	if calls == nil {
		calls = []int64{}
	}
	return faultRulesSummary{MockID: r.MockId, Rules: len(r.FaultRules), Calls: calls, Fired: r.Fired}
}

// faultRulesCreateNote is the short fault_rules description of the tools that
// create a mock; mocklet_set_fault_rules carries the full explanation.
const faultRulesCreateNote = "Optional network faults for this mock; mocklet_set_fault_rules describes every field and changes them later. " +
	"Example: the first POST /pay is processed but its answer is lost: " +
	`[{"match":{"method":"POST","path":"/pay","nth":[1]},"action":{"type":"reset","phase":"on_response"}}].`

// faultRulesArg reads the optional fault_rules argument and returns it as
// JSON for the API, or nil when absent. A JSON string holding the array is
// accepted too. The API validates the rules in full; this checks the shape
// and answers tls_handshake_fail without a round trip.
func faultRulesArg(request mcp.CallToolRequest, required bool) (json.RawMessage, *mcp.CallToolResult) {
	raw, ok := request.GetArguments()["fault_rules"]
	if !ok || raw == nil {
		if required {
			return nil, mcp.NewToolResultError("fault_rules is required: an array of rules, or [] to remove all rules")
		}
		return nil, nil
	}
	if text, isString := raw.(string); isString {
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			return nil, faultRulesError("it is not valid JSON")
		}
		raw = decoded
	}
	rules, ok := raw.([]any)
	if !ok {
		return nil, faultRulesError("it must be an array of rules")
	}
	if len(rules) > maxFaultRules {
		return nil, faultRulesError(fmt.Sprintf("at most %d rules are allowed (got %d)", maxFaultRules, len(rules)))
	}
	for i, r := range rules {
		rule, ok := r.(map[string]any)
		if !ok {
			return nil, faultRulesError(fmt.Sprintf("rule %d must be an object", i))
		}
		if errResult := checkFaultActions(i, rule); errResult != nil {
			return nil, errResult
		}
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return nil, faultRulesError(err.Error())
	}
	return b, nil
}

// checkFaultActions checks the action types of rule i.
func checkFaultActions(i int, rule map[string]any) *mcp.CallToolResult {
	field, actions := "action", []any{rule["action"]}
	if list, given := rule["actions"]; given && list != nil {
		if rule["action"] != nil {
			return faultRulesError(fmt.Sprintf("rule %d has both action and actions", i))
		}
		field = "actions[]"
		if actions, _ = list.([]any); len(actions) == 0 {
			return faultRulesError(fmt.Sprintf("rule %d: actions must be a non-empty array", i))
		}
	}
	for _, one := range actions {
		action, ok := one.(map[string]any)
		if !ok {
			return faultRulesError(fmt.Sprintf("rule %d has no %s object", i, field))
		}
		kind, _ := action["type"].(string)
		if kind == "tls_handshake_fail" {
			return mcp.NewToolResultError(fmt.Sprintf("fault_rules rule %d: %s", i, tlsFaultNote))
		}
		if !slices.Contains(faultActionTypes, kind) {
			return faultRulesError(fmt.Sprintf("rule %d: %s.type must be one of %s", i, field, strings.Join(faultActionTypes, ", ")))
		}
	}
	return nil
}

func faultRulesError(reason string) *mcp.CallToolResult {
	return mcp.NewToolResultError("fault_rules is invalid: " + reason +
		`. Expected [{"match": {"method": "POST", "path": "/pay", "nth": [1]}, "action": {"type": "reset", "phase": "on_response"}}].`)
}

func setFaultRulesHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}
	rules, errResult := faultRulesArg(request, true)
	if errResult != nil {
		return errResult, nil
	}
	body, err := json.Marshal(map[string]json.RawMessage{"fault_rules": rules})
	if err != nil {
		return requestError(err), nil
	}
	resp, err := apiClient.SetMockFaultRulesWithBodyWithResponse(ctx, mockID, "application/json", bytes.NewReader(body))
	if err != nil {
		return requestError(err), nil
	}
	if errResult := faultRulesStatusError(mockID, resp.StatusCode(), resp.Body); errResult != nil {
		return errResult, nil
	}
	heading := "Fault rules replaced; call counters start at zero"
	if string(rules) == "[]" {
		heading = "Fault rules removed"
	}
	return jsonResult(heading+" (mocklet_get_mock shows the rules)", summarizeFaultRules(mockID, resp.JSON200)), nil
}

func resetFaultCountersHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	mockID, errResult := requiredID(request, "mock_id")
	if errResult != nil {
		return errResult, nil
	}
	resp, err := apiClient.ResetMockFaultCountersWithResponse(ctx, mockID)
	if err != nil {
		return requestError(err), nil
	}
	if errResult := faultRulesStatusError(mockID, resp.StatusCode(), resp.Body); errResult != nil {
		return errResult, nil
	}
	return jsonResult("Fault rule counters reset; nth and every count from the next request", summarizeFaultRules(mockID, resp.JSON200)), nil
}

// faultRulesStatusError maps a non-200 answer of the fault rule endpoints.
func faultRulesStatusError(mockID string, status int, body []byte) *mcp.CallToolResult {
	if status == http.StatusOK {
		return nil
	}
	if status == http.StatusConflict {
		var apiErr struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Code == "mock_not_active" {
			return mcp.NewToolResultError(fmt.Sprintf("mock %s is expired or deleted; create a new one", mockID))
		}
	}
	return formatError(status, body)
}
