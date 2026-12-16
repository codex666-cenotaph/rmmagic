# Software discovery and monitoring

The agent detects well-known software on its host — today **Docker** and
**Kubernetes** — and, for software it finds active, runs a monitor that
reports live state (containers, cluster nodes, failing pods) every minute.
The monitoring packs `core.docker` and `core.kubernetes` (docs/PACKS.md)
alert on that state. Nothing has to be configured per
host: new and existing hosts are picked up automatically.

```
agent start ──► discovery pass ──► POST /agent/v1/discovery ─► device_software
     │            (every N hours,         (installed software;     device_discovery
     │             or on "Rediscover")     reply sets N)
     │
     └─ every 60s ─► monitors of active software ─► POST /agent/v1/monitors ─► device_monitors
                                                                                   │
                                                worker (30s) ─ docker / kubernetes ┘
                                                monitoring packs ─► alerts + notifications
```

## When detection runs

- **At agent start** — so every existing host is covered as soon as it runs
  an agent version with discovery, and every newly enrolled host on its
  first start.
- **Every N hours** afterwards. N defaults to 6h and is controlled
  server-side with `RMM_DISCOVERY_INTERVAL` (Go duration, clamped to
  15m–7d); the server returns it in each discovery response, so changing it
  needs no agent change. The agent's `--discovery-interval` flag is only the
  fallback before the server has answered.
- **On demand**: *Rediscover now* on the device's Software tab (the same
  agent command as *Refresh inventory*). It isn't a job: the page shows
  whether the agent was reachable, waits for the new report (usually a
  few seconds) and says when it arrived. Agents built before discovery
  existed ignore it; the tab recognises them (connected, but never sent a
  report) and offers **Update agent to vX**, which rolls the newest release
  on the device's channel out to just that device. The updated agent
  reports discovery as soon as it restarts.

Deploying a new server registers its matching agent build under Agent
Updates but does **not** roll it out: existing agents only gain discovery
once a release is rolled out to them (or per device from the Software tab).

`rmmagent discover [--monitors]` runs a pass locally and prints the result —
useful to check a rule on a host.

Monitoring packs reuse the same probe engine for their agent-side
detection (`file`, `process`, `registry`; docs/PACKS.md "Agent phase"),
three-valued: a probe is positive, negative, or unknown when it could not
be judged (service or process list unreadable, a registry read failing
for another reason than "not found", a bad glob), each with a reason the
dashboard shows. `rmmagent packs status` prints the packs the agent runs
and their detection; `rmmagent packs test --manifest FILE` runs a pack's
detection and script monitors once for authoring.

## When monitoring runs

A monitor runs for software that is installed **and has been seen active**.
It keeps running while the software stays installed, even if it stops: a
Docker daemon that dies after being discovered is reported as an `error`
snapshot (and alerts) rather than silently dropping out of monitoring. The
"has been active" set is persisted in `<state-dir>/discovery-state.json` so
a restart while the daemon is down doesn't forget it. Software that was
installed but never active (e.g. a disabled `docker` package) is listed but
not monitored. When a pass no longer finds the software, its monitor stops
and the server deletes the device's snapshot.

| Monitor | Source | Reports |
|---|---|---|
| `docker` | Engine API on `/var/run/docker.sock` (Linux) | daemon version and counts; per container: state, health, exit code, OOM, restart count and policy, compose project, CPU %, memory |
| `kubernetes` | kubelet `127.0.0.1:10248/healthz`; the distribution's kubectl with its admin kubeconfig (k3s, rke2, microk8s, k0s, kubeadm `/etc/kubernetes/admin.conf`) | kubelet health; on control-plane hosts also nodes (Ready, pressure, roles) and pods (counts + pods in CrashLoopBackOff, ImagePullBackOff, Failed/Evicted, Unschedulable, or with restarts) |

Worker nodes have no admin kubeconfig, so they report kubelet health only.

## Alerting

Assign the **Docker** (`core.docker`) and/or **Kubernetes**
(`core.kubernetes`) pack (Monitoring → Assignments). Their detection is the
discovery result, so they only evaluate devices where the software was
discovered, and a **tenant-wide** assignment covers every Docker or
Kubernetes host, including hosts discovered later. Each pack has one rule,
`health`; its params are set with an override
(`{"health": {"params": {...}}}`). The tree shows containers / cluster
nodes as instances under the pack, below the OS node.

`core.docker` params — `{containers?: [glob], ignore?: [glob], severity?}` fires for:
- the daemon not reachable (condition `daemon`);
- containers that are unhealthy, restarting, dead, or that exited
  non-cleanly / were OOM-killed while their restart policy is `always`,
  `unless-stopped` or `on-failure` (exit codes 0, 130, 137, 143 count as a
  deliberate `docker stop`);
- each `containers` glob with no running match.

`core.kubernetes` params — `{namespaces?: [glob], ignore_namespaces?: [glob],
restart_threshold?: n, severity?}` fires for: an unhealthy kubelet, an
unreachable API, nodes NotReady or under pressure, problem pods, and — with
`restart_threshold` — pods restarted at least n times (cumulative restart
count, so it clears when the pod is replaced).

Resolution is careful about missing data:
- no fresh snapshot (older than 5 min) → nothing changes;
- Docker daemon down → only the daemon alert is assessed, open container
  alerts are held until the daemon is back;
- Kubernetes worker or API down → only kubelet/API alerts are assessed;
- discovery no longer finds the software → detection is negative and all
  its alerts resolve;
- discovery never ran → detection is unknown and open alerts are held.

Note: every control-plane node of a cluster reports the cluster view, so
node/pod alerts appear once per control-plane host.

## Adding detection for other software

Detection rules are plain data (`agent/internal/discovery/rule.go`). A rule
says how to recognise the software; probes are OR-ed within `installed`
and within `active`, and an active match implies installed.

```json
{
  "name": "nginx",
  "display_name": "nginx",
  "category": "web_server",
  "os": ["linux"],
  "installed": [{"type": "binary", "target": "nginx"}],
  "active": [
    {"type": "service", "target": "nginx", "state": "running"},
    {"type": "tcp", "target": "127.0.0.1:80"}
  ],
  "version": [{"command": ["nginx", "-v"], "pattern": "nginx/([0-9.]+)"}]
}
```

| Probe `type` | `target` | Matches when |
|---|---|---|
| `binary` | executable name | found on PATH or the usual sbin/snap/rke2 dirs |
| `file` | path or glob | it exists |
| `socket` | unix socket path | it accepts a connection |
| `tcp` | `host:port` | it accepts a connection |
| `service` | systemd unit / Windows service | it exists (and is in `state`, if set) |
| `process` | process name | a process with that name runs |
| `command` | executable (+ `args`) | it exits 0 (and output matches `match`) |
| `registry` | registry key (`HKLM\SOFTWARE\...`; `HKU`, `HKCC`, `HKCR` too, not `HKCU`), optional `value`, optional `match` (regex on the value's data as text, needs `value`) | the key (value) exists (and matches); Windows only, never matches elsewhere |

A probe's optional `variant` is recorded when it matches (e.g. `k3s`,
`microk8s`), which is how one rule tells distributions apart.

Two ways to add a rule:

1. **Built in** — append it to `BuiltinRules()` in
   `agent/internal/discovery/builtin.go`. The server stores whatever the
   agent reports; no server change is needed to *see* new software on the
   Software page and device tab.
2. **Per endpoint, no new agent build** — drop a JSON file (one rule or an
   array) into `<state-dir>/discovery.d/` (`/var/lib/rmmagent/discovery.d/`).
   A local rule replaces a built-in rule of the same name. Files writable by
   group/others are refused, since `command` probes run as the agent.

For telemetry beyond installed/active, implement `discovery.Monitor`
(`Name()`, `Collect(ctx, Detection) (any, error)`), register it in an
`init()` with `RegisterMonitor`, and set the rule's `"monitor"` to its name.
Return an error only when the software itself is unhealthy — that becomes a
`status: "error"` snapshot. To alert on it, add a catalogue monitor
(`packs.BuiltinMonitors`), an evaluator next to `docker`/`kubernetes` in
`server/internal/packs/software.go`, and a built-in pack manifest in
`server/internal/packs/builtin/` (docs/PACKS.md).

## Discovery and automatic tags

Discovery results also feed the monitoring packs' automatic tags
(docs/PACKS.md "Automatic tags"): the Docker pack tags servers where
discovery found Docker `docker-host` (not laptops or desktops with Docker:
the device must also be a server), the Kubernetes pack tags hosts with
Kubernetes `kubernetes-node`, and Kubernetes (or Docker on a virtual
machine) counts as evidence that a Linux device is a server
(docs/PACKS.md "Server or workstation"). As for alerts, a tag changes only
on what the last discovery pass checked: software discovery has not
checked for is unknown and changes no tag. The role facts themselves come
from the hardware inventory: Windows agents report `product_type`
(WinNT / ServerNT / LanmanNT), Linux agents the SMBIOS `chassis_type` and
whether the systemd default target is graphical (`graphical`).
