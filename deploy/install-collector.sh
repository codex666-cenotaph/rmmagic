#!/usr/bin/env bash
#
# install-collector.sh — install the rmmagic hardware collector (rmmcollector)
# on a Linux host in the management network, enroll it and start it.
#
# The rmmagic server publishes this script, the collector binaries and the
# systemd unit under /install/, so the host needs nothing but curl:
#
#   curl -fsSL https://rmm.example.com/install/install-collector.sh \
#     | sudo RMM_ENROLL_TOKEN=rmme_... bash -s -- --server https://rmm.example.com
#
# Use a *collector* enrollment token (Hardware > Add collector). Agent tokens
# are refused. Install on a dedicated host, not on a monitored server or a
# CloudManager server.
#
# Options:
#   --server URL   rmmagic server base URL (or RMM_SERVER)
#   --token TOKEN  collector enrollment token (or RMM_ENROLL_TOKEN; preferred,
#                  keeps it out of your shell history)
#   --no-start     install and enroll, but don't start the service
#   -h, --help     show this help
#
# Running it again upgrades the binary and keeps the identity (no new token
# needed once enrolled).

set -euo pipefail

SERVER="${RMM_SERVER:-}"
TOKEN="${RMM_ENROLL_TOKEN:-}"
START=1
BIN=/usr/bin/rmmcollector
STATE=/var/lib/rmmcollector
UNIT=/etc/systemd/system/rmmcollector.service
DEFAULTS=/etc/default/rmmcollector

log() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --server) SERVER="${2:-}"; shift 2 ;;
    --token) TOKEN="${2:-}"; shift 2 ;;
    --no-start) START=0; shift ;;
    -h|--help) sed -n '2,25p' "$0" 2>/dev/null | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown option: $1 (see --help)" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "run as root (sudo)"
[ "$(uname -s)" = Linux ] || die "rmmcollector runs on Linux only"
command -v systemctl >/dev/null 2>&1 || die "systemd is required"
command -v curl >/dev/null 2>&1 || die "curl is required"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required"
[ -n "$SERVER" ] || die "give the server URL: --server https://rmm.example.com"
SERVER="${SERVER%/}"
case "$SERVER" in
  https://*) ;;
  http://localhost*|http://127.0.0.1*) ;;
  *) die "the server URL must start with https://" ;;
esac

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "unsupported architecture $(uname -m) (amd64 and arm64 are built)" ;;
esac

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
fetch() { curl -fsSL --proto '=https,http' -o "$TMP/$1" "$SERVER/install/$1" || die "could not download $SERVER/install/$1"; }

log "Downloading rmmcollector (linux/$ARCH) from $SERVER"
fetch "rmmcollector-linux-$ARCH"
fetch SHA256SUMS.collector
fetch rmmcollector.service
fetch rmmcollector.default
( cd "$TMP" && grep " rmmcollector-linux-$ARCH\$" SHA256SUMS.collector | sha256sum -c --status ) \
  || die "checksum mismatch for rmmcollector-linux-$ARCH"

log "Creating the rmmcollector service account"
if ! getent group rmmcollector >/dev/null 2>&1; then
  groupadd --system rmmcollector 2>/dev/null || addgroup --system rmmcollector
fi
if ! getent passwd rmmcollector >/dev/null 2>&1; then
  useradd --system --gid rmmcollector --no-create-home --home-dir "$STATE" \
    --shell /usr/sbin/nologin --comment "rmmagic hardware collector" rmmcollector 2>/dev/null \
  || adduser --system --ingroup rmmcollector --no-create-home --home "$STATE" \
    --shell /usr/sbin/nologin rmmcollector
fi

log "Installing $BIN and the systemd unit"
install -m 0755 "$TMP/rmmcollector-linux-$ARCH" "$BIN"
install -m 0644 "$TMP/rmmcollector.service" "$UNIT"
[ -f "$DEFAULTS" ] || install -m 0644 "$TMP/rmmcollector.default" "$DEFAULTS"
install -d -m 0700 -o rmmcollector -g rmmcollector "$STATE"
systemctl daemon-reload

if [ -f "$STATE/identity.json" ]; then
  log "Already enrolled; keeping the existing identity"
else
  if [ -z "$TOKEN" ]; then
    if [ -r /dev/tty ]; then
      printf 'Collector enrollment token (rmme_...): ' >/dev/tty
      read -rs TOKEN </dev/tty; echo >/dev/tty
    fi
    [ -n "$TOKEN" ] || die "no token: set RMM_ENROLL_TOKEN or pass --token"
  fi
  log "Enrolling with $SERVER"
  "$BIN" enroll --server "$SERVER" --token "$TOKEN" --state-dir "$STATE"
fi

if [ "$START" -eq 1 ]; then
  systemctl enable rmmcollector >/dev/null 2>&1
  systemctl restart rmmcollector
  sleep 2
  if systemctl is-active --quiet rmmcollector; then
    log "rmmcollector is running ($("$BIN" version 2>/dev/null || echo installed))"
  else
    systemctl --no-pager status rmmcollector || true
    die "rmmcollector did not start; see: journalctl -u rmmcollector"
  fi
fi
log "Done. The collector shows up under Hardware > Collectors; add BMCs there."
