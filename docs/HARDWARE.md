# Hardware monitoring via iLO (Redfish)

The agent sees the operating system. It cannot see a failed fan, a
degraded power supply, a predictive drive failure or an entry in the
Integrated Management Log, and it is gone when the server hangs. The
server's BMC (HPE iLO 4/5/6, and other Redfish BMCs) sees all of that,
out of band.

The RMM server cannot reach the iLO ports: they live in a separate
management network. So a small, separate program in that network polls
the BMCs and sends the results to the RMM: **rmmcollector**.

```
   management VLAN (iLO)                       RMM
 ┌────────────┐  Redfish/HTTPS  ┌────────────┐  HTTPS, outbound only  ┌───────────┐
 │ iLO DL380-1│◀────────────────│rmmcollector│───────────────────────▶│ rmmserver │
 │ iLO DL380-2│◀────────────────│ (own host) │  signed, hybrid PQ     └───────────┘
 └────────────┘  read-only acct └────────────┘
```

## Why a separate program

rmmcollector is not part of the agent, on purpose:

- **It holds BMC credentials.** An agent runs as root/SYSTEM on every
  endpoint and runs scripts. If the agent also held iLO passwords, any
  compromised endpoint (or anyone allowed to run scripts on it) would hold
  the keys to the servers' power and consoles.
- **It needs a different network.** The collector must reach the
  management VLAN; ordinary endpoints must not.
- **It needs no privileges.** It runs as the unprivileged `rmmcollector`
  user under a tightly sandboxed systemd unit, and refuses to run as root.
- **It can't be told to do anything.** The collector API only hands out
  the targets assigned to it and accepts snapshots. There is no script,
  shell or command channel.

Put the collector on a small dedicated VM or host with one leg in the
management VLAN. Do **not** install it on a monitored server or on a
CloudManager server: the RMM refuses to enroll a collector on a machine
that is a cloud server, and refuses to make a collector's machine a cloud
server.

## Security model

| Threat | Mitigation |
|---|---|
| Stolen collector host | iLO accounts are **read-only** (Login only). Revoke the collector in the RMM; its key stops working at once. |
| Fake iLO / man in the middle in the management network | The collector **pins** each iLO's TLS certificate (SHA-256 of the leaf). Nothing, not even the password, is sent until the pin matches. A new target is unpinned: the collector only reads the certificate, and an admin compares and trusts it in the RMM. |
| Password leaks from the RMM | Passwords are stored sealed with the master key (bound to tenant and target) and are only sent sealed to the one collector assigned to the target (HPKE with the hybrid X-Wing KEM, ML-KEM-768 + X25519, to the collector's key, bound to tenant, collector and target), and only after the certificate is pinned. They never appear in API responses. |
| Compromised RMM account | Creating, editing and trusting targets needs `devices.manage`; everything is audited. Collectors can't be used to run anything. |
| Replay / forged collector requests | Every request carries a hybrid Ed25519 + ML-DSA-65 signature over its method, URI, body and a timestamp; the server keeps only the public key. |
| Hostile iLO data | Snapshot sizes are limited and every string is truncated and sanitised on the server. |

## Setting up

### 1. A read-only account on each iLO

In the iLO web UI: *Administration › User Administration › New*, user
e.g. `rmm-monitor`, with only **Login** privilege (no Remote Console,
Virtual Media, Virtual Power and Reset, Configure iLO Settings or
Administer User Accounts). With HPONCFG / RESTful tools the equivalent is
an account whose privileges are `LoginPriv` only.

Note the iLO's certificate fingerprint: *Security › SSL Certificate*
(SHA-256). Better still, install a certificate from your own CA.

### 2. Install the collector

In the RMM: **Endpoints › Hardware › Add collector**. Pick a site; you
get a one-time collector enrollment token and the install command:

```bash
curl -fsSL https://rmm.example.com/install/install-collector.sh \
  | sudo RMM_ENROLL_TOKEN=rmme_... bash -s -- --server https://rmm.example.com
```

The RMM server publishes the installer, the collector binaries (amd64,
arm64), their checksums and the systemd unit under `/install/`. The
script verifies the download, installs `/usr/bin/rmmcollector`, creates
the service user and unit, enrolls and starts the service. Running it
again upgrades the binary and keeps the identity.

The release also publishes `.deb` and `.rpm` packages
(`rmmcollector_<version>_amd64.deb`, ...). With a package, enroll and
start by hand:

```bash
sudo rmmcollector enroll --server https://rmm.example.com --token rmme_...
sudo systemctl enable --now rmmcollector
```

Either way, you get the `rmmcollector` system user and the state
directory `/var/lib/rmmcollector` (mode 0700). `enroll` writes the
identity (`identity.json`, mode 0600, owned by `rmmcollector`); its
private keys never leave the host. Collector tokens can't enroll agents
and agent tokens can't enroll collectors.

If the RMM uses a private CA, set `RMMCOLLECTOR_CA_FILE` in
`/etc/default/rmmcollector`. The collector only talks HTTPS to the RMM
(plain HTTP only to localhost, for testing).

### 3. Add the BMCs

**Hardware › Add BMC**: name, address (`host` or `host:port`), the
read-only user and password, the collector, and optionally the expected
fingerprint. Without a fingerprint the collector reports the certificate
it sees; the BMC shows **not trusted yet** with a shield button. Compare
the fingerprint with the iLO (or run `rmmcollector fingerprint <address>`
on the collector host) and trust it. From then on the collector receives
the password and polls every `poll_interval_s` (default 60 s, 30–3600).

When the iLO's certificate changes (renewal, replacement board) the BMC
shows **certificate changed** and polling stops until you trust the new
one.

### 4. Linking BMCs to devices

The agent reports the server's DMI serial number and system UUID. Each
snapshot is matched to the device with the same serial (then UUID); the
match note on the BMC says what happened (no device, more than one
device, ...). You can also link a device by hand; that link is kept
until you unlink it. A linked device gets a **Hardware** tab.

### 5. Alerts

Assign the **Server hardware (BMC)** pack, `core.hardware` (Monitoring →
Assignments; docs/PACKS.md). Its detection is "a BMC target is linked", so
it evaluates only devices with a linked BMC; other devices are not
affected, and unlinking the BMC resolves its alerts. The pack has one rule,
`health`, whose params are set with an override
(`{"health": {"params": {...}}}`); components appear as instances
(`fan:Fan 3`, ...) under the Hardware node of the device's health tree.

| Param | Meaning |
|---|---|
| `min_health` | `warning` (default) or `critical`: component health that alerts |
| `kinds` | limit to `system`, `fan`, `temperature`, `power_supply`, `drive`, `storage_controller`, `volume`, `memory`, `processor` (empty: all) |
| `ignore` | component names to skip; `*` wildcards (e.g. `Temp 3*`) |
| `iml` | also alert on unrepaired Integrated Management Log entries |
| `stale_after_s` | alert when there is no fresh data (default 1800) |
| `severity` | fixed severity; empty follows the component health |

The rule always alerts when the BMC can't be polled and when its data
goes stale (collector down or cut off). Alerts resolve when the component
is healthy again.

## What is collected

Over Redfish, with one session per BMC (kept between polls, logged out
when the target changes or the collector stops; re-login on expiry):

- System: model, serial, UUID, power state, health, BIOS version.
- Manager (iLO): model and firmware.
- Chassis: fans and temperatures (with thresholds), power supplies.
- Storage: controllers, drives and volumes (standard `Storage`, falling
  back to HPE `SmartStorage` on older iLOs).
- Memory and processors (absent slots skipped).
- IML: warning and critical entries, newest first (max 100).
- Firmware inventory (max 200 items).

Nothing is written to the BMC.

## Operations

| Task | How |
|---|---|
| Logs | `journalctl -u rmmcollector` |
| Check a certificate | `rmmcollector fingerprint ilo-01.mgmt:443` |
| Move to another host | Install there with a new token, reassign the BMCs, revoke and delete the old collector. |
| Lost or compromised host | **Revoke** the collector in the RMM, then change the iLO account passwords. |
| Uninstall | `apt purge rmmcollector` removes the state directory and the user. |
