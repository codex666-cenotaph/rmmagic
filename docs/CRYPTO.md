# Cryptography

Every cryptographic mechanism rmmagic uses, where its keys live, and
whether it holds up against a quantum computer. **Settings → Post-quantum
status** shows the same, measured on the running server
(`GET /api/v1/settings/pqc-status`, docs/API.md).

Three kinds of protection appear below:

- **Hybrid post-quantum**: a classical algorithm and a post-quantum one
  combined so that both must be broken. Signatures: Ed25519 + ML-DSA-65
  (FIPS 204). Key exchange / encryption: X25519 + ML-KEM-768 (FIPS 203).
- **Quantum-resistant symmetric**: AES-256, SHA-256, HMAC-SHA-256,
  Argon2id. Grover's algorithm at most halves their strength; at these
  sizes that leaves 128 bits.
- **Classical**: RSA and elliptic curves alone. A large quantum computer
  breaks them. For key exchange that means *record now, decrypt later*:
  traffic recorded today could be read then. For signatures the risk only
  starts once such a computer exists.

All primitives come from the Go standard library (`crypto/ed25519`,
`crypto/mldsa`, `crypto/mlkem`, `crypto/hpke`, `crypto/hkdf`,
`crypto/tls`, Go 1.27). rmmagic implements no primitive and no hybrid
combiner of its own: the KEM combiner is the standard library's X-Wing,
and the signature combination is two independent standard signatures
over one domain-separated message, both of which must verify.

## Inventory

| What | Algorithm | Keys live | Status |
|---|---|---|---|
| Server → agent: commands, decommissions, monitoring-pack bundles | Ed25519 + ML-DSA-65 (`shared/cmdsig`, `shared/hybridsig`) | Seed derived from `RMM_MASTER_KEY` (HMAC-SHA-256, label `agent-command-signing-v2`); public key pinned in each agent's `identity.json` (`command_key`) | hybrid |
| Agent identity: connection challenge, every signed HTTPS request | Ed25519 + ML-DSA-65 (`shared/devicesig`) | Generated on the device at enrollment (`identity.json`, mode 0600); server stores the public key (`device_credentials`, `key_scheme`) | hybrid |
| Collector identity: every signed request | Ed25519 + ML-DSA-65 (`shared/devicesig`, collector domain) | Generated on the collector host (`identity.json`, 0600); server stores the public key (`collectors.pubkey`) | hybrid |
| Agent updates | Ed25519 + ML-DSA-65 over the binary (`agent/internal/update`) | Private: `RMM_UPDATE_SIGNING_KEY` (server `.env`, GitHub secret). Public: compiled into every agent (`TrustedKeysB64`) | hybrid |
| BMC passwords server → collector | HPKE, KEM X-Wing (ML-KEM-768 + X25519), HKDF-SHA256, AES-256-GCM (`shared/credbox`) | Private key generated on the collector; server stores the public key (`collectors.box_pubkey`) | hybrid |
| TLS front (dashboard, API, agents, collectors) | TLS 1.3 only; X25519MLKEM768 first, then X25519, P-256 (nginx) | Certificate in `deploy/tls` | key exchange hybrid where OpenSSL ≥ 3.5; certificate classical |
| Go clients (agent, collector, MCP server) | TLS 1.3 only; offer X25519MLKEM768, SecP256r1MLKEM768, X25519, P-256 (`shared/tlsconf`) | system roots (collector: optional `--ca-file`) | hybrid when the server offers it |
| Secrets at rest (MFA seeds, BMC/SMTP passwords, webhook keys, backup keys) | AES-256-GCM with associated data (`server/internal/secrets`) | `RMM_MASTER_KEY` | symmetric |
| Passwords | Argon2id | database | symmetric |
| Session, API and enrollment tokens | 256-bit random, stored as SHA-256 | database | symmetric |
| Database tenant context, webhook payloads | HMAC-SHA-256 | key in the database / per-channel secret | symmetric |
| CloudManager backup/migration SSH keys | ssh-ed25519 (`server/internal/cloud/backup.go`) | sealed in the database | classical (no standard PQ SSH key type) |
| Windows Authenticode | RSA/ECDSA certificate in Azure Key Vault | Key Vault | classical (outside our control) |
| Collector → BMC (Redfish) | whatever the BMC firmware negotiates; certificate pinned by SHA-256 | BMC | classical (outside our control) |
| Server → PostgreSQL | plain TCP in the compose deployment | — | not encrypted (private Docker network; see below) |
| Server → MinIO | plain HTTP in the compose deployment (`RMM_S3_USE_SSL=false`) | — | not encrypted (private Docker network) |
| NATS | started by compose, **used by nothing** | — | not used |
| SMTP, webhook receivers | Go TLS client (offers X25519MLKEM768); receiver decides | — | outside our control |

## Hybrid signatures (`shared/hybridsig`)

**Scheme 1: Ed25519 + ML-DSA-65.** ML-DSA-65 is NIST category 3, the
parameter set the IETF composite-signature work pairs with a 128-bit
classical algorithm; ML-DSA-44 would save ~1 KiB per signature and
ML-DSA-87 cost ~1.3 KiB more, neither matters at our message rates.

Every encoding starts with a 4-byte header:

| Byte | Meaning |
|---|---|
| 0 | format version, `0x01` |
| 1 | kind: `0x01` public key, `0x02` private key, `0x03` signature |
| 2–3 | scheme id, big endian: `0x0001` = Ed25519 + ML-DSA-65 |

| Object | Layout | Size |
|---|---|---|
| Public key | header ‖ Ed25519 public key (32) ‖ ML-DSA-65 public key (1952) | 1988 bytes |
| Private key | header ‖ seed (32) | 36 bytes |
| Signature | header ‖ Ed25519 signature (64) ‖ ML-DSA-65 signature (3309) | 3377 bytes |

The component keys are derived from the seed with HKDF-SHA256 (salt
`rmm-hybridsig-v1`, info `Ed25519` → 32-byte Ed25519 seed, info
`ML-DSA-65` → 32-byte ML-DSA seed, FIPS 204 `ξ`). Devices draw the seed
from `crypto/rand`; the server derives it from `RMM_MASTER_KEY`. Golden
vectors pin this (`shared/hybridsig/testdata/golden.json`).

Both components sign the same message

```
M' = "rmm-hybridsig-v1" ‖ 0x00 ‖ scheme id (2) ‖ SHA-256(encoded public key) (32)
     ‖ len(domain) (1) ‖ domain ‖ SHA-512(message) (64)
```

Ed25519 signs `M'` (pure Ed25519); ML-DSA-65 signs `M'` with the FIPS 204
context string `rmm-hybridsig-v1` (hedged signing). `Verify` accepts only
an exact-length scheme-1 signature for a known domain and only when
**both** components verify; there is no single-component verification
anywhere in rmmagic.

- *Domain separation*: the domain names the purpose. A signature for one
  domain never verifies for another, even over identical bytes; only the
  domains below are accepted.
- *No stripping, no mixing*: `M'` names the scheme and hashes the whole
  hybrid public key, so a component signature cannot be lifted into
  another context or combined with another key's component.
- Messages of any length are hashed once (an agent binary is up to
  256 MiB).

| Domain | Used for | Message |
|---|---|---|
| `rmm/device/connect/v2` | agent answers the gateway challenge | len‖device id ‖ len‖32-byte nonce |
| `rmm/device/request/v2` | agent HTTPS request | len‖device id ‖ len‖method ‖ len‖request URI ‖ unix time (8) ‖ len‖SHA-256(body) |
| `rmm/collector/request/v2` | collector HTTPS request | same, collector id |
| `rmm/server/command/v2` | CommandRequest | `cmdsig.CommandMessage`: `rmm-command-v2`, device, command id, kind, SHA-256(spec), expiry, timeout |
| `rmm/server/decommission/v2` | Decommission | `cmdsig.DecommissionMessage` (valid 10 minutes) |
| `rmm/server/pack-bundle/v2` | monitoring-pack bundle | `cmdsig.PackBundleMessage`: device, issued-at, expires-at, SHA-256(payload) |
| `rmm/release/agent-update/v2` | agent binary | the binary |

("len‖" is a 4-byte big-endian length prefix.) Request signatures now
cover the method and the request URI as well, so a request signed for one
endpoint is not valid for another, and GETs sign an empty body.

**Sizes and limits.** `X-Signature` is base64 of 3377 bytes: 4504
characters; the three auth headers add ~4.6 KB to each signed request
(measured in `shared/devicesig` tests). nginx's default
`large_client_header_buffers` (4 × 8 KiB) would fit it; `web/nginx.conf`
sets 4 × 16 KiB for margin. Go's server allows 1 MiB of headers. On the
gateway WebSocket the AuthResponse (≈3.4 KB) and HelloAck (1988-byte key)
stay far below the 2 MiB frame limit; every CommandRequest grows by
~3.3 KB.

**Text forms.** Public keys: standard base64 of the encoding (2652
characters; agents embed it). Private keys: base64 of the 36-byte
encoding, or PEM `RMM HYBRID PRIVATE KEY`. Fingerprints: `SHA256:` +
unpadded base64 of SHA-256(encoded public key), like OpenSSH.
`shared/cmd/rmmkey` generates, prints, signs and verifies
(`go run ./cmd/rmmkey` in `shared/`).

## BMC password sealing (`shared/credbox`)

HPKE (RFC 9180, base mode) from `crypto/hpke`, suite fixed:
KEM `MLKEM768-X25519` (X-Wing, draft-ietf-hpke-pq, id 0x647a), KDF
HKDF-SHA256 (0x0001), AEAD AES-256-GCM (0x0002). The collector's private
key is a 32-byte seed, its public key 1216 bytes.

```
sealed = 0x01 ‖ KEM id (2) ‖ KDF id (2) ‖ AEAD id (2) ‖ enc (1120) ‖ AES-256-GCM ciphertext ‖ tag (16)
info   = "rmm-credbox-v1:bmc-password"
aad    = len‖"bmc-password" ‖ len‖tenant id ‖ len‖collector id ‖ len‖target id
```

The server opens the stored password (AES-256-GCM under the master key,
bound to tenant and target) and seals it to the assigned collector for
each targets request; the collector learns its tenant id at enrollment.
A sealed value opens only with that collector's key and only for that
tenant, collector and target.

## TLS

- **nginx** (`web/nginx/40-rmm-tls.sh`, at container start): TLS 1.3 only.
  It writes a throw-away config with `ssl_ecdh_curve
  X25519MLKEM768:X25519:prime256v1` and runs `nginx -t` on it; if the
  OpenSSL nginx links against accepts the list (OpenSSL ≥ 3.5) that list
  is used, otherwise `X25519:prime256v1` with a warning that quotes
  nginx's error. nginx never fails to start because of the group list.
  The outcome, the OpenSSL version and the certificate's key type,
  signature algorithm, issuer and expiry go to the server on every proxied
  request (`X-RMM-Front-TLS`), together with what that connection
  negotiated (`X-RMM-TLS-Protocol`, `-Cipher`, `-Group` from
  `$ssl_protocol`, `$ssl_cipher`, `$ssl_curve`; `-` over plain HTTP).
  `proxy_set_header` replaces any copy a client sends, and the server
  believes these headers only from `RMM_TRUSTED_PROXIES`.
- **The server** records, per agent gateway connection and per collector
  request, what the front negotiated (`devices.tls_*`,
  `collectors.tls_*`) next to what the client reports (Hello fields
  `tls_version`, `tls_group`; collector header `X-Client-TLS`). The
  client's report is never used for a decision.
- **Go clients** (`shared/tlsconf`; the MCP server inlines the same
  config): `MinVersion` TLS 1.3, `CurvePreferences` set explicitly so a
  `GODEBUG` setting cannot drop X25519MLKEM768.
- **Certificates** stay classical (RSA/ECDSA): public CAs do not issue
  ML-DSA certificates and browsers do not accept them yet. A certificate
  authenticates the handshake as it happens, so it is not exposed to
  record-now-decrypt-later.

Verified live with nginx 1.31 + OpenSSL 3.5 (negotiates X25519MLKEM768
with `openssl s_client`, Chromium and the Go agent) and nginx 1.24 +
OpenSSL 3.0 (detection falls back to X25519; the status page shows
"classical key exchange" for an agent behind it).

### Internal links (compose deployment)

The server, PostgreSQL, MinIO and NATS talk over the host's private
Docker network; none of these ports is published in
`docker-compose.prod.yml`. Today:

- **PostgreSQL**: `sslmode=disable`. The status page reads the truth from
  `pg_stat_ssl` for the server's own connection. Enabling TLS needs: a CA
  and server certificate generated by `deploy.sh` (e.g. in
  `deploy/pg-tls/`), the key copied into the container owned by the
  `postgres` user with mode 0600 (Postgres refuses a key file with looser
  permissions, and bind mounts keep host ownership — so a small entrypoint
  wrapper `install -o postgres -m 0600` it into the data volume), `-c
  ssl=on -c ssl_cert_file=… -c ssl_key_file=… -c
  ssl_min_protocol_version=TLSv1.3 -c ssl_groups=X25519MLKEM768:X25519`
  (PostgreSQL 18+; the image's OpenSSL must be ≥ 3.5 for the hybrid group),
  and `sslmode=verify-full&sslrootcert=/certs/ca.crt` in
  `RMM_DATABASE_URL` for the server, the migration entrypoint, and
  `deploy/lib/postgres-upgrade.sh`. Not done in this change because it
  could not be tested end to end here (no Docker); the risk it removes is
  a process on the Docker host sniffing the bridge.
- **MinIO**: plain HTTP (`RMM_S3_USE_SSL=false`). It carries the S3 secret
  key and the agent binaries (which are signed, so tampering is caught).
  TLS needs a certificate in MinIO's `certs` directory and the server
  trusting its CA (the minio-go client uses the system pool; a CA option
  would have to be added). Same reason for not doing it now.
- **NATS**: no rmmagic component connects to it; it can be removed from
  the compose files.

## Re-enrolling

Identities from before the switch hold classical keys; there is no way to
upgrade a private key that lives on a device. Such devices and collectors
are refused with a re-enroll message (HTTP 401 / WebSocket close reason
`re-enroll required`), marked **must re-enroll** on the device page, in
the collector list and on the status page, and they receive no commands
and no BMC passwords.

Agent (each test device):

1. Install the current agent (Enrollment page installer, or
   `install-agent.sh` / `install-agent.ps1`). Built from this version it
   refuses its old `identity.json` with a message that says so.
2. Create a new enrollment token for the device's site.
3. Remove the old identity: Linux `sudo rm /var/lib/rmmagent/identity.json`
   (keep `journal`/`outbox` or remove the whole directory), Windows delete
   `%ProgramData%\rmmagent\identity.json`.
4. `rmmagent enroll --server https://<host> --token <token>`, start the
   service again.
5. In the dashboard, decommission the old entry of the device (it shows
   *must re-enroll*). Tags, pack assignments by device id and history stay
   with the old entry; re-apply device-scoped settings to the new one.

CloudManager servers: a re-enrolled cloud server is a new device, and
CloudManager still points at the old entry (`cloud_servers.device_id`, the
only place it refers to a device), so the server shows offline although
its tenants keep serving. Before decommissioning the old entries, re-link
them with `deploy/scripts/relink-cloud-servers.sql`, run as the database
owner. It pairs each such server with the re-enrolled device of the same
hostname, changes nothing unless every server has exactly one live
replacement, and prints the statements that undo it:

    docker compose -f docker-compose.prod.yml exec -T postgres \
        psql -U rmm -d rmm < deploy/scripts/relink-cloud-servers.sql            # dry run
    docker compose -f docker-compose.prod.yml exec -T postgres \
        psql -U rmm -d rmm -v apply=1 < deploy/scripts/relink-cloud-servers.sql # apply

Collector:

1. Install the current rmmcollector package.
2. Create a collector enrollment token; `sudo rm
   /var/lib/rmmcollector/identity.json`; `sudo rmmcollector enroll
   --server https://<host> --token <token>`; restart the service.
3. In Hardware, assign the BMC targets to the new collector and revoke the
   old one. Its targets need no new pin: certificate pins belong to the
   targets.

The server keeps a command-signing key derived from the master key; agents
that re-enroll pin the new hybrid key from their first HelloAck. An agent
upgraded in place that still has a classical `command_key` pin refuses
commands until that line is removed (re-enrolling removes it).

## Release signing keys

`RMM_UPDATE_SIGNING_KEY` is a hybrid private key (base64 or PEM). The
repository secret of the same name signs the release artifacts
(`.github/workflows/agent-release.yml`: `rmmkey public` for the embedded
key, `rmmkey sign` + `rmmkey verify` per binary) and gives the image build
the public key (`build-images.yml`). `deploy.sh` generates one into `.env`
on first run and replaces a classical one (backup in
`.env.classical-key.bak`); `deploy/lib/agent-build.sh` derives the public
key with `rmmkey` via the host's Go or the `golang:1.27-alpine` image.
docs/RELEASING.md has the owner's steps.

## Trust and rotation

- **Master key** (`RMM_MASTER_KEY`): seals secrets at rest and derives the
  command-signing key. Changing it orphans pinned agents (they refuse
  commands until `command_key` is removed) and makes sealed secrets
  unreadable. Keep it stable and backed up.
- **Update key**: agents trust only the public keys compiled into them.
  Rotate by shipping a build that trusts old and new keys, signed with the
  old one, then switching.
- **Device and collector keys**: per machine; revoked by decommissioning
  or revoking in the dashboard.
- **TLS certificate**: replace in `deploy/tls`; nginx re-reads facts at
  start.

## Status page

Settings → **Post-quantum status** (tenant-wide `devices.read`). Each row
is measured: the keys the server holds and their fingerprints, the trusted
keys compiled into the bundled agents, the signature format of registered
releases, stored identity schemes, password hash prefixes in the database,
the TLS front's start-up facts and this browser connection, the server's
own PostgreSQL connection (`pg_stat_ssl`), and per agent and collector the
identity scheme and the key exchange the front observed. Anything not
observable is shown as unknown.
