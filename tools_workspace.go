package main

import (
	"context"
	"net/http"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/client"
	"mocklet-mcp/internal/principal"
)

// workspaceListOutput is the structured result of mocklet_list_workspaces.
type workspaceListOutput struct {
	Items []client.Workspace `json:"items"`
}

func listWorkspacesHandler(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	resp, err := apiClient.ListWorkspacesWithResponse(ctx)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	out := workspaceListOutput{Items: resp.JSON200.Items}
	if out.Items == nil {
		out.Items = []client.Workspace{}
	}
	return structuredResult(out), nil
}

// whoamiWorkspace is a workspace in the mocklet_whoami result.
type whoamiWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// whoamiOutput is the structured result of mocklet_whoami.
type whoamiOutput struct {
	Auth       string            `json:"auth"`
	TokenID    string            `json:"token_id,omitempty"`
	UserID     string            `json:"user_id,omitempty"`
	ClientID   string            `json:"client_id,omitempty"`
	Scopes     []string          `json:"scopes,omitempty"`
	CanWrite   bool              `json:"can_write"`
	Workspaces []whoamiWorkspace `json:"workspaces"`
}

// whoamiHandler describes the credentials in use. The Mocklet API has no
// identity endpoint that accepts service tokens, so the identity comes from
// the credential itself and the API call (list workspaces) proves it works.
func whoamiHandler(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	p := currentPrincipal(ctx)
	resp, err := apiClient.ListWorkspacesWithResponse(ctx)
	if err != nil {
		return requestError(err), nil
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return formatError(resp.StatusCode(), resp.Body), nil
	}
	out := whoamiOutput{
		Auth:       p.Kind,
		TokenID:    p.TokenID,
		UserID:     p.UserID,
		ClientID:   p.ClientID,
		Scopes:     p.Scopes,
		CanWrite:   p.CanWrite(),
		Workspaces: []whoamiWorkspace{},
	}
	for _, ws := range resp.JSON200.Items {
		out.Workspaces = append(out.Workspaces, whoamiWorkspace{ID: ws.Id, Name: ws.Name, Role: string(ws.CurrentUserRole)})
	}
	return structuredResult(out), nil
}

// currentPrincipal returns the caller of an HTTP request, or the identity of
// the static stdio credentials.
func currentPrincipal(ctx context.Context) *principal.Principal {
	if p := principal.From(ctx); p != nil {
		return p
	}
	return staticPrincipal(staticToken)
}

// staticPrincipal describes the token configured for stdio mode.
func staticPrincipal(token string) *principal.Principal {
	if token == "" {
		return &principal.Principal{Kind: principal.KindNone, Key: "anonymous"}
	}
	p := &principal.Principal{Kind: principal.KindServiceToken, UpstreamToken: token}
	if id, ok := principal.ServiceTokenID(token); ok {
		p.TokenID = id
		p.Key = "token:" + id
	}
	return p
}

// workspaceIDArg returns the optional workspace_id argument, or nil for the personal scope.
func workspaceIDArg(request mcp.CallToolRequest) *string {
	value := strings.TrimSpace(request.GetString("workspace_id", ""))
	if value == "" {
		return nil
	}
	return &value
}
