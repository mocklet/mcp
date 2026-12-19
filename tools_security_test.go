package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRemoteToolsDeclareOAuth(t *testing.T) {
	remoteMode = true
	t.Cleanup(func() { remoteMode = false; newMCPServer() })
	s := newMCPServer()
	tools := s.ListTools()
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	for name, st := range tools {
		b, _ := json.Marshal(st.Tool)
		got := string(b)
		if !strings.Contains(got, `"securitySchemes":[{"scopes":["mocklet:read"`) || !strings.Contains(got, `"type":"oauth2"`) {
			t.Fatalf("%s: %s", name, got)
		}
		write := strings.Contains(got, `"mocklet:write"`)
		if ro := st.Tool.Annotations.ReadOnlyHint; ro != nil && *ro == write {
			t.Fatalf("%s: readOnly=%v but write scope=%v", name, *ro, write)
		}
	}

	remoteMode = false
	for name, st := range newMCPServer().ListTools() {
		if st.Tool.Meta != nil {
			t.Fatalf("stdio tool %s has _meta", name)
		}
	}
}
