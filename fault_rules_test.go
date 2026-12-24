package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mocklet-mcp/client"
)

const resetOnFirstPay = `[{"action":{"phase":"on_response","type":"reset"},"match":{"method":"POST","nth":[1],"path":"/pay"}}]`

func TestSetFaultRules(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotMethod, gotPath, gotBody = r.Method, r.URL.Path, string(b)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "gone") {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"mock_not_active","message":"Mock is not active"}`))
			return
		}
		_, _ = w.Write([]byte(`{"mock_id":"m1","fault_rules":[],"calls":[0]}`))
	})

	// A JSON string is accepted like an array, and unknown action parameters
	// are passed on for the API to judge.
	text := callTool(t, setFaultRulesHandler, map[string]any{"mock_id": "m1", "fault_rules": resetOnFirstPay})
	if gotMethod != http.MethodPut || gotPath != "/api/v1/mocks/m1/fault_rules" || gotBody != `{"fault_rules":`+resetOnFirstPay+`}` {
		t.Fatalf("request = %s %s %s", gotMethod, gotPath, gotBody)
	}
	if !strings.Contains(text, "counters start at zero") {
		t.Errorf("result = %s", text)
	}

	// stall and its parameters reach the API as given.
	const stall = `[{"action":{"after_events":2,"duration_ms":30000,"then":"continue","type":"stall"}}]`
	callTool(t, setFaultRulesHandler, map[string]any{"mock_id": "m1", "fault_rules": stall})
	if gotBody != `{"fault_rules":`+stall+`}` {
		t.Fatalf("stall request = %s", gotBody)
	}

	const sequence = `[{"actions":[{"status":503,"type":"status"},{"type":"reset"}],"match":{"headers":{"X-Try":{"absent":true}},"nth":[1,{"from":9}]}}]`
	callTool(t, setFaultRulesHandler, map[string]any{"mock_id": "m1", "fault_rules": sequence})
	if gotBody != `{"fault_rules":`+sequence+`}` {
		t.Fatalf("sequence request = %s", gotBody)
	}

	text = callTool(t, setFaultRulesHandler, map[string]any{"mock_id": "m1", "fault_rules": []any{}})
	if gotBody != `{"fault_rules":[]}` || !strings.HasPrefix(text, "Fault rules removed") {
		t.Errorf("clear: body %s, result %s", gotBody, text)
	}

	if text, isErr := callToolResult(t, setFaultRulesHandler, map[string]any{"mock_id": "gone", "fault_rules": []any{}}); !isErr || !strings.Contains(text, "expired or deleted") {
		t.Errorf("409: %v %s", isErr, text)
	}

	gotPath = ""
	for name, rules := range map[string]any{
		"missing":                nil,
		"not an array":           map[string]any{"action": map[string]any{"type": "reset"}},
		"bad JSON":               `[{`,
		"no action":              []any{map[string]any{"match": map[string]any{}}},
		"both":                   []any{map[string]any{"action": map[string]any{"type": "reset"}, "actions": []any{map[string]any{"type": "reset"}}}},
		"no actions":             []any{map[string]any{"actions": []any{}}},
		"unknown type in a list": []any{map[string]any{"actions": []any{map[string]any{"type": "reset"}, map[string]any{"type": "explode"}}}},
		"tls in a list":          []any{map[string]any{"actions": []any{map[string]any{"type": "tls_handshake_fail"}}}},
		"unknown type":           []any{map[string]any{"action": map[string]any{"type": "explode"}}},
		"tls in cloud":           []any{map[string]any{"action": map[string]any{"type": "tls_handshake_fail"}}},
		"too many rules": func() []any {
			r := make([]any, 51)
			for i := range r {
				r[i] = map[string]any{"action": map[string]any{"type": "close"}}
			}
			return r
		}(),
	} {
		args := map[string]any{"mock_id": "m1"}
		if rules != nil {
			args["fault_rules"] = rules
		}
		text, isErr := callToolResult(t, setFaultRulesHandler, args)
		if !isErr {
			t.Errorf("%s: want a tool error, got %s", name, text)
		}
		if name == "tls in cloud" && !strings.Contains(text, "local mocklet CLI") {
			t.Errorf("tls error does not point to the CLI: %s", text)
		}
	}
	if gotPath != "" {
		t.Errorf("invalid rules reached the API: %s", gotPath)
	}
}

func TestResetFaultCounters(t *testing.T) {
	var gotMethod, gotPath string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"mock_id":"m1","fault_rules":[],"calls":[]}`))
	})
	callTool(t, resetFaultCountersHandler, map[string]any{"mock_id": "m1"})
	if gotMethod != http.MethodPost || gotPath != "/api/v1/mocks/m1/fault_rules/reset_counters" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
}

// Servers before 2026-12-24 do not report fired.
func TestFaultRulesSummaryFired(t *testing.T) {
	body := ""
	useTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	body = `{"mock_id":"m1","fault_rules":[{"action":{"type":"reset"}}],"calls":[3],"fired":[0]}`
	if text := callTool(t, resetFaultCountersHandler, map[string]any{"mock_id": "m1"}); !strings.Contains(strings.Join(strings.Fields(text), ""), `"fired":[0]`) {
		t.Errorf("fired is missing: %s", text)
	}
	body = `{"mock_id":"m1","fault_rules":[],"calls":[3]}`
	if text := callTool(t, resetFaultCountersHandler, map[string]any{"mock_id": "m1"}); strings.Contains(text, "fired") {
		t.Errorf("fired is made up: %s", text)
	}
}

func TestGetMockShowsFiredCounters(t *testing.T) {
	const mock = `{"mock_id":"m1","fault_rules":[{"action":{"type":"reset"}},{"action":{"type":"close"}}],"fault_rule_calls":[3,5]`
	body := ""
	useTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	body = mock + `,"fault_rule_fired":[2,0]}`
	if text := callTool(t, getMockHandler, map[string]any{"mock_id": "m1"}); !strings.Contains(strings.Join(strings.Fields(text), ""), `"fault_rule_fired":[2,0]`) {
		t.Errorf("fault_rule_fired is missing: %s", text)
	}
	body = mock + `}`
	if text := callTool(t, getMockHandler, map[string]any{"mock_id": "m1"}); strings.Contains(text, "fault_rule_fired") {
		t.Errorf("fault_rule_fired is made up: %s", text)
	}
}

func TestFaultRulesOnCreateAndSpawn(t *testing.T) {
	harPath := filepath.Join(t.TempDir(), "test.har")
	if err := os.WriteFile(harPath, []byte(`{"log":{"entries":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var parts map[string][2]string
	var spawnBody string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/mocks/file" {
			parts = multipartParts(t, r)
		} else {
			b, _ := io.ReadAll(r.Body)
			spawnBody = string(b)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"mock_id":"m1"}`))
	})

	callTool(t, createMockHandler, map[string]any{"har_file_path": harPath, "fault_rules": resetOnFirstPay})
	if p := parts["fault_rules"]; p[0] != "application/json" || p[1] != resetOnFirstPay {
		t.Errorf("fault_rules part = %q", p)
	}
	callTool(t, createMockHandler, map[string]any{"har_file_path": harPath})
	if _, ok := parts["fault_rules"]; ok {
		t.Error("fault_rules part sent although not given")
	}

	callTool(t, spawnMockHandler, map[string]any{"template_public_id": "tpl_1", "sequence_mode": "stick_last", "fault_rules": resetOnFirstPay})
	if spawnBody != `{"fault_rules":`+resetOnFirstPay+`,"sequence_mode":"stick_last"}` {
		t.Errorf("spawn body = %s", spawnBody)
	}
	if text, isErr := callToolResult(t, spawnMockHandler, map[string]any{"template_public_id": "tpl_1", "fault_rules": []any{map[string]any{"action": map[string]any{"type": "tls_handshake_fail"}}}}); !isErr || !strings.Contains(text, "not available on Mocklet Cloud") {
		t.Errorf("tls on spawn: %v %s", isErr, text)
	}
}

func TestFaultRuleSchemaHasStall(t *testing.T) {
	action := faultRuleItemSchema["properties"].(map[string]any)["action"].(map[string]any)["properties"].(map[string]any)
	if types := action["type"].(map[string]any)["enum"].([]string); !slices.Contains(types, "stall") {
		t.Fatalf("full schema types = %v", types)
	}
	if after := action["after_events"].(map[string]any); after["minimum"] != 1 || after["maximum"] != 10000 {
		t.Errorf("after_events = %v", after)
	}
	if then := action["then"].(map[string]any)["enum"].([]string); !slices.Equal(then, []string{"close", "continue"}) {
		t.Errorf("then = %v", then)
	}
	brief := faultRuleBriefSchema["properties"].(map[string]any)["action"].(map[string]any)["properties"].(map[string]any)
	if types := brief["type"].(map[string]any)["enum"].([]string); !slices.Contains(types, "stall") {
		t.Errorf("brief schema types = %v", types)
	}
}

// mocklet_get_mock returns the mock through the generated client: stall
// parameters must survive the round trip.
func TestGeneratedClientKeepsStallParameters(t *testing.T) {
	const rule = `{"action":{"after_events":2,"duration_ms":30000,"then":"continue","type":"stall"}}`
	var decoded client.FaultRule
	if err := json.Unmarshal([]byte(rule), &decoded); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != rule {
		t.Fatalf("round trip = %s", encoded)
	}
}

func TestFaultRuleSchemaHasSelectors(t *testing.T) {
	match := faultRuleItemSchema["properties"].(map[string]any)["match"].(map[string]any)["properties"].(map[string]any)
	if entry := match["entry_index"].(map[string]any); entry["minimum"] != 0 || entry["maximum"] != 1000000 {
		t.Errorf("entry_index = %v", entry)
	}
	if entry := match["entry_index"].(map[string]any); entry["type"] != "integer" {
		t.Errorf("entry_index type = %v", entry["type"])
	}
	body := match["body_parameters"].(map[string]any)
	if body["type"] != "object" || body["maxProperties"] != 20 {
		t.Errorf("body_parameters = %v", body)
	}
	if values := body["additionalProperties"].(map[string]any); values["type"] != "string" {
		t.Errorf("body_parameters values = %v", values)
	}
	if names := body["propertyNames"].(map[string]any); names["minLength"] != 1 {
		t.Errorf("body_parameters names = %v", names)
	}
}

func TestGeneratedClientKeepsSelectors(t *testing.T) {
	// entry_index 0 is a real entry and must not be dropped as empty.
	const rule = `{"action":{"type":"reset"},"match":{"body_parameters":{"operationName":"Checkout"},"entry_index":0}}`
	var decoded client.FaultRule
	if err := json.Unmarshal([]byte(rule), &decoded); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != rule {
		t.Fatalf("round trip = %s", encoded)
	}
}
