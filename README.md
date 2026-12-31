# Mocklet MCP Server

Mocklet MCP Server is a [Model Context Protocol (MCP)](https://modelcontextprotocol.io/) server that allows AI assistants (such as Claude Desktop, Cursor, Windsurf, Zed, etc.) to natively interact with the [Mocklet](https://mocklet.io) API mocking platform.

With this server, an AI assistant can seamlessly upload HAR files, create templates, and spawn disposable (ephemeral) mock servers out-of-the-box for autonomous frontend prototyping and E2E testing.

Full documentation: [docs.mocklet.io/integrations/mcp](https://docs.mocklet.io/integrations/mcp) (setup per client) and the [tool reference](https://docs.mocklet.io/reference/mcp).

## Open Source & Repositories

Mocklet components are developed in GitLab, with read-only mirrors maintained on GitHub for integrations and releases.

| Component | Origin (GitLab) | Mirror (GitHub) |
|-----------|-----------------|-----------------|
| **MCP Server** | [keystr0ke/mocklet-mcp](https://gitlab.com/keystr0ke/mocklet-mcp/) | [mocklet/mcp](https://github.com/mocklet/mcp) |
| **Zed Extension** | [keystr0ke/mocklet-zed](https://gitlab.com/keystr0ke/mocklet-zed/) | [mocklet/mcp-zed](https://github.com/mocklet/mcp-zed) |

---

## Why use this?

- **Autonomous Test Generation:** The AI can independently spin up a mock server from a HAR file, write Cypress/Playwright tests to verify UI, and then tear down the mock.
- **Frontend Prototyping:** The AI agent can create a realistic backend from a Mocklet template in milliseconds and immediately start developing the dashboard or UI.
- **API Debugging:** Get mock usage statistics (hits/misses) and debug missing routes directly within the chat interface with your AI.

---

## 🛠 Installation

### Quick install (recommended)
The [`scripts/install.sh`](scripts/install.sh) script downloads the latest release binary for your OS/architecture and registers it with your client in one step:

```bash
curl -fsSL https://gitlab.com/keystr0ke/mocklet-mcp/-/raw/main/scripts/install.sh | bash -s -- claude --token "your_service_token_here"
curl -fsSL https://gitlab.com/keystr0ke/mocklet-mcp/-/raw/main/scripts/install.sh | bash -s -- codex  --token "your_service_token_here"
curl -fsSL https://gitlab.com/keystr0ke/mocklet-mcp/-/raw/main/scripts/install.sh | bash -s -- agy    --token "your_service_token_here"
```

Supports Linux and macOS (amd64/arm64). It picks up `MOCKLET_API_URL`/`MOCKLET_SERVICE_TOKEN` from the environment too, and falls back to printing the manual config snippet if the target client's CLI isn't found on `PATH`. See the client-specific sections below if you'd rather configure things by hand, or need Windows/Cursor/Zed.

### MCP Registry and Docker
The server is listed in the [official MCP Registry](https://registry.modelcontextprotocol.io) as **`io.mocklet/mcp`**, so clients that install servers from the registry can add it by name. It ships as a multi-architecture image (linux/amd64, linux/arm64) on Docker Hub as `mocklet/mcp`, mirrored to `ghcr.io/mocklet/mcp` and signed with [cosign](https://github.com/sigstore/cosign) (`cosign verify --key cosign.pub mocklet/mcp:<version>`, with [`cosign.pub`](cosign.pub) from this repository):

```bash
docker run -i --rm -e MOCKLET_SERVICE_TOKEN="your_service_token_here" mocklet/mcp
```

For clients configured with JSON:

```json
{
  "mcpServers": {
    "mocklet": {
      "command": "docker",
      "args": ["run", "-i", "--rm", "-e", "MOCKLET_SERVICE_TOKEN", "mocklet/mcp"],
      "env": { "MOCKLET_SERVICE_TOKEN": "your_service_token_here" }
    }
  }
}
```

### Requirements (build from source)
- [Go](https://go.dev/) version 1.26 or newer.

### Build from source
Clone the repository and build the binary:

```bash
git clone https://gitlab.com/keystr0ke/mocklet-mcp.git
cd mocklet-mcp
go mod tidy
go build -o mocklet-mcp .
```

This will create an executable `mocklet-mcp` binary in the current directory. Make sure to note the absolute path to this file (e.g., `/home/user/coding/mocklet-mcp/mocklet-mcp`), as you will need it to configure your clients.

---

## ⚙️ Configuration (Environment Variables)

The server requires the following environment variables to function properly:

| Variable | Description | Example |
| --- | --- | --- |
| `MOCKLET_API_URL` | The base URL of your Mocklet API. If omitted, defaults to `https://mocklet.io`; set it only for a self-hosted Mocklet. | `https://mocklet.example.com` |
| `MOCKLET_SERVICE_TOKEN` | Service token (Bearer Token) for Mocklet API authentication. | `mst_...` |

---

## 🚀 Client Setup

### Claude Desktop
Open your Claude Desktop configuration file (usually located at `~/Library/Application Support/Claude/claude_desktop_config.json` on macOS or `%APPDATA%\Claude\claude_desktop_config.json` on Windows) and add the `mcpServers` section:

```json
{
  "mcpServers": {
    "mocklet": {
      "command": "/absolute/path/to/mocklet-mcp",
      "args": [],
      "env": {
        "MOCKLET_API_URL": "https://mocklet.io",
        "MOCKLET_SERVICE_TOKEN": "your_service_token_here"
      }
    }
  }
}
```
*Restart Claude Desktop after modifying the file.*

### Claude Code (CLI)
```bash
claude mcp add mocklet -s user -e MOCKLET_API_URL="https://mocklet.io" -e MOCKLET_SERVICE_TOKEN="your_service_token_here" -- /absolute/path/to/mocklet-mcp
```
`scripts/install.sh claude` does this for you.

### Cursor
1. Go to **Settings > Features > MCP**.
2. Click **+ Add New MCP Server**.
3. Type: `command`
4. Name: `mocklet`
5. Command: `MOCKLET_API_URL="https://mocklet.io" MOCKLET_SERVICE_TOKEN="your_token" /absolute/path/to/mocklet-mcp`

### Google Antigravity (AGY)
Add the server to your MCP configuration file at `~/.gemini/config/mcp_config.json` (older installs may still use the legacy path `~/.gemini/antigravity-cli/mcp_config.json`):

```json
{
  "mcpServers": {
    "mocklet": {
      "command": "/absolute/path/to/mocklet-mcp",
      "args": [],
      "env": {
        "MOCKLET_API_URL": "https://mocklet.io",
        "MOCKLET_SERVICE_TOKEN": "your_service_token_here"
      }
    }
  }
}
```
*Restart AGY after saving the file.* `scripts/install.sh agy` does this for you.

### Codex CLI
Codex's config is TOML, not JSON. Either run:

```bash
codex mcp add mocklet --env MOCKLET_API_URL="https://mocklet.io" --env MOCKLET_SERVICE_TOKEN="your_service_token_here" -- /absolute/path/to/mocklet-mcp
```

or edit `~/.codex/config.toml` directly:

```toml
[mcp_servers.mocklet]
command = "/absolute/path/to/mocklet-mcp"
env = { MOCKLET_API_URL = "https://mocklet.io", MOCKLET_SERVICE_TOKEN = "your_service_token_here" }
```

### Cline / VS Code
If you are using the Cline (formerly Claude Dev) extension in VS Code, edit its MCP settings file (e.g. `~/Library/Application Support/Code/User/globalStorage/saoudrizwan.claude-dev/settings/cline_mcp_settings.json` on macOS):

```json
{
  "mcpServers": {
    "mocklet": {
      "command": "/absolute/path/to/mocklet-mcp",
      "args": [],
      "env": {
        "MOCKLET_API_URL": "https://mocklet.io",
        "MOCKLET_SERVICE_TOKEN": "your_service_token_here"
      }
    }
  }
}
```

### Zed IDE
For seamless integration with [Zed](https://zed.dev/), we recommend using the official Mocklet extension. You can find its source code and instructions in the [Mocklet Zed Extension Repository](https://github.com/mocklet/mcp-zed).

Alternatively, to configure the MCP server manually without the extension, open your settings file (`~/.config/zed/settings.json`) and add the `context_servers` block:

```json
{
  "context_servers": {
    "mocklet": {
      "command": "/absolute/path/to/mocklet-mcp",
      "args": [],
      "env": {
        "MOCKLET_API_URL": "https://mocklet.io",
        "MOCKLET_SERVICE_TOKEN": "your_service_token_here"
      }
    }
  }
}
```

*(Note: If you are using the Mocklet Zed Extension instead of manual config, put these variables inside a `"settings"` block instead of `"env"` and omit the `"command"`).*

---

## 🌐 Remote server (streamable HTTP)

The same binary serves MCP over streamable HTTP with `--transport http` (stdio stays the default). The hosted endpoint is `https://mcp.mocklet.io/mcp`; you can also run the server next to a self-hosted Mocklet.

```bash
MOCKLET_API_URL=http://mocklet:8080 \
MOCKLET_API_HOST=mocklet.example.com \
MCP_PUBLIC_URL=https://mocklet.example.com/mcp \
mocklet-mcp --transport http --listen :8087
```

- The server is stateless: protocol `2026-07-28` (no sessions) and `2025-11-25` clients are served on the same endpoint.
- Every request carries its own credentials in `Authorization: Bearer …`: a Mocklet service token (`mst_…`) or an OAuth access token from the Mocklet authorization server (when `OAUTH_ISSUER` is set). OAuth tokens are verified (ES256, issuer, audience = `MCP_PUBLIC_URL`, expiry, scope) and exchanged for a short-lived Mocklet token; they never reach the API. Tools that change data need the `mocklet:write` scope, otherwise the server answers `403` with `error="insufficient_scope"`. `MOCKLET_SERVICE_TOKEN` is ignored in HTTP mode. A token in the URL query is rejected with `400`.
- Without valid credentials the server answers `401` with `WWW-Authenticate: Bearer resource_metadata="…/.well-known/oauth-protected-resource/mcp"`; the protected resource metadata (RFC 9728) is served at that path and at `/.well-known/oauth-protected-resource`.
- `GET /healthz` is the health check; `GET /metrics` serves Prometheus metrics (only for direct peers on loopback or private addresses, never through a trusted proxy or with forwarding headers; use `MCP_METRICS_LISTEN` for a separate listener).
- Logs are JSON lines on stderr. Tokens, HAR content and signed URLs are never logged.
- HAR input: the remote server cannot read local files, so `har_file_path` exists only in stdio mode. HAR tools take exactly one of `har_content` (the HAR as a JSON string, up to `MCP_MAX_HAR_BYTES`) or `upload_id`. `mocklet_create_upload_url` returns a single-use link valid for 15 minutes (`curl -sS -T ./file.har "<upload_url>"`), bound to the credentials that created it; the upload is deleted once a tool hands it to Mocklet, and anything left is swept after `MCP_UPLOAD_TTL`. `mocklet_download_template_har` returns HAR files over 1 MB as a signed `/downloads/…` link.

| Variable | Default | Meaning |
| --- | --- | --- |
| `MOCKLET_API_URL` | `https://mocklet.io` | Mocklet API the tools call |
| `MOCKLET_API_HOST` | — | `Host` header sent with every API request (also in stdio mode). Set it when `MOCKLET_API_URL` is an internal address, e.g. `http://mocklet:8080` of a self-hosted all-in-one that serves the API only for its public domain |
| `MCP_LISTEN` | `:8087` | Listen address (`--listen` overrides) |
| `MCP_PUBLIC_URL` | `http://localhost:8087/mcp` | Public URL of the MCP endpoint; the OAuth resource identifier |
| `MCP_ANONYMOUS_DISCOVERY` | `false` | When `true`, requests without an `Authorization` header may run `server/discover`, `initialize`, `ping`, `tools/list`, `prompts/list` and notifications, so clients and directories can list the tools before sign-in. Every other method still answers `401` with the OAuth challenge; a request with an invalid token is always refused |
| `MCP_PUBLIC` | `false` | When `false`, responses carry `X-Robots-Tag: noindex` and `robots.txt` disallows everything |
| `OAUTH_ISSUER` | — | OAuth authorization server (`https://auth.mocklet.io`). Enables OAuth access tokens; announced in the resource metadata |
| `OAUTH_JWKS_URL` | `{issuer}/.well-known/jwks.json` | Where the ES256 signing keys are fetched (refetched on an unknown `kid`) |
| `MOCKLET_AUTH_INTERNAL_URL`, `MOCKLET_MCP_INTERNAL_TOKEN` | — | Internal token-exchange endpoint of the Mocklet auth service and its shared secret; required with `OAUTH_ISSUER` |
| `MCP_ALLOWED_HOSTS` | host of `MCP_PUBLIC_URL` | Accepted `Host` headers (loopback is always accepted); others get `403` |
| `MCP_ALLOWED_ORIGINS` | `https://claude.ai,https://claude.com,https://chatgpt.com` | Browser origins allowed to call the server; others get `403` |
| `MCP_TRUSTED_PROXIES` | — | Comma-separated CIDRs whose `X-Real-IP` is trusted as the client IP (forwarded to the API) |
| `MCP_RATE_LIMIT_RPS` | `20` | Requests per second per caller (burst ×2); `429` with `Retry-After` above it |
| `REDIS_ADDR`, `REDIS_PASSWORD` | — | Share rate limits between replicas; in-memory limits otherwise |
| `MCP_MAX_BODY_BYTES` | `8388608` | Largest request body (`413` above it) |
| `MCP_MAX_HAR_BYTES` | `5242880` | Largest HAR accepted through the remote server |
| `MCP_TOOL_TIMEOUT` | `55s` | Tool call timeout |
| `MCP_SSE_KEEPALIVE` | `25s` | Interval of `: ping` comments on streamed responses |
| `MCP_METRICS_LISTEN` | — | Separate listener for `/metrics` |
| `MCP_DOMAIN_VERIFICATION_PATH`, `MCP_DOMAIN_VERIFICATION_TOKEN` | — | Serve a plain-text domain verification token (ChatGPT) |
| `MCP_UPLOAD_STORAGE` | `memory` | Where uploaded and large downloaded HAR files live: `s3`, `filesystem` or `memory` (single process, testing) |
| `S3_ENDPOINT`, `S3_BUCKET`, `S3_REGION`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY` | — | S3-compatible bucket for `MCP_UPLOAD_STORAGE=s3` (same names as the Mocklet server) |
| `MCP_UPLOAD_PREFIX` | `mcp-uploads/` | Key prefix in the bucket; the sweeper only deletes under it, so it must not be empty |
| `MCP_UPLOAD_DIR` | `/data/uploads` | Directory for `MCP_UPLOAD_STORAGE=filesystem` (one replica) |
| `MCP_UPLOAD_TTL` | `24h` | Uploads and downloads older than this are deleted (sweep every 15 minutes) |
| `MCP_UPLOAD_HMAC_KEY` | random | At least 32 bytes; signs upload/download links. Set it when running more than one replica |
| `MCP_DEV_ANONYMOUS_SERVICE_TOKEN` | — | Testing only: token used for requests without credentials. Refused with `MCP_PUBLIC=true` |

See [SECURITY.md](SECURITY.md) for the threat model and how to report vulnerabilities.

## 🧰 Available Tools

Once connected, the AI assistant can use these tools. Every tool sets `readOnlyHint` and `destructiveHint` explicitly:

- read-only tools: `readOnlyHint: true`;
- tools that only create something new: `readOnlyHint: false`, `destructiveHint: false`;
- tools that change, replace or delete existing data: `destructiveHint: true`.

Which tool for which task:

| Task | Tools |
|---|---|
| Replay a recording once | `mocklet_create_mock` (check the HAR first with `mocklet_validate_har`) |
| Repeatable tests or CI | `mocklet_create_template` once, then `mocklet_spawn_mock` per run |
| Requests miss (404 from the mock) | `mocklet_get_mock_stats` (`hints`, `unmatched_top`), then `mocklet_get_unmatched_request` for one miss |
| Change one recorded response (503, broken body, slow) | `mocklet_patch_template_entry`, then `mocklet_spawn_mock` |
| Replace the whole recording | `mocklet_upload_template_revision` |
| Reset response sequences between runs | `mocklet_restart_mock` |
| Keep or remove a mock | `mocklet_extend_mock`, `mocklet_delete_mock` |
| Network faults (dropped connections, hangs, cut or slow bodies, error status on chosen calls) | `fault_rules` on create/spawn, `mocklet_set_fault_rules`, `mocklet_reset_fault_counters` between runs |
| Work with an API contract | `mocklet_get_contract`, `mocklet_propose_contract_change`, `mocklet_list_contract_comments`; `mocklet_create_contract` for a new one |
| A mock that checks requests against a contract | `mocklet_spawn_contract_mock` |
| Reproduce a bug from its page | `mocklet_get_defect`, then `mocklet_spawn_defect_mocks` |
| Write down how to reproduce a bug | `mocklet_create_template` for the recordings, then `mocklet_create_defect` and `mocklet_update_defect`; `mocklet_export_defect` for an issue |

Read-only:

- `mocklet_whoami` — Shows which credentials the server uses and the workspaces they can access.
- `mocklet_list_workspaces` — Lists the shared workspaces you belong to and your role in each.
- `mocklet_validate_har` — Checks a HAR file: entries (in `log.entries` order, so the position is the entry index), matching fields and warnings; creates nothing.
- `mocklet_list_mocks` — Lists active mocks (`limit` default 20, maximum 100; `cursor` for the next page).
- `mocklet_get_mock` — Gets one mock: base URL, expiry, settings and counters.
- `mocklet_get_mock_stats` — Gets hit/miss statistics, the top unmatched reasons and fix `hints` for a mock. Takes `summary_only`, `history_limit`, `group_misses`, `include_body` and `endpoints` (`all` by default, `problems` lists only endpoints with misses, faults or errors, `none` lists none; `endpoints_filter` in the result says how many were left out). `summary_only=true, endpoints=problems` is the cheapest call. **Defaults differ from the API** to keep results small for a model: `history_limit` 20 (API: 100) and `group_misses` true (API: false).
- `mocklet_get_unmatched_request` — Shows one unmatched request (by `unmatched_request_id` from stats history) with the field-level diff against the closest recorded entry; a UTF-8 body is returned as `body_text`.
- `mocklet_list_templates` — Lists templates (`limit` default 20, maximum 100).
- `mocklet_get_template_openapi` — Generates an OpenAPI 3.0 document for a template.
- `mocklet_download_template_har` — Downloads the HAR document of a template.
- `mocklet_list_contracts` — Lists the API contracts that you created, were invited to or can open through a workspace.
- `mocklet_get_contract` — Reads a contract with its OpenAPI document (`version` for an earlier version, `patch_id` for a proposal, `include_document=false` without the document).
- `mocklet_list_contract_comments` — Lists the comment threads of a contract (`state`: `open` by default, `resolved` or `all`; `limit` default 50, `offset`).
- `mocklet_list_defects` — Lists the defects that you created, were invited to or can open through a workspace (`workspace`, `state`, `severity`, `fix_status`, `label`, `query`; `limit` default 20, `offset`).
- `mocklet_get_defect` — Reads a defect with its description, steps, mocks and what became of its GitHub issue (`upstream`); `defect_id` can be the address of its page.
- `mocklet_export_defect` — Gets a defect as Markdown for an issue.

Creating data:

- `mocklet_create_mock` — Creates a temporary mock server from a HAR file.
- `mocklet_create_template` — Creates a reusable template from a HAR file.
- `mocklet_spawn_mock` — Creates a mock from an existing template.
- `mocklet_create_contract` — Creates an API contract; `source` is `openapi`, `har`, `template` or `empty`.
- `mocklet_spawn_contract_mock` — Creates a mock from a version or the open proposal of a contract. With `validation` `strict` (default) a request that differs from the contract gets `422`; with `lenient` it is only counted.
- `mocklet_create_defect` — Creates a defect as a draft. Only a person can publish it, in the web app.
- `mocklet_create_upload_url` — Creates a one-time link for uploading a large HAR file (remote server only).

Changing or deleting data:

- `mocklet_delete_mock` — Stops and deletes a mock.
- `mocklet_extend_mock` — Sets an active mock's lifetime to `ttl_seconds` from now (replaces, does not add to, the remaining time). Expired or deleted mocks cannot be revived. If the mock belongs to a cross-domain or browser-replay group, every member of the group gets the new expiry.
- `mocklet_restart_mock` — Resets a mock's response sequences to the first recorded variant (use it between test runs).
- `mocklet_patch_template_entry` — Changes the response of one template entry (`status`, `status_text`, `headers`, `body` or `body_base64`, `mime_type`, `time_ms`) as a new revision; matching rules are carried over, running mocks are unchanged. `base_version` guards against concurrent changes.
- `mocklet_set_fault_rules` — Replaces the network fault rules of a running mock (`[]` removes them) and resets their call counters. See below.
- `mocklet_reset_fault_counters` — Sets the fault rule counters back to zero and keeps the rules (`mocklet_restart_mock` does not reset them).
- `mocklet_upload_template_revision` — Replaces a template's behavior with a new HAR file.
- `mocklet_update_template` — Changes a template's name or description.
- `mocklet_delete_template` — Deletes a template with all its revisions.
- `mocklet_propose_contract_change` — Proposes a complete OpenAPI document as the next version of a contract. People approve it in the web app or with `mocklet contract approve`; there is no tool for that. `base_version` guards against concurrent changes, and `supersedes` replaces the open proposal.
- `mocklet_spawn_defect_mocks` — Starts the mocks of a defect in the cloud and returns their addresses; `not_started` says why the others need the CLI. A mock whose step was changed is replaced.
- `mocklet_update_defect` — Changes the fields or the whole document of a defect. `base_version` guards against concurrent changes.

List and get tools also return `structuredContent` with an `outputSchema`. API errors are reported with the status, the API error code and a hint.

`mocklet_create_mock`, `mocklet_list_mocks`, `mocklet_create_template` and `mocklet_list_templates` take an optional `workspace_id` (from `mocklet_list_workspaces`); without it they work in your personal scope.

`mocklet_create_mock` and `mocklet_spawn_mock` take an optional `sequence_mode` (`cycle` or `stick_last`) that controls how repeated identical requests walk through recorded response variants, and `latency_emulation` (replay the recorded `entry.time`); without them the server or template default applies. `mocklet_create_template` takes `default_latency_emulation`. The defaults differ: `mocklet_create_mock` replays without latency unless `latency_emulation=true`, while a template's `default_latency_emulation` is `true` unless set to `false`, so `mocklet_spawn_mock` replays recorded latency by default.

Stats are written in batches (by design): a request appears in `mocklet_get_mock_stats` up to about 5 s after it was answered. Read stats about 5 s after the workload finishes, or poll, before asserting on counts.

`mocklet_create_mock`, `mocklet_create_template` and `mocklet_upload_template_revision` take an optional `matching_rules` object that makes matching ignore fields which change on every call (timestamps, nonces, request IDs): `{"ignore": {"0": {"query_parameters": ["_ts"], "headers": [], "body_parameters": [], "body_paths": [], "multipart_parameters": []}}}`, keyed by the zero-based index of the HAR entry. JSON bodies are compared by meaning: white space, key order and the spelling of numbers do not count. `body_paths` leaves out fields of a JSON body at any depth (`meta.request_id`, `alerts[].startsAt`); `"exact_body": true` compares bytes only. `"match_on": ["json.order.country"]` does the opposite: only these fields of the query and the body are compared (`json.<path>`, `query.<name>`, `form.<name>`). `"body": true` leaves the whole request body out, so the entry answers any body, after the entries that compare it, and `"query": true` does the same with the query. `"path_pattern": "/orders/*"` makes the entry answer every path that the pattern matches, after the entries with the path itself (`*` stands for any characters except `/`). `"after": 1` makes the entry answer only after the entry with index 1 has answered in the same session, for example `GET /order` shows `paid` after `POST /pay`. `"when": "request.json.amount > 1000"` makes the entry answer only requests for which the condition is true, before the entries without one (a small part of the [Common Expression Language](https://cel.dev)); the other rules still apply, so it mostly comes with `"body": true`. `"set": {"id": "stableId(request.path)"}` computes fields of the JSON response for every request, but only in the CLI: a template with it cannot be started in the cloud, and `mocklet mock serve --template <id>` serves it. See [Matching](https://docs.mocklet.io/concepts/matching). A new uploaded revision keeps no rules from the previous one; a patched entry keeps them.

JSON-RPC upstreams: responses echo the request's JSON-RPC `id` automatically, but requests whose `id` differs from the recording still need `body_parameters: ["id"]` in the ignore rules of each entry. A batch is a JSON list, so it needs `body_paths: ["[].id"]` instead.

The same three tools take `redact_secrets` (default `true`): credentials, cookies and personal data are replaced with `[REDACTED]` before the HAR is stored, and the result carries a `redaction_report` (`total`, `entries_affected`, `response_values`, `fields` by location and name). Response values that are public identifiers, such as on-chain addresses under an `address` field, are kept. Pass `false` only when the replay needs the exact recorded values and the HAR holds no real secrets. `redact_headers` (a list of header names, at most 50; exact names, case-insensitive) redacts more headers, for example `X-Grafana-Id`; it needs `redact_secrets` true and is not kept with the template revision, so a later `mocklet_patch_template_entry` uses the standard rules only. Values shaped like a JSON Web Token (`eyJ…`) are redacted whatever the field name. Create results also list `warnings` (for example a `request.url` query that disagrees with `queryString`; matching uses `queryString`).

`mocklet_create_mock` and `mocklet_spawn_mock` also take `fault_rules`, an ordered list of `{"match": {...}, "action": {...}}` rules (at most 50). The first rule whose `match` (method, `path`/`path_prefix`/`path_glob`, `query`, `entry_index` = the zero-based HAR entry whose recorded request the call matches, `body_parameters` = top-level JSON object or form fields, `headers` = exact values or `{"absent": true}`) selects a request counts it and fires on the calls chosen by `nth` (numbers and ranges such as `{"from": 9}`) or `every`. `actions` instead of `action` lists the faults of successive calls, for example a `503`, then a `429`, then normal answers. `action.type` is `reset`, `close`, `hang`, `truncate`, `drip`, `stall`, `delay` or `status` (`stall` sends the status, headers and the first `bytes` or `after_events` Server-Sent Events, stays silent for `duration_ms`, then closes or, with `then: continue`, sends the rest); `phase` is `before_match` (the request never reached the service) or `on_response` (processed, then the answer is lost or damaged). `status` takes both phases: `before_match` is a refusal without processing, such as a `503` that is safe to retry. Through Mocklet Cloud, `reset`, `close` and `hang` reach clients as `502` from the edge (`524` after about 100 s). **`tls_handshake_fail` is not available on cloud mocks** (TLS ends at the edge); the tools refuse it and point to the local `mocklet` CLI: `mocklet mock serve HAR --tls --fault-rules-file FILE` or `mocklet replay HAR --fault-rules-file FILE -- COMMAND`, where every socket fault is real instead of a `502` from the edge. Templates store no fault rules; `mocklet_get_mock` shows a mock's rules, `fault_rule_calls` (how many calls each rule counted) and `fault_rule_fired` (on how many it fired; `0` means the fault has not happened since the rules were set or the counters reset). Paths in `match` start with `/`.

Mocks and template revisions report `secrets_redacted`. Redaction goes by field names, and also replaces JSON Web Tokens and further copies of a replaced credential of 8 or more characters in the same body; personal data in free-text values can remain; `false` means the HAR was stored as recorded.

## 💬 Built-in Prompts

The server also provides pre-configured prompts accessible in supported clients (like Claude) to automate popular tasks:
- **Spawn Dependency Mock**
- **Debug Mock Usage**
- **Generate Frontend with Mock Data**
- **Integration Testing Setup**
- **HAR Validation & Cleanup**
