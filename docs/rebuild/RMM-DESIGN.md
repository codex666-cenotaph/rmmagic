# RMM rebuild: design specification

Status: draft for review. Describes the product to build, based on the
behaviour of rmmagic 0.1.1. CloudManager is a separate product with its own
specification ([CLOUDMANAGER-DESIGN.md](CLOUDMANAGER-DESIGN.md)).

## 0. How to use this document

The rebuild is carried out by AI models working in parallel. So:

- **This document and the contracts are the source of truth**, not the old
  code. The old repository is a behavioural reference only.
- **Contracts come first.** `api/openapi.yaml`, `proto/`, the SQL migrations
  and the permission catalogue are written and reviewed before the code that
  uses them. Changing a contract is its own pull request.
- **Every work package in section 17 has acceptance tests.** A package is done
  when they pass in CI, not when the code looks complete.
- **Invariants in section 2 are never traded away** to make a test pass.
- Anything this document does not decide goes into `docs/decisions/` as a
  short decision record before it is built.

## 1. Product

A multi-tenant SaaS and self-hostable RMM for managed service providers
(MSPs) in Europe. An MSP manages the endpoints of its customers: Windows,
Linux and macOS, amd64 and arm64.

### 1.1 Users

| Persona | Needs |
|---|---|
| Technician | find a device, see why it is unhealthy, fix it |
| MSP admin | policies, automation, users, rollout safety, audit |
| MSP owner | customer service reports, security posture, cost of running it |
| Automation (API, MCP, assistant) | the same operations, scoped and attributable |

### 1.2 Scope

In: organisation tree; users, RBAC, MFA, API tokens, audit; enrollment and
agent lifecycle; telemetry and inventory; software discovery and monitoring;
scripts, jobs, schedules, health checks; app deployment; OS patching; signed
agent updates; monitoring policies, alerts, notifications; out-of-band
hardware monitoring; reports; remote access; AI assistant and MCP server.

Out: hosting customer environments (CloudManager), PSA/ticketing/billing,
network device (SNMP) monitoring, MDM for phones.

## 2. Invariants

1. A request, job or query of one tenant can never read or change another
   tenant's data, even with a bug in a handler's `WHERE` clause.
2. No inbound connectivity is ever required on an endpoint.
3. An agent executes nothing that is not signed by a key it pinned.
4. An agent installs no binary that is not signed by a release key compiled
   into it.
5. A command runs **at most once** on a device, whatever is redelivered.
6. An action on more than N devices (default 25) needs an explicit
   confirmation bound to the exact action, target and device count.
7. Every state change is attributable to a user, token, device or the system
   in an append-only audit log.
8. Secrets are sealed at rest, never returned by the API, never logged, and
   removed from job records once used.
9. The AI assistant and MCP server can never do more than the person or token
   behind them, and can never approve their own scripts.
10. Stale data neither raises nor resolves an alert.

## 3. Architecture

```
 Browser ── HTTPS ──┐
 API / MCP ─────────┤      ┌──────────────── rmmserver (one binary) ───────────────┐
                    ├─────▶│ api      REST, sessions, RBAC                          │
 Agent ─ WSS/HTTPS ─┤      │ gateway  agent sockets, delivery, liveness             │──▶ PostgreSQL
 Collector ─ HTTPS ─┘      │ ingest   telemetry, inventory, discovery, results      │──▶ blob store
                           │ worker   schedules, evaluators, notifications, rollups │     (fs or S3)
                           └────────────────────────────────────────────────────────┘
```

- **Modular monolith.** One binary, `--roles=api,gateway,ingest,worker`. A
  small site runs all roles in one container; a large one splits them.
- **PostgreSQL is the only stateful dependency.** Queues use `FOR UPDATE SKIP
  LOCKED`; cross-process wake-ups use `LISTEN/NOTIFY`. No message broker (the
  current stack starts NATS and does not use it).
- **Blob store** behind an interface: local filesystem or S3-compatible.
- **Gateway scale-out:** each gateway records which devices it holds
  (`device_connections`). Whoever creates a job inserts it and issues a
  `NOTIFY`; the holding gateway delivers. A missed notification is repaired by
  the drain on reconnect and a periodic sweep.

### 3.1 Stack

| Part | Choice |
|---|---|
| Server, agent, collector, MCP | Go |
| Database | PostgreSQL, `pgx`, `sqlc`-generated queries |
| API | OpenAPI 3.1 spec-first; server stubs and TypeScript client generated |
| Agent protocol | Protobuf over WebSocket on TLS 443; `buf` |
| Web | React, TypeScript, Vite, TanStack Query, a component library with design tokens |
| Deployment | Docker Compose first; Helm later |

Changes from today: queries and the API client are generated instead of
hand-written (the web client alone is about 3,300 lines), and request
validation comes from the spec instead of each handler.

### 3.2 Repository layout

```
api/openapi.yaml        proto/            db/migrations/   db/queries/
cmd/{rmmserver,rmmagent,rmmcollector,rmmmcp,agentsim}
internal/
  platform/   db, auth, authz, audit, secrets, blobs, httpx, clock
  modules/    org, identity, devices, telemetry, automation, software,
              patching, updates, monitoring, hardware, reports, assistant
  agent/      conn, identity, exec, collect, discovery, update, platform/{linux,windows,darwin}
web/          deploy/           docs/decisions/   test/{e2e,isolation,load}
```

Each module owns its tables, queries, handlers and background jobs, and
exposes a Go interface to other modules. No module queries another module's
tables. This is what lets separate agents build modules in parallel.

## 4. Tenancy and data isolation

Hierarchy: **Tenant** (the MSP) → **Customer** → **Site** → **Device**.
Devices also carry free-form **tags**.

- Every tenant-owned table has `tenant_id` and `FORCE ROW LEVEL SECURITY`.
- The server logs in as a role that is not owner, not superuser, has no
  `BYPASSRLS` and cannot `SET ROLE` to one that does. It refuses to start
  otherwise. Migrations run as the owner in a separate step.
- Each transaction sets `app.tenant_id` with `SET LOCAL` plus an HMAC of it;
  policies ignore a tenant whose signature does not verify, so injected SQL
  cannot switch tenants.
- Pre-authentication lookups (login, session, token, device, enrollment) go
  through `SECURITY DEFINER` functions that require a signed system marker.
- Policies call `(SELECT current_tenant_id())` so the check runs once per
  query. A test fails the build for any table without a policy.

## 5. Identity, authentication, authorisation

### 5.1 People

- Argon2id passwords; server-side sessions; `__Host-` cookie; TOTP with
  recovery codes; optional mandatory MFA per tenant.
- **New:** WebAuthn passkeys, OIDC single sign-on per tenant, user invitation
  by email, and self-service password reset.
- State-changing cookie requests must be same-origin; bodies must be JSON.
- Rate limits on login, MFA and enrollment, stored in the database so they
  hold across replicas.

### 5.2 RBAC

A role is a set of permissions. An assignment binds a user to a role at a
**scope**: tenant, customer or site. API tokens hold a subset of their
creator's permissions and one scope.

Permissions: `tenant.manage`, `users.read|manage`, `org.read|manage`,
`devices.read|manage|enroll`, `scripts.read|manage|execute`,
`apps.read|manage|deploy`, `patching.install|manage`, `agent.update`,
`policies.read|manage`, `alerts.read|manage`, `remote.connect`,
`audit.read`, `tokens.manage`.

| Built-in role | Adds |
|---|---|
| Read-only | all `*.read` except `audit.read` |
| Technician | execute, deploy, patch install, device manage and enroll, alert manage, remote connect |
| Admin | user, org, script, policy, app and patch management, agent update, audit |
| Owner | `tenant.manage`, `tokens.manage` |

Each operation in `openapi.yaml` declares its permission (`x-permission`).
The router is generated from it, so an unguarded endpoint cannot exist.

### 5.3 Devices and collectors

- Enrollment token: site-scoped, typed (`agent` or `collector`), hashed,
  expiring, limited uses, shown once.
- The device generates an Ed25519 key locally; the server stores the public
  key. Connections authenticate by signing a server nonce; HTTPS uploads sign
  timestamp, method, path and body hash (±5 minutes), with separate domain
  prefixes.
- Revocation takes effect immediately and drops the live connection.
- **Decision:** application-level signatures, not mTLS, so TLS can terminate
  at any proxy or load balancer.

### 5.4 Command signing

The server signs every command, decommission and update offer. **Change from
today:** the signing key is its own key with a key ID, not derived from the
master key. The agent receives the set of public keys at enrollment and
accepts new ones only when signed by a key it already trusts. This allows
rotation without pushing scripts to remove a pinned key.

## 6. Agent

One static binary, root or SYSTEM, installed as a systemd unit, Windows
service or launchd daemon. Not sandboxed: its job is to administer the host.

| Area | Behaviour |
|---|---|
| Connection | WSS, proxy-aware, jittered exponential backoff up to 5 min, heartbeat 30 s; offline after 3 missed |
| Transport safety | refuses plain HTTP except loopback or an explicit opt-in; no redirects off the server origin |
| Execution | journal the command ID before starting; never start an expired command; private temp dir; parameters as environment variables; timeout with process-tree kill; 1 MiB output cap |
| Outbox | results persist on disk until acknowledged, across restarts |
| Telemetry | CPU, memory, disks, network every 60 s |
| Inventory | hardware, serial and UUID, OS build, packages, services, at start and periodically |
| Discovery | declarative detectors (binary, file, socket, port, service, process, command) plus monitors (Docker, Kubernetes); local rule files accepted only if not group/world writable |
| Update | download, verify hash and signature, atomic swap, keep previous, watchdog rolls back if no healthy reconnect in 5 min |
| Lifecycle | `enroll`, `run`, `status`, `diagnose`, `uninstall` |

Platform differences live behind `platform` interfaces (packages, services,
patching, inventory). Each interface has a fake for tests.

**Capabilities.** `Hello` lists what the agent supports (for example
`patch.native`, `shell`, `discovery.kubernetes`, `result.structured/1`). The
server never sends a command an agent did not advertise, and the UI says why
an action is unavailable.

## 7. Agent protocol

Protobuf `Envelope{message_id, in_reply_to, oneof payload}`.

| Direction | Messages |
|---|---|
| Handshake | `AuthChallenge`, `AuthResponse`, `Hello`, `HelloAck` |
| Agent → server | `Heartbeat`, `CommandAck`, `CommandProgress`, `CommandResult`, `UpdateStatus`, `ShellData` |
| Server → agent | `CommandRequest`, `CommandCancel`, `UpdateOffer`, `Decommission`, `ShellStart/Data/Resize/Stop` |

`CommandRequest{command_id, kind, spec, expires_at, timeout_s, key_id,
signature}`. Kinds: `script`, `package_install`, `package_remove`,
`patch_scan`, `patch_install`, `reboot`, `inventory_refresh`, `uninstall`.

`CommandResult{command_id, status, exit_code, output, truncated,
structured_json, started_at, finished_at}`. **Change from today:** machine
results are in `structured_json` with a versioned schema per kind, not parsed
out of console output.

Delivery: at-least-once from the server, exactly-once effect through the
agent journal. The server keeps a command `sent` until `CommandAck`.
Unknown fields are ignored in both directions; the server supports agents two
minor versions back.

## 8. Data model

All tables below have `id`, `tenant_id` and timestamps unless noted.

| Module | Tables (key columns) |
|---|---|
| org | `tenants`, `customers(name)`, `sites(customer_id, timezone)` |
| identity | `users(email, password_hash, mfa_secret_enc, status)`, `webauthn_credentials`, `recovery_codes`, `sessions(token_hash, mfa_passed, expires_at)`, `roles(permissions[])`, `assignments(scope_type, scope_id)`, `api_tokens(token_hash, permissions[], scope)`, `audit_log(actor, action, target, ip, details)` partitioned monthly |
| devices | `devices(site_id, hostname, os, arch, agent_version, status, last_seen_at, tags[], capabilities[], update_channel)`, `device_keys(pubkey, fingerprint, revoked_at)`, `enrollment_tokens`, `device_connections(gateway_id)` |
| telemetry | `samples` partitioned daily, `samples_hourly`, `samples_daily`, `inventory_hw`, `inventory_packages(device_id, name, version)`, `inventory_services` |
| automation | `scripts(language, ai_cleared, category, tags)`, `script_versions`, `jobs(kind, spec, status, command_id, created_by, origin, expires_at)`, `job_outputs`, `automations` (section 9), `automation_runs`, `health_states(device_id, check_id, status)` |
| software | `discovered_software`, `monitor_snapshots`, `app_packages(os, install, detection)` |
| patching | `patch_status(os_build, latest_build, reboot_pending, scanned_at)`, `patch_items(security, category)` |
| updates | `agent_releases` (global: channel, version, os, arch, sha256, signature, storage_key), `rollouts`, `device_updates(phase)` |
| monitoring | `alerts(dedup_key, rule_type, severity, status, fired_at, resolved_at, acked_by)`, `channels(type, config, secret_enc)`, `deliveries(attempts, next_attempt_at)`, `maintenance_windows` |
| hardware | `collectors`, `bmc_targets(address, password_sealed, tls_fingerprint, device_id)`, `bmc_snapshots` |
| assistant | `ai_settings(provider, model, api_key_enc)`, `conversations`, `messages`, `run_proposals` |

Telemetry is the volume driver: 10,000 devices at one sample a minute is 14.4
million rows a day. Keep raw 14 days, hourly 13 months, daily 5 years
(configurable); drop partitions rather than delete. Writes go through an
ingest interface so a time-series store can replace it later.

## 9. One targeting and automation model

Today schedules, monitoring policies, patch policies and deployment rules each
target devices differently. Replace this with one **Selector** and one
**automation** record.

```json
{
  "scope": {"type": "tenant|customer|site|device", "id": "..."},
  "filters": {"tags_any": [], "tags_all": [], "os": [], "class": "server|workstation|any",
              "hostname_glob": null}
}
```

A selector is resolved by one function, used by dispatch, schedules,
policies, reports and the confirmation dialog, and always intersected with the
caller's permitted scope.

| Automation type | Trigger | Action |
|---|---|---|
| `script_schedule` | cron with timezone | run a script |
| `health_check` | cron | run a script, map result to healthy/warning/critical |
| `patch_policy` | maintenance window or daily | install updates, reboot rule |
| `deployment` | hourly reconcile | install an app where detection says it is missing |

Missed cron runs are not replayed. Each run records the resolved devices and
why others were skipped.

### 9.1 Scripts and jobs

- Languages: bash, PowerShell, Python, batch. Declared parameters with type,
  default, required and secret flag.
- Versioned; the last N versions are kept and restorable.
- A job freezes the script body and version it ran.
- States: `queued → sent → running → succeeded | failed | timed_out |
  expired | cancelled`.
- Default expiry 24 h, maximum 7 days.
- Over the threshold the API answers 409 with a device count and a
  5-minute token bound to tenant, action, target and count.
- Retention of job history is configurable.

### 9.2 App deployment

A package has an OS, an install method (system package manager, script, or
winget) and a detection rule (package name, package contains, service
contains). Script packages need `scripts.execute` tenant-wide. The winget
catalogue is searchable in the UI and mirrored server-side.

### 9.3 OS patching

Windows Update Agent, apt, dnf/yum, zypper and `softwareupdate`, built into
the agent behind the platform interface. Scan devices seen in the last 7 days
whose scan is older than 12 h, and again after a restart. States:
`unsupported, not_scanned, error, security_updates, reboot_required,
updates_available, up_to_date`. Feature and major upgrades are opt-in. A
manual restart expires after 10 minutes so a device that returns later is not
restarted by surprise.

## 10. Agent releases and rollout

- Global catalogue per channel, OS and arch. Binaries are signed offline or
  in CI; the server cannot make an agent run an unsigned binary.
- Server images bundle agents and register them when the signing key matches.
- Windows binaries and installers are Authenticode-signed.
- Rolling update: one device at a time (**new:** configurable wave size and a
  canary tag first), pause on failure or 15 minutes without progress, resume
  with optional skip.
- Public installer download of the newest signed binary, with checksum;
  enrolling still needs a token.

## 11. Monitoring and alerting

Pipeline: state → effective policy → findings → alert lifecycle → delivery.

- Rule types: CPU, memory, disk per mount, offline, service down, Docker,
  Kubernetes, hardware, health check, patch compliance (**new**), backup age
  (**new**, fed by CloudManager or a script).
- Inheritance: tenant < tag < customer < site < device; the nearest scope wins
  per rule type; at equal rank the newest wins. The UI shows the effective
  policy and which policy each rule came from.
- One open alert per `dedup_key`. Resolution is automatic. Acknowledge and
  **new:** snooze, assign, and maintenance windows that suppress notification.
- Channels: email, HMAC-signed webhook (`timestamp.body`), **new:** Teams and
  Slack. Outbox with retries and backoff; redirects are not followed.
- Evaluators are pure functions over (policies, state), unit-tested without a
  database.

## 12. Hardware monitoring

`rmmcollector` is a separate, unprivileged program in the management network
that polls BMCs over Redfish, read-only, and only connects outbound.

- It pins each BMC certificate; nothing, the password included, is sent until
  an administrator has trusted the fingerprint.
- Passwords reach only the assigned collector, sealed to its X25519 key.
- No command channel to the collector. Snapshot sizes are capped and strings
  sanitised.
- BMCs link to devices by serial number, then system UUID, or by hand.

## 13. Remote access

- **Phase 1:** link-out to an external tool with a per-tenant URL template
  containing `{$INVENTORY_NUMBER}`, and detection of whether its client is
  installed. This is what exists today.
- **Phase 2:** built-in remote shell (PTY/ConPTY) multiplexed on the agent
  socket, xterm.js in the browser, permission `remote.connect`, MFA step-up,
  idle timeout, full recording to the blob store and audit. The protocol
  reserves the messages from day one; the current product does not implement
  it.

## 14. AI assistant and MCP

- Tools are generated from the OpenAPI operations marked `x-ai-tool`, shared
  by the in-app assistant and the MCP server, so they cannot drift.
- Calls run in-process against the real handlers with the user's principal.
  Operations marked `x-human-only` are never exposed.
- Scripts run by AI must be `ai_cleared` by a person; editing body, language
  or parameters revokes clearance. Otherwise the assistant may propose one run
  on one device, which the user approves; proposals expire after 24 h.
- Provider-agnostic interface with per-tenant provider, model and sealed key.
  **New:** disabled by default with a data-processing notice, and an EU
  provider option stated in the UI.
- Device-supplied text (output, hostnames, logs) is untrusted data in
  prompts, never instructions.
- MCP over stdio and Streamable HTTP; HTTP holds no shared credential.

## 15. API and web

### 15.1 API conventions

`/api/v1`, JSON, RFC 9457 problem errors, cursor pagination and server-side
filtering and sorting on every list, `Idempotency-Key` on job creation, 202
with a resource to poll (or server-sent events) for long work. Agent and
collector endpoints live under `/agent/v1` and `/collector/v1`.

### 15.2 Web information architecture

| Section | Pages |
|---|---|
| Dashboard | fleet health, open alerts, patch posture, failed jobs |
| Customers | customers and sites |
| Endpoints | devices, device detail (overview, telemetry, inventory, software, updates, hardware, jobs, log), enrollment, hardware |
| Updates | overview, OS updates, patch policies, agent releases and rollout |
| Software | inventory, app packages, deployments, quick deploy |
| Monitoring | alerts, health checks, policies, channels |
| Automation | scripts, jobs, schedules |
| Reports | customer service report, exports |
| Admin | users, roles, tokens, audit, settings, version |

Requirements: command palette; assistant panel on every page; light and dark
themes; usable on a phone; WCAG 2.1 AA; English first with all strings
translatable (Dutch next); permissions hide what a user cannot do.

### 15.3 Reports

Per customer and period: devices with inventory, health, patch state, uptime
and load; alerts; jobs; daily series; software; activity. **New:** generated
server-side so they can be scheduled and emailed, as PDF, XLSX and CSV.

## 16. Operations and non-functional requirements

| Requirement | Target |
|---|---|
| Scale, one server | 10,000 connected agents, proven with `agentsim` |
| Command to online agent | p95 under 2 s |
| Dashboard list pages | p95 under 500 ms at 10,000 devices |
| Availability | stateless roles can run in two or more replicas |
| Observability | structured logs, Prometheus metrics, traces, `/healthz`, `/readyz` |
| Backup | one command backs up and restores the database; taken before every upgrade |
| Upgrades | forward-only migrations, compatible with the previous server during a rolling update |
| Privacy | EU hosting, per-tenant export and deletion, configurable retention |

Delivery: `main` → nightly → beta → release, promoting the exact tested
commit; installations follow one channel. Signed container images and
packages (deb, rpm, msi, pkg), SBOMs, and vulnerability and secret scanning
in CI.

## 17. Build plan

Packages in one wave can be built in parallel once the previous wave's
contracts are merged.

| Wave | Package | Acceptance |
|---|---|---|
| 0 | Contracts: OpenAPI, proto, schema, permissions, decision records | generators run clean; human review |
| 0 | Skeleton: layout, CI, dev stack, `agentsim` shell | `make build test` green from a fresh clone |
| 1 | Platform: DB with RLS, auth, authz, audit, secrets | isolation suite: every endpoint probed cross-tenant; raw SQL cannot switch tenant; route coverage |
| 1 | Org, users, roles, tokens + web shell | a site-scoped technician sees only that site |
| 2 | Enrollment, gateway, protocol, agent core | e2e: install, online, revoke disconnects within 5 s |
| 2 | Telemetry, inventory, device pages | partitions and rollups verified; 10k-agent load test |
| 3 | Selector, scripts, jobs, schedules, health checks | kill agent and gateway mid-job: it runs exactly once; 409 confirmation |
| 3 | Policies, alerts, notifications | merge table tests; stale data changes nothing; webhook signature verifies |
| 4 | Releases and rollout | bad binary rolls back; unsigned or tampered binary refused |
| 4 | Patching (one package per OS) | real VM per OS scans and installs in nightly CI |
| 4 | App packages and deployments; discovery and monitors | detection prevents reinstall |
| 5 | Hardware collector; reports; assistant and MCP; remote access phase 1 | Redfish emulator e2e; AI cannot exceed permissions or self-approve |
| 6 | Migration tooling, hardening, external penetration test | section 18 rehearsed on a copy of production |

Tests use a real PostgreSQL, no database mocks. Each module ships unit and
integration tests; `test/e2e` drives real agents in containers and VMs.

## 18. Migrating from the current product

1. **Database.** An importer maps the old schema to the new one, keeping
   tenant, customer, site, device and user IDs. It needs `RMM_MASTER_KEY` to
   re-seal secrets.
2. **Agents, without re-enrolling.** The new agent reads the existing
   `identity.json` (device ID, key, server URL, pinned command key). Ship it
   as a normal update signed with the **existing release key**.
3. **Protocol bridge.** The new gateway accepts the old protocol long enough
   to deliver that update to devices that are offline at cutover (90 days).
4. **Cutover per tenant**, with the old system read-only and kept for rollback
   until the device count matches.

Losing the release signing key or the master key makes a clean migration
impossible. Back both up before starting.

## 19. Decisions for review

| # | Recommendation | Alternative |
|---|---|---|
| R1 | Keep Go, PostgreSQL, React | a different stack loses the behavioural reference |
| R2 | Modular monolith | microservices: more operations for self-hosters |
| R3 | Signature-based device identity | mTLS with an internal CA |
| R4 | Unified selector and automation model (section 9) | port the four current models as they are |
| R5 | Built-in remote shell in phase 2 | stay link-out only |
| R6 | Separate product from CloudManager | one dashboard with two apps, as today |
