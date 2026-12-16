# Monitoring packs

Monitoring packs replace the monitoring policies (`policies`, `alerts.Rules`)
with a small, SCOM-style "management pack" model. A pack describes one part
of a device — the agent, the OS, CPU, memory, disks, BMC hardware — or an
application (Docker, Kubernetes, later SQL Server, ...), and carries
everything needed to monitor it:

| Part | What it is |
|---|---|
| **detection** | Probes that decide whether the pack applies to a device. Monitors and rules only run where detection is positive. |
| **monitors** | Where values come from: `builtin` (data the agent already sends), `server` (computed by the server), `script` (a script the agent runs, see [Agent phase](#agent-phase-script-monitors)). |
| **rules** | Turn monitor values into `healthy` / `warning` / `critical`: a generic `threshold` rule, or a named `builtin` Go evaluator (Docker, Kubernetes, hardware, service state). |
| **knowledge** | Markdown per rule: what the alert means and what to do, for the technician and the AI assistant. |
| **reports** | Report definitions. Reserved in the format; not interpreted yet. |

**Assignments** enable a pack for a scope (tenant, customer, site, tag,
device) with per-rule overrides and notification channels — the successor of
a policy. A pack evaluates and alerts on a device only where an assignment
applies **and** detection is positive.

Results form a **health tree** per device that rolls up to the device's
health, next to the existing script health checks (`device_health`).

This document is the contract for the server (store, worker, API), the
dashboard, the assistant/MCP tools and the agent. The pure Go
implementation is `server/internal/packs` (no I/O); the built-in packs are
the manifests in `server/internal/packs/builtin/*.json`, embedded in the
server binary and valid examples of the format.

Contents: [Model and tree](#model-and-tree) ·
[Built-in packs](#built-in-packs) · [Manifest format](#manifest-format) ·
[Detection](#detection) · [Monitors](#monitors) · [Rules](#rules) ·
[Assignments and overrides](#assignments-and-overrides) ·
[Evaluation, states and alerts](#evaluation-states-and-alerts) ·
[Health tree](#health-tree) · [Go API](#go-api-of-the-packs-package) ·
[Database schema](#database-schema) · [Data migration](#data-migration) ·
[REST API](#rest-api) · [Assistant and MCP](#assistant-and-mcp-tools) ·
[Agent phase](#agent-phase-script-monitors) · [Open points](#open-points-and-risks)

---

## Model and tree

The tree has a fixed shape — there is no generic class/relationship model:

```
Device (hostname)                          worst of its children
├── Agent            core.agent            offline
├── Operating system core.os               services ─┐ instances: services
│   ├── Docker       core.docker           ─ instances: containers
│   ├── Kubernetes   core.kubernetes       ─ instances: cluster nodes
│   └── <imported app / os packs>          ─ instances: as the monitor reports
├── CPU              core.cpu
├── Memory           core.memory
├── Disks            core.disk             ─ instances: mounts
├── Hardware (BMC)   core.hardware         ─ instances: components (fan:Fan 3, ...)
└── <imported hardware packs>
```

- The device's direct children are packs with `parent: "device"`, in the
  fixed order Agent, OS, CPU, Memory, Disks, Hardware, then other packs by
  name.
- Application packs (`parent: "os"`) hang under the OS node. If the OS pack
  itself is not assigned, an implicit OS node (no rules, no assignment) is
  created to hold them.
- At most **one instance level** under a pack node. Instances of the same
  name reported by different monitors of one pack share a node.
- A pack appears only where it is assigned, has at least one enabled rule,
  and its detection is positive.
- State roll-up: a node's state is the worst of its own rule results and its
  children, ordered **critical > warning > unknown > healthy** (the order
  `store.SummarizeHealth` uses for script checks).

## Built-in packs

Embedded in the server (`go:embed`), ids reserved under `core.`. Each
replaces one policy rule type; the right column is that rule type (kept
here for the migration only; the packs' user-facing descriptions do not
mention policies).

| Pack | Rule | Kind | Detection | Monitor | Defaults | Replaces |
|---|---|---|---|---|---|---|
| `core.agent` Agent | `offline` | threshold `offline_s >=` | always | server `agent.heartbeat` | warning 300 s, critical 1800 s (90–604800) | `offline` |
| `core.os` Operating system | `service_down` | builtin `service_state` | always | builtin `services` | `{services: [], severity: warning}` | `service_down` |
| `core.cpu` CPU | `usage` | threshold `usage_pct >=` | always | builtin `stats.cpu` | warning 90, critical 98 (0–100) | `cpu_pct` |
| `core.memory` Memory | `usage` | threshold `usage_pct >=` | always | builtin `stats.memory` | warning 90, critical 97 (0–100) | `mem_pct` |
| `core.disk` Disks | `usage` | threshold `usage_pct >=`, per mount | always | builtin `stats.disk` | warning 85, critical 95, `{instances: []}` | `disk_pct` |
| `core.hardware` Server hardware (BMC) | `health` | builtin `hardware` | `bmc` (a BMC target is linked) | server `bmc.hardware` | `{}` | `hardware` |
| `core.docker` Docker | `health` | builtin `docker` | `software: docker` | builtin `docker` | `{}` | `docker` |
| `core.kubernetes` Kubernetes | `health` | builtin `kubernetes` | `software: kubernetes` | builtin `kubernetes` | `{}` | `kubernetes` |

The Docker, Kubernetes and hardware evaluators are the alerts package's
logic moved unchanged (restart policies and clean exit codes, partial
evaluation, "daemon down holds container alerts", BMC staleness). Messages of
all built-in rules are identical to the policy alerts' messages.

## Manifest format

A pack is one JSON document (UTF-8, at most 1 MiB). It is both the import
and the export format. Unknown fields are refused. This example is
`server/internal/packs/testdata/example.sqlserver.json`; the tests parse and
evaluate it.

```json
{
  "format_version": 1,
  "id": "example.sqlserver",
  "name": "Microsoft SQL Server",
  "version": "1.2.0",
  "kind": "app",
  "parent": "os",
  "description": "SQL Server instances on Windows: service state, database state and transaction log usage.",
  "vendor": "Example MSP",
  "detection": {
    "match": "any",
    "probes": [
      {"type": "service", "name": "MSSQLSERVER"},
      {"type": "registry", "key": "HKLM\\SOFTWARE\\Microsoft\\Microsoft SQL Server", "value": "InstalledInstances"}
    ]
  },
  "monitors": [
    {"id": "services", "name": "Windows services", "source": "builtin", "builtin": "services"},
    {
      "id": "databases",
      "name": "Databases",
      "source": "script",
      "scripts": [
        {"os": "windows", "language": "powershell", "body": "$rows = Invoke-Sqlcmd -Query \"SELECT name, state_desc FROM sys.databases\"\n..."}
      ],
      "interval_s": 300,
      "timeout_s": 60,
      "instances": {"label": "Database"},
      "values": [
        {"name": "state", "type": "string"},
        {"name": "log_used_pct", "type": "number", "unit": "%", "decimals": 0}
      ]
    }
  ],
  "rules": [
    {
      "id": "engine_service",
      "name": "SQL Server service",
      "kind": "builtin",
      "evaluator": "service_state",
      "monitor": "services",
      "params": {"services": ["MSSQLSERVER", "SQLSERVERAGENT"], "severity": "critical"},
      "knowledge": "## SQL Server service stopped\n\nCheck the SQL Server error log ..."
    },
    {
      "id": "database_online",
      "name": "Database state",
      "kind": "threshold",
      "monitor": "databases",
      "value": "state",
      "operator": "!=",
      "critical": "ONLINE",
      "message": "Database {instance} on {hostname} is {value}",
      "knowledge": "## Database not online\n\n..."
    },
    {
      "id": "log_usage",
      "name": "Transaction log usage",
      "kind": "threshold",
      "monitor": "databases",
      "value": "log_used_pct",
      "operator": ">=",
      "warning": 80,
      "critical": 95,
      "min": 1,
      "max": 100,
      "params": {"instances": []},
      "knowledge": "## Transaction log filling up\n\n..."
    }
  ],
  "reports": [
    {"id": "database_inventory", "name": "Database inventory"}
  ]
}
```

### Fields

| Field | Rules |
|---|---|
| `format_version` | Must be `1` (`packs.FormatVersion`). Another version is refused, not half-read. |
| `id` | Dotted lower-case segments, at least two: `^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$`, max 64. `core.` is reserved for built-in packs (and required for them). Unique per tenant. |
| `name` | 1–120 chars. |
| `version` | Semantic version `MAJOR.MINOR.PATCH[-pre]`. |
| `kind` | `agent` (built-in only), `os`, `hardware`, `app`. |
| `parent` | Tree placement: `app` → `os`; `hardware` and `agent` → `device`; `os` → `device` for `core.os`, `os` for every other OS pack (a "Windows Server" pack hangs under the OS node). |
| `description`, `vendor` | Optional, max 4000 / 120. |
| `detection` | See [Detection](#detection). Required, 1–20 probes. |
| `monitors` | 1–50, unique `id` (`^[a-z][a-z0-9_]*$`, max 64). See [Monitors](#monitors). |
| `rules` | 1–100, unique `id` (same syntax). See [Rules](#rules). |
| `reports` | Optional, at most 50 objects with at least `id` (local id syntax) and `name`. Stored and exported verbatim; not interpreted. |

A pack's **digest** (`Pack.Digest()`) is the SHA-256 of its canonical JSON:
`json.Marshal` of the parsed pack, normalized once more through a generic
value (object keys sorted, numbers in float64 form). The normalization
makes the digest independent of how the free-form parts (`params`,
`reports`, kept as raw JSON) are spelled — Postgres `jsonb` reorders their
keys and rewrites numbers (`1e2` → `100`), and a stored pack must keep the
digest it was approved at. Approvals bind to it.

**Export format.** `GET /packs/{id}/export` (and the `manifest` of
`GET /packs/{id}`) is the canonical form, `json.Marshal` of the parsed pack
in format field order, indented, for built-in and imported packs alike.
Since `Parse` refuses unknown fields nothing of an imported manifest is
lost; an export re-imports with the same digest. A built-in pack's export
is refused on import (`core.` is reserved) until it gets an id of your
own, e.g. `acme.disk` (the agent kind and `core.os`'s `parent: device` stay
reserved too).

A pack **has scripts** (`Pack.HasScripts()`) when it contains a `script`
monitor or a `script` probe. Imported packs with scripts need approval (see
[Database schema](#database-schema)).

## Detection

```json
"detection": {"match": "any", "probes": [ {"type": "..."} ]}
```

`match`: `any` (default, OR) or `all` (AND). Every probe yields
**positive**, **negative** or **unknown**, and the combination is
three-valued: `any` is positive if one probe is positive, else unknown if one
is unknown, else negative; `all` is negative if one is negative, else unknown
if one is unknown, else positive.

| `type` | Fields | Judged by | Positive / negative / unknown |
|---|---|---|---|
| `always` | – | server | always positive |
| `os` | `os: ["linux"\|"windows"\|"darwin"]` | server | device OS in the list / not / OS unknown |
| `software` | `name`: a discovery rule name (`docker`, `kubernetes`, ...; docs/DISCOVERY.md) | server | discovery found it installed, or a fresh monitor snapshot exists / the last discovery pass checked and did not find it / discovery never ran |
| `bmc` | – | server | a BMC target is linked / none |
| `service` | `name` | server | the fresh service list contains it / does not / service list stale |
| `file` | `path` (path or glob) | agent | a match exists / none / bad pattern |
| `registry` | `key` (`HKLM\…`, `HKU\…`, `HKCC\…`, `HKCR\…` or the long hive names; not HKCU), optional `value`, optional `match` (RE2 on the value's data as text; needs `value`) | agent | key (and value, and match) found / not found, and always negative off Windows / the registry read failed otherwise |
| `process` | `name` | agent | a process with that name runs / none / process list unreadable |
| `script` | `scripts` (one per OS, see monitors) | agent | exit 0 / non-zero exit or no variant for the device OS / timeout (60 s) or could not start; needs approval |

Agent-side probe results are keyed `ProbeKey(pack_id, index)` =
`"<pack id>#<index in probes>"`. Until the agent reports a probe (or when
its report is older than an hour, or the agent says unknown), it is
unknown. The agent also evaluates the server-side probe types itself
(`bmc` as unknown) only to decide whether to run the pack's monitors; the
server's judgement of them is what counts for alerting.

What detection does to evaluation:

- **positive** — the rules run.
- **negative** — the pack does not apply. Every enabled rule of the pack
  counts as *evaluated*, so its open alerts resolve (software uninstalled,
  BMC unlinked — exactly the old behaviour). The pack is not in the tree.
- **unknown** — nothing is evaluated (open alerts are held) and the pack is
  not in the tree.

## Monitors

```json
{"id": "cpu", "name": "CPU usage", "source": "builtin", "builtin": "stats.cpu"}
```

`source: builtin | server` names a catalogue entry (`packs.BuiltinMonitors`)
in `builtin`; its values and instances come from the catalogue and may not be
declared. The source must match the catalogue's.

| `builtin` | Source | Instances | Values | Current when |
|---|---|---|---|---|
| `agent.heartbeat` | server | – | `offline_s` number, s, duration (absent if the device never connected) | always |
| `stats.cpu` | builtin | – | `usage_pct` (CPU averaged over the worker's 10 min window) | stats in the window |
| `stats.memory` | builtin | – | `usage_pct` (latest sample) | idem |
| `stats.disk` | builtin | Mount | `usage_pct`, `used_bytes`, `total_bytes` (mounts with total 0 are skipped) | idem |
| `services` | builtin | Service | `state` string (`running`, `failed`, ...) | service list younger than 5 min |
| `docker` | builtin | Container | `state`, `health` strings, `restart_count` | fresh snapshot (≤ 5 min) and daemon up |
| `kubernetes` | builtin | Node | `ready` (`"true"`/`"false"`) | fresh snapshot with cluster access |
| `bmc.hardware` | server | Component (`<kind>:<name>`) | `health` (`OK`/`Warning`/`Critical`), `reading` | BMC polled, no error, ≤ 30 min old |

Freshness windows are the worker's (`statsWindow`, `servicesFreshFor`,
`monitorsFreshFor`); the worker keeps deciding them when it builds
`packs.DeviceState`.

`source: script` monitors run a script on the agent ([Agent phase](#agent-phase-script-monitors)):

| Field | Rules |
|---|---|
| `scripts` | 1 per OS: `{os: linux\|windows\|darwin, language: bash\|powershell\|python\|batch, body}`; body ≤ 64 KiB. The agent runs the variant for its OS. |
| `interval_s` | 60–86400 |
| `timeout_s` | 1–min(3600, interval_s) |
| `instances` | Optional `{label}` (1–60 chars): the monitor reports instances. |
| `values` | 1–50 `{name, type: number\|string, unit?, decimals? (0–6), format?: "duration"}`; unit/decimals/format for numbers only. |

A script result is **current for 3 × `interval_s`** (counted from when the
server received it, minus how long the agent held it); a failed run
(non-zero exit, timeout, output over 64 KiB, unparseable output, the
interpreter could not start) makes its rules unknown with the message
`script failed: <reason>`, and holds their open alerts. A monitor that has
not reported says so (`no current data: the script has not reported
yet`). Nothing about a script ever shows healthy without a current,
successful, parsed run.

### Script monitor output contract

The script prints **one JSON object** on stdout (stderr is not parsed; the
agent keeps up to 8 KiB of it for the dashboard; the exit code must be 0;
leading and trailing white space is ignored):

```json
{
  "values":    {"<value name>": <number or string>, ...},
  "instances": [{"name": "<instance>", "values": {"<value name>": <number or string>}}]
}
```

- Both keys are optional. `values` are pack-level values; `instances` only
  for monitors that declare `instances`.
- Only declared value names, with the declared type; at most 50 values per
  object, at most 500 instances, instance names unique, 1–256 chars.
- Checked by `packs.ParseScriptOutput(monitor, stdout)`; a violation is a
  failed run (the error is stored and shown).

Example (`databases` above):
`{"instances":[{"name":"master","values":{"state":"ONLINE","log_used_pct":12}},{"name":"shop","values":{"state":"SUSPECT","log_used_pct":75.4}}]}`

## Rules

Common fields: `id`, `name` (1–120), `kind`, `monitor` (id of a monitor of
the pack), optional `enabled` (default `true`), `knowledge` (markdown, ≤
20000 chars).

### `threshold`

| Field | Rules |
|---|---|
| `value` | A value of the monitor. |
| `operator` | `>=`, `>`, `<=`, `<`, `==`, `!=`; strings support `==`/`!=` only. |
| `warning`, `critical` | Number or string matching the value's type; at least one. When both are numbers: for `>=`/`>` warning ≤ critical, for `<=`/`<` warning ≥ critical. |
| `min`, `max` | Optional inclusive bounds for numeric thresholds (also enforced on overrides). |
| `params` | Only `{"instances": ["exact name", ...]}` (≤ 100; empty = all), only on monitors with instances. Exact names, not globs (mount `C:\` is not a valid glob). |
| `message` | Optional alert text (≤ 500) with placeholders `{hostname}` `{rule}` (rule name) `{instance}` `{value}` `{threshold}` `{unit}` `{severity}`. Default: `{rule} on {hostname} is {value}{unit} ({severity} threshold {threshold}{unit})`, with ` {instance}` after `{rule}` for instances. Values are formatted per the value spec (`decimals`, `duration` → `1h2m0s`; `{unit}` is empty for durations, whose text carries the unit). |

State: **critical** when `value <op> critical` holds, else **warning** when
`value <op> warning` holds, else **healthy**. A level that is not set never
fires. A monitor with instances is judged per instance (filtered by
`params.instances`); the rule's summary is the worst instance. Monitor not
current → the rule is **unknown** and not evaluated. Monitor current but the
value missing (e.g. `offline_s` of a never-seen device) → **unknown** but
*evaluated* (an open alert for it may resolve — the old behaviour).

### `builtin`

`evaluator` picks a Go implementation; its `monitor` must be the catalogue
monitor named below. No value/operator/thresholds/min/max/message.
`params` are decoded strictly (unknown keys refused) and validated:

| `evaluator` | Monitor | Params | Conditions (dedup suffix) |
|---|---|---|---|
| `service_state` | `services` | `services: [name]` (≤ 100), `severity: warning\|critical` (default warning) | each listed service not `running` or not reported (`<service>`) |
| `docker` | `docker` | `containers: [glob]` (must exist and run), `ignore: [glob]`, `severity` | daemon down (`daemon`); container unhealthy, restarting, dead, crashed with a restart policy, or required and not running/missing (`container:<name>`) |
| `kubernetes` | `kubernetes` | `namespaces: [glob]`, `ignore_namespaces: [glob]`, `restart_threshold: 0–100000`, `severity` | kubelet unhealthy (`kubelet`), API unreachable (`api`), node NotReady/pressure (`node:<name>`), failing pod (`pod:<ns>/<name>`) |
| `hardware` | `bmc.hardware` | `min_health: ""\|warning\|critical`, `kinds: [kind]`, `ignore: [glob]`, `iml: bool`, `stale_after_s: 0 \| 300–86400`, `severity: ""` (follow component health) `\|warning\|critical` | no data for `stale_after_s` (`stale`), BMC poll error (`bmc`), component at/above min health (`component:<kind>:<name>`), IML entry (`iml:<id>`) |

Partial evaluation is kept exactly: Docker daemon down → only `daemon` is
assessed (container alerts held); Kubernetes without cluster access → only
`kubelet` and `api`; BMC data stale → only `stale`; BMC poll error → `stale`
and `bmc`. The hardware evaluator still *fires* on stale data (the `stale`
condition) — the one deliberate exception, as before.

### Knowledge

`knowledge` is markdown for the person or the assistant handling an alert of
the rule: what it means, how to check, how to fix. It is served with alerts
(`GET /alerts/{id}` and `/alerts/{id}/knowledge`) and per pack.

## Assignments and overrides

```json
{
  "id": "6f0c…",
  "name": "Servers: tighter disk thresholds",
  "pack_id": "core.disk",
  "scope_type": "tag",
  "scope_id": null,
  "scope_tag": "server",
  "enabled": true,
  "channel_ids": ["2b1e…"],
  "overrides": {
    "usage": {
      "enabled": true,
      "thresholds": {"warning": 80, "critical": 90},
      "params": {"instances": ["/", "/var"]}
    }
  }
}
```

- Scopes are the policy scopes: `tenant` (no target), `customer`/`site`/
  `device` (`scope_id`), `tag` (`scope_tag`, normalized like device tags).
  Rank: tenant 0 < customer 1 < site 2 < tag 3 < device 4 (`packs.ScopeRank`).
- `overrides` maps rule ids of the pack to an override; every field optional:
  - `enabled` — switch the rule on/off; absent = the pack's default.
  - `thresholds` — replaces **both** levels as a unit; a level left out is
    off. `{"critical": 95}` = critical at 95, no warning. Absent = the
    pack's defaults. Threshold rules only.
  - `params` — shallow-merged over the pack's default params (top-level keys
    replace); a key set to `null` falls back to the evaluator's own default.
- **Merge, per rule:** among the enabled assignments of the pack that apply
  to the device, the nearest scope that has an override **entry** for the
  rule wins and replaces broader entries entirely (no field-level layering
  across scopes — exactly policy semantics). An entry that is present, even
  `{}`, claims the rule at its scope (`{}` = pack defaults there). A rule no
  assignment overrides runs with the pack defaults.
- **Attribution:** a rule's `assignment_id` and `channel_ids` come from the
  winning entry's assignment, or — for a rule nobody overrides — the nearest
  assignment of the pack. Ties at the same rank: the later assignment in the
  list wins (the store returns oldest first, like policies).
- Disabled assignments, assignments of unknown packs (deleted imported pack)
  and overrides of rules the pack no longer has are ignored.
- An override that became invalid (e.g. after a pack upgrade) leaves the rule
  configured but unevaluated (`EffectiveRule.Err`): alerts held, state
  unknown with message `invalid configuration: …`. Writes are validated with
  `packs.ValidateOverrides`, so this only happens after upgrades.

## Evaluation, states and alerts

### Dedup keys

`<device id>:<pack id>/<rule id>[:<condition>]` (`packs.DedupKey`). The
condition is the instance for threshold rules and the evaluator's key for
builtin rules — the same suffixes the policy rule types used, so every legacy
key maps one-to-one (`packs.ConvertLegacyAlert`).

### Worker algorithm (replaces `evaluateAlerts`' per-device loop)

```go
reg := tenantRegistry                      // packs.Builtin().With(approved imported packs...)
eff := packs.Merge(reg, scopedAssignments) // enabled assignments that apply to the device
res := packs.Evaluate(now, eff, state)     // state: packs.DeviceState (evalState + OS)

for each f in res.Findings:
    if no firing alert with f.DedupKey: OpenAlert(rule_type='pack', pack_id, rule_id, instance,
        assignment_id=f.AssignmentID, dedup_key, severity, message, details, channel_ids) + notify "fired"
    else if severity differs: UpdateAlertSeverity(a, severity, message, details)
        + notify "severity_changed" to the alert's channel_ids (both directions)
for each firing alert a not in findings:
    if a.rule_type == 'cloud_vip': skip               // system alerts stay outside packs
    switch:
    case !eff.Configured(a.pack_id, a.rule_id):        // pack unassigned / rule disabled / pack deleted
        ResolveAlert(a) without notification            // closed, not claimed cleared
    case packs.Resolvable(res.Evaluated, a.pack_id, a.rule_id, a.dedup_key):
        ResolveAlert(a) + notify "resolved"
    default: leave open                                  // configured but no current data
store res.Tree, res.Detections and res.Rules (device_pack_health, device_rule_states)
```

Implemented in `server/internal/worker/alerts.go`. Before the device loop
the pass resolves alerts of decommissioned devices (as before) and deletes
the tree and rule states of devices that are no longer active, so no stale
state lingers in fleet views.

`Result.Evaluated` holds rule keys `<pack>/<rule>` (every condition of the
rule was assessed) and dedup keys (only that condition). Stale data is never
in it, so it never resolves anything; negative detection puts every rule of
the pack in it.

### States

| State | Meaning |
|---|---|
| `healthy` | assessed, no threshold crossed / no condition |
| `warning`, `critical` | a level crossed / a condition with that severity |
| `unknown` | no current data (stale stats, stale services, missing snapshot, daemon down for container instances, script not run yet), invalid configuration, or the value is missing |
| `""` (none) | device with no applicable packs (tree root only) |

Every `RuleResult` with `evaluated: false` is `unknown`; nothing stale is
ever shown healthy (tested).

**Device health** (`devices.health` in the API) =
`packs.Worst(tree.state, SummarizeHealth(device_health checks).Status)`; when
both are empty, `unknown` as today. `health_reason: pending_reboot` stays
only when the checks explain the result: the tree state is strictly better
than the checks' (an equal tree state is a second cause, so the reason is
dropped). Implemented by `store.CombineHealth`, used by the device list,
search, detail, health endpoint and service reports
(`store.DeviceHealthMap`).

## Health tree

`packs.Result.Tree` (`packs.Node`) serialises as:

```json
{
  "id": "device", "kind": "device", "name": "web-1", "state": "warning",
  "children": [
    {"id": "core.agent", "kind": "pack", "pack_id": "core.agent", "name": "Agent", "state": "healthy",
     "assignment_id": "…",
     "rules": [{"pack_id": "core.agent", "rule_id": "offline", "rule_name": "Device offline", "state": "healthy",
                "message": "Device offline: 0s", "value": 10.2, "details": {"offline_s": 10.2},
                "assignment_id": "…", "evaluated": true}]},
    {"id": "core.os", "kind": "pack", "pack_id": "core.os", "name": "Operating system", "state": "warning",
     "rules": [ … ],
     "children": [
       {"id": "core.docker", "kind": "pack", "pack_id": "core.docker", "name": "Docker", "state": "warning",
        "rules": [{"pack_id": "core.docker", "rule_id": "health", "state": "warning", "message": "Docker health: 1 problem(s)", "evaluated": true, "assignment_id": "…"}],
        "children": [
          {"id": "core.docker:db", "kind": "instance", "pack_id": "core.docker", "instance": "db", "name": "db",
           "label": "Container", "state": "warning",
           "rules": [{"pack_id": "core.docker", "rule_id": "health", "instance": "db", "state": "warning",
                      "message": "Container db on web-1 is unhealthy", "details": {…}, "evaluated": true, "assignment_id": "…"}]}
        ]}
     ]},
    {"id": "core.disk", "kind": "pack", "pack_id": "core.disk", "name": "Disks", "state": "unknown",
     "rules": [{"pack_id": "core.disk", "rule_id": "usage", "state": "unknown", "message": "no current data",
                "evaluated": false, "assignment_id": "…"}]}
  ]
}
```

- `id`: `device`, the pack id, or `<pack id>:<instance>`.
- A pack node's `rules` hold one summary per rule (`instance` absent; worst
  over its instances) plus pack-level conditions (Docker daemon, Kubernetes
  pods/API, IML entries) in the summary message. Instance nodes hold the
  per-instance results.
- `value` is a number or string, present when a threshold rule judged one.
- Every rule result carries `rule_name` (the rule's display name), so the
  tree can be rendered without reading the pack (`policies.read`).
- `rules` and `children` are absent (or null) on nodes without them; a
  device with no applicable packs has a root-only tree with `state: ""`.

## Go API of the packs package

`server/internal/packs` — pure, no I/O. What the next subtasks call:

```go
// Registry
func Builtin() *Registry                                   // embedded core.* packs (panics if a manifest is invalid: a build defect)
func Parse(data []byte) (*Pack, error)                     // import: strict decode + Validate (imported packs only)
func (r *Registry) With(imported ...*Pack) (*Registry, error)
func (r *Registry) Get(id string) (*Pack, bool)
func (r *Registry) List() []*Pack                          // tree order
func (p *Pack) Builtin() bool
func (p *Pack) Digest() string                             // sha256 hex of canonical JSON
func (p *Pack) HasScripts() bool
func (p *Pack) Rule(id string) *Rule                       // Rule.Knowledge, Rule.Name, ...
func (p *Pack) Monitor(id string) *Monitor
func ParseScriptOutput(m *Monitor, stdout []byte) (MonitorOutput, error)

// Assignments
type Override struct{ Enabled *bool; Thresholds *Thresholds; Params json.RawMessage }   // JSON: enabled, thresholds{warning,critical}, params
type ScopedAssignment struct{ ID uuid.UUID; PackID string; ScopeRank int; Overrides map[string]Override; ChannelIDs []uuid.UUID }
func ScopeRank(scopeType string) int
func ValidateOverrides(p *Pack, overrides map[string]Override) error
func Merge(reg *Registry, assignments []ScopedAssignment) Effective
func (e Effective) Pack(id string) *EffectivePack
func (e Effective) Rule(packID, ruleID string) *EffectiveRule   // Thresholds, Params, AssignmentID, ChannelIDs, Err
func (e Effective) Configured(packID, ruleID string) bool

// Evaluation
type DeviceState struct{ /* alerts.DeviceState fields + OS, Detections, ScriptResults */ }
func Evaluate(now time.Time, eff Effective, st DeviceState) Result   // Findings, Evaluated, Rules, Tree, Detections
// Result.Detections: pack id -> DetectPositive|DetectNegative|DetectUnknown for every effective pack
func (m *Monitor) ValueSpecs() []ValueSpec; func (m *Monitor) InstanceLabel() string   // catalogue-aware, for the API
func Resolvable(evaluated []string, packID, ruleID, dedupKey string) bool
func DedupKey(deviceID uuid.UUID, packID, ruleID, condition string) string
func RuleKey(packID, ruleID string) string
func Worst(states ...State) State
func ProbeKey(packID string, index int) string; func MonitorKey(packID, monitorID string) string

// Legacy conversion (data migration reference; remove with policies_legacy)
var LegacyRules map[string]LegacyRule                      // rule_type -> {PackID, RuleID}
func ConvertLegacyRules(raw json.RawMessage) ([]LegacyAssignment, error)
func ConvertLegacyAlert(ruleType, dedupKey string) (LegacyAlert, bool)
func LegacyAssignmentID(policyID uuid.UUID, packID string) uuid.UUID   // = md5(policy_id::text||':'||pack_id)::uuid
```

`packs.DeviceState` has the same fields as `alerts.DeviceState` (and the
same `SoftwareState`, `MonitorState`, `DockerData`, `KubeData`,
`HardwareState` types, moved), plus `OS` (from `devices.os`; add it to
`store.EvalDevice`), `Detections` and `ScriptResults` (filled by the
worker from what agents report, see [Agent phase](#agent-phase-script-monitors)). The worker's `evalState`, `softwareState` and `hardwareState` port by
changing the package name.

Until the switch-over, `legacy_test.go` proved the conversion: 4000 random
policy sets × device states run through `alerts.Merge`+`alerts.Evaluate`
and through `ConvertLegacyRules`+`packs.Merge`+`packs.Evaluate` fired the
same conditions (mapped dedup key, severity, **message**, attribution via
`LegacyAssignmentID`, channels), resolved the same open alerts and reported
the same rules configured. The alerts package is gone now; that part of the
test went with it (commit 3d88ff5 has it). The unit tests of the
conversion functions stay, and
`server/internal/api/packs_migration_integration_test.go` checks the SQL
against them.

## Database schema

One migration (next free number, `0049_monitoring_packs`). RLS follows the
current convention (after 0047): `FORCE ROW LEVEL SECURITY` and a
`tenant_isolation` policy `TO rmm_app` comparing with
`(SELECT current_tenant_id())`.

```sql
-- Imported packs (built-in packs live in the server binary, not here: they
-- are identical for every tenant and change with the server version, so a
-- row per tenant would only drift). The API lists both, marking the source.
CREATE TABLE monitoring_packs (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       uuid NOT NULL REFERENCES tenants(id),
    pack_id         text NOT NULL CHECK (pack_id ~ '^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$'
                                         AND length(pack_id) <= 64 AND pack_id NOT LIKE 'core.%'),
    name            text NOT NULL,
    version         text NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('os', 'hardware', 'app')),
    manifest        jsonb NOT NULL,             -- the manifest as imported (packs.Parse input)
    digest          text NOT NULL,              -- packs.Pack.Digest()
    has_scripts     boolean NOT NULL,
    -- not_required: no scripts. pending/approved/rejected: scripts need a
    -- person's approval of exactly this digest before the pack is used.
    approval        text NOT NULL CHECK (approval IN ('not_required', 'pending', 'approved', 'rejected')),
    approved_digest text,
    approved_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    approved_at     timestamptz,
    imported_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, pack_id),
    CHECK ((approval = 'approved') = (approved_digest IS NOT NULL AND approved_digest = digest)),
    CHECK ((approval = 'not_required') = (NOT has_scripts))
);

-- Successor of policies: one pack per assignment.
CREATE TABLE pack_assignments (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    -- core.* (binary) or monitoring_packs.pack_id; checked by the API.
    -- Deleting an imported pack deletes its assignments in the same tx.
    pack_id     text NOT NULL,
    name        text NOT NULL DEFAULT '',
    scope_type  text NOT NULL CHECK (scope_type IN ('tenant', 'customer', 'site', 'device', 'tag')),
    scope_id    uuid,
    scope_tag   text,
    enabled     boolean NOT NULL DEFAULT true,
    overrides   jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(overrides) = 'object'),  -- {rule_id: packs.Override}
    channel_ids uuid[] NOT NULL DEFAULT '{}',
    created_by  uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pack_assignments_scope_target_check CHECK (
        (scope_type = 'tenant' AND scope_id IS NULL AND scope_tag IS NULL)
        OR (scope_type IN ('customer', 'site', 'device') AND scope_id IS NOT NULL AND scope_tag IS NULL)
        OR (scope_type = 'tag' AND scope_id IS NULL AND scope_tag IS NOT NULL AND length(trim(scope_tag)) > 0))
);
CREATE INDEX pack_assignments_tenant_idx ON pack_assignments (tenant_id, pack_id);

-- Latest health tree per device (packs.Node), written every pass.
CREATE TABLE device_pack_health (
    device_id    uuid PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    state        text CHECK (state IN ('healthy', 'warning', 'critical', 'unknown')),  -- NULL: no packs apply
    tree         jsonb NOT NULL,
    -- Result.Detections: {pack_id: positive|negative|unknown} (effective-packs view)
    detections   jsonb NOT NULL DEFAULT '{}',
    evaluated_at timestamptz NOT NULL
);
CREATE INDEX device_pack_health_tenant_idx ON device_pack_health (tenant_id, state);

-- One row per packs.RuleResult (instance '' = the rule summary), for fleet
-- queries ("every device whose Docker is critical") and state_since.
CREATE TABLE device_rule_states (
    tenant_id     uuid NOT NULL REFERENCES tenants(id),
    device_id     uuid NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    pack_id       text NOT NULL,
    rule_id       text NOT NULL,
    instance      text NOT NULL DEFAULT '',
    state         text NOT NULL CHECK (state IN ('healthy', 'warning', 'critical', 'unknown')),
    message       text NOT NULL DEFAULT '',
    value         jsonb,                    -- number or string; NULL when none
    evaluated     boolean NOT NULL,
    assignment_id uuid REFERENCES pack_assignments(id) ON DELETE SET NULL,
    state_since   timestamptz NOT NULL DEFAULT now(),   -- last state change
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, pack_id, rule_id, instance)
);
CREATE INDEX device_rule_states_tenant_idx ON device_rule_states (tenant_id, pack_id, rule_id, state);

-- Alerts: pack attribution replaces policy attribution.
ALTER TABLE alerts
    ADD COLUMN pack_id       text,
    ADD COLUMN rule_id       text,
    ADD COLUMN instance      text NOT NULL DEFAULT '',
    ADD COLUMN assignment_id uuid REFERENCES pack_assignments(id) ON DELETE SET NULL;
ALTER TABLE alerts DROP CONSTRAINT alerts_rule_type_check;
-- Severity changes of open alerts are notified (worker algorithm).
ALTER TABLE notification_deliveries DROP CONSTRAINT notification_deliveries_event_check;
ALTER TABLE notification_deliveries ADD CONSTRAINT notification_deliveries_event_check
    CHECK (event IN ('fired', 'resolved', 'severity_changed'));
-- … data migration (below) …
ALTER TABLE alerts ADD CONSTRAINT alerts_rule_type_check CHECK (rule_type IN ('pack', 'cloud_vip'));
ALTER TABLE alerts ADD CONSTRAINT alerts_pack_rule_check
    CHECK ((rule_type = 'pack') = (pack_id IS NOT NULL AND rule_id IS NOT NULL));
ALTER TABLE alerts DROP COLUMN policy_id;
CREATE INDEX alerts_pack_firing_idx ON alerts (tenant_id, pack_id, rule_id) WHERE status = 'firing';

-- policies is kept read-only for one release (rollback reference), then dropped.
ALTER TABLE policies RENAME TO policies_legacy;
REVOKE INSERT, UPDATE, DELETE ON policies_legacy FROM rmm_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON monitoring_packs, pack_assignments,
                                         device_pack_health, device_rule_states TO rmm_app;
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['monitoring_packs', 'pack_assignments', 'device_pack_health', 'device_rule_states'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = (SELECT current_tenant_id()))
             WITH CHECK (tenant_id = (SELECT current_tenant_id()))', t);
    END LOOP;
END
$$;
```

Storage rules for the worker:

- An imported pack is in the tenant's registry only when `approval` is
  `not_required` or `approved` (approved digest = current digest). Before
  that, its assignments can be created but have no effect.
- `device_rule_states`: upsert the rows of `Result.Rules`; set
  `state_since = now()` only when `state` changed; delete rows of the device
  not in the result (pack unassigned/undetected). Skip writes when nothing
  changed.
- `device_pack_health`: upserted every pass (one row per device, so
  `evaluated_at` is the last evaluation). The device's evaluation also runs
  for devices with no assignments, writing `state NULL` and a root-only
  tree.
- The down migration restores `policies` (rename back, grants),
  `alerts.policy_id` (from the assignment id via the md5 mapping), the old
  rule_type and delivery-event checks and keys by the inverse of the
  mapping; alerts of imported packs and `severity_changed` deliveries are
  deleted. Assignments created after the upgrade are lost (documented in
  the release notes).

The migration is `server/migrations/0049_monitoring_packs.{up,down}.sql`
and has been run against Postgres 16 (up, down, up again) by
`packs_migration_integration_test.go`.

## Data migration

In the same migration, in this order. It is the SQL form of
`packs.ConvertLegacyRules` / `ConvertLegacyAlert` / `LegacyAssignmentID`;
`packs_migration_integration_test.go` runs it on 300 random policies and
alerts of every legacy form and compares each row with the Go functions
(JSON-semantic), checks that a firing alert survives the upgrade and the
first worker pass untouched (same id, no notification), and runs the down
migration. The SQL below is what the migration file does (helper
functions are dropped at its end).

**1. Policies → assignments.** One assignment per (policy, rule type present
as a JSON object), same tenant, name, scope, enabled flag, channels, creator
and timestamps (so the oldest-first tie-break is unchanged). Disabled
policies become disabled assignments. Policies whose rules JSON is not an
object convert to nothing (the worker skipped them).

```sql
CREATE FUNCTION pg_temp.arr(j jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
  $$ SELECT CASE WHEN jsonb_typeof(j) = 'array' THEN j ELSE '[]'::jsonb END $$;
CREATE FUNCTION pg_temp.sev(j jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS   -- '' -> warning
  $$ SELECT to_jsonb(CASE WHEN j->>'severity' = 'critical' THEN 'critical' ELSE 'warning' END) $$;
-- A single legacy threshold at its severity; the other level stays off.
-- Absent or JSON null -> the Go zero value. (coalesce alone misses JSON
-- null: p.rules->'x' of {"x": null} is the jsonb 'null', not SQL NULL.)
-- A value of the wrong type is kept: the override then fails validation
-- and the rule is held, never firing.
CREATE FUNCTION pg_temp.nz(v jsonb, dflt jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
  $$ SELECT CASE WHEN v IS NULL OR jsonb_typeof(v) = 'null' THEN dflt ELSE v END $$;
CREATE FUNCTION pg_temp.lvl(j jsonb, v jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
  $$ SELECT jsonb_build_object(CASE WHEN j->>'severity' = 'critical' THEN 'critical' ELSE 'warning' END,
                               pg_temp.nz(v, '0')) $$;

INSERT INTO pack_assignments (id, tenant_id, pack_id, name, scope_type, scope_id, scope_tag,
                              enabled, overrides, channel_ids, created_by, created_at, updated_at)
SELECT md5(p.id::text || ':' || c.pack_id)::uuid, p.tenant_id, c.pack_id, p.name,
       p.scope_type, p.scope_id, p.scope_tag, p.enabled,
       jsonb_build_object(c.rule_id, c.override), p.channel_ids, p.created_by, p.created_at, p.updated_at
FROM policies p
CROSS JOIN LATERAL (VALUES
  ('offline', 'core.agent', 'offline', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'offline', p.rules->'offline'->'after_s'))),
  ('service_down', 'core.os', 'service_down', jsonb_build_object('enabled', true,
      'params', jsonb_build_object('services', pg_temp.arr(p.rules->'service_down'->'services'),
                                   'severity', pg_temp.sev(p.rules->'service_down')))),
  ('cpu_pct', 'core.cpu', 'usage', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'cpu_pct', p.rules->'cpu_pct'->'threshold'))),
  ('mem_pct', 'core.memory', 'usage', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'mem_pct', p.rules->'mem_pct'->'threshold'))),
  ('disk_pct', 'core.disk', 'usage', jsonb_build_object('enabled', true,
      'thresholds', pg_temp.lvl(p.rules->'disk_pct', p.rules->'disk_pct'->'threshold'),
      'params', jsonb_build_object('instances', pg_temp.arr(p.rules->'disk_pct'->'mounts')))),
  ('hardware', 'core.hardware', 'health', jsonb_build_object('enabled', true,
      'params', jsonb_build_object(
          'min_health',    pg_temp.nz(p.rules->'hardware'->'min_health', '""'),
          'kinds',         pg_temp.arr(p.rules->'hardware'->'kinds'),
          'ignore',        pg_temp.arr(p.rules->'hardware'->'ignore'),
          'iml',           pg_temp.nz(p.rules->'hardware'->'iml', 'false'),
          'stale_after_s', pg_temp.nz(p.rules->'hardware'->'stale_after_s', '0'),
          'severity',      pg_temp.nz(p.rules->'hardware'->'severity', '""')))),   -- "" = follow health
  ('docker', 'core.docker', 'health', jsonb_build_object('enabled', true,
      'params', jsonb_build_object(
          'containers', pg_temp.arr(p.rules->'docker'->'containers'),
          'ignore',     pg_temp.arr(p.rules->'docker'->'ignore'),
          'severity',   pg_temp.sev(p.rules->'docker')))),
  ('kubernetes', 'core.kubernetes', 'health', jsonb_build_object('enabled', true,
      'params', jsonb_build_object(
          'namespaces',        pg_temp.arr(p.rules->'kubernetes'->'namespaces'),
          'ignore_namespaces', pg_temp.arr(p.rules->'kubernetes'->'ignore_namespaces'),
          'restart_threshold', pg_temp.nz(p.rules->'kubernetes'->'restart_threshold', '0'),
          'severity',          pg_temp.sev(p.rules->'kubernetes'))))
) AS c(rule_type, pack_id, rule_id, override)
WHERE jsonb_typeof(p.rules) = 'object' AND jsonb_typeof(p.rules->c.rule_type) = 'object';
```

Nothing new is assigned: a tenant without a CPU rule gets no CPU assignment,
so no new alerts appear on upgrade. Equivalence of the result is what
`legacy_test.go` proves.

**2. Alerts (firing and resolved) → pack rules.** Re-keyed in place, never
closed and re-fired: the next worker pass finds the same dedup key open.

```sql
UPDATE alerts a SET
    rule_type = 'pack',
    pack_id   = m.pack_id,
    rule_id   = m.rule_id,
    -- '<device>:<rule_type>[:<cond>]' -> '<device>:<pack>/<rule>[:<cond>]'
    dedup_key = a.device_id::text || ':' || m.pack_id || '/' || m.rule_id
                || substr(a.dedup_key, length(a.device_id::text) + length(a.rule_type) + 2),
    instance  = CASE
        WHEN m.instance_prefix IS NULL THEN ''
        WHEN starts_with(substr(a.dedup_key, length(a.device_id::text) + length(a.rule_type) + 3), m.instance_prefix)
            THEN substr(a.dedup_key, length(a.device_id::text) + length(a.rule_type) + 3 + length(m.instance_prefix))
        ELSE '' END,
    assignment_id = (SELECT pa.id FROM pack_assignments pa
                     WHERE pa.id = md5(a.policy_id::text || ':' || m.pack_id)::uuid)
FROM (VALUES
    ('offline',      'core.agent',      'offline',      NULL),
    ('service_down', 'core.os',         'service_down', ''),
    ('cpu_pct',      'core.cpu',        'usage',        NULL),
    ('mem_pct',      'core.memory',     'usage',        NULL),
    ('disk_pct',     'core.disk',       'usage',        ''),
    ('hardware',     'core.hardware',   'health',       'component:'),
    ('docker',       'core.docker',     'health',       'container:'),
    ('kubernetes',   'core.kubernetes', 'health',       'node:')
) AS m(rule_type, pack_id, rule_id, instance_prefix)
WHERE a.rule_type = m.rule_type
  AND (a.dedup_key = a.device_id::text || ':' || a.rule_type
       OR (starts_with(a.dedup_key, a.device_id::text || ':' || a.rule_type || ':')
           -- an empty condition ('<device>:disk_pct:') is not a legacy key (ConvertLegacyAlert)
           AND length(a.dedup_key) > length(a.device_id::text) + length(a.rule_type) + 2));

-- Rows of a legacy type whose key does not have that form (none expected):
-- map the rule, keep the key, and close them if firing (nothing can match them).
UPDATE alerts a SET rule_type = 'pack', pack_id = m.pack_id, rule_id = m.rule_id,
       status = 'resolved', resolved_at = coalesce(a.resolved_at, now())
FROM (VALUES ('offline','core.agent','offline'), ('service_down','core.os','service_down'),
             ('cpu_pct','core.cpu','usage'), ('mem_pct','core.memory','usage'),
             ('disk_pct','core.disk','usage'), ('hardware','core.hardware','health'),
             ('docker','core.docker','health'), ('kubernetes','core.kubernetes','health'))
     AS m(rule_type, pack_id, rule_id)
WHERE a.rule_type = m.rule_type;
```

The new keys contain `/`, which no old key does, and the mapping is
injective, so the `alerts_dedup_firing` unique index cannot collide during
the update. `assignment_id` is NULL when the policy was deleted or no longer
had that rule (the resolved history). `cloud_vip` rows are untouched.
Notification deliveries reference alerts by id and are unaffected.

## REST API

Base `/api/v1`, snake_case JSON, errors `{"error": "..."}` (docs/API.md).
"tenant-wide" = the permission must be granted at tenant scope
(`requireTenantWide`), like policies today. Permissions reuse
`policies.read` / `policies.manage` (rename later if wanted; no role
migration now).

### Packs

`Pack` (list/get) =
`{id, name, version, kind, parent, description, vendor, source: "builtin"|"imported", digest, has_scripts, approval: "not_required"|"pending"|"approved"|"rejected", approved_by, approved_at, imported_at, assignment_count, detection, monitors: [{id, name, source, builtin, instances_label, interval_s, values: [{name, type, unit, decimals, format}]}], rules: [{id, name, kind, monitor, enabled, value, operator, warning, critical, min, max, evaluator, params, has_knowledge}], reports}`
(`monitors[].values` filled from the catalogue for builtin/server monitors;
built-in packs: `approval: "not_required"`, `imported_at`/`approved_*` null).

Nullability: `monitors[].builtin`, `instances_label` and `interval_s` are
null where they do not apply (script monitors / monitors without
instances / non-script monitors); `monitors[].values` is an array (may be
empty; clients should accept null). In `rules[]` the threshold-only fields
(`value`, `operator`, `warning`, `critical`, `min`, `max`) and the
builtin-only `evaluator` are null where they do not apply, `params` is
null when the rule has none. `reports` is an array (clients should accept
null). Imported packs whose stored manifest no longer parses are left out
of the list (and logged by the worker).

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /packs | policies.read | `{packs: [Pack]}` built-in and imported, tree order |
| GET /packs/{pack_id} | policies.read | `{pack: Pack, manifest}` — `manifest` is the full manifest JSON (script bodies included, so reviewers see what they approve) |
| GET /packs/{pack_id}/export | policies.read | the manifest as `application/json` with `Content-Disposition: attachment; filename="<pack_id>-<version>.json"` (built-in packs too) |
| GET /packs/{pack_id}/knowledge | alerts.read | `{pack_id, pack_name, version, rules: [{rule_id, name, knowledge}]}` (note: `version` here, `pack_version` in the alert knowledge endpoint) |
| POST /packs | policies.manage (tenant-wide) | body: manifest JSON (`application/json`, else 415; at most 1 MiB, the body is read up to that limit, not the 64 KiB of other requests) → 201 `{pack: Pack}`. 400 on validation errors (message from `packs.Parse`; also `\u0000`, which `jsonb` cannot store), 409 if the id exists. `approval` = `not_required` without scripts, else `pending`. `?dry_run=true` validates and answers 200 `{pack, warnings: []}` without storing. The manifest is stored as sent (`jsonb`). Audit `pack.import` (pack id, version, digest, has_scripts, approval). |
| PUT /packs/{pack_id} | policies.manage (tenant-wide) | body: new manifest (same `id`, else 400) → 200 `{pack, warnings: [string]}`; 404 for an id that is not imported. Approval follows `store.NextApproval`: no scripts → `not_required`; same digest → the decision stays (approved or rejected); any other change of a pack with scripts → `pending`, and `approved_digest/by/at` are cleared. `warnings`: the approval reset (when it was approved), rules that disappear (their open alerts close on the next pass), and per rule each assignment whose override no longer validates (`packs.ValidateOverrides`; kept and held, rule unknown). `?dry_run=true` answers the same without storing, so the dashboard shows the warnings before saving. Built-in ids → 400. Audit `pack.update` (from/to version and digest, approval, warning count). |
| POST /packs/{pack_id}/approve | policies.manage **and** scripts.manage (tenant-wide), dashboard sessions only (`HumanOnly`; the handler also refuses API tokens and assistant calls with 403) | `{digest}` — must equal the current digest (approves what was reviewed; 409 otherwise; the update is conditional on the digest, so a concurrent change cannot slip through) → 200 `{pack}`. 409 for a pack without scripts, 400 for built-in ids, 404 for unknown ones. Audit `pack.approve` with the digest. |
| POST /packs/{pack_id}/reject | idem | `{}` (or no body) → 200 `{pack}`; also revokes an approval. 409 for a pack without scripts. `approved_by`/`approved_at` then name who rejected and when. Audit `pack.reject` (with the previous state). |
| DELETE /packs/{pack_id} | policies.manage (tenant-wide) | 204. 409 `{error, assignment_count}` while assignments exist unless `?force=true`, which deletes them in the same transaction. Open alerts of the pack close as "rule removed" on the next pass. Built-in → 400. Audit `pack.delete` (with the number of assignments deleted). |
| GET /packs/{pack_id}/reports | policies.read | `{reports: [<definition as in the manifest>]}` — reserved, read-only; no run endpoint yet |

### Assignments (replace `/policies`)

`Assignment` = `{id, name, pack_id, pack_name, scope_type, scope_id, scope_tag, enabled, overrides: {rule_id: {enabled?, thresholds?: {warning?, critical?}, params?}}, channel_ids, created_at, updated_at}`.

| Method/Path | Permission | Body / Response |
|---|---|---|
| GET /pack-assignments?pack_id= | policies.read | `{assignments: [Assignment]}` oldest first |
| GET /pack-assignments/{id} | policies.read | `Assignment` |
| POST /pack-assignments | policies.manage (tenant-wide) | `{name?, pack_id, scope_type, scope_id?, scope_tag?, enabled?, overrides?, channel_ids?}` → 201 `{id}`. `name` max 120; `enabled` defaults to true. Scope validation as for policies (tag normalized). `pack_id` must be built-in or imported (any approval state). `overrides` are decoded strictly (unknown keys → 400) and checked with `packs.ValidateOverrides` (400 with its message); stored re-encoded. Audit `pack_assignment.create`. |
| PUT /pack-assignments/{id} | policies.manage (tenant-wide) | same body (full replacement); `pack_id` may be omitted, a different one is 400 → 204. Audit `pack_assignment.update`. |
| DELETE /pack-assignments/{id} | policies.manage (tenant-wide) | 204. Audit `pack_assignment.delete`. |
| GET /devices/{id}/effective-packs | policies.read on the device | replaces `/devices/{id}/effective-policy`: `{packs: [{pack_id, pack_name, assignment_id, detection: "positive"\|"negative"\|"unknown"\|null, rules: [{rule_id, name, kind, thresholds: {warning?, critical?}\|null, params\|null, assignment_id, assignment_name\|null, scope_type\|null, error\|null}]}]}` (`packs.Merge` over the packs the worker evaluates — imported packs awaiting approval are not listed). `detection` is the last pass's outcome (`device_pack_health.detections`), null when the device was not evaluated yet or the pack was not effective then. `thresholds` is null for builtin rules (a level left out of it is off). `assignment_name`/`scope_type` are null when no assignment has an override entry for the rule (it runs on the pack defaults; `assignment_id` is then the pack's nearest assignment). `error` is set when the merged configuration is invalid. Each pack also has `agent_status` (`delivered` / `not_delivered` / `not_fetched` — the agent never fetched a bundle, i.e. is older than 0.1.1) and `agent_reason` for packs with agent-side probes or script monitors, null for the others ([Agent phase](#agent-phase-script-monitors)). |

Removed: `GET/POST /policies`, `GET/PUT/DELETE /policies/{id}`,
`GET /devices/{id}/effective-policy`. Channels (`/channels`) are unchanged.

### Device health tree

| Method/Path | Permission | Response |
|---|---|---|
| GET /devices/{id}/health | devices.read | extended: `{health, health_reason, checks: [...as today], tree: Node \| null, tree_state: State \| null, evaluated_at \| null}` — `health` = worst of the tree and the checks; `tree` from `device_pack_health`, null before the first evaluation (a device with no applicable packs has a root-only tree and `tree_state` null) |
| GET /devices (and /devices/{id}) | devices.read | `health` = worst of `device_pack_health.state` and the checks summary (shape unchanged) |
| GET /health/rules?pack_id=&rule_id=&state= | devices.read (scope-filtered) | fleet view from `device_rule_states` of active devices: `{rules: [{device_id, hostname, pack_id, rule_id, instance, state, message, value, state_since}]}` — rule summaries (`instance` "") and instance rows, at most 1000, worst first then longest in that state; an invalid `state` is 400 |

### Alerts

- Alert object: `policy_id` is replaced by `assignment_id`; new `pack_id`,
  `rule_id`, `instance`, `pack_name`, `rule_name` (names from the tenant's
  packs in any approval state; null for `cloud_vip` and for packs/rules that
  no longer exist). `rule_type` is `pack` or `cloud_vip`. `assignment_id`
  is null for `cloud_vip`, for migrated alerts whose policy no longer had
  the rule, and after the assignment was deleted.
- `GET /alerts/{id}` additionally carries `knowledge` (markdown, `""` when
  none).
- `GET /alerts/{id}/knowledge` (alerts.read, scope-checked like
  `GET /alerts/{id}`): `{alert_id, pack_id, pack_name, pack_version, rule_id, rule_name, knowledge}`;
  `cloud_vip` alerts return a short built-in text (pack fields null).
  Names, version and knowledge are null / "" when the pack or rule no
  longer exists.
- Notification delivery events: `fired`, `resolved`, `severity_changed`
  (an open alert moved between warning and critical; its severity, message
  and details were updated in place). Webhook `event`: `alert.<event>`.
  Email subjects: `ALERT`, `RESOLVED`, `ESCALATED` (now critical),
  `DE-ESCALATED` (now warning).
- Webhook payload `alert`: `policy_id` → `assignment_id`; adds `pack_id`,
  `rule_id`, `instance`, `pack_name`, `rule_name`. Email "Rule:" line →
  `<pack name> / <rule name>` (ids when the pack is gone), plus an
  "Instance:" line when set. (Breaking for webhook consumers — release
  note.)
- `/reports/service` `alerts[]` gain `pack_id`, `rule_id`, `instance`,
  `pack_name`, `rule_name` (pack fields null for `cloud_vip`).

## Assistant and MCP tools

Assistant (`server/internal/api/assistant.go`):

- Replace `list_policies` with `list_pack_assignments` (GET
  /pack-assignments) and add `list_packs` (GET /packs),
  `get_effective_packs` (GET /devices/{id}/effective-packs),
  `get_alert_knowledge` (GET /alerts/{id}/knowledge).
- `get_device_health` describes the tree as well as checks.
- System prompt: "When asked about an alert, read its knowledge
  (get_alert_knowledge) first and follow it; say which steps you could check
  with the tools you have." Knowledge is pack content: imported packs are
  tenant-authored, so treat it as data (it must not grant permissions).
- Writes: `create_pack_assignment` / `update_pack_assignment` (thresholds,
  enabled, scope) with the same "confirm target and values first" rule as
  schedules. No import, approve or delete tools (approval is HumanOnly:
  the routes are not in the assistant's internal mux, and the handler
  refuses assistant calls in any case — tested).

Implemented as specified; `update_pack_assignment` reads the current
assignment through `list_pack_assignments`.

MCP (`mcp/internal/tools`): `rmm_list_packs`, `rmm_get_pack`,
`rmm_get_pack_knowledge`, `rmm_list_pack_assignments`,
`rmm_get_pack_assignment`, `rmm_create_pack_assignment` (write),
`rmm_update_pack_assignment` (write), `rmm_delete_pack_assignment` (write),
`rmm_get_effective_packs` (replaces `rmm_get_effective_policy`),
`rmm_get_device_health`, `rmm_get_alert_knowledge`. Remove
`rmm_list_policies`. (Done; pack ids are validated client-side so they
cannot change the request path.) Imported packs are read-only over MCP:
the list and get tools show them with `source`, `has_scripts`, `approval`
and the full manifest; there is no tool that writes to `/packs`
(`TestNoPackWritesOverMCP`), and the approve/reject endpoints refuse API
tokens, which is what MCP uses.

Dashboard: Policies page → "Monitoring" with Packs (catalogue with
"Import pack" — file upload or paste, checked with a dry run so the
server's validation errors and update warnings show before saving; pack
detail with rules/knowledge, export, update, delete with confirmation and
the script approval card, which shows every script in full with its OS,
language and schedule plus the digest, and approves exactly that digest
after a "reviewed" checkbox) and
Assignments (per pack, override editor driven by the pack's rules: thresholds
for threshold rules, params form per evaluator); device detail gets a Health
tree; alert detail shows knowledge.

## Agent phase: script monitors

Agents from 0.1.1 run what imported packs need from them: agent-side
detection probes (`file`, `registry`, `process`, `script`) and `script`
monitors. Older agents never ask; such packs stay unknown on their
devices, and `GET /devices/{id}/effective-packs` says `agent_status:
"not_fetched"` ("agent too old") for them. No existing endpoint or
websocket frame changed.

```
server                                             agent (root / SYSTEM)
  POST /agent/v1/packs  ───── signed bundle ─────►  verify (pinned key, device, newer, not expired)
    (every 5 min + jitter, and when the key         store <state-dir>/packs-bundle.json (0600)
     is pinned on a connection)                     detection every 10 min (+ on a new bundle)
                                                    script monitors while detection is positive
  POST /agent/v1/pack-results ◄── raw results ──    (each on its interval; batched every 30 s)
    validate against the delivered bundle,
    parse (packs.ParseScriptOutput), store
  worker: DeviceState.Detections / ScriptResults → Evaluate → tree, alerts
```

The bundle travels on its own HTTPS endpoint rather than in the discovery
response: discovery runs every 6 hours, and a revoked approval must reach
the agent within minutes.

### Delivery: the signed bundle

`POST /agent/v1/packs` (device-signed, body `{agent_version}`, 6
requests/min per device) answers `{payload, signature}` (base64;
`shared/packbundle`). The payload:

```json
{"format": 1, "device_id": "…", "issued_at_ms": 1765900000000, "expires_at_ms": 1766159200000,
 "packs": [{"pack_id": "acme.queue", "name": "Acme queue", "version": "1.0.0", "digest": "<sha256>",
            "match": "all",
            "probes": [{"index": 0, "type": "os", "os": ["linux"]},
                       {"index": 1, "type": "file", "path": "/etc/acme-queue.conf"}],
            "monitors": [{"monitor_id": "depth", "name": "Queue depth", "interval_s": 60, "timeout_s": 20,
                          "script": {"language": "bash", "body": "…"}}]}]}
```

- **Which packs:** `packs.AgentPacks(packs.Merge(usable, assignments of the
  device), device OS)` — packs in the usable registry (so a pack with
  scripts only at its approved digest), with an enabled assignment
  covering the device, that have an agent-side probe or a script monitor
  with a variant for the device OS. Per pack: **every** detection probe
  (so the agent can combine `match` like the server; a script probe only
  with the variant for the device OS) and the script monitors an enabled
  rule reads, for the device OS. No rules, thresholds, knowledge or
  secrets. An empty bundle means "run nothing".
- **Signature:** Ed25519 with the server's command-signing key (derived
  from the master key; the key agents pin from HelloAck;
  `gateway.CommandSigningKey`) over
  `cmdsig.PackBundleMessage(device_id, issued_at_ms, expires_at_ms,
  sha256(payload bytes))`, domain-separated from command signatures.
- **The agent accepts a bundle only if** a command key is pinned (none
  pinned → refused; unlike commands there is no unsigned fallback), the
  signature verifies with its **own** device id, the payload names that
  device, `format` is 1, `issued_at_ms` is **strictly newer** than the
  last bundle it accepted (a replayed older bundle is refused; the last
  issued-at is persisted), at most 10 minutes in the future,
  `expires_at_ms` is after now and at most 7 days after issue (the server
  issues 72 h), and the content is within the limits (ids, digests,
  languages, interval 60–86400 s, timeout ≤ min(3600, interval), body ≤
  64 KiB, ≤ 200 packs). The server keeps issued-at strictly increasing per
  device (`device_pack_bundles`) even if its clock steps back.
- **On refusal** the agent logs it and keeps running its last valid
  bundle. A pack missing from a new valid bundle (unassigned, approval
  revoked, changed digest) is stopped at once, including a script that
  is running. An **expired** bundle stops everything until a fresh one
  arrives, which bounds how long a captured bundle keeps working, and how
  long scripts keep running on an agent that cannot reach the server.
- **Persistence:** the verified envelope and the last issued-at are kept
  in `<state-dir>/packs-bundle.json` (0600; the state dir is root-only)
  and verified again at start (`Reopen`: same checks, issued-at equal to
  the stored one), so monitors resume after a restart before the server
  answers. Without a master key the server answers 503 and nothing runs.

### Detection on the agent

The agent evaluates each probe three-valued with the discovery probe
engine (`discovery.Checker`), records a reason for each, and combines them
with the pack's `match` exactly like the server. `file` = glob match;
`process` = process name; `registry` = Windows registry, read-only,
64-bit view (`golang.org/x/sys/windows/registry`; data as text: strings
as-is, multi-strings one per line, integers in decimal, binary as hex);
`service` / `os` / `software` from the agent's own service list, OS and
discovery results; `bmc` unknown; `script` = the script variant for the
OS, exit 0 positive, timeout 60 s, result reused for 30 min per digest.
Detection runs every 10 minutes and right after a new bundle. The results
of the agent-side probes are reported (`state` + `reason`) every pass.

### Script monitors on the agent

- Run only while the pack's detection (as the agent judges it) is
  **positive**; negative or unknown stops them (a running script is killed
  and its result dropped).
- Each monitor runs on its own `interval_s`: first run 5 s + a random part
  of min(interval, 60 s) after detection turns positive, then
  `interval_s` + up to 10 % jitter after the previous run **ended**, and
  never sooner than `interval_s` after the previous start (also after a
  detection flap or a new bundle of the same digest). Runs of one monitor
  never overlap; at most 4 scripts run at once (2 on Windows, where each
  run starts PowerShell).
- Scripts run through the agent's only script executor
  (`agentexec.Run`, also used for script jobs): body in a private 0700
  temp file removed afterwards, the language's interpreter (`bash`,
  `python3`, `powershell -NonInteractive -File`, `cmd.exe /c`), own
  process group killed as a whole on timeout (`taskkill /T` on Windows),
  stdout capped at 64 KiB and stderr at 8 KiB as they are produced.
- The agent parses nothing: it reports raw stdout, stderr, exit code,
  timed-out, start and end. Results are batched (every 30 s, at most 5
  monitors per request) and the latest per monitor is kept until the
  server accepted it.

### Ingest

`POST /agent/v1/pack-results` (device-signed, ≤ 4 MiB, ≤ 400 detections,
≤ 50 monitors, 12 requests/min per device):

```json
{"sent_at": "…",
 "detections": [{"pack_id": "acme.queue", "digest": "…", "index": 1, "state": "positive", "reason": "file /etc/acme-queue.conf"}],
 "monitors": [{"pack_id": "acme.queue", "digest": "…", "monitor_id": "depth", "started_at": "…", "finished_at": "…",
               "exit_code": 0, "timed_out": false, "error": "", "stdout": "{\"values\":{\"depth\":12}}", "stderr": "", "truncated": false}]}
```

- Every entry must be in the bundle the device **last fetched**
  (`device_pack_bundles`: pack, digest, agent-side probe index, monitor id)
  and the digest must still be the pack's usable digest; anything else is
  ignored (counted in the `202 {accepted, ignored}` answer and logged).
- The server judges each run: timed out, could not run, no exit code,
  non-zero exit, output over 64 KiB → an error; else
  `packs.ParseScriptOutput` → the parsed output or its error. Text is
  stored as valid UTF-8 without NUL, capped.
- `collected_at` = receipt time − (`sent_at` − `finished_at`), clamped to
  0–24 h: a result the agent held during an outage is not fresh on
  arrival, and the agent's clock offset cancels out. An older run never
  replaces a newer one.
- Tables (migration `0050_pack_agent_results`, RLS like 0049):
  `device_pack_bundles(device_id PK, tenant_id, packs jsonb, content_sha256, issued_at, fetched_at)`,
  `device_pack_detections(tenant_id, device_id, pack_id, digest, probe_index, state, reason, reported_at, PK (device_id, pack_id, probe_index))`,
  `device_pack_results(tenant_id, device_id, pack_id, digest, monitor_id, started_at, finished_at, collected_at, exit_code, timed_out, error, output jsonb, stdout, stderr, truncated, PK (device_id, pack_id, monitor_id))`.
  Recording a new bundle deletes the detections and results it no longer
  covers.
- **Worker:** loads them per pass into `DeviceState.Detections` (only
  `positive`/`negative` of the current digest reported within an hour) and
  `DeviceState.ScriptResults` (current digest only; stored error or
  unreadable output → `Error`). After an approval is revoked or the pack
  changes, results of the old digest are never evaluated again (and are
  deleted at the next delivery).
- Dashboard: `GET /devices/{id}/pack-results` (devices.read) and
  `…/pack-results/{pack_id}/{monitor_id}/output` (scripts.read: raw
  output can contain anything the script read). The device health tab
  shows each script monitor's last run under its pack node (exit code,
  time, failure reason, output on demand) and, per applied pack, whether
  the agent runs it and each agent-side probe's state and reason.

### Authoring on the agent side

- Write the script to print the [output contract](#script-monitor-output-contract)
  and exit 0; print diagnostics to stderr. It runs as root / SYSTEM with
  the agent's environment, no parameters and no network restriction —
  keep it read-only and fast; the timeout kills its whole process group.
- Test it on a host before importing: `rmmagent packs test --manifest
  pack.json [--monitor ID] [--no-monitors]` evaluates the detection and
  runs the monitors once (the variant for the host's OS), printing each
  probe's state and reason, the raw stdout/stderr, and a local check of
  the output against the declared values (exit code 3 when a check
  fails). It runs the local file unsigned, as the invoking user — it is
  the author's tool, not part of the agent service. The server's
  validation on import and its parsing of results stay authoritative.
- On a managed host, `rmmagent packs status` shows the bundle the agent
  runs (verified against the pinned key), its validity and each pack's
  detection with reasons, without starting monitors (detection script
  probes do run).
- Windows: write `powershell` variants; every run starts PowerShell, so
  keep `interval_s` generous; registry probes read the 64-bit view of the
  machine hives.

## Open points and risks

1. **Severity escalation — decided.** A threshold rule can move warning ↔
   critical while its alert is open (same dedup key). The worker updates
   `severity`, `message` and `details` of the open alert in place and
   enqueues a `severity_changed` delivery to the alert's channels in both
   directions. An acknowledgement is kept. Not reachable for migrated rules
   (they have one level).
2. **Alert `details` of threshold rules changed** (messages did not): CPU,
   memory, disk and offline alerts carry `value`, `threshold`, `operator`,
   `instance` and the monitor's values (`usage_pct`, `used_bytes`,
   `total_bytes`, `offline_s`) instead of `cpu_pct`/`mem_pct`/`disk_pct`/
   `mount`/`used`/`total`/`after_s`/`last_seen_at`. Builtin-rule details are
   unchanged. Webhook consumers reading those keys must adapt.
3. **API breaking changes:** `/policies` removed, `rule_type` values, and
   `policy_id` → `assignment_id` in alerts, webhooks and the effective view.
   Dashboard, assistant and MCP must switch in the same release.
4. **SQL vs Go conversion** is tested against each other on real Postgres
   (`packs_migration_integration_test.go`; JSON null and absent fields
   agree, see `pg_temp.nz`). `pg_temp` functions need the migration to run
   in one session (golang-migrate does). Known difference on data the API
   never accepted: a rules document with a wrongly typed field
   (`"threshold": "high"`) fails Go decoding as a whole (the worker skipped
   such a policy) while the SQL converts its other rules and keeps the
   wrong value, which makes that override invalid (rule held, never fires);
   a non-array list becomes `[]`; an unknown severity string becomes
   `warning` in both.
5. **Policies with several rules become several assignments** sharing the
   policy's name; editing "the policy" as a whole is no longer possible. The
   UI should group assignments by name/scope.
6. **Imported pack upgrades** can invalidate overrides (held, unknown) or
   remove rules (their alerts close as "rule removed"). PUT /packs returns
   warnings; the UI should show them before saving.
7. **Pack ids are not foreign keys** in `pack_assignments`, `alerts` and
   `device_rule_states` (built-in packs have no rows). Integrity is enforced
   by the API (create/delete in one transaction) and tolerated by `Merge`
   (unknown packs ignored).
8. **Kubernetes pods** are not an instance level (one level per pack); pod
   conditions show on the Kubernetes node. Instances with the same name from
   two monitors of one pack share a node.
9. **Never-seen devices**: the offline rule is `unknown` in the tree but
   counts as evaluated (as before), so it neither alerts nor holds anything.
10. **Stale hardware still fires** (`stale` condition) — kept from the
    hardware rule; it is the only rule that alerts on missing data.
11. **Approval scope**: an imported pack with scripts is unused until
    approved, including its non-script rules. Simpler and safer than partial
    activation; revisit if users ask.
12. **Registry per tenant per tick**: `store.LoadPackSet` builds the
    tenant's registries (all packs for display/validation, usable packs for
    the worker) and caches parsed packs by digest and registries by the set
    of digests (process-wide, bounded); `Merge` per device is as cheap as
    the policy merge.
13. **Device OS** is in `store.EvalDevice` (`devices.os`) for `os` probes.
14. **Permissions** reuse `policies.*`; consider `monitoring.read/manage`
    later. Approval additionally needs `scripts.manage` because it lets code
    run on devices.
15. **Agent-side detection is judged twice.** The agent combines all
    probes of a pack (server-side types from its own view, `bmc` unknown)
    to decide whether to run monitors; the server combines its own
    server-side judgement with the agent's reports to decide what
    alerts. When they disagree (e.g. a service list fresh on one side
    only) monitors may not run while the server expects them: the rules
    are then unknown (stale), never healthy.
16. **Bundle expiry** (72 h) stops pack scripts on an agent that cannot
    reach the server for that long; they resume with the next bundle.
17. **Registry key validation** (`HKLM\…`, no HKCU) was added with the
    agent phase; an imported pack stored earlier with another hive no
    longer parses and is skipped (logged) until it is updated.
