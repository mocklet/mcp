package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

// optionalBoolArg reads an optional boolean argument. It returns nil when the
// argument is absent or null. "true" and "false" strings are accepted for
// clients that send every value as text; anything else is a tool error.
func optionalBoolArg(request mcp.CallToolRequest, name string) (*bool, *mcp.CallToolResult) {
	raw, ok := request.GetArguments()[name]
	if !ok || raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case bool:
		return &v, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true":
			t := true
			return &t, nil
		case "false":
			f := false
			return &f, nil
		}
	}
	return nil, mcp.NewToolResultError(fmt.Sprintf("%s must be true or false (got %#v)", name, raw))
}

// optionalIntArg reads an optional whole-number argument within [lo, hi].
func optionalIntArg(request mcp.CallToolRequest, name string, lo, hi int) (*int, *mcp.CallToolResult) {
	raw, ok := request.GetArguments()[name]
	if !ok || raw == nil {
		return nil, nil
	}
	var f float64
	switch v := raw.(type) {
	case float64:
		f = v
	case int:
		f = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return nil, intArgError(name, raw, lo, hi)
		}
		f = parsed
	default:
		return nil, intArgError(name, raw, lo, hi)
	}
	if f != float64(int(f)) || f < float64(lo) || f > float64(hi) {
		return nil, intArgError(name, raw, lo, hi)
	}
	n := int(f)
	return &n, nil
}

func intArgError(name string, raw any, lo, hi int) *mcp.CallToolResult {
	return mcp.NewToolResultError(fmt.Sprintf("%s must be a whole number between %d and %d (got %#v)", name, lo, hi, raw))
}

// storeResultHeading summarizes the warnings and the redaction report of a
// create or upload result in one line, so they are not missed in the JSON.
func storeResultHeading(base string, v any) string {
	return resultHeading(base, v, true)
}

// patchResultHeading is storeResultHeading for an entry patch, which takes
// its redaction setting from the template revision and has no
// redact_secrets argument.
func patchResultHeading(base string, v any) string {
	return resultHeading(base, v, false)
}

func resultHeading(base string, v any, suggestOptOut bool) string {
	b, err := json.Marshal(v)
	if err != nil {
		return base
	}
	var fields struct {
		Warnings        []string `json:"warnings"`
		RedactionReport *struct {
			Total           int `json:"total"`
			EntriesAffected int `json:"entries_affected"`
			ResponseValues  int `json:"response_values"`
		} `json:"redaction_report"`
	}
	if json.Unmarshal(b, &fields) != nil {
		return base
	}
	var notes []string
	if n := len(fields.Warnings); n > 0 {
		notes = append(notes, fmt.Sprintf("%s in warnings: some entries may not match as recorded", plural(n, "HAR warning", "HAR warnings")))
	}
	if r := fields.RedactionReport; r != nil && r.Total > 0 {
		note := fmt.Sprintf("redaction replaced %s in %s", plural(r.Total, "value", "values"), plural(r.EntriesAffected, "entry", "entries"))
		if r.ResponseValues > 0 {
			note += fmt.Sprintf(", %d of them in responses", r.ResponseValues)
		}
		note += " (redaction_report lists the fields"
		if suggestOptOut {
			note += "; redact_secrets=false keeps recorded values"
		}
		notes = append(notes, note+")")
	}
	if len(notes) == 0 {
		return base
	}
	return base + "; " + strings.Join(notes, "; ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
