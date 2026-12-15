# rmmagic MCP server

`rmmmcp` is a [Model Context Protocol](https://modelcontextprotocol.io)
server that connects AI agents to a rmmagic instance. It wraps the
existing control-plane REST API as MCP tools and speaks MCP over stdio,
so it plugs into Claude Desktop, the Claude Agent SDK, and any other
MCP-capable client.

The server adds **no privileges of its own**: it authenticates to the API
with a tenant API token, and the token's permissions and scope decide
what an agent can read or do. Mint a narrowly-scoped, read-only token if
you only want the agent to observe; grant `scripts.execute`,
`devices.manage`, or `alerts.manage` only when you want it to act.

## Transports

`rmmmcp` speaks MCP over two transports:

- **stdio (default)** — a local subprocess an MCP client spawns and talks to
  over stdin/stdout (Claude Desktop, Claude Code, the Agent SDK). It
  authenticates with a single token from `RMM_MCP_TOKEN`.
- **HTTP (`--http ADDR`)** — a remote/network MCP server (Streamable HTTP
  transport at `POST /mcp`) that web-based agents and connectors reach over
  the network. It holds **no shared credential**: each request authenticates
  itself with the caller's `rmm_...` token in the `Authorization: Bearer`
  header, which is forwarded to the API. This is multi-tenant safe.

## Configuration

| Variable | Meaning |
|---|---|
| `RMM_MCP_SERVER_URL` | Base URL of the rmmagic server, e.g. `https://rmm.example.com`. Required. |
| `RMM_MCP_TOKEN` | A rmmagic API token (`rmm_...`). Required for **stdio**; ignored for HTTP (each request carries its own). |

Logs go to stderr; on stdio, stdout carries the JSON-RPC stream.

## Build & run

```sh
go -C mcp build -o rmmmcp ./cmd/rmmmcp

# stdio (local client spawns it)
RMM_MCP_SERVER_URL=https://rmm.example.com \
RMM_MCP_TOKEN=rmm_xxxxxxxx \
  ./rmmmcp

# remote HTTP server (web agents / connectors reach it over the network)
RMM_MCP_SERVER_URL=https://rmm.example.com \
  ./rmmmcp --http :9090
```

### Remote HTTP transport

The HTTP server exposes a single endpoint, `POST /mcp`, that accepts JSON-RPC
2.0 messages (single or batched) and returns JSON-RPC responses; `initialize`
returns an `Mcp-Session-Id` header. Point an MCP client that supports remote
servers at the URL and have it send the rmmagic API token as a bearer token:

```sh
curl -s -X POST https://rmm.example.com:9090/mcp \
  -H 'Authorization: Bearer rmm_xxxxxxxx' \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call",
       "params":{"name":"rmm_list_devices","arguments":{}}}'
```

Put it behind TLS (a reverse proxy or load balancer) for production use.

## Client configuration

Add an `mcpServers` entry pointing at the binary, for example in a Claude
Desktop / Agent SDK config:

```json
{
  "mcpServers": {
    "rmmagic": {
      "command": "/path/to/rmmmcp",
      "env": {
        "RMM_MCP_SERVER_URL": "https://rmm.example.com",
        "RMM_MCP_TOKEN": "rmm_xxxxxxxx"
      }
    }
  }
}
```

## Tools

Each tool maps to one REST endpoint. Read-only tools need only the `*.read`
permissions; the rest require the matching management permission.

| Tool | Endpoint | Permission |
|---|---|---|
| `rmm_list_customers` | `GET /customers` | `org.read` |
| `rmm_list_sites` | `GET /customers/{id}/sites` | `org.read` |
| `rmm_list_devices` | `GET /devices` | `devices.read` |
| `rmm_get_device` | `GET /devices/{id}` | `devices.read` |
| `rmm_get_device_stats` | `GET /devices/{id}/stats` | `devices.read` |
| `rmm_get_device_inventory` | `GET /devices/{id}/inventory` | `devices.read` |
| `rmm_get_device_software` | `GET /devices/{id}/software` | `devices.read` |
| `rmm_list_software` | `GET /software` | `devices.read` |
| `rmm_get_effective_packs` | `GET /devices/{id}/effective-packs` | `policies.read` |
| `rmm_get_device_health` | `GET /devices/{id}/health` | `devices.read` |
| `rmm_set_device_tags` | `PUT /devices/{id}/tags` | `devices.manage` |
| `rmm_list_scripts` | `GET /scripts` | `scripts.read` |
| `rmm_get_script` | `GET /scripts/{id}` | `scripts.read` |
| `rmm_create_script` | `POST /scripts` | `scripts.manage` |
| `rmm_update_script` | `PATCH /scripts/{id}` | `scripts.manage` |
| `rmm_dispatch_script` | `POST /scripts/{id}/dispatch` | `scripts.execute` |
| `rmm_list_jobs` | `GET /jobs` | `scripts.read` |
| `rmm_get_job` | `GET /jobs/{id}` | `scripts.read` |
| `rmm_get_job_output` | `GET /jobs/{id}/output` | `scripts.read` |
| `rmm_list_schedules` | `GET /schedules` | `scripts.read` |
| `rmm_list_packs` | `GET /packs` | `policies.read` |
| `rmm_get_pack` | `GET /packs/{pack_id}` | `policies.read` |
| `rmm_get_pack_knowledge` | `GET /packs/{pack_id}/knowledge` | `alerts.read` |
| `rmm_list_pack_assignments` | `GET /pack-assignments` | `policies.read` |
| `rmm_get_pack_assignment` | `GET /pack-assignments/{id}` | `policies.read` |
| `rmm_create_pack_assignment` | `POST /pack-assignments` | `policies.manage` (tenant-wide) |
| `rmm_update_pack_assignment` | `PUT /pack-assignments/{id}` | `policies.manage` (tenant-wide) |
| `rmm_delete_pack_assignment` | `DELETE /pack-assignments/{id}` | `policies.manage` (tenant-wide) |
| `rmm_list_alerts` | `GET /alerts` | `alerts.read` |
| `rmm_get_alert` | `GET /alerts/{id}` | `alerts.read` |
| `rmm_get_alert_knowledge` | `GET /alerts/{id}/knowledge` | `alerts.read` |
| `rmm_ack_alert` | `POST /alerts/{id}/ack` | `alerts.manage` |
| `rmm_list_audit` | `GET /audit` | `audit.read` |

### Cleared for AI

`rmm_dispatch_script` only runs scripts a person has approved for AI use
(`ai_cleared` on the script). The agent can still write scripts with
`rmm_create_script` / `rmm_update_script`, but new scripts start
uncleared, and changing a script's body, language or parameters revokes
its clearance. Approval happens in the dashboard (Scripts → Approve for
AI); the API refuses clearance changes made with an API token, so the
MCP server can never approve its own scripts.

### Mass-action safeguard

`rmm_dispatch_script` honors the API's blast-radius guard. If a target
resolves to more devices than the server's threshold, the API replies with
`confirmation_required` and a `confirm_token`. Call the tool again with
that `confirm_token` to proceed — the agent therefore always sees the real
device count before anything runs.

## Design

- `internal/mcp` — a dependency-free MCP server over stdio (JSON-RPC 2.0,
  newline-delimited): `initialize`, `tools/list`, `tools/call`, `ping`.
- `internal/rmm` — the REST client (bearer auth, error surfacing).
- `internal/tools` — the tool definitions and their argument schemas.

The module uses only the Go standard library.
