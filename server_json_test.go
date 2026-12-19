package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestServerJSON(t *testing.T) {
	b, err := os.ReadFile("server.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Packages []struct {
			Identifier string `json:"identifier"`
			Transport  struct {
				Type string `json:"type"`
			} `json:"transport"`
		} `json:"packages"`
		Remotes []struct {
			Type    string `json:"type"`
			URL     string `json:"url"`
			Headers []struct {
				Name       string `json:"name"`
				IsRequired bool   `json:"isRequired"`
				IsSecret   bool   `json:"isSecret"`
			} `json:"headers"`
		} `json:"remotes"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Packages) != 1 || !strings.HasPrefix(doc.Packages[0].Identifier, "docker.io/mocklet/mcp:") || doc.Packages[0].Transport.Type != "stdio" {
		t.Fatalf("packages: %+v", doc.Packages)
	}
	if len(doc.Remotes) != 1 || doc.Remotes[0].Type != "streamable-http" || doc.Remotes[0].URL != "https://mcp.mocklet.io/mcp" {
		t.Fatalf("remotes: %+v", doc.Remotes)
	}
	h := doc.Remotes[0].Headers
	if len(h) != 1 || h[0].Name != "Authorization" || h[0].IsRequired || !h[0].IsSecret {
		t.Fatalf("remote headers: %+v", h)
	}
}
