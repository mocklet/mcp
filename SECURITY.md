# Security

## Reporting a vulnerability

Email **contact@mocklet.io** with "Security" in the subject, with a description and, if possible, a way to reproduce it. Please do not open a public issue for security problems. We answer within three working days and tell you when a fix is released.

Supported versions: the latest release of `mocklet-mcp` and the hosted server at `https://mcp.mocklet.io/mcp`.

## Threat model (remote server)

`mocklet-mcp --transport http` is an OAuth 2.1 resource server in front of the Mocklet API. It holds no user data of its own: HAR uploads are kept in object storage for at most `MCP_UPLOAD_TTL` (24 hours), and only until a tool has handed them to Mocklet.

### Assets

- Mocklet credentials of the caller: service tokens (`mst_…`), OAuth access tokens, the short-lived user JWT obtained by token exchange.
- The caller's mocks, templates and HAR recordings (may contain personal data or secrets from recorded traffic).
- The internal token-exchange secret (`MOCKLET_MCP_INTERNAL_TOKEN`) and the link-signing key (`MCP_UPLOAD_HMAC_KEY`).

### Trust boundaries

1. AI client (Claude, ChatGPT, IDE agents) → Cloudflare → gateway → MCP server. Everything in a request is untrusted.
2. MCP server → Mocklet management API (internal network). Management authorizes every operation again; the MCP server is not a policy decision point for workspaces or roles.
3. MCP server → auth internal listener (token exchange, never routed by the gateway).
4. MCP server → object storage (uploads under a dedicated prefix).

### Threats and mitigations

| Threat | Mitigation |
| --- | --- |
| Token theft from URLs or logs | Tokens are accepted only in `Authorization`; a token in the query string is rejected (`400`). Access logs record the path without the query, and the principal key (`token:<public id>` / `user:<id>`), never a token, HAR content or a signed URL. |
| Token passthrough / confused deputy | OAuth access tokens are verified (ES256, JWKS, `iss`, `aud` = this server's URL, `exp`/`nbf`, `typ`) and **never forwarded**: they are exchanged for a 5-minute user JWT over the internal listener. Only Mocklet's own service tokens are forwarded as-is. |
| Token from another resource or issuer | `aud` must equal `MCP_PUBLIC_URL`; `iss` must equal `OAUTH_ISSUER`; only `ES256` is accepted (no `none`/HS256 confusion). |
| Revoked grants keep working | The token exchange checks the grant on every cache miss; the user JWT is cached for at most 4 minutes, so revocation takes effect within 5 minutes. |
| Read-only grants changing data | Tools that change data need `mocklet:write`; without it the server answers `403 insufficient_scope` (step-up). Management enforces the same rule on the user JWT. |
| DNS rebinding, cross-site requests from browsers | `Host` allowlist and `Origin` allowlist (`403`); CORS only for allowed origins. |
| Abuse, brute force, resource exhaustion | Per-IP limit before authentication, 20 rps per caller after it (Redis-backed across replicas), 10 uploads per minute, 8 MiB request bodies, 5 MiB HAR, 55 s tool timeout, server read/write timeouts. |
| Upload link misuse | Links are HMAC-signed over method, id, expiry and an opaque owner tag; they expire after 15 minutes and are single use (create-only write). An `upload_id` only works for the credentials that created the link. Downloads use the same signature scheme. |
| Leftover HAR data | Uploads are deleted after a successful hand-off; a sweeper deletes anything older than `MCP_UPLOAD_TTL` under `MCP_UPLOAD_PREFIX`. |
| Prompt injection through tool metadata | Tool descriptions and server instructions state facts only and give the model no commands. Tool results are user data. |
| Exposure of internal endpoints | `/metrics` is hidden from requests that came through the gateway (or served on `MCP_METRICS_LISTEN`); the token-exchange listener is not routed publicly and requires a constant-time-compared secret. |
| Internal addresses in errors | Transport errors returned to clients omit the internal API URL. |
| Anonymous discovery | `MCP_ANONYMOUS_DISCOVERY=true` serves only `server/discover`, `initialize`, `ping`, `tools/list`, `prompts/list` and notifications without a token, limited per client IP. These return static data and never call the Mocklet API. Tool calls, batches and anything else answer `401`. |
| Testing shortcuts in production | `MCP_DEV_ANONYMOUS_SERVICE_TOKEN` is refused together with `MCP_PUBLIC=true` and logs a warning on start. |

### Out of scope

- Authorization decisions on workspaces, roles and objects (Mocklet management).
- The OAuth authorization server, consent screen and client registration (Mocklet auth service).
- The stdio transport, which runs on the user's machine with the user's own service token and file access.
