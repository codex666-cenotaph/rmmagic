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

Requirements: Go 1.27+, Docker, Node 26+ (dashboard), and optionally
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

Run the server (all roles in one process) and the dashboard. The server
logs in as the restricted `rmm_app` role, which row-level security binds;
`provision-app-role` (run by the container entrypoint in production) uses
the owner connection to let it log in with `RMM_APP_DB_PASSWORD`:

```sh
export RMM_APP_DB_PASSWORD='rmm-app-dev-only'
go -C server run ./cmd/rmmserver provision-app-role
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

Plain `http://` works here only because the server is on a loopback host
(`localhost`, `127.0.0.0/8`, `::1`). The agent runs the server's commands
as root, so it refuses plain HTTP to any other host. Use `https://`, or on
an isolated test network add `--allow-insecure` (or set
`RMM_ALLOW_INSECURE=1`) to `enroll`. The opt-in is recorded in the
identity, and the agent logs a warning on every start.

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

### Releases and deployments

Changes reach `main` through pull requests. A nightly build of `main`
deploys itself to the test instance, a tested nightly is promoted to beta
for pilot sites, and an accepted beta becomes the release. Each
installation follows one channel (`nightly`, `beta` or `stable`) with
`deploy/install-auto-update.sh`. The current version is in `VERSION`.
See `docs/RELEASING.md`.

### HTTPS for the production stack

`deploy.sh` asks whether the stack should serve HTTPS (the default), and
then sets `RMM_COOKIE_SECURE=true`. nginx in the `web` container serves
HTTPS on 443 once `deploy/tls/` holds `fullchain.pem` and `privkey.pem`.
Port 80 then redirects to HTTPS and answers Let's Encrypt HTTP-01
challenges. If no certificate is there yet, `deploy.sh` offers a
self-signed one. Agents don't trust a self-signed certificate, so
replace it before you enroll devices. See `deploy/tls/README.md` for
certbot, your own certificate, or your own reverse proxy in front.
Running without TLS has to be confirmed explicitly and prints a
warning on every deploy. Local development (`make dev`,
`docker-compose.yml`) stays on plain HTTP.

nginx accepts TLS 1.3 only. Session tickets are off. Key exchange offers
the hybrid post-quantum group `X25519MLKEM768` first (then `X25519`,
P-256) when the image's OpenSSL has it (3.5 or newer): the container
asks nginx at start (`nginx -t` on a test config) and falls back to the
classical groups, with a warning in the log, if it does not. The result,
and what each connection negotiated, is shown under **Settings →
Post-quantum status**. If TLS ends at your own proxy, that proxy decides,
and the status page shows the key exchange as unknown. Agents, the
collector and the MCP server require TLS 1.3 and offer `X25519MLKEM768`.
docs/CRYPTO.md describes every cryptographic mechanism and its
post-quantum status.

Dashboard responses carry a Content-Security-Policy, `X-Frame-Options:
DENY` (and `frame-ancestors 'none'`), `Referrer-Policy`,
`X-Content-Type-Options` and, over TLS, `Strict-Transport-Security`
(`web/nginx/security-headers.conf`).

### Agents enrolled against a plain-HTTP server

From this version on, agents refuse an `http://` server URL unless the
host is loopback, at enrollment and at every start. Over plain HTTP
anyone on the network path could read everything and impersonate the
server to an agent that has not pinned its command key yet (below). An existing agent whose
`identity.json` (`/var/lib/rmmagent` or `%ProgramData%\rmmagent`) holds
an `http://` `server_url` logs an error and stops. If it got there by
auto-update, it rolls back to the previous binary so the device stays
reachable. To fix it:

- Serve the server over HTTPS (above), set `"server_url"` in
  `identity.json` to the `https://` address, and restart the agent. You
  can push this as a script from the dashboard while the agent still runs
  the old version. Then update the agent again.
- Isolated test networks only: add `"allow_insecure": true` to
  `identity.json`, set `RMM_ALLOW_INSECURE=1` in the service environment,
  or run `rmmagent run --allow-insecure`. The agent logs a warning on
  every start.

The installers (`install-agent.sh --allow-insecure`,
`install-agent.ps1 -AllowInsecure`) apply the same rule before they
download anything.

### Signed agent commands

TLS ends at nginx (or your own proxy), so on its own it can't prove to an
agent that a command came from the rmmagic server. The server therefore
signs every command frame (scripts, package installs, inventory refresh),
every decommission and every monitoring-pack bundle with a hybrid
Ed25519 + ML-DSA-65 key derived from `RMM_MASTER_KEY` (both halves must
verify; docs/CRYPTO.md).
The signature covers the device it is for, the command ID, kind, the
script or package spec, the expiry and the timeout; a decommission is
also valid for 10 minutes only. The agent learns the public key from the
server when it connects and pins the first one it sees in `identity.json`
(`command_key`). From then on it refuses anything unsigned or signed with
another key: a refused command shows as a failed job with the reason, and
a refused decommission is logged and ignored. An agent with no key pinned
runs nothing; the gateway refuses to start without `RMM_MASTER_KEY`.

`RMM_MASTER_KEY` must stay stable anyway (it also seals MFA secrets). If
you do replace it, agents log that the server key differs and refuse
commands until `command_key` is removed from their `identity.json`. The
agent re-reads the file at every connection, so: push a script that
removes the field (the agents still accept the old key), then replace the
master key and restart the server right away. Each agent pins the new key
when it reconnects. An agent that reconnects in between pins the old key
again; for those, run the script again from the device or by hand.

### Database roles

The server never runs as the database owner. It logs in as `rmm_app`, a
role that is not a superuser, has no `BYPASSRLS`, owns no tables and can't
switch to a role that does, so the row-level security policies bind every
query it runs, even SQL that tries `RESET ROLE` or `SET ROLE`.

| Variable | Used by | Role |
|---|---|---|
| `RMM_DATABASE_URL` | migrations, `fix-migration-history`, `provision-app-role`, `bootstrap` | owner (`rmm`) |
| `RMM_APP_DB_PASSWORD` | the server, to the host and database of `RMM_DATABASE_URL` | `rmm_app` |
| `RMM_APP_DATABASE_URL` (optional) | the server, instead of the two above | a login you manage, member of `rmm_app` |

The container entrypoint runs the migrations and then
`rmmserver provision-app-role`, which gives `rmm_app` `LOGIN` with
`RMM_APP_DB_PASSWORD` (sent as a SCRAM verifier, never in clear text) and
removes any attribute that bypasses RLS. It runs on every start, so it is
idempotent. `deploy.sh` and `deploy/redeploy.sh` generate the password and
store it when it is missing, so existing installations switch over on their
next (auto-)update. Without it the server still starts the old way (owner
connection plus `SET ROLE rmm_app`) and logs a warning. At startup the
server checks its login, and refuses to start when that login is a
superuser, has `BYPASSRLS` or can become the table owner (set `RMM_DEV=true`
to only log this in development).

The owner is still a superuser, because the Postgres image makes
`POSTGRES_USER` one and the migrations need privileges a plain owner lacks:
`CREATE ROLE rmm_app`, `CREATE EXTENSION`, and the SECURITY DEFINER
`auth_lookup_*` functions, which run as their owner and must bypass RLS to
find a row before the tenant is known (the tables `FORCE` RLS, so a plain
owner would be bound by it too). Only the entrypoint's migration step, the
provisioning step and `bootstrap` use it.

Row-level security selects the tenant from `app.tenant_id`, a setting any
SQL in a session can change. So the server also sets `app.tenant_sig`, an
HMAC-SHA256 of the tenant ID, and `current_tenant_id()` ignores a tenant
without a valid signature. The pre-login `auth_lookup_*` functions, which
return password hashes and session and token rows, answer only in a
transaction carrying a signed system marker (`Store.System`). SQL injected
into a query can then neither switch tenants nor read those secrets. The
key is derived from the app role's password, so there is nothing new to
configure: `provision-app-role` stores it in `db_context_key`, a table
`rmm_app` cannot read, and the server checks at startup that it signs with
the stored key. Until a key is provisioned nothing is checked, and the
server warns. New row-level security policies must call the function as
`(SELECT current_tenant_id())`, so the check runs once per query and not
once per row; an integration test enforces this.

### Upgrading from Postgres 16

Postgres now runs version 19 in a new `postgres` volume. Postgres can't open
another major version's data directory, so `deploy.sh` and
`deploy/redeploy.sh` copy an existing `pgdata` volume into the new one before
starting the stack (`deploy/lib/postgres-upgrade.sh`). The stack stops during
the copy, and every table's row count is checked afterwards. The old
`pgdata` volume is left as it was, as a backup; remove it with
`docker volume rm <project>_pgdata` once you're happy. `make dev-stack` does
the same for the local dev stack.

### Database backups and going back a version

`deploy/db-backup.sh` writes compressed backups of the database to
`deploy/backups/` on the host and restores them. `deploy.sh` and
`deploy/redeploy.sh` take one before every deploy, since migrations only go
forward; the newest 10 are kept (`RMM_BACKUP_KEEP`).

    deploy/db-backup.sh backup --note "before the import"
    deploy/db-backup.sh list
    deploy/db-backup.sh restore latest --rollback    # database and release it was taken on
    deploy/db-backup.sh restore rmm-20261216T033000Z-0.1.0.tar

A backup is one `.tar` with a `pg_dump` custom-format dump (gzip level 9),
the cluster's roles, and a manifest naming the rmmagic version, schema
migration and Postgres version it was taken on. It is taken while the stack
runs.

`restore` stops the server, backs up the current database, restores the
backup beside it and only then drops the old one, so a failed restore leaves
the database as it was. With `--rollback` it then checks out the release
tag of the backup's version and deploys that. Without it, the stack is
started when the backup's schema is the one the current checkout runs;
otherwise the server stays stopped and the script prints how to go back to
the backup's version, or forward again on the current one (`--start`).

Each restore first adds a backup of the database it replaces, so after one,
`latest` is that backup: name the file you want. A backup can't be restored
into an older Postgres major version than it was taken on. The backups hold
all tenant data and password hashes (directory mode 700); they do not hold
the env file's secrets, such as `RMM_MASTER_KEY`, or the MinIO volume, and
they are on the same disk as the database: copy them elsewhere for disaster
recovery. For the dev stack add `--compose-file docker-compose.yml`.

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

## Hardware monitoring (iLO)

Server hardware health (fans, power supplies, drives, memory, IML) comes
from the BMC over Redfish, polled read-only by **rmmcollector**: a
separate, unprivileged program on a host in the management network that
only connects out to the RMM. iLO certificates are pinned and passwords
are only ever sent sealed to the assigned collector. BMCs are linked to
agent devices by serial number; add a `hardware` rule to a policy to
alert. Install it with the one-line command shown under Hardware › Add
collector (served from `/install/install-collector.sh`); `.deb` / `.rpm`
packages are published with each release. See `docs/HARDWARE.md`.

## CloudManager

The top bar switches between the **RMM** and **CloudManager** apps.
CloudManager hosts customer environments (one Docker Compose stack per
customer) on your own servers. What a customer gets is defined by an
**environment template** in CloudManager → Templates: a compose file,
the ports to allocate, the settings to ask for or generate, and an
optional post-install hook. The original Nextcloud + Euro-Office stack
ships as the built-in template; duplicate it or create your own. It used to be a separate
SSH-driven project; here a cloud server is simply an enrolled Linux
device, and every operation (probe, provision/redeploy, start/stop,
remove, orphan cleanup, health checks, folder browsing) runs as a task
through that server's RMM agent. No SSH keys or inbound access needed.

1. Enroll the server like any endpoint (`deploy/install-agent.sh`).
2. CloudManager → Servers → **Add server**, pick the device and set the
   public host users will reach it at.
3. Tenants → **Provision tenant**, pick a template. Docker and the
   compose plugin are installed on first use.

**Moving / copying tenants:** on the Tenants page, select one or more
tenants and use **Move / copy**, then pick the target server; progress,
errors and results are under **Moves & copies** in the CloudManager menu. Tenants are
copied with rsync over SSH while they keep running, frozen briefly for
the final delta, and started on the target, so the downtime is the
freeze plus the restart. Copies create new tenants (standby/test). A
move can wait for a manual cutover, can delete the old stack, and keeps
the tenant's backup policy when the target can reach its destination.
The target's sshd must accept root key logins from the source (a
one-off key, restricted to rsync into the tenant's folder). **Run
pre-flight test** in the same dialog checks all of it first — both
agents online, target folder free, sshd and the key, SSH from the source,
a 16 MB test copy (throughput and a copy-time estimate), integrity, disk
space and the backup destination — without touching the tenants.

**Images and manifests:** each tenant keeps the images it was created
with (pinned by digest) until you **Upgrade** it in the tenant dialog;
changing Cloud Settings never changes a running tenant. A manifest
(`rmmagic-tenant.json`) next to each tenant's data records what it is and
runs, so **Find stacks on disk** on a server page can import its stacks
again — e.g. after a host is decommissioned and added back.

**Backups:** Cloud Settings → *Backup destinations* (folder/NFS mount,
SFTP or S3) and *Backup policies* (schedule + retention); assign a
policy in the tenant dialog's Backups tab or as the default for new
tenants. Backups are encrypted restic snapshots taken by each server's
agent; restore is in the same tab.

**Clusters, https and customer domains:** tenant ports are normally only
reachable on the local network (`http://<server>:<port>`). CloudManager →
**Clusters** groups servers behind one public IP: a Caddy reverse proxy on
the cluster's proxy server serves every tenant on
`https://<tenant>.<base domain>` (and the customer's own domains) with
automatic Let's Encrypt certificates.

1. Pick a Linux server with Docker as proxy; forward ports 80 and 443 of
   the public IP to it.
2. DNS: `*.<base domain>` → the public IP (once).
3. Clusters → **Add cluster** (public IP, base domain, proxy server), then
   put the other servers in it (server → Edit; set a private address if the
   proxy reaches them on another address).
4. A customer's own domain: tenant dialog → **Domains**. They point the name
   at the public IP (HTTP validation), or, with acme-dns configured, add a
   one-time `_acme-challenge` CNAME so the certificate exists before the
   switch (DNS validation; `deploy/acme-dns/config.cfg.example`,
   `RMM_ACMEDNS_URL`).

The proxy config is pushed automatically when servers, tenants or domains
change, and running stacks are told their new addresses without a restart.

**Keep customer environments off the dashboard's site.** Serve tenants
from a different registrable domain than the RMM dashboard (e.g. the
dashboard on `rmm.example-msp.com`, tenants on `*.example-hosting.net`),
not from sibling sub-domains of it. Browsers treat sibling sub-domains as
the same *site*, so script in a customer environment would get past
`SameSite` cookie protection. The server refuses cookie-authenticated
writes from any origin but the dashboard's own (and the session cookie is
`__Host-` prefixed with secure cookies), but a separate site keeps that
from being the only line of defence.

See `docs/API.md` (CloudManager) for the API and security model, and
`docs/SEGMENTATION.md` for VLANs, the host firewall and how the cluster
keeps proxies, nodes and BMCs apart.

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
