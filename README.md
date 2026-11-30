# rmmagic

European RMM alternative — a multi-tenant SaaS RMM (Remote Monitoring &
Management) platform for MSPs. Go control plane + Go endpoint agent
(Linux first), React dashboard, security-first design.

## Layout

| Path | What |
|---|---|
| `server/` | Control plane: REST API, agent gateway (WSS), worker/scheduler — one binary, role flags |
| `agent/` | Endpoint agent: enrollment, heartbeat, script/package execution, remote shell |
| `shared/` | Protocol types and version info shared by server and agent |
| `mcp/` | Model Context Protocol server — connects AI agents to the REST API |
| `proto/` | Protobuf definitions of the agent↔server wire protocol |
| `web/` | React + TypeScript dashboard |
| `docs/` | Architecture decisions, threat model, plan |

## Development

Requirements: Go 1.24+, Docker, Node 22+ (dashboard), and optionally
`buf`, `golang-migrate`, `staticcheck`.

```sh
make dev-stack    # postgres, nats, minio, mailpit
make migrate-up   # apply database migrations
make build        # build all Go modules
make test         # run all tests
```

Bootstrap the first tenant (privileged DB connection; password via env
so it stays out of shell args):

```sh
export RMM_DATABASE_URL='postgres://rmm:rmm-dev-only@localhost:5432/rmm?sslmode=disable'
RMM_BOOTSTRAP_PASSWORD='choose-a-long-password' \
  go -C server run ./cmd/rmmserver bootstrap \
  --tenant "My MSP" --slug my-msp --email you@example.com
```

Run the server (all roles in one process) and the dashboard:

```sh
RMM_MASTER_KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n') \
RMM_COOKIE_SECURE=false \
  go -C server run ./cmd/rmmserver --roles=api,gateway,worker
cd web && npm install && npm run dev   # http://localhost:5173, proxies /api
```

Enroll a Linux endpoint: create an enrollment token in the dashboard
(Enrollment page), then on the endpoint:

```sh
go -C agent build -o rmmagent ./cmd/rmmagent
sudo ./rmmagent enroll --server http://localhost:8080 --token rmme_...
sudo ./rmmagent run        # use --state-dir for non-root development
```

For a real endpoint, `deploy/install-agent.sh` does this end to end —
it builds/installs the binary, prompts for the server URL and token, and
optionally installs a systemd unit so the agent runs at boot:

```sh
sudo deploy/install-agent.sh                       # guided, interactive
sudo deploy/install-agent.sh \
  --server https://rmm.example.com --token rmme_... --service   # unattended
```

The device appears on the Devices page within seconds (heartbeat) and
charts fill in as stats arrive (60s interval). Decommissioning from the
dashboard revokes the device identity and disconnects the agent.

Integration tests (live RLS tenant-isolation probes, full API flows):

```sh
make test-integration   # resets the dev database schema
```

## Production deployment (HTTPS)

`./deploy.sh` runs everything with Docker Compose (`docker-compose.prod.yml`)
behind [Caddy](https://caddyserver.com), which gets a free Let's Encrypt
certificate for your domain and renews it automatically. You set the
domain in the dashboard; there is nothing to edit on the server.

On an Azure VM (any Ubuntu server works the same):

1. **VM**: Ubuntu 24.04 LTS, ideally in an EU region. Give it a **static**
   public IP (Standard SKU), so DNS never goes stale.
2. **Network Security Group**, inbound: TCP **443** and **80** from Any
   (agents connect from anywhere; 80 is used for first setup and the
   HTTP→HTTPS redirect), SSH 22 **only from your own IP** (or use JIT /
   Bastion). Deny everything else; the database, NATS and MinIO are never
   published.
3. **DNS**: at your domain's DNS provider, add an `A` record such as
   `rmm.example.com → <static IP>`. (On Cloudflare, use "DNS only" / grey
   cloud: its proxy would end TLS before Caddy.) Optionally add a CAA
   record: `example.com. CAA 0 issue "letsencrypt.org"`.
4. On the VM: `sudo ./install-prereqs.sh`, then `./deploy.sh`. It asks for
   the domain. You can enter it now, or leave it empty and set it later.
5. **Settings → Domain & HTTPS** (dashboard): enter the domain and save,
   then **Check status**. When DNS and the certificate show *ok*, open
   `https://<domain>`, sign in there, and switch on **Redirect HTTP to
   HTTPS** (optionally **HSTS**). The redirect can't be enabled before the
   certificate works, so you can't lock yourself out.

Until a domain is set, the dashboard is served over plain HTTP at
`http://<server-ip>`. On a public server, either pass the domain up front
(`./deploy.sh --domain=rmm.example.com`) or limit port 80 to your own IP
until HTTPS is active. Session cookies become `Secure` automatically on
HTTPS, and agent install commands on the Enrollment page use the address
you're signed in on, so enroll agents from the `https://` dashboard.

Back up `.env` and the `caddy_data` Docker volume (certificates and ACME
account). Troubleshooting: `docker compose -f docker-compose.prod.yml logs
caddy`. Typical causes are DNS not yet pointing at the server and a closed
port 80/443.

## Docker & Kubernetes monitoring

Agents discover installed software at start and every 6 hours
(`RMM_DISCOVERY_INTERVAL` on the server). Hosts running Docker or
Kubernetes are monitored automatically — containers, daemon health,
kubelet, nodes and failing pods show on the device's **Software** tab and
the fleet-wide **Software** page. To alert, add a `docker` / `kubernetes`
rule to a policy; a tenant-wide rule covers every discovered host,
including new ones. Detection is rule-based, so other software can be
added with a few lines (or a JSON file on the endpoint). See
`docs/DISCOVERY.md`.

## CloudManager

The top bar switches between the **RMM** and **CloudManager** apps.
CloudManager hosts Nextcloud + Euro-Office tenants (one Docker Compose
stack per customer) on your own servers. It used to be a separate
SSH-driven project; here a cloud server is simply an enrolled Linux
device, and every operation (probe, provision/redeploy, start/stop,
remove, orphan cleanup, health checks, folder browsing) runs as a task
through that server's RMM agent. No SSH keys or inbound access needed.

1. Enroll the server like any endpoint (`deploy/install-agent.sh`).
2. CloudManager → Servers → **Add server**, pick the device and set the
   public host users will reach it at.
3. Tenants → **Provision tenant**. Docker and the compose plugin are
   installed on first use.

See `docs/API.md` (CloudManager) for the API and security model.

### Agents installed before the sandbox fix (Linux)

Older agent units ran the agent under a systemd sandbox
(`ProtectSystem=full`), which every job inherits: package installs, Docker
installs and vendor installers then fail with "Read-only file system".
New installs no longer set it. For existing agents, add
`deploy/scripts/lift-agent-sandbox.sh` as a bash script under Scripts and
run it once on your Linux devices (it restarts the agent). The one-time
agent upgrade applies the same fix. CloudManager tasks work either way:
they detect the sandbox and run outside it via `systemd-run`.

## Architecture

See `docs/PLAN.md` for the MVP architecture, data model, security
design (device identity, RLS tenant isolation, signed auto-updates,
RBAC, audit logging), and milestone breakdown.
