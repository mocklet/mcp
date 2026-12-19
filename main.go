package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/mark3labs/mcp-go/server"
	"mocklet-mcp/client"
	"mocklet-mcp/internal/principal"
)

// defaultAPIURL is the hosted Mocklet API, used when MOCKLET_API_URL is unset.
const defaultAPIURL = "https://mocklet.io"

var (
	apiClient *client.ClientWithResponses
	mcpServer *server.MCPServer

	// staticToken is MOCKLET_SERVICE_TOKEN, used in stdio mode.
	staticToken string

	// version is set at build time with -ldflags "-X main.version=...".
	version = "dev"
)

func main() {
	flags := flag.NewFlagSet("mocklet-mcp", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	transport := flags.String("transport", envOr("MCP_TRANSPORT", "stdio"), "transport: stdio or http")
	listen := flags.String("listen", "", "HTTP listen address (http transport; default MCP_LISTEN or :8087)")
	showVersion := flags.Bool("version", false, "print the version and exit")
	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stderr)
			flags.Usage()
			return
		}
		// Earlier versions took no arguments, and some client configs pass
		// extra ones: keep ignoring what is not understood.
		fmt.Fprintf(os.Stderr, "mocklet-mcp: ignoring arguments: %v\n", err)
	}
	if *showVersion {
		fmt.Println(version)
		return
	}

	switch *transport {
	case "stdio":
		runStdio()
	case "http":
		if err := runHTTP(*listen); err != nil {
			fmt.Fprintf(os.Stderr, "mocklet-mcp: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "mocklet-mcp: unknown transport %q (use stdio or http)\n", *transport)
		os.Exit(2)
	}
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func runStdio() {
	staticToken = os.Getenv("MOCKLET_SERVICE_TOKEN")
	if staticToken == "" {
		fmt.Fprintf(os.Stderr, "Warning: MOCKLET_SERVICE_TOKEN is not set\n")
	}

	c, err := newAPIClient(apiURL(), nil)
	if err != nil {
		log.Fatalf("Failed to create API client: %v", err)
	}
	apiClient = c
	mcpServer = newMCPServer()

	fmt.Fprintf(os.Stderr, "Starting Mocklet MCP Server...\n")
	if err := server.ServeStdio(mcpServer); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}

func apiURL() string {
	if u := os.Getenv("MOCKLET_API_URL"); u != "" {
		return u
	}
	return defaultAPIURL
}

// newAPIClient returns a Mocklet API client that authenticates each request
// as the principal in its context, or with the static stdio token.
func newAPIClient(baseURL string, httpClient *http.Client) (*client.ClientWithResponses, error) {
	opts := []client.ClientOption{client.WithRequestEditorFn(authorizeRequest)}
	if host := apiHost(); host != "" {
		opts = append(opts, client.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			req.Host = host
			return nil
		}))
	}
	if httpClient != nil {
		opts = append(opts, client.WithHTTPClient(httpClient))
	}
	return client.NewClientWithResponses(baseURL, opts...)
}

// apiHost is MOCKLET_API_HOST: the Host header for API requests when
// MOCKLET_API_URL is an internal address (self-hosted all-in-one serves the
// API only for its public domain).
func apiHost() string {
	return strings.TrimSpace(os.Getenv("MOCKLET_API_HOST"))
}

func authorizeRequest(ctx context.Context, req *http.Request) error {
	token := staticToken
	if p := principal.From(ctx); p != nil {
		token = p.UpstreamToken
		if p.ClientIP != "" {
			req.Header.Set("X-Real-IP", p.ClientIP)
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return nil
}

// newMCPServer builds the MCP server with all tools and prompts.
func newMCPServer(opts ...server.ServerOption) *server.MCPServer {
	base := []server.ServerOption{
		server.WithTitle("Mocklet"),
		server.WithWebsiteURL("https://docs.mocklet.io/integrations/mcp"),
		server.WithToolCapabilities(false),
		server.WithPromptCapabilities(false),
		server.WithInstructions(serverInstructions),
		server.WithRecovery(),
	}
	s := server.NewMCPServer("mocklet-mcp", version, append(base, opts...)...)
	mcpServer = s
	registerTools()
	registerPrompts()
	return s
}

// serverInstructions is sent to clients on initialize and server/discover.
// It states facts about Mocklet only; it gives the model no commands.
const serverInstructions = "Mocklet turns recorded HTTP traffic (HAR files) into hosted API mocks. " +
	"A mock is a temporary HTTPS server with its own base URL that replays the recorded responses; it expires after its TTL (default 1 hour, at most 365 days) unless extended. " +
	"A template is a stored HAR from which new mocks can be spawned; templates keep revisions. " +
	"Mocks and templates belong to your personal scope or to a shared workspace, where your role (owner, editor or viewer) limits what you can change. " +
	"Each mock and template revision reports secrets_redacted: false means its HAR was stored as recorded and may contain cookies, tokens and personal data; " +
	"true means values were replaced by field name only, so personal data in free-text values (names inside display strings, card digits, account IDs) can remain. " +
	"Documentation: https://docs.mocklet.io/integrations/mcp"
