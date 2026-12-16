# Agent packaging

`.deb` / `.rpm` packages for the rmmagic endpoint agent, built with
[nfpm](https://nfpm.goreleaser.com/). This is the distributable install
path; for building from a source checkout use `deploy/install-agent.sh`.

## Layout

| File | Purpose |
|---|---|
| `nfpm.yaml` | Package definition (contents, metadata, maintainer scripts) |
| `rmmagent.service` | systemd unit installed to `/lib/systemd/system` |
| `scripts/postinstall.sh` | deb `postinst` / rpm `%post` — reload systemd, restart on upgrade |
| `scripts/preremove.sh` | deb `prerm` / rpm `%preun` — stop+disable on real removal |
| `scripts/postremove.sh` | deb `postrm` / rpm `%postun` — reload systemd, purge state on `purge` |
| `build.sh` | Cross-compile binaries + run nfpm per arch/format |

## Build

```sh
go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest   # one-time
make agent-packages          # -> dist/*.deb, *.rpm (linux amd64+arm64) + windows .exe
make agent-binaries          # binaries only, no nfpm needed
```

Or directly, with overrides:

```sh
VERSION=0.4.0 agent/packaging/build.sh --targets "linux/amd64 linux/arm64 windows/amd64"
```

Windows targets produce a bare `rmmagent-windows-<arch>.exe` (static,
cross-compiled). It can be Authenticode-signed with a certificate in Azure
Key Vault — see below.

## Windows code signing (Azure Key Vault)

`sign-windows.sh` Authenticode-signs the Windows agent with a code-signing
certificate held in Azure Key Vault, using [jsign](https://ebourg.github.io/jsign/).
Signing happens inside the vault (only the file digest is sent), so HSM-held,
non-exportable keys — as GlobalSign and other CAs require — work. It uses the
same app registration + certificate as ScreenConnect's **Configure Azure
Certificate**; the app needs certificate *get* and key *sign* on the vault
(RBAC: *Key Vault Certificate User* + *Key Vault Crypto User*).

Signatures are RFC 3161-timestamped (GlobalSign's TSA by default; override
with `CODESIGN_TSA_URL`), so they stay valid after the certificate expires.
Signing always runs **before** the hybrid update signature, because it changes
the `.exe` bytes.

- **Self-built deploys:** `./deploy.sh --setup-codesign` asks for the vault,
  certificate name, tenant ID, client ID and client secret, stores them in
  `.env` (mode 600) and rebuilds. The server image build signs the bundled
  Windows agent; the client secret reaches the build as a BuildKit secret and
  is never written to an image layer.
- **GitHub releases / CI images:** set repository *variables*
  `CODESIGN_AZURE_VAULT`, `CODESIGN_AZURE_CERT`, `CODESIGN_AZURE_TENANT_ID`,
  `CODESIGN_AZURE_CLIENT_ID` and the *secret* `CODESIGN_AZURE_CLIENT_SECRET`.
- **By hand:** `JSIGN_JAR=jsign-7.6.jar CODESIGN_AZURE_VAULT=… CODESIGN_AZURE_CERT=…
  CODESIGN_AZURE_TENANT_ID=… CODESIGN_AZURE_CLIENT_ID=… CODESIGN_AZURE_CLIENT_SECRET=…
  sh agent/packaging/sign-windows.sh dist/*.exe`

Without `CODESIGN_AZURE_VAULT` set, signing is skipped and the `.exe` ships
unsigned (Windows SmartScreen will warn).

The version defaults to `git describe` (leading `v` stripped); untagged
builds become a `0.0.0-<commit>` semver prerelease so nfpm is happy.

## Install on a device (from your server)

Register a release under **Agent Updates** (see below), then on the device:

```sh
# Linux — downloads the latest release from your server, verifies its sha256,
# enrolls, and installs a systemd unit.
curl -fsSL https://YOUR_SERVER/install/install-agent.sh \
  | sudo RMM_ENROLL_TOKEN=rmme_... bash -s -- --server https://YOUR_SERVER --service --yes
```

```powershell
# Windows (PowerShell as Administrator)
irm https://YOUR_SERVER/install/install-agent.ps1 -OutFile install-agent.ps1
$env:RMM_ENROLL_TOKEN = "rmme_..."
powershell -ExecutionPolicy Bypass -File .\install-agent.ps1 -Server https://YOUR_SERVER -Service -Yes
```

The raw binaries are at `https://YOUR_SERVER/releases/latest/rmmagent-<os>-<arch>[.exe]`.
The dashboard's **Enrollment** page shows these commands with your server and a
fresh token filled in.

## Install / lifecycle (deb/rpm)

```sh
sudo apt install ./rmmagent_<version>_amd64.deb     # or: dnf install ./rmmagent-<version>.x86_64.rpm
sudo rmmagent enroll --server https://YOUR_SERVER --token rmme_...
sudo systemctl enable --now rmmagent
```

The package ships the binary to `/usr/bin/rmmagent`, the unit, and a
root-only `/var/lib/rmmagent` state dir. A fresh install does **not**
auto-start the service (the device isn't enrolled yet); an upgrade
restarts it only if it was already running. `apt purge` removes the state
directory (device identity); a plain remove keeps it so reinstalling
resumes the same identity.

## Signing (release only)

The base `nfpm.yaml` produces unsigned packages so local/dev builds need no
keys. The plan calls for GPG-signed deb/rpm at release; wire that into the
release pipeline by setting nfpm's `deb.signature.key_file` /
`rpm.signature.key_file` (and `*_KEY_ID`) via a release-only overlay config
that merges over this one, keeping signing keys out of the default build.

## Auto-update signing & release flow

The agent verifies a detached **hybrid Ed25519 + ML-DSA-65 signature over
the exact binary bytes** (plus sha256; both halves must verify, see
docs/CRYPTO.md) against a public key embedded at build time before
swapping. Generate the keypair once with the repository's key tool:

```sh
cd shared
go run ./cmd/rmmkey generate -pem > update_key.pem            # private (CI secret)
go run ./cmd/rmmkey public < update_key.pem                   # public (base64, ~2.6 KB)
go run ./cmd/rmmkey sign -in rmmagent -out rmmagent.sig < update_key.pem
```

Put the private key in the `RMM_UPDATE_SIGNING_KEY` repo secret. Builds embed
the public key via the `TRUSTED_UPDATE_KEYS` ldflag (comma-separated base64,
set automatically by `agent-release.yml`; `build.sh` reads it from the env). A
build with no embedded key refuses all updates (fail closed).

**Server-built agents (default for `deploy.sh`):** the server image compiles
the agent from the same source (linux/amd64, linux/arm64, windows/amd64). On
startup the server signs those binaries with `RMM_UPDATE_SIGNING_KEY` and
registers them as **stable** releases — idempotently, never rolling anything
out by itself. `deploy.sh` generates the key into `.env` on first run (back it
up: agents only accept updates signed by the key they were built with),
derives the public key, and passes it plus the git version into the build:

```sh
./deploy.sh --build      # builds server+agents, server registers the agents
```

Check the server log for `registered bundled agent release`, then roll out
from **Agent Updates**. Pre-built GHCR images bundle agents that trust the CI
key, so they are only auto-registered when `RMM_UPDATE_SIGNING_KEY` is that
same key; use `--build` to build agents that trust your server's key.

**Releasing via GitHub instead:**

1. `git tag vX.Y.Z && git push --tags` → `.github/workflows/release.yml`
   builds, signs, and publishes binaries to a GitHub Release plus an
   `agent_releases.json` manifest (version/os/arch/sha256/signature).
2. In the dashboard → **Agent Updates → Register release**: pick the channel,
   os/arch, choose the binary file (sha256 auto-computed), paste the
   `signature` from the manifest, and submit. The server stores the binary
   and serves it to agents behind device auth — so a **private repo /
   auth-walled artifact host is fine**; agents never touch GitHub.
3. **Roll out** the release to a site/customer/device and watch each device's
   phase reach `applied` on the same page.

Releases registered with an external `url` instead of an uploaded binary are
downloaded by agents unauthenticated (only suitable for a public artifact
host).
