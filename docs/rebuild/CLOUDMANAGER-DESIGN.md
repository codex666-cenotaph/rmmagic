# CloudManager rebuild: design specification

Status: draft for review. Describes the product to build, based on the
CloudManager inside rmmagic 0.1.1 and the earlier standalone CloudManager.
The RMM is a separate product with its own specification
([RMM-DESIGN.md](RMM-DESIGN.md)). CloudManager must work without it.

## 0. How to use this document

Same rules as for the RMM: contracts (`api/openapi.yaml`, `proto/`, SQL
migrations, template schema, operation catalogue) come first and are the
source of truth; each work package in section 18 is done when its acceptance
tests pass; the invariants in section 2 are never traded away; undecided
points become decision records.

## 1. Product

CloudManager lets an MSP host application environments for its customers on
servers it owns: one isolated Docker Compose stack per customer application,
with domains, TLS, backups, moves and upgrades, without hand work on the
servers. The first two applications are Nextcloud with Euro-Office, and
Keycloak for single sign-on.

### 1.1 Terms

The current product uses "tenant" both for the MSP and for a hosted stack.
The rebuild does not.

| Term | Meaning | Today |
|---|---|---|
| Organization | the MSP using CloudManager | tenant |
| Customer | the MSP's client | customer |
| Template | versioned definition of an application | environment template |
| Instance | one deployed stack for one customer | cloud tenant |
| Node | a Linux server that runs instances or a proxy | cloud server |
| Cluster | nodes behind one public IP and proxy layer | cluster |
| Operation | a durable multi-step workflow | task, migration, backup run |

### 1.2 Scope

In: node onboarding; template library; instance lifecycle; secrets; health;
reverse proxy, TLS, custom domains, proxy failover; network segmentation and
host firewall; backups, restore and file restore; move, copy and pre-flight;
discovery and import; linking a customer's applications; audit, RBAC, API.

Out: general server administration and patching (RMM), provisioning physical
hardware or hypervisors, Kubernetes as a target, billing (usage is exported).

## 2. Invariants

1. No inbound management access to a node is required.
2. A node executes only signed, typed operations; free-form script exists only
   inside templates an organization admin has saved.
3. No operation deletes customer data except `remove instance` and an explicit
   cleanup, and both delete only folders that carry CloudManager's marker for
   that instance.
4. A move never changes the source before the freeze, and the source is
   restarted if anything fails before the target is healthy.
5. A running instance changes only when someone acts on it: editing a template
   or a default never alters it. Images are pinned by digest.
6. Instances cannot reach each other except through links declared by both
   templates.
7. Secrets are sealed at rest, delivered only inside the operation that needs
   them, stored on the node with mode 600, and never in logs or records.
8. Every operation can be retried: running a step twice has the same result.
9. One organization can never see or act on another's data.

## 3. Lessons from the two predecessors

| Earlier design | Problem to avoid | Rebuild |
|---|---|---|
| Standalone: SSH from a central host | the host holds a root-capable key to every node; needs inbound access | outbound node agent |
| Standalone: fixed Compose template in code | one application only | versioned template library |
| Standalone: in-process background tasks | work lost on restart; status set before the work finished | durable operations, status from observed state |
| Standalone: shell text built from inputs | injection risk and quoting bugs | typed operations, inputs as data |
| Standalone: one admin flag | no scoping or audit | RBAC, scopes, audit, MFA |
| Built-in: bash tasks through the RMM agent | cannot run without the RMM; results parsed from output | own agent, structured results |
| Built-in: separate state machines for moves, backups, deploys | repeated retry and recovery logic | one operation engine |

## 4. Architecture

```
 Browser / API ──HTTPS──▶ ┌───────────── cmserver ─────────────┐
                          │ api · agent gateway · engine ·      │──▶ PostgreSQL
 cmagent (each node) ─WSS▶│ reconciler · scheduler · notifier   │──▶ blob store
                          └─────────────────────────────────────┘
 Internet ─▶ VIP ─▶ proxy nodes (Caddy + keepalived) ─▶ backend nodes (instances)
 cmagent ──restic──▶ backup destination (folder/NFS, SFTP, S3)
```

- Modular monolith in Go, PostgreSQL as the only stateful dependency, React
  and TypeScript web app. Docker Compose deployment.
- **cmagent** is a small agent for Linux nodes, connected outbound over WSS.
  It can run beside the RMM agent on the same host.
- The control plane holds **desired state**. The agent reports **observed
  state**. A reconciler turns differences into operations.

### 4.1 Repository layout

```
api/openapi.yaml   proto/   db/{migrations,queries}   templates/<key>/
cmd/{cmserver,cmagent}
internal/platform/   db, auth, authz, audit, secrets, blobs
internal/modules/    nodes, templates, instances, operations, network,
                     backup, migration, links, health
internal/agent/      conn, identity, ops/*, docker, restic, firewall
web/   test/{e2e,chaos}   docs/decisions/
```

## 5. Identity and access

- Users: argon2id, sessions, TOTP and passkeys, OIDC sign-in, API tokens,
  append-only audit, `FORCE` row-level security per organization with the
  server on a non-owner role.
- Permissions: `nodes.read|manage`, `instances.read|manage|delete`,
  `templates.read|manage`, `clusters.read|manage`, `backups.read|manage|restore`,
  `secrets.reveal`, `users.manage`, `org.manage`, `audit.read`.
- Scopes: organization, cluster, customer.
- `templates.manage` is equivalent to root on every node, because hooks run as
  root. Only Owner and Admin hold it, and saving a template needs MFA step-up.
- No default credentials. The first owner is created by a bootstrap command.

## 6. Node agent

Enrollment: one-time token; Ed25519 key generated on the node; X25519 key for
sealed secrets; server command keys pinned at enrollment with signed
rotation. All commands are signed, carry an expiry, and are journaled before
they run.

The agent implements a fixed **operation catalogue** in Go:

| Group | Operations |
|---|---|
| Node | `probe`, `browse`, `install_runtime`, `metrics` |
| Stack | `stack.render`, `stack.pull`, `stack.up`, `stack.stop`, `stack.down`, `stack.reconfigure`, `stack.health`, `stack.remove` |
| Hooks | `hook.run(name)` |
| Backup | `backup.check`, `backup.snapshot`, `backup.forget`, `snapshot.list`, `snapshot.find`, `restore.full`, `restore.files` |
| Transfer | `transfer.prepare`, `transfer.sync`, `transfer.revoke` |
| Network | `proxy.apply`, `proxy.remove`, `firewall.apply` |
| Inventory | `discover`, `cleanup`, `manifest.write` |

Each has a protobuf request and result, is idempotent, streams progress and
log lines, honours cancel, and has a timeout. Paths are validated by the
agent itself (absolute, under the data root, last element the instance slug),
not only by the server.

Docker and Compose are installed on first use from pinned, checksummed
sources.

## 7. Operation engine

One engine runs every multi-step workflow.

```
operation(type, subject, input, status: queued|running|waiting|succeeded|failed|cancelled)
  └ step(seq, node, agent_op, status, attempts, result, compensation, log)
```

- Steps and their compensations are declared per operation type. On failure or
  cancel, completed steps are compensated in reverse.
- Steps are persisted before dispatch; a restart resumes where it was.
- **Locks:** one operation per instance; per node a limit on concurrent heavy
  operations (moves default 2).
- A step with no progress past its limit, or on an offline node, marks the
  operation `stuck`; an admin can abort it, which compensates.
- Destructive operations require typing the instance name, over the API an
  explicit `confirm` field.

Operation types: `provision`, `start`, `stop`, `redeploy`, `upgrade`,
`reconfigure`, `remove`, `backup`, `restore`, `file_restore`, `move`, `copy`,
`preflight`, `discover`, `import`, `cleanup`.

## 8. Templates

A template is data, versioned immutably. Instances point at one version.

```yaml
key: nextcloud-eurooffice
version: 3
compose: docker-compose.yml        # references ${KEY} only
ports:
  - {key: NC_PORT, base: 8100, public: true, health_path: /status.php}
  - {key: OO_PORT, base: 8200, public: true, health_path: /healthcheck, subdomain: oo}
  - {key: DB_PORT, base: 13306, public: false}
variables:
  - {key: NC_IMAGE, kind: constant, type: image, default: "nextcloud:28-apache"}
  - {key: ADMIN_PASSWORD, kind: input, type: password, required: true}
  - {key: DB_PASSWORD, kind: generated, length: 24}
data_dirs: [nextcloud-data, db-data, onlyoffice-data]
hooks: {pre_start, post_install, pre_backup, post_backup, post_file_restore}
backup: {excludes: [db-data], file_root: nextcloud-data/data}
move: {freeze_first: [nextcloud]}
uses:     [{key: SSO, provides: oidc}]
provides: []
upgrade: {image_rules: [{key: NC_IMAGE, policy: no_major_skip_no_downgrade}]}
```

| Variable kind | Meaning |
|---|---|
| `input` | asked per instance |
| `constant` | one value per template, such as an image |
| `generated` | random secret per instance |

- Secrets are written to `secrets/<KEY>` for Docker secrets; to `.env` only if
  the variable says `env: true`.
- Validation on save: every `${KEY}` is defined, ports do not clash, no
  privileged containers, host network, Docker socket or mounts outside the
  instance folder unless the template is explicitly marked trusted (**new**).
- Built-ins ship with the server and can be duplicated, not edited.
- Templates can be exported and imported as a signed bundle (**new**).

## 9. Instance lifecycle

Desired state: `running | stopped | removed`. Observed state comes from the
agent. Displayed status is derived from desired, observed and the current
operation: `provisioning, running, degraded, stopped, updating, migrating,
restoring, removing, removed, error`.

**Provision:** allocate ports (unique per node, reserved in the same
transaction) → generate and seal secrets → render → pull and resolve digests
→ `pre_start` → up → `post_install` → health → write manifest → push proxy and
firewall state.

**Redeploy** keeps template version and digests. **Upgrade** takes a backup
first (**new**, default on), moves to the current template version, and on
failure returns to the previous one; where the application has already
migrated its data, the pre-upgrade backup is restored.

**Manifest:** every deploy writes `manifest.json` and the template definition
next to the data (IDs, name, ports, image references and digests,
non-secret variables, backup policy). It travels with moves and backups and
allows adoption of existing stacks.

**Health:** per node sweep (default 5 min) of each public health path and
container state; 72 hours of detail, then daily availability (**new**) for
SLA reporting. Three failures raise an alert.

## 10. Networking, proxy and TLS

A **cluster** is a public IP, a base domain, one or more proxy nodes and any
number of backend nodes.

- Each public port gets a generated name: `<instance>.<base>` for the primary,
  `<instance>-<subdomain>.<base>` for the rest. One wildcard DNS record.
- Custom domains per instance, validated by HTTP-01 (records point at the
  public IP) or DNS-01 through acme-dns, so a certificate exists before the
  switch.
- Caddy config lists every served name explicitly; no on-demand TLS. It is
  desired state: built by the server, hashed, validated on the node before it
  replaces the running one.
- Failover: keepalived with a floating IP, unicast VRRP, per-cluster secret;
  several proxies need shared S3 certificate storage with its own keys. A
  missing floating IP raises a critical alert and restarts keepalived.
- Proxy nodes hold no instances.
- Instances publish ports on the node's private address only. **Change:** if
  the node does not have that address the deploy fails, instead of falling
  back to every interface.
- Host firewall: an nftables table of its own that lets only proxies, the
  floating IP, allowed sources and linked instances reach instance ports,
  matched before Docker's DNAT. It touches no other port.
- **Segmentation wizard:** DMZ, backend, backup and management segments;
  validates addresses against what agents report; generates switch plan, edge
  firewall rules and netplan; applies private addresses, floating IP and
  firewall in one transaction.
- Serve customer domains from a different registrable domain than the
  CloudManager dashboard; the setup warns when they share one.

## 11. Linking applications

Templates declare what they `provide` and `use`. Linking two instances of the
same customer gives the consumer the provider's URLs and a client ID and
secret, and the provider the list of its consumers. The secret is derived from
the master key and the link ID, so relinking rotates it. Changes trigger a
`reconfigure` of both. Keycloak and Nextcloud single sign-on is the reference
case. The firewall opens only the declared ports between the two.

## 12. Backups and restore

- Encrypted restic snapshots, one repository per instance, keyed by instance
  ID so history survives moves. restic is a pinned, checksummed binary.
- Destinations: folder or NFS mount, SFTP (key generated by the server), S3.
  Each destination records which nodes can reach it.
- Policies: interval, optional hour in a chosen timezone, keep last, daily,
  weekly, monthly. Defaults per cluster, then organization.
- Running instance: `pre_backup` (maintenance mode, database dump), snapshot,
  `post_backup` always, even after a failure.
- Full restore: restore beside the stack, swap, redeploy, load dump; put the
  old folder back on failure. **New:** restore as a new instance, for testing.
- File restore: browse and search a snapshot, restore beside or over, then
  `post_file_restore`.
- **New:** append-only or object-locked destinations so a compromised node
  cannot destroy backups, with pruning done by a separate trusted runner;
  scheduled restore verification; alerts on failure and on age.
- Repository passwords can be revealed with `secrets.reveal`, audited.

## 13. Move, copy and pre-flight

```
queued → prepare(target) → sync(source, live, ≤3) → [wait for cutover]
       → freeze + delta(source) → deploy(target) → switch record → [remove source]
failure or cancel: restart source → revoke key → delete marked partial copy
```

- Transfer is rsync over SSH from source to target with a one-off Ed25519 key,
  restricted by source address and forced command to receiving into one
  folder, with the target host key pinned. The key is revoked at the end.
- Live passes repeat while one takes over 60 s. Cancel is possible until the
  freeze.
- A move keeps identity, secrets, URLs within a cluster and backup history; a
  move to another cluster sends custom domains back to verification. A copy
  creates a new instance.
- Pre-flight runs the whole transfer path with a 16 MB test payload and
  reports reachability, keys, throughput, estimated duration, disk space and
  backup access, without touching the instance.
- Downtime is measured and shown.
- **Alternative to assess:** transfer through a restic repository both nodes
  can reach, which removes node-to-node SSH at the cost of extra storage.

## 14. Discovery and import

`discover` reads manifests under a node's data root and classifies each:
`importable`, `reattach` (record on a retired node), `known`, `elsewhere`
(stale copy), `conflict`, `invalid`, or `legacy` (no manifest). `import`
adopts them, sealing the secrets found on disk. Secrets travel sealed to the
server, never as plain output. `cleanup` removes only marked orphans and
keys of ended moves.

## 15. Data model

All tables carry `org_id`.

| Area | Tables (key columns) |
|---|---|
| identity | `organizations`, `users`, `sessions`, `roles`, `assignments`, `api_tokens`, `audit_log` |
| customers | `customers(name, domain, admin_email, external_ref)` |
| nodes | `nodes(cluster_id, public_host, private_address, data_root, facts, status)`, `node_keys`, `enrollment_tokens`, `node_metrics` |
| templates | `templates(key)`, `template_versions(spec, sha256)` |
| instances | `instances(customer_id, node_id, template_version_id, slug, desired_state, variables, images, secrets_sealed, data_path, quota)`, `instance_ports(node_id, port, unique)`, `instance_links`, `domains(hostname unique, validation, status)`, `health_checks` |
| operations | `operations`, `operation_steps`, `locks` |
| network | `clusters(public_ip, base_domain unique, vip, vrrp_id, firewall)`, `cluster_proxies(priority, applied_hash, vrrp_state)`, `network_plans` |
| backup | `destinations(kind, config, secrets_sealed)`, `policies`, `backups(snapshot_id, bytes, status, pruned)`, `reachability` |
| alerts | `alerts`, `channels`, `deliveries` |
| settings | `org_settings` |

## 16. API and web

`/api/v1`, OpenAPI first, problem+json errors, pagination, `Idempotency-Key`,
and every mutating call that does work returns `202 {operation_id}`. Progress
and logs stream over server-sent events. Signed outgoing webhooks announce
operation results and alerts.

Main resources: `nodes`, `clusters`, `templates`, `instances` (actions,
domains, links, backups, health), `operations`, `backup/destinations`,
`backup/policies`, `customers`, `alerts`, `audit`, `settings`.

| Page | Content |
|---|---|
| Overview | health, failed operations, node capacity, backup coverage |
| Customers | customers, their instances and settings |
| Instances | list with bulk move and copy; detail: status, health, links, domains, backups, moves, log |
| Nodes | list, onboarding, facts, load, discover, cleanup |
| Clusters | schematic map, proxies, domains, segmentation wizard |
| Templates | library and editor with validation and version diff |
| Operations | every running and past operation with steps and log |
| Settings | backups, defaults, users, tokens, audit, notifications |

Requirements match the RMM web app: responsive, light and dark, WCAG 2.1 AA,
translatable.

**New:** capacity view and a placement suggestion when provisioning, based on
node load, disk and the instance's quota. Quotas (users, storage) are applied
through template hooks; today they are only recorded.

## 17. Optional RMM integration

Loose coupling over public APIs; no shared database or code import.

| Feature | How |
|---|---|
| Single sign-on | both apps trust the same OIDC provider |
| Customers | one-way sync from the RMM, matched on `external_ref` |
| Node and device | match on machine serial; show a link each way |
| Alerts | CloudManager webhook creates or resolves alerts in the RMM |
| Backup compliance | RMM reads backup age for service reports |

## 18. Build plan

| Wave | Package | Acceptance |
|---|---|---|
| 0 | Contracts, skeleton, template schema, operation catalogue | generators clean; human review |
| 1 | Identity, RBAC, audit, RLS | cross-organization probe suite |
| 1 | Operation engine against fake agents | kill server at every step: resumes or compensates |
| 2 | Agent core, enrollment, node pages | signed commands only; redelivery runs once |
| 2 | Templates and validation | built-ins load; escaping mounts rejected |
| 3 | Lifecycle, ports, secrets, health | e2e: provision, upgrade, failed upgrade returns, remove |
| 4 | Proxy, TLS, domains | e2e with a test ACME server, HTTP-01 and DNS-01 |
| 4 | Backup and restore | data identical after restore; failed restore leaves original |
| 5 | Move, copy, pre-flight | failure injected at every step; no data loss |
| 5 | Failover, firewall, segmentation | two proxy VMs: VIP moves; blocked sources stay blocked |
| 6 | Linking, discovery and import | SSO login works; a rebuilt node's instances are adopted |
| 7 | Migration tooling, hardening, penetration test | section 19 rehearsed |

End-to-end tests run on real VMs with Docker and systemd; containers are not
enough for firewall, VRRP and transfer tests.

## 19. Adopting existing instances

Running customer stacks must not be redeployed or copied to migrate.

1. Install `cmagent` on each node.
2. Export templates, clusters, domains, backup destinations and policies, and
   sealed secrets from the old database with an importer that needs the old
   `RMM_MASTER_KEY`.
3. Import instances using the existing `rmmagic-tenant.json` manifests (format
   2, and format 1 for older stacks), keeping instance IDs, ports, paths and
   image digests, so restic history continues.
4. Stacks from the standalone CloudManager have no manifest. A one-off
   importer reads its database and Compose files and attaches them to a
   "legacy Nextcloud" template.
5. Take over the proxy last, cluster by cluster; certificates are reused from
   the existing storage where possible.
6. Disable the old system's scheduled work for adopted instances, so two
   controllers never act on one stack.

## 20. Decisions for review

| # | Recommendation | Alternative |
|---|---|---|
| C1 | Own node agent, product works without the RMM | reuse the RMM agent: less code, hard dependency |
| C2 | Typed Go operations; bash only in template hooks | keep server-built bash tasks: faster to port |
| C3 | One operation engine | per-feature state machines |
| C4 | Rename tenant/server to instance/node | keep current names |
| C5 | Docker Compose only | Kubernetes: far larger scope |
| C6 | Keep rsync over SSH for moves | restic-based transfer (section 13) |
| C7 | Backup immutability in the first release | later |
