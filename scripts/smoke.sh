#!/bin/sh
# Smoke test of a deployed remote MCP server. Needs curl and jq.
#
#   MCP_URL                     endpoint, e.g. https://mcp.mocklet.io/mcp
#   AUTH_URL                    authorization server (optional), e.g. https://auth.mocklet.io
#   MOCKLET_DEMO_SERVICE_TOKEN  service token for server/discover and tools/list (optional)
set -eu

: "${MCP_URL:?Set MCP_URL}"
base="${MCP_URL%/mcp}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

echo "Protected resource metadata"
code="$(curl -sS -o "$tmp/prm.json" -w '%{http_code}' "$base/.well-known/oauth-protected-resource/mcp")"
[ "$code" = 200 ] || fail "protected resource metadata answered $code"
resource="$(jq -r .resource "$tmp/prm.json")"
[ "$resource" = "$MCP_URL" ] || fail "resource is $resource, want $MCP_URL"
if [ -n "${AUTH_URL:-}" ]; then
  jq -e --arg as "$AUTH_URL" '.authorization_servers | index($as)' "$tmp/prm.json" >/dev/null ||
    fail "authorization_servers does not list $AUTH_URL"
fi

echo "Tool call without a token"
code="$(curl -sS -o /dev/null -D "$tmp/h401" -w '%{http_code}' -X POST "$MCP_URL" \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mocklet_whoami","arguments":{}}}')"
[ "$code" = 401 ] || fail "tool call without a token answered $code, want 401"
grep -i '^www-authenticate:.*resource_metadata=' "$tmp/h401" >/dev/null || fail "401 without resource_metadata"

# With MCP_ANONYMOUS_DISCOVERY the tool list is public; without it, 401.
echo "Tool list without a token"
code="$(curl -sS -o "$tmp/anon.json" -w '%{http_code}' -X POST "$MCP_URL" \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}')"
case "$code" in
  200) jq -e '.result.tools | length > 0 and all(._meta.securitySchemes[0].type == "oauth2")' "$tmp/anon.json" >/dev/null ||
    fail "anonymous tools/list has no tools or tools without securitySchemes" ;;
  401) ;;
  *) fail "tools/list without a token answered $code, want 200 or 401" ;;
esac

meta='"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"mocklet-smoke","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}'
call() {
  curl -sS -o "$tmp/$2.json" -w '%{http_code}' -X POST "$MCP_URL" \
    -H "Authorization: Bearer $MOCKLET_DEMO_SERVICE_TOKEN" \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -H 'MCP-Protocol-Version: 2026-07-28' -H "Mcp-Method: $1" \
    -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"$1\",\"params\":{$meta}}"
}

if [ -n "${MOCKLET_DEMO_SERVICE_TOKEN:-}" ]; then
  echo "server/discover"
  code="$(call server/discover discover)"
  [ "$code" = 200 ] || fail "server/discover answered $code"
  jq -e '.result.supportedVersions | length > 0' "$tmp/discover.json" >/dev/null || fail "server/discover: $(head -c 300 "$tmp/discover.json")"

  echo "tools/list"
  code="$(call tools/list tools)"
  [ "$code" = 200 ] || fail "tools/list answered $code"
  count="$(jq '.result.tools | length' "$tmp/tools.json")"
  [ "$count" -gt 0 ] || fail "tools/list returned no tools"
  bad="$(jq -r '.result.tools[] | select((.annotations.title // "") == "" or ((.annotations.readOnlyHint // null) == null and (.annotations.destructiveHint // null) == null)) | .name' "$tmp/tools.json")"
  [ -z "$bad" ] || fail "tools without title or readOnlyHint/destructiveHint: $bad"
  echo "  $count tools"
else
  echo "Skipping server/discover and tools/list: MOCKLET_DEMO_SERVICE_TOKEN is not set"
fi

if [ -n "${AUTH_URL:-}" ]; then
  echo "Authorization server metadata"
  code="$(curl -sS -o "$tmp/as.json" -w '%{http_code}' "$AUTH_URL/.well-known/oauth-authorization-server")"
  [ "$code" = 200 ] || fail "authorization server metadata answered $code"
  jq -e --arg iss "$AUTH_URL" '
    .issuer == $iss
    and (.authorization_endpoint | type == "string")
    and (.token_endpoint | type == "string")
    and (.jwks_uri | type == "string")
    and (.code_challenge_methods_supported | index("S256"))
  ' "$tmp/as.json" >/dev/null || fail "authorization server metadata misses fields: $(head -c 500 "$tmp/as.json")"
fi

echo "OK"
