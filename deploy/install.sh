#!/usr/bin/env bash
#
# install.sh — one-line installer for the rmmagic endpoint agent.
#
# Downloads the prebuilt, static agent binary from the public GitHub release
# (no auth, no source checkout, no Go toolchain, no API rate limits),
# verifies its checksum, installs it, enrolls the device, and starts a
# hardened systemd service. Designed to be piped straight from curl:
#
#   curl -fsSL https://raw.githubusercontent.com/codex666-cenotaph/rmmagic/main/deploy/install.sh \
#     | sudo bash -s -- --server https://rmm.example.com --token rmme_...
#
# Works on any Linux (the binary is static). The enrollment token is
# single-use and short-lived — create one on the dashboard's Enrollment
# page. Prefer the RMM_ENROLL_TOKEN env var over --token so it stays out of
# shell history.
#
# Options / env vars:
#   --server URL   / RMM_SERVER        control-plane base URL (required to enroll)
#   --token TOKEN  / RMM_ENROLL_TOKEN  enrollment token (required to enroll)
#   --tag TAG      / RMM_AGENT_TAG     release tag to install (default: latest)
#   --install-dir DIR                  binary location   (default: /usr/local/bin)
#   --state-dir DIR                    identity dir      (default: /var/lib/rmmagent)
#   --skip-enroll                      install/service only (already enrolled)
#   --no-service                       install + enroll, don't touch systemd
#   -h, --help                         show this help

set -euo pipefail

REPO="codex666-cenotaph/rmmagic"

SERVER="${RMM_SERVER:-}"
TOKEN="${RMM_ENROLL_TOKEN:-}"
TAG="${RMM_AGENT_TAG:-latest}"
INSTALL_DIR="${RMM_INSTALL_DIR:-/usr/local/bin}"
STATE_DIR="${RMM_STATE_DIR:-/var/lib/rmmagent}"
SERVICE_NAME="rmmagent"
SKIP_ENROLL=0
WANT_SERVICE=1

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mWARN\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mERROR\033[0m %s\n' "$*" >&2; exit 1; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --server)      SERVER="$2"; shift 2 ;;
    --token)       TOKEN="$2"; shift 2 ;;
    --tag)         TAG="$2"; shift 2 ;;
    --install-dir) INSTALL_DIR="$2"; shift 2 ;;
    --state-dir)   STATE_DIR="$2"; shift 2 ;;
    --skip-enroll) SKIP_ENROLL=1; shift ;;
    --no-service)  WANT_SERVICE=0; shift ;;
    -h|--help)     sed -n '2,/^set -euo/p' "$0" | sed '$d;s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown option: $1" ;;
  esac
done

[[ "$(id -u)" == 0 ]] || die "must run as root — pipe to 'sudo bash' or run with sudo"
command -v curl >/dev/null || die "curl is required"

case "$(uname -m)" in
  x86_64|amd64)  ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "unsupported architecture: $(uname -m)" ;;
esac
ASSET="rmmagent-linux-${ARCH}"

# Stable download URLs — no API call, so no 60/hr unauthenticated rate limit.
if [[ "$TAG" == "latest" ]]; then
  BASE="https://github.com/${REPO}/releases/latest/download"
else
  BASE="https://github.com/${REPO}/releases/download/${TAG}"
fi

# --- download + verify -----------------------------------------------------
BIN="$(mktemp)"; SUMS="$(mktemp)"
trap 'rm -f "$BIN" "$SUMS"' EXIT

log "Downloading ${ASSET} (${TAG})"
curl -fSL --retry 3 -o "$BIN" "${BASE}/${ASSET}" \
  || die "download failed. If '${TAG}' has no Linux binary, cut a release built by .github/workflows/release.yml (it publishes ${ASSET} + SHA256SUMS), or use deploy/install-agent.sh to build from source."

if curl -fsSL -o "$SUMS" "${BASE}/SHA256SUMS" 2>/dev/null; then
  want="$(grep -E "  ${ASSET}\$" "$SUMS" | awk '{print $1}')"
  if [[ -n "$want" ]]; then
    got="$(sha256sum "$BIN" | awk '{print $1}')"
    [[ "$got" == "$want" ]] || die "checksum mismatch for ${ASSET} (want $want, got $got)"
    log "Checksum verified"
  else
    warn "SHA256SUMS present but has no entry for ${ASSET} — skipping verification"
  fi
else
  warn "no SHA256SUMS published for this release — skipping checksum verification"
fi

# --- install ---------------------------------------------------------------
INSTALLED_BIN="${INSTALL_DIR%/}/rmmagent"
log "Installing to ${INSTALLED_BIN}"
install -D -m 0755 "$BIN" "$INSTALLED_BIN"
install -d -m 0700 "$STATE_DIR"
"$INSTALLED_BIN" version || true

# --- enroll ----------------------------------------------------------------
if [[ "$SKIP_ENROLL" == 0 ]]; then
  if [[ -f "${STATE_DIR}/identity.json" ]]; then
    log "Device already enrolled (${STATE_DIR}/identity.json) — skipping enroll"
  else
    [[ -n "$SERVER" ]] || die "enrollment needs a server URL (pass --server or set RMM_SERVER, or use --skip-enroll)"
    [[ -n "$TOKEN"  ]] || die "enrollment needs a token (pass --token or set RMM_ENROLL_TOKEN, or use --skip-enroll)"
    log "Enrolling with ${SERVER}"
    "$INSTALLED_BIN" enroll --server "$SERVER" --token "$TOKEN" --state-dir "$STATE_DIR"
    log "Enrolled ✅"
  fi
fi

# --- service ---------------------------------------------------------------
if [[ "$WANT_SERVICE" == 1 ]] && command -v systemctl >/dev/null; then
  unit="/etc/systemd/system/${SERVICE_NAME}.service"
  log "Writing systemd unit ${unit}"
  # The agent runs scripts and installs packages, so root installs keep
  # privileges broad; tighten per your threat model.
  cat >"$unit" <<EOF
[Unit]
Description=rmmagic endpoint agent
Documentation=https://github.com/${REPO}
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=${INSTALLED_BIN} run --state-dir ${STATE_DIR}
Restart=always
RestartSec=5s
NoNewPrivileges=false
ProtectSystem=full
ProtectHome=true
PrivateTmp=true
ProtectKernelTunables=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
ReadWritePaths=${STATE_DIR}

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable --now "${SERVICE_NAME}.service"
  log "Service running — follow logs with: journalctl -u ${SERVICE_NAME} -f"
else
  log "Skipping service. Run in foreground with: ${INSTALLED_BIN} run --state-dir ${STATE_DIR}"
fi

log "Agent install complete."
