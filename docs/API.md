# API v1

Base path `/api/v1`. All bodies JSON. Errors: `{"error": "message"}` with
4xx/5xx status. Browser auth via HttpOnly session cookie (`__Host-rmm_session` with
`RMM_COOKIE_SECURE=true`, `rmm_session` on plain-http setups); API
clients via `Authorization: Bearer rmm_<token>`.

Request bodies must be sent as `Content-Type: application/json` (charset
parameter allowed); anything else is 415. Cookie-authenticated POST, PUT,
PATCH and DELETE requests, `/auth/login` included, must come from the
dashboard's own origin: the browser's `Sec-Fetch-Site: same-origin`, or
an `Origin` equal to the origin the request was sent to (from
`X-Forwarded-Proto`/`X-Forwarded-Host` behind the bundled nginx, else
`Host`) or listed in `RMM_PUBLIC_URL` (comma-separated). Others get 403
`cross-origin request refused`. Bearer-token, agent and collector requests
are not affected.

## Auth

| Method/Path | Body | Response |
|---|---|---|
| POST /auth/login | `{email, password}` | 200 `{mfa_required: bool}`; sets session cookie. 401 on bad credentials. |
| POST /auth/mfa/verify | `{code}` (TOTP or recovery code) | 200 `{}` — upgrades pending session. 401 bad code. |
| POST /auth/logout | – | 204 |
| GET /auth/me | – | 200 `{user: {id, email, mfa_enabled}, tenant: {id, name, slug}, grants: [{scope_type, scope_id, permissions: [string]}]}` |
| GET /version | – | 200 `{version, commit, channel: release\|beta\|nightly\|dev, protocol}`: the build this server runs (docs/RELEASING.md) |
| POST /auth/mfa/setup | – | 200 `{secret, otpauth_url}` (authed, MFA not yet enabled) |
| POST /auth/mfa/enable | `{code}` | 200 `{recovery_codes: [string]}` — shown once |

After login with `mfa_required: true`, only `/auth/mfa/verify` and
`/auth/logout` are usable until verification succeeds.

## Organization (customers → sites)

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /customers | org.read | `{customers: [{id, name, created_at}]}` (filtered to accessible scopes) |
| POST /customers | org.manage | `{name}` → 201 `{id, name, created_at}` |
| PATCH /customers/{id} | org.manage | `{name}` → 200 |
| DELETE /customers/{id} | org.manage | 204 (409 if it still has sites) |
| GET /customers/{id}/sites | org.read | `{sites: [{id, customer_id, name, timezone}]}` |
| POST /customers/{id}/sites | org.manage | `{name, timezone?}` → 201 |
| PATCH /sites/{id} | org.manage | `{name?, timezone?}` → 200 |
| DELETE /sites/{id} | org.manage | 204 |

## Users & roles

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /users | users.read | `{users: [{id, email, status, mfa_enabled, assignments: [{id, role_id, role_name, scope_type, scope_id}]}]}` |
| POST /users | users.manage | `{email, password}` → 201 `{id, email}` |
| PATCH /users/{id} | users.manage | `{status: "active"\|"disabled"}` → 200 |
| GET /roles | users.read | `{roles: [{id, name, permissions, is_builtin}]}` |
| POST /users/{id}/assignments | users.manage | `{role_id, scope_type: "tenant"\|"customer"\|"site", scope_id?}` → 201 `{id}` |
| DELETE /assignments/{id} | users.manage | 204 |

## API tokens

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /api-tokens | tokens.manage | `{tokens: [{id, name, permissions, scope_type, scope_id, last_used_at, expires_at, revoked_at, created_at}]}` |
| POST /api-tokens | tokens.manage | `{name, permissions: [string], scope_type?, scope_id?, expires_at?}` → 201 `{id, token}` — plaintext shown once |
| DELETE /api-tokens/{id} | tokens.manage | 204 (revokes) |

Requested permissions must be a subset of the caller's own.

## Devices

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /devices | devices.read | `{devices: [{id, site_id, site_name, customer_id, customer_name, hostname, os, arch, agent_version, status: "active"\|"decommissioned", tags, auto_tags, online: bool, health: "healthy"\|"warning"\|"critical"\|"unknown", away: {since, as_of} \| null, last_seen_at, created_at}]}` (scope-filtered). `tags` is the effective tag set (manual and automatic, what targeting reads); `auto_tags` the tags in it no person set (granted by monitoring packs, docs/PACKS.md "Automatic tags"). `away` is set while the device is offline and allowed to be (it does not run the Agent pack's offline rule): `health` is then its last known state, as of `away.as_of` (docs/PACKS.md "Offline devices"). `identity_scheme` is the scheme of the device's identity key (`ed25519+ml-dsa-65`; `ed25519` for a key enrolled before the switch to post-quantum signatures) and `must_reenroll` is true for such an active device: the server refuses it (docs/CRYPTO.md) |
| GET /devices/{id} | devices.read | one device object (shape above); `health` is the worst of its checks and its pack tree |
| GET /devices/search?q=&state=&customer_id=&os=&tag=&sort=&page=&limit= | devices.read | one page of devices plus per-state counts (`all` and a search without `state` leave decommissioned devices out; `state=decommissioned` lists them): `state` `online`, `offline` and `stale` (offline > 24 h; both without away devices), `never`, `critical`, `warning`, `outdated`, `decommissioned`, `away` (offline workstations shown with their last known health); `tag` an exact tag (manual or automatic); `q` also matches tags |
| GET /devices/{id}/tags | devices.read | `{tags, manual_tags, auto_tagging, details: [{tag, applied, manual, automatic, suppressed, blocked: "suppressed"\|"role_conflict"?, grants: [{pack_id, pack_name, reason, since, granted, observed, streak, pending: "add"\|"remove"?}]}]}` — where each tag comes from |
| PUT /devices/{id}/tags | devices.manage | `{tags}`: the tags the device should show. Manual tags stay manual, automatic ones stay automatic; a new tag becomes manual (at most 20 manual tags), except a suppressed automatic tag, which is restored; a manual tag left out is removed; an automatic tag left out is **suppressed** on the device (stays off; "Unmark as server"). → the tags object above. Audit `device.tags` |
| POST /devices/{id}/tags/{tag}/suppress, DELETE …/suppress | devices.manage | keep an automatic tag off the device / lift that → the tags object. Audit `device.tag.suppress` / `device.tag.restore` |
| POST /devices/{id}/tags/{tag}/manual, DELETE …/manual | devices.manage | keep the tag as a manual tag regardless of packs / drop the manual tag (an automatic grant stays) → the tags object. Audit `device.tag.manual_add` / `device.tag.manual_remove` |
| GET /devices/{id}/stats?since=RFC3339&until=RFC3339 | devices.read | `{samples: [{ts, cpu_pct, mem_used, mem_total, disks: [{mount, fstype?, used, total}], net: {rx_bytes, tx_bytes}}]}` ascending by ts; default window = last hour. Optical and image volumes (CDFS, UDF, iso9660, cd9660, squashfs) are dropped at ingest |
| GET /devices/{id}/health | devices.read | `{health, health_reason, checks: [{schedule_id, name, status, message, job_id, checked_at}], tree, tree_state, evaluated_at, away}` — latest result of each health check, worst first, and the monitoring-pack health tree (`tree`, `tree_state` and `evaluated_at` are null before the first evaluation; docs/PACKS.md). `health` is the worst of the checks and the tree. `away` `{since, as_of}`: the tree is the last known one of a device that is offline (or just reconnected and not refreshed yet), null otherwise |
| POST /devices/{id}/decommission | devices.manage | 200 `{}` — revokes the device identity and disconnects a live agent |

## Software discovery

Agents detect installed software (Docker, Kubernetes, ...) at start and
every discovery interval, and monitor active software every minute. See
`docs/DISCOVERY.md`.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /devices/{id}/software | devices.read | `{discovered_at\|null, rules: [name], interval_s, software: [{name, display_name, category, active, version, variants, evidence, monitor, first_seen_at, updated_at}], monitors: {name: {status: "ok"\|"error", error?, data, collected_at}}, agent_update: {release_id, version}\|null}` |
| GET /software?name= | devices.read | `{software: [{...software row, device_id, hostname, site_id, customer_id, monitor_status, monitor_error, monitor_collected_at}]}` across active devices (scope-filtered); `name` optional |
| POST /devices/{id}/software/refresh | devices.manage | 202 `{requested, discovered_at, ever_discovered, agent_version}` — asks a connected agent to re-run discovery (and inventory). `requested: false` = agent not connected; poll `GET /devices/{id}/software` until `discovered_at` changes; `ever_discovered: false` = the agent has never reported discovery (likely a build that predates it and ignores the request); `agent_update: {release_id, version}\|null` = newer release to roll out |
| POST /devices/{id}/inventory/refresh | devices.manage | also re-runs discovery on a connected agent |

Alerting on discovered software is done by the built-in monitoring packs
`core.docker` and `core.kubernetes` (rule `health`; see
[Monitoring packs](#monitoring-packs)). Their detection is the discovery
result, so an assignment only evaluates devices where the software was
discovered. Override params:

- `core.docker` / `health`: `{containers?: [glob], ignore?: [glob], severity?}`
- `core.kubernetes` / `health`: `{namespaces?: [glob], ignore_namespaces?: [glob], restart_threshold?: int, severity?}`

Alerts carry `rule_type: "pack"` with `pack_id` `core.docker` /
`core.kubernetes` and `rule_id` `health`.

Agent endpoints (device request signature, like `/agent/v1/stats`;
unknown fields are ignored for forward compatibility):

| Method/Path | Body | Response |
|---|---|---|
| POST /agent/v1/discovery | `{ran_at, rules: [name], detections: [{name, display_name, category, installed, active, version, variants, evidence, monitor}]}` — installed software only; software of an evaluated rule that is not reported is removed | 202 `{interval_s}` — when to run the next pass (`RMM_DISCOVERY_INTERVAL`, default 6h) |
| POST /agent/v1/monitors | `{collected_at, monitors: {name: {status, error?, data}}}` | 202 `{}` |

## Remote access (ScreenConnect)

| Method/Path | Permission | Notes |
|---|---|---|
| GET /settings/script-versions | tenant.manage | `{keep_versions, min, max}`: earlier versions kept per script (default 10) |
| PUT /settings/script-versions | tenant.manage | `{keep_versions}` (1-100); lowering it prunes every script's history at once |
| GET /settings/remote-access | devices.read | `{screenconnect_url, screenconnect_url_default, placeholder}` |
| PUT /settings/remote-access | tenant.manage | `{screenconnect_url}`: absolute http(s) URL containing `{$INVENTORY_NUMBER}`, or `""` to hide the buttons |

The dashboard builds each device's link by replacing `{$INVENTORY_NUMBER}`
with the URL-encoded hostname (the device's name in ScreenConnect). Device
objects carry `screenconnect`: `installed` when a service named
`ScreenConnect Client (…)` / `connectwisecontrol-…` / `screenconnect-…` is
in the device's services inventory, `missing` when services were reported
without it (the UI then links to App Deployment), `unknown` when no
services were reported (e.g. macOS, whose agent doesn't collect services).

## Enrollment tokens

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /enrollment-tokens | devices.enroll | `{tokens: [{id, site_id, site_name, kind, expires_at, max_uses, use_count, revoked_at, created_at}]}` |
| POST /enrollment-tokens | devices.enroll | `{site_id, kind?: "agent"\|"collector", expires_at?, max_uses?}` → 201 `{id, token}` — plaintext `rmme_...` shown once. Defaults: kind `agent`, 24h expiry, max_uses 1. An agent token can't enroll a collector and vice versa. |
| DELETE /enrollment-tokens/{id} | devices.enroll | 204 (revokes) |

Install command to display with a new token:
`rmmagent enroll --server https://<host> --token <token> && rmmagent run`
(the agent refuses `http://` except to a loopback host or with
`--allow-insecure` / `RMM_ALLOW_INSECURE=1`)

## Hardware monitoring (collectors and BMCs)

Out-of-band hardware health from server BMCs (HPE iLO via Redfish),
polled read-only by a separate `rmmcollector` in the management network.
See `docs/HARDWARE.md` for the design and security model.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /collectors | devices.read | `{collectors: [{id, site_id, site_name, name, hostname, machine_id, os, arch, version, status: "active"\|"revoked", online, last_seen_at, last_ip, created_at, revoked_at, targets}]}` |
| PATCH /collectors/{id} | devices.manage | `{name}` |
| POST /collectors/{id}/revoke | devices.manage | revokes the key at once; its BMCs stop being polled |
| DELETE /collectors/{id} | devices.manage | 204; its BMCs lose their collector |
| GET /bmc-targets | devices.read | `{targets: [target]}`; target = `{id, name, address, username, collector_id, collector_name, tls_fingerprint, observed_fingerprint, certificate_status: "unpinned"\|"pinned"\|"mismatch", device_id, device_hostname, device_pinned, match_note, enabled, poll_interval_s, created_at, updated_at, snapshot: {status: "ok"\|"error", error, serial_number, system_uuid, model, health, power_state, collected_at, collector_id} \| null}`. The password is never returned |
| POST /bmc-targets | devices.manage | `{name, address, username, password, collector_id?, tls_fingerprint?, device_id?, enabled?, poll_interval_s?}` → 201 `{id}`. `address` is `host` or `host:port`; `tls_fingerprint` is the SHA-256 of the certificate (hex, colons allowed); `poll_interval_s` 30–3600, default 60 |
| GET /bmc-targets/{id} | devices.read | target plus `data`: the last snapshot (system, bmc, components, events, firmware) |
| PATCH /bmc-targets/{id} | devices.manage | same fields as create, all optional; `password` absent: kept. `collector_id` / `device_id` = the nil UUID unassigns / unlinks (the next snapshot matches by serial again); a `device_id` links by hand (`device_pinned`). Changing the address drops the snapshot |
| DELETE /bmc-targets/{id} | devices.manage | 204 |
| POST /bmc-targets/{id}/trust | devices.manage | `{fingerprint}`: pin the certificate the collector observed; 409 if it no longer matches `observed_fingerprint` |
| GET /devices/{id}/hardware | devices.read | `{target}`: the BMC linked to the device with `data`, or `{target: null}` |

Alerting is the built-in monitoring pack `core.hardware` (rule `health`,
see [Monitoring packs](#monitoring-packs)); its detection is "a BMC target
is linked", so it evaluates only devices with a linked BMC. Override
params:
`{min_health?: "" | "warning" | "critical", kinds?: [kind], ignore?: [glob], iml?: bool, stale_after_s?: int, severity?}`
with kinds `system`, `fan`, `temperature`, `power_supply`, `drive`,
`storage_controller`, `volume`, `memory`, `processor` (empty: all). It
also alerts when the BMC can't be polled or its data is older than
`stale_after_s` (default 1800). Alerts carry `rule_type: "pack"`,
`pack_id: "core.hardware"`, `rule_id: "health"`.

### Collector API

Served under `/collector/v1/` (not `/api/v1`). Every request except
`enroll` is signed: headers `X-Collector-Id`, `X-Timestamp` (unix
seconds, ±5 min) and `X-Signature` (base64 of the 3377-byte hybrid
Ed25519 + ML-DSA-65 signature, `shared/devicesig`, domain
`rmm/collector/request/v2`: over the collector id, method, request URI,
timestamp and SHA-256 of the body; docs/CRYPTO.md has the byte layout).

| Method/Path | Body / Response |
|---|---|
| POST /collector/v1/enroll | `{token, hostname, machine_id, os, arch, version, pubkey, box_pubkey}` (base64 hybrid Ed25519 + ML-DSA-65 public key, 1988 bytes, and X-Wing public key, 1216 bytes; classical keys → 400) → 201 `{collector_id, tenant_id}`. 409 when `machine_id` is a CloudManager server's |
| GET /collector/v1/targets | `{targets: [{id, name, address, username, password_box, tls_fingerprint, poll_interval_s}]}`: enabled targets assigned to this collector. `password_box` (HPKE X-Wing to `box_pubkey`, associated data tenant + collector + target; `shared/credbox`) is empty until the certificate is pinned |
| POST /collector/v1/snapshots | `{snapshots: [...]}` (max 50) → `{accepted}`. Only targets assigned to this collector are stored; strings are truncated and lists capped |

401 means the collector was revoked or deleted, or (with a message that
says so) that it was enrolled with classical keys and must re-enroll.

## Scripts

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /scripts?archived=true | scripts.read | `{scripts: [{id, name, description, category, language, body, parameters, version, ai_cleared, ai_cleared_by?, ai_cleared_at?, archived, created_at, updated_at}]}` (default list excludes archived) |
| POST /scripts | scripts.manage | `{name, description?, category?, language: "bash"\|"powershell"\|"python"\|"batch", body, parameters?: [{name, description?, default?, required?}]}` → 201 `{id}` |
| GET /scripts/{id} | scripts.read | one script object |
| PATCH /scripts/{id} | scripts.manage | same body as POST → 200 (bumps `version` and keeps the replaced version in the history; omitting `category` keeps it; changing `body`, `language` or `parameters` revokes `ai_cleared`) |
| GET /scripts/{id}/versions | scripts.read | → `{current: Version, versions: [Version], keep_versions}`, newest first; `Version = {version, name, description, category, tags, language, body, parameters, author, written_at, replaced_at?}` |
| POST /scripts/{id}/versions/{version}/restore | scripts.manage | saves that earlier version as a new version (the current one stays in the history) → 200 `{version}`; 400 when the version was pruned or the script is archived |
| PUT /scripts/{id}/ai-clearance | scripts.manage | `{cleared: bool}` → 200 script object. Approves or revokes the script for use by the AI assistant / MCP server. Dashboard sessions only: API tokens and the assistant get 403 |
| DELETE /scripts/{id} | scripts.manage | 200 (archives; archived scripts cannot be dispatched) |
| POST /scripts/{id}/dispatch | scripts.execute | see below |

### Dispatch and the blast-radius safeguard

**Cleared for AI.** The dashboard AI assistant can only dispatch scripts
with `ai_cleared: true` (otherwise 403 "script is not cleared for AI"); the
MCP server applies the same check before dispatching. The assistant can
still create and edit scripts, but new scripts start uncleared and a person
must approve them first — or approve a single run in the chat (see "One-time
run proposals" under AI assistant).

`POST /scripts/{id}/dispatch` body:
`{target, parameters?: {name: value}, timeout_s? (default 300), expires_in_s? (default 86400, max 604800), confirm_token?}`
with `target` exactly one of `{device_ids: [uuid]}`, `{site_id}`,
`{customer_id}`, `{os}` (every active device of that OS string), or
`{tag}` (every active device carrying that tag) — legacy shorthand
`{device_id}` still accepted. The target expands to its **active**
devices at dispatch time; targeting devices outside the caller's
scripts.execute scope fails the request.

If the target resolves to more than the blast-radius threshold
(default 25 devices), the response is **409**
`{confirmation_required: true, device_count, confirm_token}`; repeat the
identical request with `confirm_token` set to proceed. Tokens are bound
to tenant + script + exact target + count and expire after 5 minutes.

Success: 201 `{job_ids: [uuid], device_count}` (plus `job_id` when the
target was a single device). One job per device; offline devices get the
command when they reconnect, until `expires_at` passes.

## Jobs

| Method/Path | Permission | Response |
|---|---|---|
| GET /jobs?device_id= | scripts.read | `{jobs: [{id, kind, script_id?, script_name?, device_id, hostname, command_id, status, timeout_s, language?, parameters, spec?, schedule_id?, created_at, expires_at, sent_at?, started_at?, finished_at?}]}` newest first, scope-filtered |
| GET /jobs/{id} | scripts.read | one job object |
| GET /jobs/{id}/output | scripts.read | `{output, exit_code}` |

Job statuses: `pending` (queued, device offline) → `sent` → terminal
`succeeded`/`failed`/`timed_out`/`expired`. The worker sweeps queued
jobs past `expires_at` to `expired`.

Job kinds: `script`, `package_install`, `package_remove`, `agent_upgrade`,
`cloud_task` (CloudManager, below). `SECRET_*` parameters of cloud tasks
are always shown redacted and are deleted from the job once it finishes.

## App deployment

Install or remove OS packages (apt/dnf, chosen per host) as jobs. Uses the
same dispatch pipeline, offline queue, and blast-radius 409 confirmation as
script dispatch. Package names are validated server-side.

| Method/Path | Permission | Body / Response |
|---|---|---|
| POST /apps/deploy | apps.deploy | `{operation: install\|remove, packages: [string], device_id? \| target, timeout_s?, expires_in_s?, confirm_token?}` → 201 `{job_ids, device_count}` (plus `job_id` for a single device) |

Package jobs appear in `/jobs` with `kind` = `package_install`/`package_remove`
and a `spec` of `{packages: [...]}` instead of a script.

### Rule-based deployment

The managed layer on top of `/apps/deploy`. **App packages** are reusable,
OS-specific app definitions (install spec + how to detect the app is already
present). **Deployment rules** bind a package to a scope
(tenant/customer/site/device) with optional tag and hostname filters. The
worker reconciles each enabled rule at most hourly: it resolves the scope,
applies the filters (the package OS is always enforced), skips devices that
already have the app (inventory detection) or that already have an install in
flight, and creates install jobs for the rest: `package_install` jobs for
package installs, `script` jobs for script installs.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /winget/search | apps.read | `?q=&limit=` (1-100, default 25) search the winget community catalog → `{packages: [{id, name, publisher, moniker?, version, tags?}], catalog: {packages, loaded_at}}`; 503 when the catalog can't be downloaded |
| GET /app-packages | apps.read | `?archived=true` to include archived → `{packages: [AppPackage]}` |
| POST /app-packages | apps.manage | `{name, description?, os: linux\|windows\|darwin, install_method?: packages\|script\|winget, packages?: [string], script_id?, script_parameters?: {NAME: value}, winget?: {id, name?, version?, scope?: machine\|any}, detection_method?: package_name\|package_contains\|service_contains, detection_names?: [string], timeout_s?}` → 201 `{id}` |
| GET /app-packages/{id} | apps.read | → `AppPackage` |
| GET /app-packages/{id}/status | apps.read | every device an enabled rule of the package targets → `{devices: [{device_id, hostname, customer_id, customer_name, site_name, online, rules: [string], state: installed\|succeeded\|installing\|pending\|failed, job_id, job_status, job_at, exit_code, error}], summary: {state: count}}`; `error` is the output tail of a failed install |
| PUT /app-packages/{id} | apps.manage | same body as POST → 204 |
| DELETE /app-packages/{id} | apps.manage | archive (soft-delete) → 204 |
| GET /deployment-rules | apps.read | → `{rules: [DeploymentRule]}` |
| POST /deployment-rules | apps.manage | `{package_id, name, scope_type, scope_id?, filters: {tags?, tags_match?: any\|all, hostname_regex?}, enabled}` → 201 `{id}` |
| GET /deployment-rules/{id} | apps.read | → `DeploymentRule` |
| PUT /deployment-rules/{id} | apps.manage | same body as POST → 204 |
| DELETE /deployment-rules/{id} | apps.manage | → 204 |

Install methods (`install_method`, default `packages`):

- `packages`: install `packages` with the host package manager (apt/dnf).
  Stored as `install: {method: "packages", packages: [...]}`; packages
  created before install methods existed have no `method` and mean this.
- `script`: run library script `script_id` on each device, the same way a
  script job runs (as SYSTEM/root). `script_parameters` are merged over the
  script's defaults at each reconcile, so script edits and new defaults
  apply to later installs. The script must be live, its language must run
  on the package OS (powershell/batch/python on Windows, bash/python on
  Linux and macOS), and required parameters must be set. Script packages,
  and rules for them, also need `scripts.execute` tenant-wide, because a
  rule runs the script unattended. Stored as `install: {method: "script",
  script_id, parameters}`; responses add `script_name`.
- `winget` (Windows only): install winget package `winget.id`. All winget
  packages share three generic PowerShell scripts in the script library
  (category "App deployment", tags `winget` and `winget-generic-<action>`):
  Install, Update and Uninstall winget package. They read the package
  from the script parameters `PackageId`, `PackageName`, `Version` and
  `Scope`; the package stores those values. Saving a winget package
  creates the scripts if missing and restores them if changed or archived
  (a rename is kept). Rules run the install script like a script package;
  the update and uninstall scripts are run from Scripts or a schedule with
  the same `PackageId`. `version` pins a version (empty = latest); `scope`
  `machine` (default) installs for all users and falls back to no scope
  when the package has no machine installer. Needs `scripts.manage` and
  `scripts.execute` tenant-wide. Detection defaults to `package_contains`
  the package name. Stored as `install: {method: "winget", script_id,
  update_script_id, uninstall_script_id, parameters: {PackageId,
  PackageName, Version?, Scope}, winget: {id, name, version, scope}}`.
  Packages saved before the generic scripts existed are moved onto them by
  the deployment worker, and their own scripts are archived.

  The catalog is downloaded from
  `https://cdn.winget.microsoft.com/cache/source2.msix` on first search and
  refreshed daily; set `RMM_WINGET_SOURCE_URL` to use a mirror.

Detection (`detection_method`; every name must match):

- `package_name` (default): exact installed package name. For package
  installs, empty `names` means "detect by the install package names".
- `package_contains`: some installed software name contains the text
  (case-insensitive), e.g. `ScreenConnect Client`.
- `service_contains`: some service name contains the text, e.g.
  `ScreenConnect Client` (Windows) or `connectwisecontrol` (Linux).

Script installs require detection names, since without them the installer
would rerun every hour. Deployment-created jobs carry no `created_by`
(system actor) and appear in `/jobs` like any other job.

## OS updates

Operating system patching for Windows (Windows Update Agent), Linux
(apt, dnf/yum, zypper) and macOS (`softwareupdate`). Scans and installs are
jobs of `kind` = `os_update` that run a script built into the server, so
they work with every deployed agent and appear in `/jobs`
(`parameters.ACTION` is `scan` or `install`). The script's output is parsed
when the result arrives and stored per device: OS name, version and
**build**, the **latest version** the device's update source offers (Windows
feature update, newer macOS, Ubuntu release, RPM `*-release`), pending
updates (with the security ones flagged) and whether a restart is pending.

The worker scans every device that was seen in the last 7 days and whose
last scan is older than 12 hours, and rescans 15 minutes after an install
restarts a device. The fleet view also reports the newest build of each OS
version in the fleet, so devices behind on cumulative updates stand out.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /os-updates | devices.read | → `{devices: [DeviceOSStatus], os_versions: [{os_name, os_version, latest_build, devices, behind}], summary}` |
| GET /devices/{id}/os-updates | devices.read | → `{status: DeviceOSStatus, updates: [{id, title, version?, current?, security, category, reboot}], jobs: [Job]}` (`jobs` only with scripts.read) |
| POST /os-updates/scan | osupdates.install | `{device_ids: [uuid], confirm_token?}` → 201 `{results: [{device_id, hostname, job_id?, skipped?}], queued}` |
| POST /os-updates/install | osupdates.install | `{device_ids, include?: all\|security, allow_upgrade?: bool, reboot?: never\|if_required\|always, confirm_token?}` → 201 as above |
| POST /os-updates/reboot | osupdates.install | `{device_ids, confirm_token?}` → 201 as above. Restarts the devices about a minute after they receive the request |

A restart (`/os-updates/reboot`, an `os_update` job with
`parameters.ACTION` = `reboot`) only goes to devices whose agent is
connected and that aren't installing updates, and expires after 10 minutes,
so a device that comes back later is not restarted unexpectedly. Once the
device has scheduled the restart its pending restart is cleared,
`last_reboot_at` is set, and it is rescanned 15 minutes later.
`DeviceOSStatus` also carries `reboot_in_flight`.

`DeviceOSStatus.state` is one of `unsupported`, `not_scanned`, `error`,
`security_updates`, `reboot_required`, `updates_available`, `up_to_date`.
Scan and install use the blast-radius 409 confirmation of script dispatch.
Devices on another OS, or with an OS update job already in flight, come
back with `skipped`. An install restarts the device one to two minutes
after the run finishes (`if_required` by default), so its result is
reported first. `allow_upgrade` also installs feature / major upgrades:
Windows feature updates, new major macOS versions and Ubuntu release
upgrades.

### OS update automation

Policies install updates on a schedule: a **maintenance window** on chosen
weekdays (typical for servers) or **daily** (typical for workstations and
other endpoints). When a window opens the worker queues one install job per
matching device, once per window; jobs expire when the window closes, so
devices that stay offline wait for the next window. Devices whose last
scan (under 24 h old) found nothing to install are skipped.

A device's class comes from its `server` or `workstation` tag, otherwise
from the OS: Windows Server installation type, a Linux host without a
graphical target, or (macOS) always workstation. Devices not scanned yet
match only `device_class: all` policies.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /os-update-policies | devices.read | → `{policies: [OSUpdatePolicy]}` |
| POST /os-update-policies | osupdates.manage | `{name, enabled, scope_type: tenant\|customer\|site\|device, scope_id?, device_class: all\|server\|workstation, os_filter?: [windows\|linux\|darwin], schedule_kind: maintenance_window\|daily, days_of_week?: [0-6, Sunday=0], start_time: "HH:MM", duration_minutes?: 30-1440 (180), timezone?: IANA (UTC), include?, allow_upgrades?, reboot?}` → 201 `{id}` |
| GET /os-update-policies/{id} | devices.read | → `OSUpdatePolicy` (adds `next_window_at`, `window_open`, `last_window_at`, `last_job_count`) |
| PUT /os-update-policies/{id} | osupdates.manage | same body as POST → 204 |
| DELETE /os-update-policies/{id} | osupdates.manage | → 204 |

`osupdates.install` is granted to Technician and above, `osupdates.manage`
(tenant-wide) to Admin and above. Each window run writes an
`os_update_policy.run` audit entry with the number of queued devices and
the reasons others were skipped.

## Agent updates

Signed auto-update. `agent_releases` is a **global** catalog (shared across
tenants) of binaries the agent verifies (sha256 + a detached hybrid
Ed25519 + ML-DSA-65 signature, domain `rmm/release/agent-update/v2`,
against an embedded trusted key; `POST /agent-releases` refuses a
signature that is not in the hybrid format) before atomically swapping and
restarting; a watchdog rolls back to the previous binary if the new one
fails to reconnect. Rollouts and per-device update state are tenant-scoped.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /agent-releases?channel= | devices.read | `{releases: [{id, channel, version, os, arch, url?, has_binary, sha256, signature, size_bytes, notes, created_at}]}` newest first |
| POST /agent-releases | agent.update | `{channel, version, os, arch, url?, sha256, signature, size_bytes?, notes?}` → 201 `{id}`. `url` is optional — omit it for a server-hosted release and upload the binary next |
| POST /agent-releases/{id}/binary | agent.update | multipart `file=<binary>` → 200 `{size_bytes}`. Stores the binary in server blob storage; the upload's sha256 must equal the release's registered `sha256` |
| POST /agent-releases/{id}/rollout | agent.update | `{device_id? \| target, confirm_token?}` → 200 `{version, matched, online_offered}`. 400 if the release has no binary/url yet |
| GET /device-updates | devices.read | `{updates: [{device_id, version, phase, error?, offered_at, updated_at}]}` |
| POST /devices/{id}/update-channel | devices.manage | `{channel: stable\|beta}` → 200 |
| GET /agent-rollout | devices.read | `{rollout: {id, status, current_device_id, current_version?, current_started_at, paused_device_id, paused_reason?, skipped_device_ids, updated_count, created_at, updated_at, finished_at} \| null, outdated: [{device_id, hostname, platform, agent_version, target_version, online, phase?}], up_to_date}` — the latest rolling update and the agents still behind the newest release for their channel/OS/arch |
| POST /agent-rollout | agent.update (tenant-wide) | `{}` → 201 `{rollout}`. 409 while another rolling update is running or paused |
| POST /agent-rollout/{id}/pause \| resume \| cancel | agent.update (tenant-wide) | resume takes `{skip_failed?}` to leave the device that failed out → 200 `{rollout}`. 409 when the job isn't in a state for the action |

Rollout offers the release only to targeted devices whose `os`/`arch` match
it. An offer a device never started on (it was offline) is re-sent when it
reconnects.

A rolling update offers each outdated device the newest release for its
channel and platform, one device at a time: the next one starts when the
previous agent reconnects on the new version. A `failed`/`rolled_back` phase,
or 15 minutes without progress, pauses the job with the device and reason.
Resuming re-evaluates which agents are outdated. Offline devices are passed
over and updated when they reconnect while the job runs; the job completes
once no device is outdated. Update phases (reported by the agent): `offered` → `downloading` →
`verified` → `applied`, or `failed`/`rolled_back`. On `applied` the device's
recorded `agent_version` advances. The release pipeline
(`.github/workflows/agent-release.yml`) builds, signs (`rmmkey sign`), and publishes
binaries to a GitHub Release plus an `agent_releases.json` registration
manifest.

**Binary hosting (private repos):** a release may be **server-hosted** —
register metadata, then upload the binary via `POST /agent-releases/{id}/binary`.
The control plane stores it (filesystem by default; S3/MinIO when
`RMM_S3_ENDPOINT` is set) and serves it to agents at the device-authenticated
endpoint below, so the source repo / artifact host can stay private and
agents need no extra credentials.

| Method/Path | Auth | Response |
|---|---|---|
| GET /agent/v1/releases/{id}/download | device request signature over method and request URI (`X-Device-Id`/`X-Timestamp`/`X-Signature`) | the binary (`application/octet-stream`) |

The `UpdateOffer.url` is this relative path for server-hosted releases (the
agent resolves it against its server URL and signs the request) or an
absolute URL for externally-hosted releases (fetched unauthenticated).

**Server-built releases:** the server image bundles agent binaries built from
the same source. With `RMM_UPDATE_SIGNING_KEY` set (base64 PKCS#8 DER, PEM, or
base64 seed), the server signs them on startup and registers one stable,
server-hosted release per os/arch (skipped if that version is already
registered, or if the binaries were not built to trust that key). See
`agent/packaging/README.md`.

**Installer downloads (first install):** a device has no identity before it
enrolls, so installers fetch the agent from a public endpoint that serves the
newest *downloadable* release (binary uploaded, or external URL) per os/arch:

| Method/Path | Auth | Response |
|---|---|---|
| GET /releases/latest/rmmagent-{os}-{arch}[.exe] | none (`os`: linux/windows/darwin, `arch`: amd64/arm64; optional `?channel=beta`) | server-hosted: the binary, with `X-Rmm-Agent-Version`, `X-Rmm-Agent-Sha256` and `Content-Disposition`; external: `302` to the release URL; `404` if none registered |

Only signed release binaries are exposed (they embed the update *public* key,
no secrets); enrolling still requires a single-use enrollment token. The web
container also publishes the install scripts at `/install/install-agent.sh` and
`/install/install-agent.ps1`; both download from this endpoint and verify the
`X-Rmm-Agent-Sha256` checksum. The Enrollment page shows ready-to-copy commands.

## Schedules

Cron-style recurring dispatch, evaluated in UTC by the worker role.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /schedules | scripts.read | `{schedules: [{id, script_id, script_name, name, cron, target, parameters, timeout_s, expires_in_s, enabled, check_type, warning_exit_codes, requires_ai_clearance, paused_not_cleared, next_run_at, last_run_at, created_at}]}` |
| POST /schedules | scripts.execute | `{script_id, name, cron, target, parameters?, timeout_s?, expires_in_s?, enabled?, check_type?, warning_exit_codes?, confirm_token?}` → 201 `{id, next_run_at}` |
| GET /schedules/{id} | scripts.read | one schedule object |
| PUT /schedules/{id} | scripts.execute | same body as POST → 200 |
| DELETE /schedules/{id} | scripts.execute | 204 |

Schedules created or changed by the AI assistant need a script that is
cleared for AI (otherwise 403) and get `requires_ai_clearance: true`: the
worker only fires them while the script stays cleared (`paused_not_cleared`
reports when it is skipped). Saving the schedule as a person clears the
flag. A schedule's `script_id` can't be changed on update (400).

`cron` is a 5-field expression or `@hourly`/`@daily`/`@weekly`/`@monthly`.
Creating or updating a schedule applies the same blast-radius 409
confirmation as dispatch, using the target's current resolution. Each
firing creates one job per active device in the target and is audited as
`schedule.run` (actor `system`). Missed firings (worker down) are not
replayed; the next run is computed from the current time.

### Health checks

A schedule with `check_type` other than `none` is a **health check**: it
runs its script through the normal job pipeline, and each completed job's
result is mapped to a per-device health state (`healthy` / `warning` /
`critical`). A device's overall `health` is the worst of its checks;
devices with no check results report `unknown`.

- `check_type: "exit_code"` — exit `0` is healthy, any code listed in
  `warning_exit_codes` is a warning, anything else (including timeout or
  failure) is critical.
- `check_type: "output"` — the script prints a `HEALTH=healthy|warning|critical`
  token on stdout (case-insensitive, `ok`/`pass`/`warn`/`fail` aliases
  accepted); the last match wins. No token yields `unknown`.

A warning is a check that ran fine and found something to look at, so its
job is recorded as `succeeded` even when the script exited non-zero; the
warning shows on the device. Critical results keep the job `failed`, and
checks that never completed stay `timed_out` / `expired`.

Results are read via `GET /devices/{id}/health`.

## Monitoring packs

Monitoring packs replace the former monitoring policies (`/policies` and
`/devices/{id}/effective-policy` are gone). A pack describes one part of a
device (agent, OS, CPU, memory, disks, BMC hardware) or an application
(Docker, Kubernetes, imported packs) with detection, monitors, rules and
per-rule knowledge; assignments enable a pack for a scope with per-rule
overrides and notification channels. The full contract (manifest format,
merge semantics, health tree, JSON shapes) is docs/PACKS.md.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /packs | policies.read | `{packs: [Pack]}` built-in and imported, tree order |
| GET /packs/{pack_id} | policies.read | `{pack: Pack, manifest}` |
| GET /packs/{pack_id}/export | policies.read | the manifest (canonical form) as a JSON download (`<pack_id>-<version>.json`); re-imports with the same digest |
| GET /packs/{pack_id}/knowledge | alerts.read | `{pack_id, pack_name, version, rules: [{rule_id, name, knowledge}]}` |
| GET /packs/{pack_id}/reports | policies.read | `{reports: [Report], invalid_reports: [string]}` — the pack's report definitions (docs/PACKS.md "Reports"); `invalid_reports` lists entries of a manifest stored before 0.1.1 that do not match the format (ignored) |
| GET /packs/{pack_id}/reports/{report_id}?scope=&scope_id=&from=&to= | devices.read (on the scope) | runs a report over the recorded history. `scope`: `tenant` (default: every device the caller can see), `customer`, `site` (devices.read on that whole customer / site) or `device`, with `scope_id`. Period as for `/reports/service` (default 30 days, at most 366). → `{pack_id, pack_name, pack_version, report, scope: {type, id, name}, from, to, generated_at, devices, history_days, truncated, sections: [SectionResult]}`; 400 for a bad scope or period or more than 5000 devices; 404 for an unknown pack, report or scope target |
| GET /pack-reports | devices.read | `{packs: [{pack_id, pack_name, kind, source, usable, reports: [Report], invalid_reports, rules: [{id, name}]}]}` — every pack's report definitions, for report pickers |
| POST /packs[?dry_run=true] | policies.manage (tenant-wide) | body: the manifest (`application/json`, at most 1 MiB) → 201 `{pack}`; 400 with the validation message (unknown fields, `core.` prefix reserved, size); 409 if the id is already imported. Packs with scripts **or automatic tags** start `approval: pending`. `dry_run=true` validates only → 200 `{pack, warnings: []}`. Audit `pack.import` (with the tags) |
| PUT /packs/{pack_id}[?dry_run=true] | policies.manage (tenant-wide) | body: the new manifest (same id) → 200 `{pack, warnings: [string]}`; a content change of a pack with scripts or tags resets approval to `pending`; `warnings`: approval reset, rules removed, tags added or no longer granted, assignments whose overrides no longer validate (kept, rule held). Built-in ids 400. `dry_run=true` stores nothing. Audit `pack.update` |
| POST /packs/{pack_id}/approve | policies.manage **and** scripts.manage (tenant-wide); dashboard sessions only — API tokens and the assistant get 403 | `{digest}` (the digest that was reviewed) → 200 `{pack}`; 409 when the pack changed since or needs no approval (no scripts, no tags). Audit `pack.approve` with the digest and tags |
| POST /packs/{pack_id}/reject | idem | `{}` → 200 `{pack}` (also revokes an approval); 409 for a pack that needs no approval. Audit `pack.reject` |
| GET /packs/{pack_id}/tags | policies.read | the pack's automatic tags with fleet coverage: `{pack_id, auto_tagging, active, tags: [{tag, description, condition, coverage: {tag, granted, applied, suppressed, role_conflict, pending, manual}, targeted_by: [{kind: "pack_assignment"\|"schedule"\|"deployment_rule"\|"os_update_policy", id, name, enabled, detail}]}]}` — counts over the active devices the caller can see; `targeted_by` is everything that selects devices by the tag |
| GET /packs/recommended-setup | policies.read | the role-based Agent setup (docs/PACKS.md "Offline devices"): `{applied, auto_tagging, devices: {server, workstation, untagged}, steps: [{key, name, pack_id, scope_type, scope_tag, overrides, description, existing_assignment_id}], effects: [{key, devices, text}]}` — what it would create and what that changes on today's devices |
| POST /packs/recommended-setup | policies.manage (tenant-wide) | `{channel_ids?}` → 200, the same object plus `created: [id]`: creates the missing assignments (an Agent pack assignment for the tag that exists already is kept as is). Audit `pack_assignment.create` per assignment |
| GET /settings/packs | policies.read | `{auto_tagging, updated_at}` (automatic tagging defaults to on) |
| PUT /settings/packs | policies.manage (tenant-wide) | `{auto_tagging}`; switching off removes every automatic tag at once (manual tags stay; audited per device as `device.tags.auto`), switching on starts over with the hysteresis. Audit `pack_settings.update` |
| DELETE /packs/{pack_id}[?force=true] | policies.manage (tenant-wide) | 204; 409 `{error, assignment_count}` while assignments exist unless `force=true` (deletes them in the same transaction). Built-in ids 400. Audit `pack.delete` |
| GET /pack-assignments?pack_id= | policies.read | `{assignments: [Assignment]}` oldest first |
| GET /pack-assignments/{id} | policies.read | `Assignment` |
| POST /pack-assignments | policies.manage (tenant-wide) | `{name?, pack_id, scope_type, scope_id?, scope_tag?, enabled?, overrides?, channel_ids?}` → 201 `{id}`; 400 on an unknown pack or invalid overrides |
| PUT /pack-assignments/{id} | policies.manage (tenant-wide) | same body (pack_id cannot change) → 204 |
| DELETE /pack-assignments/{id} | policies.manage (tenant-wide) | 204 |
| GET /devices/{id}/effective-packs | policies.read (device) | `{packs: [{pack_id, pack_name, assignment_id, detection, agent_status, agent_reason, rules: [...]}]}` — `agent_status` (`delivered`, `not_delivered`, `not_fetched` = the agent never fetched a pack bundle, i.e. built before 0.1.1) for packs with agent-side probes or script monitors, else null |
| GET /devices/{id}/pack-results | devices.read (device) | what the agent reported for its packs: `{bundle: {fetched_at, issued_at, pack_ids} \| null, detections: [{pack_id, probe_index, probe_type, state, reason, reported_at, current}], monitors: [{pack_id, monitor_id, monitor_name, interval_s, started_at, finished_at, collected_at, exit_code, timed_out, error, output, output_bytes, truncated, current, stale}]}` — `error` non-empty = failed run (rules unknown); `output` is the parsed script output; `current` = reported for the pack's approved digest |
| GET /devices/{id}/pack-results/{pack_id}/{monitor_id}/output | scripts.read (device) | `{pack_id, monitor_id, finished_at, exit_code, stdout, stderr, truncated}` — raw output of the last run (stdout ≤ 64 KiB, stderr ≤ 8 KiB) |
| GET /health/rules?pack_id=&rule_id=&state= | devices.read (scope-filtered) | `{rules: [{device_id, hostname, pack_id, rule_id, instance, state, message, value, state_since}]}`, worst first, at most 1000 |
| GET /devices/{id}/rule-history?pack_id=&rule_id=&instance=&from=&to= | devices.read (device) | one rule result's history (default the last 7 days): `{device_id, pack_id, rule_id, rule_name, instance, from, to, intervals: [{from, to, state}], seconds: {healthy, warning, critical, unknown, offline}, changes: [{at, from, to}], series: {monitor_id, value, unit, format, bucket_s, points: [{t, min, avg, max}], operator, warning, critical} \| null}` — `state` includes `none` (no result: pack not assigned/detected) and `offline` (an end-user device was offline: no data, not counted; not for the Agent pack); `series` only for numeric threshold rules, with the device's effective thresholds |

Agent endpoints (device request signature, like `/agent/v1/stats`;
agents built before 0.1.1 never call them). Details: docs/PACKS.md,
"Agent phase".

| Method/Path | Body | Response |
|---|---|---|
| POST /agent/v1/packs | `{agent_version}` (at most 4 KiB) | 200 `{payload, signature}` (base64): the device's monitoring-pack bundle signed with the server's command key (`shared/packbundle`); packs may carry `tag_probes` (agent-side probes of automatic-tag conditions, indexes 100-299; also for packs not assigned to the device, then without monitors); 503 without a master key; 429 above 6 requests/min per device |
| POST /agent/v1/pack-results | `{sent_at, detections: [{pack_id, digest, index, state, reason}], monitors: [{pack_id, digest, monitor_id, started_at, finished_at, exit_code, timed_out, error, stdout, stderr, truncated}]}` (at most 4 MiB, 400 detections, 50 monitors) | 202 `{accepted, ignored}` — entries not covered by the bundle the device last fetched (detection probe 0-19 or tag probe 100-299 indexes), or of a digest that is no longer approved, are ignored; 429 above 12 requests/min per device |

Alerts: `rule_type` is `pack` (with `pack_id`, `rule_id`, `instance`,
`assignment_id`, `pack_name`, `rule_name`) or `cloud_vip`.
`GET /alerts/{id}` adds `knowledge`; `GET /alerts/{id}/knowledge` returns
`{alert_id, pack_id, pack_name, pack_version, rule_id, rule_name, knowledge}`.
Notification deliveries have the events `fired`, `resolved` and
`severity_changed` (an open alert moved between warning and critical);
webhooks send `alert.<event>` with `assignment_id`, `pack_id`, `rule_id`,
`instance`, `pack_name`, `rule_name` in `alert` (`policy_id` is gone).

## Post-quantum status

| Method/Path | Permission | Response |
|---|---|---|
| GET /settings/pqc-status | devices.read (tenant-wide) | `{generated_at, server: [{id, title, rows: [{id, label, value, detail?, keys?, status}]}], fleet: {summary: {total, hybrid, classical_kex, must_reenroll, unknown}, items: [{kind: "agent"\|"collector", id, name, location, version, last_seen_at, identity, identity_status, sealing?, tls_protocol?, tls_cipher?, tls_group?, tls_seen_at?, client_tls?, kex_status, status: "hybrid"\|"classical_kex"\|"must_reenroll"\|"unknown", reason}]}, outside: [row]}` |

Read-only and measured at request time (docs/CRYPTO.md, "Status page"):
row `status` is `hybrid`, `symmetric` (quantum-resistant symmetric /
hash), `classical`, `plaintext`, `unknown` (not observable), `missing`
(not configured) or `not_used`. Server sections: `signatures`
(command/bundle key and fingerprint, identity scheme, the update keys the
bundled agents trust and the key this server signs with, the signature
format of registered releases), `encryption` (BMC password sealing,
secrets at rest, password and token hashing — password hashes are
checked in the database), `tls` (the TLS front's own start-up facts, what
this request negotiated, the served certificate) and `internal`
(PostgreSQL from `pg_stat_ssl` of the server's own connection, object
storage, NATS). TLS facts come from headers the bundled nginx sets
(`X-RMM-TLS-Protocol`, `-Cipher`, `-Group`, `X-RMM-Front-TLS`) and are
believed only from `RMM_TRUSTED_PROXIES`; otherwise they are `unknown`.
Fleet items list active agents and collectors, worst first; key exchange
is the server's observation of the current or last connection, `client_tls`
what the client reports (informational). Also exposed to the assistant
(`get_pqc_status`) and the MCP server (`rmm_get_pqc_status`).

## Audit log

| Method/Path | Permission | Response |
|---|---|---|
| GET /audit?limit=50&before=RFC3339 | audit.read | `{entries: [{id, actor_type, actor_id, action, target_type, target_id, ip, details, created_at}]}` newest first |

## Reports

| Method & path | Permission | Notes |
|---|---|---|
| GET /reports/service?customer=&from=&to= | devices.read | A service report: everything that happened on a customer's endpoints in a period. `from`/`to` are RFC 3339 or `YYYY-MM-DD` (`to` exclusive; default the last 30 days; at most 366 days). With `customer` the caller needs devices.read on the whole customer; without it the report covers every visible device. Returns `{generated_at, from, to, load_since, customer, sites, devices, alerts, jobs, daily, software, activity, pack_health, alerts_truncated, jobs_truncated, activity_truncated}` |

- `devices[]`: inventory (OS, hardware, serial, app count), current health and
  patch state (`patch: {state, pending, security, reboot_required, …}`), and
  for the period `uptime_pct` (share of minutes the agent reported in),
  `cpu_avg/cpu_max/mem_avg/mem_max`, `disk_pct` (fullest volume at the last
  sample), and counts of alerts and jobs. Devices enrolled after the period
  are left out.
- `pack_health[]`: per monitoring pack with history on the devices in the
  period, `{pack_id, pack_name, rules: [{rule_id, rule_name, devices,
  seconds: {healthy, warning, critical, unknown}, healthy_pct, incidents}]}`
  (a pack report `state_summary` section; docs/PACKS.md "Reports").
- `alerts[]`: alerts open at any point in the period, with `duration_s`
  (to resolution, or to the end of the period while open), `rule_type`,
  `pack_id`, `rule_id`, `instance`, `pack_name`, `rule_name` (pack fields
  null for `cloud_vip`). Up to 20,000.
- `jobs[]`: jobs created in the period, CloudManager tasks excluded, with a
  readable `name` (script, packages, or OS update action). Up to 50,000.
- `daily[]`: one entry per UTC day: alerts, jobs and failed jobs, and the
  average CPU/memory of the devices that reported. Load is read from raw
  telemetry over at most the last 93 days of the period (`load_since`).
- `software[]`: applications across the devices (system components left
  out), most widespread first.
- `activity[]`: audit entries on the customer, its sites and devices; `null`
  without a customer or without audit.read.

The dashboard's Reports page builds its PDF, Excel and CSV exports from this
response in the browser.

## CloudManager

Customer environments hosted on RMM-managed Linux servers. A **cloud
server** is an enrolled device; a **cloud tenant** is one customer's
Docker Compose stack on it, deployed from an **environment template**
in the library (e.g. the built-in Nextcloud + Euro-Office template).
Not to be confused with the RMM tenant (your MSP account), which owns
all of these rows.

Every host-side operation is a **cloud task**: a server-built bash
script delivered as a `cloud_task` job to the server's agent and run as
root. Inputs travel only as job parameters (`RMM_PARAM_*`); results come
back as `CM:key=value` output lines and are applied when the job
finishes. Endpoints that start work return `202 {task_id}` at once; poll
`GET /cloud/tasks/{id}` (or the tenant) for the outcome. Tasks for an
offline server queue like any job.

Authorization is the server's device site scope: `cloud.read` to view,
`cloud.manage` to change anything or run tasks. Built-in roles: every
role has `cloud.read`; Owner and Admin have `cloud.manage`.

| Method/Path | Permission | Notes |
|---|---|---|
| GET /cloud/summary | cloud.read | server/tenant counts, per-server load (CPU/memory from agent stats) plus `history`: the last hour of CPU/memory/disk percentages per server |
| GET /cloud/servers | cloud.read | `{servers: [...]}` scope-filtered |
| POST /cloud/servers | cloud.manage | `{device_id, name?, public_host?, data_root?, notes?, tags?}`; Linux devices only, one server per device; queues a probe |
| GET /cloud/servers/{id} | cloud.read | |
| PATCH /cloud/servers/{id} | cloud.manage | same body as create (without device_id) |
| DELETE /cloud/servers/{id} | cloud.manage | 409 while tenant records remain; the device stays enrolled |
| POST /cloud/servers/{id}/probe | cloud.manage | task: CPU/RAM/disk at the data root, OS, kernel, Docker |
| POST /cloud/servers/{id}/browse | cloud.manage | `{path}` → task whose result is `{path, parent, exists, dirs}` |
| POST /cloud/servers/{id}/discover | cloud.manage | task: lists tenant stacks under the data root by their manifests; result `{data_root, stacks: [{folder, running, status, detail, manifest, existing_tenant_id?}], legacy: [folders without a manifest]}` (read through `GET /cloud/tasks/{id}`, re-classified on every read). Also queued when a server is added |
| POST /cloud/servers/{id}/import | cloud.manage | `{task_id, folders: [..]}` (a discovery of this server, under a day old) → `{results: {folder: "imported"\|"reattached"\|reason}}` |
| POST /cloud/servers/{id}/cleanup | cloud.manage | task: removes stacks under the data root with no live tenant record, partial copies of ended migrations, and revokes transfer keys of ended migrations (in-flight migrations are kept); result `{removed: [...], revoked: [...]}` |
| GET /cloud/servers/{id}/tasks?include_health= | cloud.read | recent tasks, newest first |
| GET /cloud/tasks/{id} | cloud.read | `{id, action, status, applied, result, output, exit_code, ...}` |
| GET /cloud/tenants?server_id= | cloud.read | `{tenants: [...]}` with latest `health` |
| POST /cloud/tenants | cloud.manage | `{name, display_name, admin_email, server_id, customer_id?, template_id?, variables?, max_users?, storage_gb?}` → `201 {id, task_id}`; `variables` holds the template's input values by key; without `template_id` the built-in Nextcloud + Euro-Office template is used (and `admin_password` is accepted as shorthand for `variables.ADMIN_PASSWORD`). Allocates the template's ports (next free port on the server from each base) and queues provisioning |
| GET /cloud/tenants/{id} | cloud.read | includes `provision_log` |
| POST /cloud/tenants/{id}/action | cloud.manage | `{action: start\|stop\|redeploy\|upgrade\|deprovision}` → `202 {task_id, warning?}`; 409 while another task for the tenant is in flight. `redeploy` deploys what the tenant runs (its template version and pinned images); `upgrade` moves it to its template's current version (see *Pinned images*) |
| DELETE /cloud/tenants/{id}?force= | cloud.manage | needs `deprovisioned` status unless `force=true` (leftovers: server cleanup) |
| GET /cloud/tenants/{id}/health?hours= | cloud.read | `{checks: [...]}` (1–72h) |
| GET /cloud/templates | cloud.read | `{templates: [...], builtins: [...]}`; seeds the built-in templates on first use |
| POST /cloud/templates | cloud.manage (tenant-wide) | a template (below), or `{from_builtin, slug?, name?}` → `201 {id}` |
| GET /cloud/templates/{id} | cloud.read | |
| PUT /cloud/templates/{id} | cloud.manage (tenant-wide) | full template; bumps `version` (its tenants show `template_outdated` until upgraded) |
| DELETE /cloud/templates/{id} | cloud.manage (tenant-wide) | 409 while tenants use it |
| GET /cloud/settings | cloud.read | `{settings, defaults}` |
| PUT /cloud/settings | cloud.manage (tenant-wide) | `tenant_data_root`, `health_interval_s`, `migration_parallel`, `default_backup_policy_id` |

A template is `{slug, name, description, compose, ports, variables,
data_dirs, pre_start, post_install, pre_backup, post_backup,
backup_excludes, freeze_first}`:

- `compose`: the `docker-compose.yml`, referencing `${KEY}` for every
  port and variable plus `${TENANT}`, `${PUBLIC_HOST}`, `${ADMIN_EMAIL}`.
- `ports`: `[{key, label, base, public?, health_path?}]` — a host port per
  tenant; public ports become tenant links, `health_path` is fetched by
  the health sweep.
- `variables`: `[{key, label, kind, type?, default?, required?, length?, env?, help?}]`
  with `kind` `input` (asked per tenant), `constant` (template-wide, e.g.
  an image) or `generated` (random secret per tenant); `type` is `text`,
  `email`, `number`, `image` or `password` (inputs only). Secrets
  (generated and password inputs) are written to `secrets/<key>` for
  Docker secrets, and to `.env` only with `env: true`. `image` variables
  are pinned per tenant.
- `data_dirs`: folders created in the tenant folder before start-up.
- `provides`: `[{name, label?, ports?, values?}]` — what the stack offers
  the customer's other tenants under a capability name (e.g. `oidc`,
  `smtp`): `ports` are port keys linked tenants may reach directly (the
  host firewall opens them to those tenants only), `values` non-secret
  variable keys they are told.
- `uses`: `[{key, label?, provides, required?, help?}]` — what the stack can
  use from another tenant of the same customer. With key `SSO` the
  compose file and hooks see `LINK_SSO_ENABLED` (1/0), `LINK_SSO_TENANT`,
  `LINK_SSO_URL`, `LINK_SSO_HOST`, `LINK_SSO_URL_<PORT>`, `LINK_SSO_ADDR`,
  `LINK_SSO_PORT_<PORT>`, `LINK_SSO_<VALUE>`, `LINK_SSO_CLIENT_ID` (the
  tenant's ID) and, as a secret, `LINK_SSO_CLIENT_SECRET`. A provider gets,
  per capability, `LINKED_<CAP>_CONSUMERS` (`client-id=url ...`) and, as a
  secret, `LINKED_<CAP>_CLIENTS` (one `client-id url secret` line per
  linked tenant), so it can register them; both ends get the same secret,
  derived from the server's master key and the link (relinking changes
  it). The built-in Keycloak template provides `oidc` and creates a realm
  and a client per linked tenant; the built-in Nextcloud uses `SSO` and
  configures the user_oidc app against it. Every stack also gets
  `CUSTOMER_NAME`, `CUSTOMER_DOMAIN` and `CUSTOMER_ADMIN_EMAIL` (empty
  without a customer). A changed link, customer setting or provider
  address reaches running stacks by a reconfigure, which recreates the
  services that use them.
- Hooks (bash, run as root in the tenant folder): `pre_start` after the
  images are pulled, before `up` (a failure aborts the deploy; e.g. load a
  restored database dump); `post_install` after `up` on every deploy (a
  failure leaves the stack up with a warning); `pre_backup` / `post_backup`
  around the snapshot of a running stack (e.g. maintenance mode + dump).
  Deploy hooks get every key and secret in their environment, backup hooks
  the stack's `.env`.
- `backup_excludes`: folders left out of a running stack's snapshot
  (`pre_backup` dumped them); a restore recreates them empty.
- `freeze_first`: services a move stops before the rest of the stack.

Compose file and hooks are limited to 48 KB together (they travel as a
task parameter).

Tenant statuses: `provisioning`/`starting`/`stopping`/`deprovisioning`
while a task runs, then `running`/`stopped`/`deprovisioned`, or `error`
with `last_error`. Tenant credentials (admin password, DB password,
Euro-Office JWT secret) are sealed with the master key and sent to the
server only inside provision tasks; on the server they live in
`<data_path>/secrets/` (mode 600) and are consumed through Docker
secrets. The worker queues one health task per server with running
tenants every `health_interval_s` (each port's `health_path` in the
template the tenant runs and container state, checked on the server
itself) and keeps 72h of history; a check is `{time, healthy, checks:
{KEY: {ok, ms}}, containers_status}`.

`PUT /cloud/settings` also takes `migration_parallel` (1–10, default 2)
and `default_backup_policy_id` (policy given to newly provisioned
tenants, or null).

### Pinned images and tenant manifests

Every tenant keeps what it was provisioned (or last upgraded) with: the
template definition of its last successful deploy (`template_version`)
and its image variables, in its record as `images: {KEY: {ref, digest}}`.
Redeploy, move, copy and restore keep them; editing the template never
changes an existing tenant. After each deploy the agent reports the
registry digest each reference resolved to, and later deploys pull
`name@digest`, so a moving tag such as `:latest` recreates the same
image. `upgrade` deploys the template's current version (its compose
file, hooks and images by tag; new ports allocated, new generated
secrets created) and adopts it and the new digests on success; a failed
upgrade leaves the record on the old version (redeploy returns to it).
Nextcloud images are refused when they skip a major version or go back
one; the built-in template runs MariaDB with `MARIADB_AUTO_UPGRADE=1`.
Back up first: a Nextcloud upgrade migrates its data on start.

The same facts are written next to the tenant's data as
`<data_path>/rmmagic-tenant.json` (format 2: tenant ID, name, display
name, admin email, template slug and version, `image.<KEY>` /
`digest.<KEY>`, `port.<KEY>`, `var.<KEY>` inputs, plan, backup policy; no
secrets), with the template definition in `rmmagic-template.json`, by
every deploy, and back-filled by the worker for older tenants
(`manifest_at` in tenant JSON). It travels with moves, copies and
backups — a restore deploys the images recorded with the restored data —
and lets **discover/import** adopt a server's stacks again, e.g. after
the host was decommissioned and added back:

| Status | Meaning | Import does |
|---|---|---|
| `importable` | no record with that tenant ID | creates the record with the manifest's ID, name, ports, images and plan, the stored template definition (linked to the library template with that slug, or a new one) and the secrets read from the stack's `secrets/` |
| `reattach` | the record sits on a server whose device is decommissioned | moves the record to this server (path, ports from the manifest, secrets from the stack) |
| `known` | already this server's tenant | — |
| `elsewhere` | the tenant runs on another active server: a stale copy | — (Clean up removes it) |
| `conflict` | name or ports taken by another tenant | — |
| `invalid` | unreadable manifest or missing secrets | — |

A discovery prints each stack's secrets once; the server seals them with
the master key when it applies the result and removes them from the
stored job output in the same transaction. Stacks without a manifest are
listed as `legacy` and can't be imported. Format 1 manifests (written
before templates) import onto the built-in Nextcloud template.

### Moving and copying tenants

A **move** relocates a tenant to another cloud server (same record,
credentials and backup history); a **copy** creates a new tenant on the
target from a source tenant (standby, test, or a manual backup copy;
same credentials, since the database carries them). Both run as a chain
of cloud tasks so the tenant is offline only for the freeze, the final
delta and the start on the target:

| Stage | Server | Does |
|---|---|---|
| `prepare` | target | installs rsync/sshd if needed; authorizes a one-off ed25519 key for root with a forced command that only allows `rsync --server` receiving into the tenant's target folder; pre-pulls the images; for a move with a backup policy, checks the backup destination from the target |
| `sync` | source | live rsync over SSH (host key pinned) while the tenant runs; repeated (up to 3 passes) while a pass takes over a minute |
| `ready` | — | only with `auto_cutover: false`: waits for `POST …/cutover` (one more live pass runs first) |
| `final` | source | freeze: stops the stack, copies the delta. A copy restarts the source right away; a failed delta restarts it too |
| `finalize` | target | revokes the key, deploys the stack with the target's ports and public host (the provision script: trusted domains, Euro-Office URLs), starts it (or leaves it stopped: stopped tenants, copies without `start_copy`) |
| `remove_source` | source | only with `remove_source: true` (move): deletes the old stack |

A move switches the tenant record to the target (server, ports, path)
when `finalize` succeeds. Failures take the recovery path: `rollback`
(start the source again, if it was running) then `revoke` (drop the key,
delete the partial copy — only a folder carrying this migration's
marker). The source is never changed before the freeze, and a migration
can be cancelled until then. The key's private half is sealed with the
master key and dropped when the migration ends; task parameters holding
it are scrubbed like other secrets.

At most `migration_parallel` migrations run per server (source or
target); more stay `queued`. Target ports are reserved from creation.
The source needs to reach the target on SSH (`transfer_host`, default
the target's `public_host`, port as reported by its sshd), and the
target's sshd must allow root key logins (`PermitRootLogin` not `no`).

The engine needs the master key to open the transfer key and tenant
secrets. When the `gateway` and `worker` roles run as separate
processes, give them `RMM_MASTER_KEY` as well: the gateway then starts
each next step as soon as a result arrives, and the worker advances
queued migrations and schedules backups (without it, neither happens).

| Method/Path | Permission | Notes |
|---|---|---|
| POST /cloud/migrations | cloud.manage at both servers | `{tenant_ids: [..], target_server_id, mode: move\|copy, auto_cutover?: true, remove_source?: false, start_copy?: false, target_names?: {tenant_id: slug}, name_suffix?: "-copy", transfer_host?}` → `202 {migration_ids}`. Tenants must be `running` or `stopped`, with no other task, backup or migration in flight |
| POST /cloud/migrations/preflight | cloud.manage at both servers | same body as above → `202 {migration_ids}` of `kind: preflight` migrations: a **pre-flight test** per tenant (see below); the tenants are not touched |
| GET /cloud/migrations?tenant_id= | cloud.read | active ones plus those finished in the last 7 days (any age with `tenant_id`) |
| GET /cloud/migrations/{id} | cloud.read | adds `log`; `downtime_seconds` from freeze to running on the target |
| POST /cloud/migrations/{id}/cancel | cloud.manage | until the freeze; cleans up the target |
| POST /cloud/migrations/{id}/cutover | cloud.manage | starts the cutover of a `ready` migration (earlier: turns on automatic cutover) |
| POST /cloud/migrations/{id}/abort | cloud.manage | gives up on a **stuck** step (`stuck_reason` set: the server is decommissioned, its agent is offline, or the step ran past its timeout without reporting); 409 while the step progresses. The step's job is completed as failed (a late result is ignored) and the migration takes its recovery path; aborting a recovery step skips it with a warning, so repeated aborts always end the migration |

**Pre-flight tests** run the real transfer path without the tenant's
data: the target is prepared in test mode (sshd and the transfer key,
tested with a login over its own sshd; the tenant's target folder;
Docker; the backup destination — nothing is installed beyond
rsync/sshd and no images are pulled), the source logs in with the key
(trying the transfer host, then the target's addresses), measures the
tenant and rsyncs a 16 MB test payload into a scratch folder
(`rmmagic-preflight-<id>` next to the target folder), and the target
verifies checksum and file ownership, checks free disk space against
the tenant's size, then revokes the key and removes the scratch folder.
Results are the migration's `checks`
(`[{id, status: ok|warn|fail, label, detail}]`, e.g. `target_online`,
`target_folder`, `sshd`, `key_login`, `ssh`, `size`, `copy` (with the
measured rate), `estimate`, `integrity`, `disk`, `backup`, `copy_name`);
the test `succeeded` when nothing failed. Tests need no migration slot,
reserve no ports, may run beside a real migration and are left out of
`GET /cloud/migrations` (read them by ID). Real moves and copies report
the same checks from their prepare/sync steps.

**Failed and stuck migrations.** A failed step needs nothing from you:
the recovery path restarts a frozen source, removes the partial copy and
revokes the key; the migration ends `failed` with its `error` and the
tenant returns to its previous status (`error` if the source could not
be restarted). A step whose server stops answering would otherwise wait
until its job expires (a day; a week for clean-up steps) — that is when
`stuck_reason` is set and `abort` is allowed. If a clean-up step had to
be skipped, run **Clean up** on that server later
(`POST /cloud/servers/{id}/cleanup`): besides orphaned stacks it removes
partial copies (folders marked by a migration that has ended) and
revokes transfer keys of ended migrations; folders and keys of
migrations still in flight are kept. Ended migrations stay as history
(tenant Moves tab; the list endpoint shows a week).

While a move runs the tenant is `migrating` and lifecycle actions,
deletes and policy changes return 409; a tenant being copied (either
end) can't be changed either. Tenant JSON carries `migration_id` /
`migration_stage` of an active migration.

### Backups

Backups are restic snapshots taken by the agent of the tenant's current
server into a per-tenant repository (`<slug>-<id prefix>`) on a
**destination**, on a **policy**. Both are tenant-wide configuration:
`cloud.read` to view, tenant-wide `cloud.manage` to change. restic is
installed on first use (distro package, else a pinned upstream build).

A running stack is backed up with Nextcloud in maintenance mode and a
MariaDB dump (`--single-transaction`; raw `db-data` is left out); a
stopped stack as-is. Snapshots use the tenant ID as restic host, so a
tenant's history and retention continue after a move. After each backup
the policy's retention runs (`forget --prune`) and pruned snapshots are
flagged. Restore swaps the snapshot in next to the stack, then redeploys
it for its current server and loads the dump; on failure the previous
folder is put back.

**A move takes the tenant's policy along when the destination is
reachable from the target** (checked during `prepare`, and recorded as
reachability); otherwise the policy is detached and the migration
carries a warning. Copies start without a policy.

| Method/Path | Permission | Notes |
|---|---|---|
| GET /cloud/backup/destinations | cloud.read | `{destinations: [{id, name, kind, config, location, has_ssh_key, has_s3_keys, policy_count, reachability: [{server_id, server_name, ok, error, checked_at}]}]}` |
| POST /cloud/backup/destinations | cloud.manage (tenant-wide) | `{name, kind: local\|sftp\|s3, config, repo_password?, ssh_private_key?, s3_access_key?, s3_secret_key?}` → `201 {id, public_key}`. `local`: `config.path` (a folder on each server, e.g. an NFS mount); `sftp`: `host, port?, user, path` — without `ssh_private_key` a key pair is generated and its `public_key` returned for the SFTP server's authorized_keys; `s3`: `endpoint?, bucket, prefix?, region?` plus keys. Without `repo_password` one is generated |
| PATCH /cloud/backup/destinations/{id} | cloud.manage (tenant-wide) | same body; empty secrets keep the stored ones; the repository password can't change |
| DELETE /cloud/backup/destinations/{id} | cloud.manage (tenant-wide) | 409 while policies use it; stored backups are not touched |
| POST /cloud/backup/destinations/{id}/test | cloud.manage at the server | `{server_id}` → task opening (creating) a check repository; records reachability |
| POST /cloud/backup/destinations/{id}/reveal-password | cloud.manage (tenant-wide) | `{repo_password}`, audited — to read backups outside the RMM |
| GET /cloud/backup/policies | cloud.read | `{policies: [...]}` with `tenant_count` |
| POST /cloud/backup/policies | cloud.manage (tenant-wide) | `{name, destination_id, interval_hours: 1–720, run_at_hour?: 0–23 (UTC, intervals ≥ 24h), keep_last, keep_daily, keep_weekly, keep_monthly, enabled}` |
| PATCH /cloud/backup/policies/{id} | cloud.manage (tenant-wide) | same body |
| DELETE /cloud/backup/policies/{id} | cloud.manage (tenant-wide) | 409 while tenants use it |
| PUT /cloud/tenants/{id}/backup-policy | cloud.manage | `{policy_id}` (null = no backups) |
| PUT /cloud/tenants/{id}/links | cloud.manage | `{links: {KEY: tenant id \| null}}`: link uses of the tenant's template to tenants of the same customer that provide them (400 otherwise). Tenant responses carry `provides` (capability names) and `links` (`[{key, label, provides, required, help, target_id, target_name}]`). Changing a tenant's customer drops links to other customers; deleting a provider removes the links to it |
| GET /cloud/customers | cloud.read | customers with CloudManager settings → `{customers: [{customer_id, customer_name, domain, admin_email}]}` |
| GET /cloud/customers/{id} | cloud.read | one customer's settings (empty when none were saved) |
| PUT /cloud/customers/{id} | cloud.manage | `{domain, admin_email}`: shared by the customer's tenants. New tenants are prefilled with the admin email and offered a host name under the domain; stacks see `CUSTOMER_DOMAIN` |
| PUT /cloud/tenants/{id}/customer | cloud.manage | `{customer_id}` (null = none): the RMM customer the tenant belongs to. A tenant is one application stack, so a customer with Nextcloud, mail and Keycloak has three tenants. Tenant responses carry `customer_id` and `customer_name`; a copy keeps its source's customer; deleting the customer unassigns its tenants |
| GET /cloud/tenants/{id}/backups | cloud.read | `{backups: [{kind: backup\|restore, trigger, status, snapshot_id, snapshot_time, added_bytes, total_bytes, pruned, error, server_name, destination_name, ...}]}` |
| POST /cloud/tenants/{id}/backup | cloud.manage | backup now → `202 {task_id}` |
| POST /cloud/tenants/{id}/restore | cloud.manage | `{backup_id}` (a succeeded, unpruned snapshot of this tenant) → `202 {task_id}`; the tenant is `restoring` meanwhile |

The worker queues due backups (interval counted from the last attempt;
with `run_at_hour`, only in that UTC hour) for `running`/`stopped`
tenants whose server is online.

### Clusters, proxy and host names

Without a cluster, tenants are reached at `http://<public_host>:<port>`,
which usually only works on the local network. A **cluster** groups
servers that share one public IP, one reverse proxy and a backup policy:

- the **proxy servers** (one or more of the cluster's servers, in priority
  order) run Caddy in Docker (`rmm-proxy`, host network, ports 80/443;
  image `RMM_CADDY_IMAGE`, built from `server/internal/cloud/caddy.Dockerfile`
  with the acme-dns DNS provider, S3 certificate storage and keepalived,
  labelled `rmmagic.build=<first 12 hex of the Dockerfile's sha256>`; a
  proxy server whose image can't be pulled or carries another build label
  builds `rmmagic-caddy:<build>` locally from that Dockerfile);
- every tenant on the cluster's servers gets a **generated host name** per
  public port: `<tenant>.<base_domain>` for the primary port and
  `<tenant>-<subdomain>.<base_domain>` for the others (`subdomain` on the
  template port, default the key without `_PORT`, e.g. `acme-oo`). The MSP
  points `*.<base_domain>` at the public IP once;
- customers can add their **own domain** per tenant (custom domains);
- Caddy routes on host name to `<server private_address or
  public_host>:<port>` and obtains a Let's Encrypt certificate per name.
  Its config lists every name explicitly (no on-demand TLS), so it never
  requests certificates for names we don't serve.

**Failover.** With a floating IP (`proxy_vip`, a free IPv4 address on the
proxies' network) every proxy also runs keepalived (`rmm-vrrp`, host
network): the healthiest proxy highest in the order holds the IP (VRRP,
priority `200 - 10 × position`, router ID `vrrp_id` allocated per
cluster); a proxy whose Caddy stops answering on its admin endpoint gives
it up within seconds. The firewall forwards 80/443 to the floating IP, so
it never changes when a proxy fails or is replaced. More than one proxy
requires a floating IP and **shared certificate storage** (`cert_storage`,
an S3 bucket with its own keys, sealed with the master key; never backup
credentials, as proxies face the internet): certificates, ACME accounts,
locks and HTTP-01 tokens live there, so a standby serves the same
certificates when it takes over. Servers that stop being proxies (or whose
cluster is deleted) get a `proxy_remove` task that removes both containers
and `/opt/rmmagic-proxy`.

The proxy's config is desired state: the server builds it from the
cluster's servers, tenants and verified names and pushes it with a
`proxy_sync` task whenever its hash differs from what the proxy last
applied (on every relevant API change and on each worker tick; a sent
config that didn't take is retried after 15 minutes). The config is
validated with the image before it replaces the running one.

When the way users reach a running tenant changes (it joins or leaves a
cluster, a custom name is verified), the worker queues a `reconfigure`
task: `.env` gets the new values and the template's `post_install` hook
runs again, without restarting the stack. Deploy tasks and hooks get:

| Variable | Value |
|---|---|
| `URL_<PORT_KEY>` | base URL of each public port, e.g. `URL_NC_PORT=https://acme.cloud.example.com` (direct: `http://<public_host>:<port>`) |
| `PUBLIC_URL` | URL of the primary port |
| `PUBLIC_SCHEME` | `https` behind the cluster proxy, else `http` |
| `PUBLIC_DOMAINS` | every host name the tenant is served at (space-separated) |
| `TRUSTED_PROXIES` | the proxy's address (for `X-Forwarded-*`) |

A custom domain is served once its DNS checks out (checked when added,
every 5 minutes by the worker, or on demand):

- `http01` (default): every A/AAAA record of the name is the cluster's
  public IP (a CNAME to such a name is fine). Caddy then validates over
  HTTP / TLS-ALPN.
- `dns01`: `_acme-challenge.<name>` is a CNAME to the name we registered
  for it on our acme-dns server (`RMM_ACMEDNS_URL`); Caddy answers DNS-01
  through acme-dns, so the certificate can be issued before the name
  points at the cluster. A fixed TXT record can't work: Let's Encrypt asks
  for a new token on every issuance and renewal. Credentials are sealed
  with the master key.

When a tenant moves to a server in another cluster its custom names go
back to DNS verification; moves within a cluster keep every URL.

| Method/Path | Permission | Notes |
|---|---|---|
| GET /cloud/clusters | cloud.read | `{clusters: [...], dns01_available}`; each with `proxies: [{server_id, server_name, position, priority, status, error, caddy_version, applied_at, sync_at, vrrp_state, vrrp_state_at, vip_held, vip_checked_at}]` (`vrrp_state`: `MASTER`, `BACKUP`, `FAULT`, `STOPPED` or null; `vip_held`: whether the VIP was really on one of the proxy's interfaces at the last health check or sync), `proxy_vip`, `vrrp_id`, `active_proxy_id`, `vip_lost_since`, `vip_remediated_at`, `vip_remediations` (floating IP monitor: when no proxy with a current report holds the VIP for 2 minutes, the worker opens a critical `cloud_vip` alert on the primary proxy, sent to every notification channel, and restarts keepalived on the online proxies, again every 10 minutes while it lasts; the alert resolves when a proxy holds it again; two holders raise a warning without a restart), `cert_storage: {endpoint, bucket, prefix, region}`, `cert_storage_keys_set`, and over all proxies `proxy_status` (`in_sync`, `pending`, `error`, `no_proxy`), `proxy_error`; `proxy_server_id`/`proxy_server_name`/`caddy_version`/`applied_at` describe the primary |
| POST /cloud/clusters | cloud.manage | `{name, public_ip, base_domain, proxy_server_ids?: [...], proxy_vip?, cert_storage?: {endpoint, bucket, prefix?, region?}, cert_storage_access_key?, cert_storage_secret_key?, default_backup_policy_id?, acme_email?, acme_ca?, host_firewall?, firewall_allow?: [ip or cidr], notes?}` → `201 {id}`; `host_firewall` installs the nftables host firewall on every member (see `docs/SEGMENTATION.md`), `firewall_allow` (max 50) are extra sources allowed to tenant ports besides the proxies and the VIP; proxy servers (max 4, priority order; `proxy_server_id` alone still works) join the cluster. More than one proxy needs `proxy_vip` and `cert_storage`. Storage keys are write-only (both empty on update: kept). `acme_ca` empty = Let's Encrypt production (e.g. the staging directory for tests). 409 when the base domain is taken or a proxy serves another cluster |
| GET /cloud/clusters/{id} | cloud.read | `{cluster, servers, domains, dns01_available}`; `domains` lists every host name on the cluster's servers with `tenant_id`, `tenant_name`, `server_id`, `server_name` |
| GET /cloud/clusters/{id}/tasks | cloud.read | `{tasks}`: `proxy_sync`, `proxy_remove` and `reconfigure` tasks on the cluster's servers, newest first (max 200) |
| PATCH /cloud/clusters/{id} | cloud.manage | same body as create; proxies left out of `proxy_server_ids` get `proxy_remove` |
| DELETE /cloud/clusters/{id} | cloud.manage | 409 while servers remain; its proxies get `proxy_remove` |
| POST /cloud/clusters/{id}/sync | cloud.manage | push the proxy config again → `202 {task_ids}` |
| POST /cloud/clusters/{id}/servers | cloud.manage | `{server_id, private_address?}`: add a server (moving it out of another cluster), or set a member's private address (omitted: kept, `""`: use its public host). 409 when the server is a proxy of another cluster or its device is decommissioned |
| DELETE /cloud/clusters/{id}/servers/{serverId} | cloud.manage | take a server out of the cluster; its tenants lose their generated host names. 409 for the cluster's proxy servers (take it off the proxies first) |
| POST /cloud/clusters/{id}/segmentation/check | cloud.read | Segmentation wizard dry run. Body: `{plan, addresses: {server_id: ip}, proxy_vip?, host_firewall?, firewall_allow?}`; `plan` = `{environment: "incus"\|"physical", dmz: {vlan, cidr, gateway}, backend: {...}, backup?: {...}, mgmt?: {...}, dns?, incus_parent?, data_ports?, backup_ports?, backup_target?, rmm_address?, servers?: {server_id: {backup_address?, instance?}}}`. → `{plan (normalised), check: {issues: [{level: "error"\|"warning", server_id?, field?, message}], servers: [{server_id, address_nic, backup_address_nic, no_inventory, segments}]}}`. Proxies' addresses must be in the DMZ, nodes' in the backend (and backup); each address is looked for on the NICs the agent last reported. 400 for an invalid plan |
| POST /cloud/clusters/{id}/segmentation | cloud.manage | Same body plus `acknowledge_warnings`: stores the plan (`network_plan` on the cluster), sets the members' private addresses, the floating IP and the host firewall in one transaction, then re-syncs proxies and firewalls. `422 {check, error}` when the check has errors, or warnings that weren't acknowledged; nothing changes then |
| PATCH /cloud/servers/{id} | cloud.manage | also `{cluster_id, private_address}` (absent: unchanged; `""`: leave the cluster / use `public_host`). Tenant ports are published on the private address. Servers carry `firewall_status` (`off`, `pending`, `in_sync`, `error`), `firewall_error`, `firewall_applied_at` |
| GET /cloud/tenants/{id}/domains | cloud.read | `{domains: [{id, hostname, url, port_key, kind, validation, status, dns: [{name, type, value, note}], last_error, ...}], cluster, dns01_available}`; `status` is `pending_dns`, `verified` (in the proxy's next config) or `active` |
| POST /cloud/tenants/{id}/domains | cloud.manage | `{hostname, port_key?, validation?: http01\|dns01}` → `201` domain with the DNS records the customer must create; 409 when the name is in use (by any tenant) or the server isn't in a cluster |
| POST /cloud/tenants/{id}/domains/{domainId}/verify | cloud.manage | check the DNS now |
| DELETE /cloud/tenants/{id}/domains/{domainId} | cloud.manage | custom names only |

New tenants on a cluster's server get the cluster's backup policy
(falling back to the global default).

## AI assistant

| Method & path | Permission | Notes |
|---|---|---|
| POST /assistant/chat | any user | `{message, conversation_id?}` → `{reply, tool_calls, conversation_id}`. The server stores the conversation and loads its history itself; omit `conversation_id` to start a new one. 404 for someone else's conversation, 409 while the previous message in it is still being answered. With `Accept: application/x-ndjson` the reply is streamed as progress events ending in `done` / `error` (both carry `conversation_id`). The legacy `{messages: [...]}` form (full history from the client) still works and is not stored. A stored turn keeps running if the client disconnects; its reply is saved. |
| GET /assistant/conversations | any user | `{conversations: [{id, title, created_at, updated_at}]}` — the caller's own, most recent first (max 100) |
| GET /assistant/conversations/{id} | any user | `{conversation, messages: [{id, role, content, tool_calls, is_error, created_at}], pending}`; `pending` is true while the last message is still being answered |
| DELETE /assistant/conversations/{id} | any user | 204 |
| POST /assistant/proposals | scripts.execute on the device | Assistant only (a person gets 400): `{script_id, device_id, parameters?, timeout_s?, reason?}` → 201 `{proposal, note}` |
| GET /assistant/proposals/{id} | any user | The caller's own proposal: `{id, conversation_id, status, script: {id, name, language, body, parameters, version, current_version, ai_cleared}, device_id, device_hostname, parameters, timeout_s, reason, job_id, created_at, expires_at, decided_at}`. `status` is `pending`, `approved`, `rejected`, `expired` or `outdated` (the script was changed or archived since; `body` is then left out) |
| POST /assistant/proposals/{id}/approve | any user + scripts.execute on the device | Runs the proposed script version once, as the caller → 200 proposal with `job_id`. 409 when it is no longer pending, expired or outdated. Dashboard sessions only: API tokens and the assistant get 403 |
| POST /assistant/proposals/{id}/reject | any user | → 200 proposal. Dashboard sessions only |
| GET /assistant/settings | tenant.manage | `{enabled, provider, model, key_set, custom_prompt, default_prompt}`; `default_prompt` is the built-in instructions (read-only) |
| PUT /assistant/settings | tenant.manage | `{enabled, provider, model, api_key?, custom_prompt?}` → 204. Omitting `api_key` / `custom_prompt` keeps the stored value; `custom_prompt: ""` clears it (max 8000 characters) |

Conversations are private to the user who had them. The model receives the
last 40 stored messages as history.

**One-time run proposals.** When no script cleared for AI fits, the assistant
can call `propose_script_run` for one script on one device. The chat shows a
card with the exact script version, device and parameters; the user's
"Approve & run" runs it once, as them (audited as `job.dispatch` with the
`proposal_id`), and the script stays uncleared. A proposal belongs to the
user it was made for, can be decided once, expires after 24 hours, and is
void once the script is edited or archived. The `propose_script_run` tool
call in `tool_calls` carries the `proposal_id`.

`custom_prompt` is the tenant's own way of working. It is appended after the
built-in instructions, which win on conflict; permission checks and the
"cleared for AI" rule are enforced by the API regardless of any prompt.
