package main

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

// matchingParameterKinds are the matching rules that are lists of names,
// from MatchingParameters in the OpenAPI contract.
var matchingParameterKinds = []string{"headers", "query_parameters", "body_parameters", "body_paths", "multipart_parameters", "match_on"}

// The rules that are not lists of names.
const (
	anyBodyRule     = "body"
	anyQueryRule    = "query"
	exactBodyRule   = "exact_body"
	pathPatternRule = "path_pattern"
	afterRule       = "after"
	whenRule        = "when"
	setRule         = "set"

	maxWhenBytes = 1024
	maxSetFields = 20
	// maxSetTextBytes bounds a path and an expression of set.
	maxSetTextBytes = 1024
)

// matchingRulesOption declares the optional matching_rules argument of the
// tools that send a HAR to be stored.
func matchingRulesOption(extra string) mcp.ToolOption {
	names := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	params := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}}
	for _, kind := range matchingParameterKinds {
		params["properties"].(map[string]any)[kind] = names
	}
	params["properties"].(map[string]any)[anyBodyRule] = map[string]any{"type": "boolean"}
	params["properties"].(map[string]any)[anyQueryRule] = map[string]any{"type": "boolean"}
	params["properties"].(map[string]any)[exactBodyRule] = map[string]any{"type": "boolean"}
	params["properties"].(map[string]any)[pathPatternRule] = map[string]any{"type": "string"}
	params["properties"].(map[string]any)[afterRule] = map[string]any{"type": "integer", "minimum": 0}
	params["properties"].(map[string]any)[whenRule] = map[string]any{"type": "string", "minLength": 1, "maxLength": maxWhenBytes}
	params["properties"].(map[string]any)[setRule] = map[string]any{
		"type": "object", "minProperties": 1, "maxProperties": maxSetFields,
		"additionalProperties": map[string]any{"type": "string", "minLength": 1, "maxLength": maxSetTextBytes},
	}
	desc := "Optional rules for fields that change on every call (timestamps, nonces, request IDs, CSRF tokens). " +
		"A live request matches a recorded one only when its method, path, query and body are the same, so such fields make every replay miss; " +
		"the fields named here are left out when matching. " +
		`Shape: {"ignore": {"<HAR entry index>": {"query_parameters": [...], "headers": [...], "body_parameters": [...], "body_paths": ["items[].id"], "multipart_parameters": [...], "match_on": ["json.order.country"], "query": true, "body": true, "exact_body": true, "path_pattern": "/orders/*", "after": 1, "when": "request.json.amount > 1000", "set": {"id": "stableId(request.path)"}}}}; every field is optional. ` +
		"The key is the zero-based index of the entry in log.entries; body_parameters are top-level fields of a form (application/x-www-form-urlencoded) body or of a body that parses as a JSON object under any other Content-Type except multipart; multipart/form-data fields go in multipart_parameters. " +
		"body_paths leaves out fields of a JSON body at any depth, with [] for every element of a list: meta.request_id, alerts[].startsAt, [].id. Names are case-sensitive, and a name with special characters is written as [\"a.b\"].c. " +
		"JSON bodies are compared by meaning (white space, key order and number spelling do not count); exact_body: true compares bytes only and cannot be combined with other body rules. " +
		"match_on does the opposite: only these fields of the query and the body are compared (json.<path>, query.<name> or form.<name>, 1 to 16), whatever else the request contains. Use it when only a few fields select the response; it cannot be combined with any other rule about the query or the body, and every field must be in the recorded request and not redacted. Entries with more fields are tried first, all of them after the entries that compare the whole body. " +
		"body: true leaves the whole body out: the entry answers any body (webhook receivers), after the entries that compare it. " +
		"query: true does so with the query: the entry answers any query, after the entries that compare it. " +
		"path_pattern makes the entry answer every path it matches, after the entries with the path itself: * stands for any characters except /, and the pattern must match the recorded path. Use it for ids in paths. " +
		"after makes the entry answer only after the entry with that index has answered in the same session, for state such as an order that is paid only after POST /pay: record GET /order both times and give the second one after: <index of POST /pay>. " +
		"Of several entries for the same request the one whose awaited entry answered last wins; until then the entry without after answers, or the request misses with after_not_reached when there is none. It can be combined with every other rule, but not with browser replay or one mock per domain. The state is one per session, not one per order or user: requests with the same X-Mocklet-Session header share it, and so do all requests without the header. mocklet_restart_mock clears it. " +
		"when is a condition on the request in a small part of CEL (Common Expression Language); the entry answers only requests for which it is true, before the entries without when, in HAR order. Use it when a range or a combination of values selects the response, such as 402 above a limit. " +
		"The other rules of the entry still compare the request with the recording, so give body: true (or query: true, query_parameters, path_pattern) for what may differ. Variables: request.method, request.path, request.segments[0], request.query.<name>, request.headers['x-plan'] (lower case), request.json.<path>. " +
		"Allowed: == != < <= > >=, in ['a','b'], startsWith('a') with a constant on one side; && || !; has(request.json.a); int(request.query.page); request.json.items.exists(i, i.sku == 'A1') and all. No arithmetic, regular expressions or other functions. " +
		"A comparison with a missing field is an error, also with !=, and a condition that ends in an error is not true. It must be true for the entry's own recorded request and must not depend on a redacted value; at most 1024 bytes each and 100 different ones (16 KiB) in one recording. A miss because of it has the reason when_false; a JSON body above 1 MiB or a very long list gives 413 condition_too_complex. " +
		"set computes fields of the entry's JSON response for every request, such as {\"id\": \"'pay_' + stableId(request.headers['idempotency-key'])\", \"created_at\": \"now\"}. It works only in the local CLI: store it in a template (mocklet_create_template, mocklet_upload_template_revision) and give the user the command `mocklet mock serve --template <template id>`. mocklet_create_mock, mocklet_spawn_mock and share links refuse it with local_only_rules, so use it only when the client needs such values and runs where the CLI can run. " +
		"A name is the path of a field that the recorded response has (id, data[0].id), at most 20 per entry; a value is an expression with all of when, and now (the time of the request), baseUrl (the address of the mock), stableId(text) (16 hex digits, the same for the same text), string, size, + - * and a ? b : c. An expression that fails, for example because a header is missing, answers 500 dynamic_response_failed. " +
		`Example: {"ignore": {"0": {"query_parameters": ["_ts"]}, "3": {"body_parameters": ["nonce"]}}}. ` +
		"See https://docs.mocklet.io/concepts/matching."
	if extra != "" {
		desc += " " + extra
	}
	return mcp.WithObject("matching_rules",
		mcp.Description(desc),
		mcp.Properties(map[string]any{
			"ignore": map[string]any{
				"type":                 "object",
				"description":          "HAR entry index (as a string, \"0\" for the first entry) to the request fields ignored for that entry",
				"additionalProperties": params,
			},
		}),
		mcp.AdditionalProperties(false),
	)
}

// matchingRulesArg reads and checks the optional matching_rules argument and
// returns it as JSON for the API, or nil when it is absent. A JSON string
// holding the object is accepted too, for clients that send objects as text.
func matchingRulesArg(request mcp.CallToolRequest) (json.RawMessage, *mcp.CallToolResult) {
	raw, ok := request.GetArguments()["matching_rules"]
	if !ok || raw == nil {
		return nil, nil
	}
	if text, isString := raw.(string); isString {
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			return nil, matchingRulesError("it is not valid JSON")
		}
		raw = decoded
	}
	rules, ok := raw.(map[string]any)
	if !ok {
		return nil, matchingRulesError("it must be an object")
	}
	for key := range rules {
		if key != "ignore" {
			return nil, matchingRulesError(fmt.Sprintf("unknown field %q; only \"ignore\" is supported", key))
		}
	}
	ignore, ok := rules["ignore"].(map[string]any)
	if !ok {
		return nil, matchingRulesError("\"ignore\" must be an object keyed by HAR entry index")
	}
	for index, value := range ignore {
		if n, err := strconv.Atoi(index); err != nil || n < 0 || strconv.Itoa(n) != index {
			return nil, matchingRulesError(fmt.Sprintf("key %q in \"ignore\" is not a HAR entry index (0, 1, 2, ...)", index))
		}
		params, ok := value.(map[string]any)
		if !ok {
			return nil, matchingRulesError(fmt.Sprintf("ignore[%q] must be an object", index))
		}
		for kind, names := range params {
			if kind == anyBodyRule || kind == anyQueryRule || kind == exactBodyRule {
				if _, ok := names.(bool); !ok {
					return nil, matchingRulesError(fmt.Sprintf("ignore[%q].%s must be true or false", index, kind))
				}
				continue
			}
			if kind == pathPatternRule {
				if pattern, ok := names.(string); !ok || !strings.HasPrefix(pattern, "/") || !strings.Contains(pattern, "*") {
					return nil, matchingRulesError(fmt.Sprintf(`ignore[%q].path_pattern must be a path with *, like "/orders/*"`, index))
				}
				continue
			}
			if kind == afterRule {
				if n, ok := names.(float64); !ok || n < 0 || n != math.Trunc(n) || strconv.Itoa(int(n)) == index {
					return nil, matchingRulesError(fmt.Sprintf("ignore[%q].after must be the index of another HAR entry (0, 1, 2, ...)", index))
				}
				continue
			}
			if kind == whenRule {
				if text, ok := names.(string); !ok || text == "" || len(text) > maxWhenBytes {
					return nil, matchingRulesError(fmt.Sprintf("ignore[%q].when must be a condition of 1 to %d bytes, for example request.json.amount > 1000", index, maxWhenBytes))
				}
				continue
			}
			if kind == setRule {
				if !validSet(names) {
					return nil, matchingRulesError(fmt.Sprintf("ignore[%q].set must be an object with 1 to %d fields of the response and an expression of 1 to %d bytes for each, for example {\"id\": \"stableId(request.path)\"}", index, maxSetFields, maxSetTextBytes))
				}
				continue
			}
			if !slices.Contains(matchingParameterKinds, kind) {
				return nil, matchingRulesError(fmt.Sprintf("ignore[%q] has unknown field %q; use %s, query, body, exact_body, path_pattern, after, when, set", index, kind, strings.Join(matchingParameterKinds, ", ")))
			}
			list, ok := names.([]any)
			if ok && kind == "match_on" && len(list) == 0 {
				return nil, matchingRulesError(fmt.Sprintf("ignore[%q].match_on must name at least one field", index))
			}
			if !ok {
				return nil, matchingRulesError(fmt.Sprintf("ignore[%q].%s must be an array of names", index, kind))
			}
			for _, name := range list {
				if s, ok := name.(string); !ok || strings.TrimSpace(s) == "" {
					return nil, matchingRulesError(fmt.Sprintf("ignore[%q].%s must contain only non-empty strings", index, kind))
				}
			}
		}
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return nil, matchingRulesError(err.Error())
	}
	return b, nil
}

func validSet(value any) bool {
	fields, ok := value.(map[string]any)
	if !ok || len(fields) == 0 || len(fields) > maxSetFields {
		return false
	}
	for path, expression := range fields {
		text, ok := expression.(string)
		if !ok || text == "" || len(text) > maxSetTextBytes || path == "" || len(path) > maxSetTextBytes {
			return false
		}
	}
	return true
}

func matchingRulesError(reason string) *mcp.CallToolResult {
	return mcp.NewToolResultError("matching_rules is invalid: " + reason + `. Expected {"ignore": {"0": {"query_parameters": ["timestamp"]}}}.`)
}
