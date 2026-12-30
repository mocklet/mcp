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
// It states facts about Mocklet and which tool serves which task; it gives
// the model no commands. Keep it short: clients put it into the model's context.
const serverInstructions = "Mocklet turns recorded HTTP traffic (HAR files) into hosted API mocks. " +
	"A mock is a temporary HTTPS server with its own base_url that replays the recorded responses; it expires after its TTL (default 1 hour, at most 365 days) unless extended. " +
	"A template is a stored HAR with revisions from which new mocks are spawned. " +
	"Mocks and templates belong to your personal scope or to a shared workspace, where your role (owner, editor or viewer) limits what you can change.\n\n" +
	"Tools by task:\n" +
	"- Replay a recording once: mocklet_create_mock. Unsure about a HAR: mocklet_validate_har (creates nothing; lists entries by index, with warnings).\n" +
	"- Repeatable tests or CI: mocklet_create_template once (or reuse one from mocklet_list_templates), then mocklet_spawn_mock for each run.\n" +
	"- Requests miss (the mock answers 404): mocklet_get_mock_stats; hints and unmatched_top name the cause and the fix, summary_only=true with endpoints=problems is the cheapest call; " +
	"stats are written in batches, so a request can take up to about 5 s to show up after it was answered: read them about 5 s after the workload ends, or poll; " +
	"mocklet_get_unmatched_request shows the field-level diff of one miss. Fix with matching_rules on a new mock or template revision.\n" +
	"- Change one recorded response (error status, broken body, slow answer): mocklet_patch_template_entry, then mocklet_spawn_mock; running mocks keep their revision. " +
	"Replace the whole recording: mocklet_upload_template_revision.\n" +
	"- Between test runs: mocklet_restart_mock resets response sequences to the first recorded variant and what the rule after waits for. Keep a mock: mocklet_extend_mock. Clean up: mocklet_delete_mock.\n" +
	"- Recorded latency: latency_emulation on create or spawn. Defaults differ: mocklet_create_mock replays without latency unless latency_emulation=true; " +
	"a template's default_latency_emulation is true unless set to false, and mocklet_spawn_mock uses it when latency_emulation is omitted.\n" +
	"- Network faults (dropped connections, hangs, cut or slow bodies, error statuses on chosen calls): fault_rules on create or spawn, or mocklet_set_fault_rules on a running mock; " +
	"mocklet_reset_fault_counters between runs (mocklet_restart_mock does not reset them). Phase before_match = request never processed; on_response = matched and processed as usual, then the answer is lost. " +
	"Through Mocklet Cloud, dropped connections and hangs are expected to reach clients as 502 (524 after about 100 s). " +
	"tls_handshake_fail is not available in the cloud (TLS ends at the edge); use the local CLI: mocklet mock serve --tls --fault-rules-file, or mocklet replay --fault-rules-file.\n" +
	"- API contracts (OpenAPI documents that people agree on): mocklet_list_contracts, mocklet_get_contract and mocklet_list_contract_comments read them, mocklet_create_contract makes one from an OpenAPI document, a HAR or a template. " +
	"mocklet_propose_contract_change proposes the next version, which people approve in the web app or the CLI. mocklet_spawn_contract_mock starts a mock that checks requests against the contract.\n" +
	"- Defects (pages with a bug, and the mocks and calls that reproduce it): mocklet_list_defects, mocklet_get_defect and mocklet_export_defect (Markdown for an issue) read them, mocklet_spawn_defect_mocks starts their mocks. " +
	"mocklet_create_defect makes a draft from templates, mocklet_update_defect changes it; who can open a defect is decided by a person in the web app.\n\n" +
	"Matching: a request matches a recorded entry when the method, path, query (HAR queryString), body and the presence of an Authorization header agree. " +
	"Values that change per call (timestamps, nonces, request ids) need ignore rules in matching_rules, keyed by the entry's zero-based index. " +
	"JSON bodies are compared by meaning: white space, key order and number spelling do not count, every value and list order do (exact_body: true compares bytes only). Other bodies are compared byte for byte. " +
	"Ignore rules leave out body fields: body_paths name fields of a JSON body at any depth (meta.request_id, alerts[].startsAt); body_parameters apply to application/x-www-form-urlencoded bodies (parsed as a form) " +
	"and to bodies that parse as a JSON object under any other Content-Type except multipart; multipart_parameters apply to multipart/form-data fields; body: true accepts any body, query: true any query. match_on ([\"json.order.country\"]) compares only the named fields of the query and the body. path_pattern (\"/orders/*\") accepts any path it matches, for ids in paths. after (an entry index) lets the entry answer only after that entry has answered in the same session (X-Mocklet-Session header, or all requests without it), for state such as an order that is paid after POST /pay. when (\"request.json.amount > 1000\") is a condition on the request in a small part of CEL, for responses that depend on a range or a combination of values. set ({\"id\": \"stableId(request.path)\"}) computes fields of the response, but only in the local CLI: templates with it have local_only: true, cannot be spawned or shared, and are served with `mocklet mock serve --template <id>`. " +
	"A compressed request body (Content-Encoding gzip, deflate, br, zstd, snappy) is decoded before it is compared. " +
	"Identical requests recorded several times, also when their JSON is only spelled differently, answer in recorded order (sequence_mode cycle or stick_last).\n" +
	"JSON-RPC: calls usually share one method and path, so the body selects the response. A response echoes the request's JSON-RPC id automatically; " +
	"requests whose ids differ from the recording still need body_parameters [\"id\"] in the ignore rules of each entry, and entries with a batch body_paths [\"[].id\"].\n\n" +
	"Redaction: HARs are redacted by default (redact_secrets=true); create and upload results carry redaction_report with the replaced fields. " +
	"secrets_redacted=false on a mock or revision means its HAR was stored as recorded and may contain cookies, tokens and personal data; " +
	"true means values were replaced by field name, along with JSON Web Tokens and further copies of a replaced credential of 8 or more characters in the same body; personal data in free-text values (names inside display strings, card digits, account IDs) can remain.\n\n" +
	"Cost: results are read in full, so stats default here to 20 grouped history entries; include_body only when request bodies matter. " +
	"mocklet_download_template_har returns the whole HAR. mocklet_list_mocks is paged with cursor; mocklet_list_templates returns at most 100.\n" +
	"Documentation: https://docs.mocklet.io/integrations/mcp"
