package main

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

const testDefect = `{"id":"d1","state":"draft","version":4,"fields":{"title":"Charges twice"},"document":{"description":"the whole text","steps":[]},
	"fix_status":"fixed","upstream":{"status":"fixed_released","fix_url":"https://github.com/acme/shop/pull/2","fixed_in":"v1.3.0","error":false},
	"created_by":{"display_name":"Ada","email":"ada@example.com"}}`

func TestReadDefects(t *testing.T) {
	query := ""
	contractAPI(t, "GET /api/v1/defects", http.StatusOK, `{"items":[`+strings.Repeat(testDefect+",", 24)+testDefect+`]}`, func(r *http.Request) { query = r.URL.RawQuery })
	text := callTool(t, listDefectsHandler, map[string]any{"workspace": "personal", "state": "draft", "severity": "high", "fix_status": "fixed", "label": "pay", "query": "twice"})
	if strings.Count(text, "Charges twice") != 20 || strings.Count(text, `"fixed_in": "v1.3.0"`) != 20 || !strings.Contains(text, `"total": 25`) || strings.Contains(text, "@example.com") {
		t.Errorf("list: %s", text)
	}
	if query != "workspace=personal&state=draft&severity=high&fix_status=fixed&label=pay&q=twice" {
		t.Errorf("filters: %s", query)
	}
	contractAPI(t, "GET /api/v1/defects", http.StatusOK, `{"items":[{"id":"d1"}]}`, nil)
	if text, isError := callToolResult(t, listDefectsHandler, map[string]any{"fix_status": "fixed"}); !isError || !strings.Contains(text, "too old for fix_status") {
		t.Errorf("a server without the filter: %s", text)
	}
	if text := callTool(t, listDefectsHandler, nil); !strings.Contains(text, `"total": 1`) {
		t.Errorf("a server without the filter, not asked for it: %s", text)
	}
	contractAPI(t, "GET /api/v1/defects/d1", http.StatusOK, testDefect, nil)
	for _, id := range []string{"d1", "https://app.mocklet.io/defects/d1#c=t1", "https://app.mocklet.io/defects/d1/edit"} {
		if text := callTool(t, getDefectHandler, map[string]any{"defect_id": id}); !strings.Contains(text, "the whole text") || !strings.Contains(text, `"fix_status": "fixed"`) || !strings.Contains(text, `"status": "fixed_released"`) || strings.Contains(text, "@example.com") {
			t.Errorf("get %s: %s", id, text)
		}
	}
	for _, address := range []string{"https://app.mocklet.io/contracts/c1", "https://app.mocklet.io/defects/d1?version=3"} {
		if text, isError := callToolResult(t, getDefectHandler, map[string]any{"defect_id": address}); !isError {
			t.Errorf("%s: %s", address, text)
		}
	}
	contractAPI(t, "GET /api/v1/defects/d1", http.StatusUnauthorized, `{"code":"defect_password_required","message":"It needs a password"}`, nil)
	if text, isError := callToolResult(t, getDefectHandler, map[string]any{"defect_id": "d1"}); !isError || !strings.Contains(text, "tools do not take") {
		t.Errorf("password: %s", text)
	}
	contractAPI(t, "GET /api/v1/defects/d1/export.md", http.StatusOK, "# Charges twice", nil)
	if text := callTool(t, exportDefectHandler, map[string]any{"defect_id": "d1"}); text != "# Charges twice" {
		t.Errorf("export: %s", text)
	}
}

// defectChanges answers each change with the next version and keeps what was sent.
func defectChanges(t *testing.T, patchStatus int) *[]string {
	t.Helper()
	var sent []string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = append(sent, r.Method+" "+r.URL.Path+" "+string(body))
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			w.WriteHeader(http.StatusCreated)
		case http.MethodPatch:
			w.WriteHeader(patchStatus)
		}
		_, _ = io.WriteString(w, testDefect)
	})
	return &sent
}

func TestCreateDefect(t *testing.T) {
	sent := defectChanges(t, http.StatusOK)
	text := callTool(t, createDefectHandler, map[string]any{"title": "Charges twice", "labels": []any{"pay"}, "workspace_id": "w1", "document": map[string]any{"steps": []any{
		map[string]any{"kind": "text", "markdown": "Look", "id": "s_1"},
		map[string]any{"kind": "mock", "name": "payments", "template_id": "t1", "revision_version": float64(2), "settings": map[string]any{"ttl_seconds": float64(60)}},
	}}})
	if strings.Contains(text, "the whole text") || !strings.Contains(text, `"version": 4`) {
		t.Errorf("result: %s", text)
	}
	want := `POST /api/v1/defects {"document":{"description":"","steps":[{"id":"s_1","kind":"text","markdown":"Look"},` +
		`{"id":"s_2","kind":"mock","name":"payments","revision_version":2,"settings":{"fault_rules":[],"latency_emulation":false,"sequence_mode":"cycle","ssl_enabled":true,"ttl_seconds":60},"template_id":"t1"}]},` +
		`"labels":["pay"],"title":"Charges twice","workspace_id":"w1"}`
	id := regexp.MustCompile(`s_[a-z0-9]{12}`)
	if len(*sent) != 1 || id.ReplaceAllString((*sent)[0], "s_2") != want {
		t.Errorf("sent %v, want %s", *sent, want)
	}
	for name, args := range map[string]map[string]any{
		"no title":       {},
		"document text":  {"title": "A", "document": "text"},
		"steps no list":  {"title": "A", "document": map[string]any{"steps": "text"}},
		"step no object": {"title": "A", "document": map[string]any{"steps": []any{"text"}}},
		"settings":       {"title": "A", "document": map[string]any{"steps": []any{map[string]any{"kind": "mock", "settings": "none"}}}},
	} {
		if text, isError := callToolResult(t, createDefectHandler, args); !isError {
			t.Errorf("%s: %s", name, text)
		}
	}
	if len(*sent) != 1 {
		t.Errorf("a wrong request was sent: %v", *sent)
	}
}

func TestUpdateDefect(t *testing.T) {
	sent := defectChanges(t, http.StatusOK)
	callTool(t, updateDefectHandler, map[string]any{"defect_id": "d1", "base_version": float64(3), "fixed_in": "", "document": map[string]any{"description": "New"}})
	want := []string{
		`PUT /api/v1/defects/d1/content {"base_version":3,"document":{"description":"New","steps":[]}}`,
		`PATCH /api/v1/defects/d1 {"base_version":4,"fixed_in":""}`,
	}
	if got, _ := json.Marshal(*sent); string(got) != mustJSON(t, want) {
		t.Errorf("sent %s", got)
	}
	defectChanges(t, http.StatusConflict)
	text, isError := callToolResult(t, updateDefectHandler, map[string]any{"defect_id": "d1", "base_version": float64(3), "title": "B", "document": map[string]any{}})
	if !isError || !strings.Contains(text, "saved as version 4") {
		t.Errorf("half a change: %s", text)
	}
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, testDefect)
	})
	text, isError = callToolResult(t, updateDefectHandler, map[string]any{"defect_id": "d1", "base_version": float64(3), "title": "B", "document": map[string]any{}})
	if !isError || !strings.Contains(text, "not known whether") {
		t.Errorf("a lost answer: %s", text)
	}
	for _, args := range []map[string]any{{"defect_id": "d1", "title": "B"}, {"defect_id": "d1", "base_version": float64(3)}} {
		if text, isError := callToolResult(t, updateDefectHandler, args); !isError {
			t.Errorf("%v: %s", args, text)
		}
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSpawnDefectMocks(t *testing.T) {
	mock := func(name, more string) string {
		return `{"step_id":"s_` + name + `","name":"` + name + `","env_name":"` + strings.ToUpper(name) + `_URL","template_name":"T","revision_version":1,"matching_rules":{},` +
			`"settings":{"ttl_seconds":60,"ssl_enabled":true,"latency_emulation":false,"sequence_mode":"cycle","fault_rules":[]},` + more + `}`
	}
	run := `{"defect_id":"d1","title":"A","version":7,"mocks":[` + strings.Join([]string{
		mock("new", `"recording_gone":false,"cloud":{"available":true,"reasons":[]}`),
		mock("old", `"recording_gone":false,"cloud":{"available":true,"reasons":[]}`),
		mock("full", `"recording_gone":false,"cloud":{"available":true,"reasons":[]}`),
		mock("gone", `"recording_gone":true,"cloud":{"available":false,"reasons":[]}`),
		mock("local", `"recording_gone":false,"cloud":{"available":false,"reasons":[{"code":"response_set","text":"computes response fields"}]}`),
	}, ",") + `]}`
	var spawned []string
	useTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, run)
			return
		}
		spawned = append(spawned, r.URL.String())
		status, answer := http.StatusCreated, `{"step_id":"s_new","mock_id":"m1","base_url":"https://m1.example.com","expires_at":"2026-12-30T10:00:00Z"}`
		switch {
		case strings.Contains(r.URL.Path, "s_old"):
			status, answer = http.StatusOK, strings.ReplaceAll(answer, "m1", "m2")
		case strings.Contains(r.URL.Path, "s_full"):
			status, answer = http.StatusTooManyRequests, `{"code":"mock_limit","message":"Too many mocks"}`
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	})
	text := callTool(t, spawnDefectMocksHandler, map[string]any{"defect_id": "d1"})
	for _, want := range []string{"2 of 5 mocks run", `"env_name": "NEW_URL"`, "https://m1.example.com", "https://m2.example.com", "Too many mocks", "recording was deleted", "because it computes response fields."} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %s", want, text)
		}
	}
	if len(spawned) != 3 || spawned[0] != "/api/v1/defects/d1/steps/s_new/spawn?version=7" {
		t.Errorf("spawned %v", spawned)
	}
	spawned = nil
	callTool(t, spawnDefectMocksHandler, map[string]any{"defect_id": "d1", "only": []any{"old"}})
	if len(spawned) != 1 {
		t.Errorf("only one was asked for: %v", spawned)
	}
	for _, only := range []any{[]any{"none"}, "old", []any{float64(1)}, []any{}} {
		if text, isError := callToolResult(t, spawnDefectMocksHandler, map[string]any{"defect_id": "d1", "only": only}); !isError || len(spawned) != 1 {
			t.Errorf("only %v: %s", only, text)
		}
	}
}
