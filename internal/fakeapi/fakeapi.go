// Package fakeapi is a minimal in-memory Mocklet API for tests and the CI
// conformance job. It accepts one service token and knows a few objects.
package fakeapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Token is the service token the fake API accepts.
const Token = "mst_fake_conformance"

// Handler returns the fake API.
func Handler() http.Handler {
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mock := map[string]any{"mock_id": "m_fake", "base_url": "https://m-fake.mocklet.test", "expires_at": "2030-01-01T00:00:00Z", "parent_mock_id": nil}
	mux.HandleFunc("GET /api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"items": []any{map[string]any{"id": "ws_fake", "name": "Fake", "current_user_role": "owner", "member_count": 1, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}}})
	})
	mux.HandleFunc("GET /api/v1/mocks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"items": []any{mock}})
	})
	mux.HandleFunc("GET /api/v1/mocks/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "m_fake" {
			writeJSON(w, 404, map[string]string{"code": "not_found", "message": "Mock not found"})
			return
		}
		writeJSON(w, 200, mock)
	})
	mux.HandleFunc("GET /api/v1/mocks/{id}/stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"mock": mock, "endpoints": []any{}})
	})
	mux.HandleFunc("POST /api/v1/mocks/file", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		writeJSON(w, 201, mock)
	})
	mux.HandleFunc("POST /api/v1/har/validate-file", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		writeJSON(w, 200, map[string]any{"valid": true, "errors": []any{}})
	})
	mux.HandleFunc("GET /api/v1/templates", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"items": []any{}})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") != Token {
			writeJSON(w, 401, map[string]string{"code": "unauthorized", "message": "Invalid token"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}
