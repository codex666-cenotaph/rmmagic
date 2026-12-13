#!/usr/bin/env bash
#
# install-agent.sh — deploy the rmmagic endpoint agent on a Linux host.
#
# Walks through the full agent setup, prompting for anything it isn't
# given on the command line (or in the environment):
#   1. binary    download the latest release from your server (default),
#                build from source (--build), or use a prebuilt binary
#   2. enroll    ask for the server URL + enrollment token, register the device
#   3. service   optionally install a systemd unit so the agent runs at boot
#
# Every prompt has a matching flag/env var, so the script is fully
# non-interactive when you supply them (handy for golden images / CI).
# Run with no arguments for a guided install.
#
# Usage:
#   sudo deploy/install-agent.sh [options]
#     --server URL        server base URL (e.g. https://rmm.example.com)
#     --token TOKEN       enrollment token (rmme_...)
#     --state-dir DIR     device identity directory   (default: /var/lib/rmmagent)
#     --bin PATH          prebuilt rmmagent binary (skip download/build)
#     --build             build from this source checkout instead of downloading
#     --channel NAME      release channel to download: stable|beta (default: stable)
#     --install-dir DIR   where to install the binary  (default: /usr/local/bin)
#     --service           install and start a systemd service (no prompt)
#     --no-service        do not install a service (no prompt)
#     --service-name NAME systemd unit name            (default: rmmagent)
#     --run-user USER     user the service runs as     (default: root)
#     --skip-enroll       binary/service only; device already enrolled
#     --allow-insecure    accept a plain-http:// server URL on a remote host
#                         (unencrypted; trusted test networks only). Without
#                         it the URL must be https:// (http:// only to
#                         localhost). Env: RMM_ALLOW_INSECURE=1
#     --yes               assume "yes" for prompts; never go interactive
#     -h, --help          show this help
#
# One-command install on a fresh host (the server publishes this script):
#   curl -fsSL https://rmm.example.com/install/install-agent.sh \
#     | sudo RMM_ENROLL_TOKEN=rmme_... bash -s -- --server https://rmm.example.com --service --yes
#
# Secrets: the enrollment token is single-use and short-lived. Prefer
# passing it via the RMM_ENROLL_TOKEN env var (or the interactive prompt,
# which does not echo) over --token, so it stays out of your shell history.

set -euo pipefail

# When piped into bash (curl ... | bash) there is no script file: BASH_SOURCE
# is empty, there is no checkout to build from, and we can't re-exec.
SELF="${BASH_SOURCE[0]:-}"
[[ -n "$SELF" && -f "$SELF" ]] || SELF=""
REPO_ROOT=""
[[ -n "$SELF" ]] && REPO_ROOT="$(cd "$(dirname "$SELF")/.." && pwd)"
ORIG_ARGS=("$@")

# --- defaults --------------------------------------------------------------
SERVER="${RMM_SERVER:-}"
TOKEN="${RMM_ENROLL_TOKEN:-}"
STATE_DIR="${RMM_STATE_DIR:-/var/lib/rmmagent}"
PREBUILT_BIN="${RMM_AGENT_BIN:-}"
CHANNEL="${RMM_CHANNEL:-stable}"
FORCE_BUILD=0
INSTALL_DIR="${RMM_INSTALL_DIR:-/usr/local/bin}"
SERVICE_NAME="${RMM_SERVICE_NAME:-rmmagent}"
RUN_USER="${RMM_RUN_USER:-root}"
WANT_SERVICE="ask"   # ask | yes | no
SKIP_ENROLL=0
ASSUME_YES=0
case "${RMM_ALLOW_INSECURE:-}" in 1|true|TRUE|yes|YES|on|ON) ALLOW_INSECURE=1 ;; *) ALLOW_INSECURE=0 ;; esac

# --- helpers ---------------------------------------------------------------
log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mWARN\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mERROR\033[0m %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

# Locate the go toolchain, tolerating sudo's sanitized PATH. A bare `sudo`
# resets PATH to the sudoers secure_path, so a go installed under
# /usr/local/go or the invoking user's home is invisible to root. Probe the
# usual spots, then fall back to the invoking user's login environment.
find_go() {
  if have go; then command -v go; return 0; fi
  local c
  for c in /usr/local/go/bin/go /usr/lib/go/bin/go /snap/bin/go "$HOME/go/bin/go"; do
    [[ -x "$c" ]] && { echo "$c"; return 0; }
  done
  if [[ -n "${SUDO_USER:-}" ]]; then
    local g; g="$(sudo -u "$SUDO_USER" sh -lc 'command -v go' 2>/dev/null)"
    [[ -n "$g" ]] && { echo "$g"; return 0; }
  fi
  return 1
}

# Run a command as the user who invoked sudo (so the repo/module/build
# caches are used and stay owned by them), or directly if not under sudo.
as_builder() {
  if [[ "$(id -u)" == 0 && -n "${SUDO_USER:-}" ]]; then
    sudo -u "$SUDO_USER" -H "$@"
  else
    "$@"
  fi
}

# ask "prompt" "default" -> echoes the answer (default if non-interactive)
ask() {
  local prompt="$1" default="${2:-}" reply
  if [[ "$ASSUME_YES" == 1 || ! -t 0 ]]; then
    echo "$default"; return
  fi
  if [[ -n "$default" ]]; then
    read -r -p "$prompt [$default]: " reply </dev/tty || true
    echo "${reply:-$default}"
  else
    read -r -p "$prompt: " reply </dev/tty || true
    echo "$reply"
  fi
}

# confirm "prompt" "default(y/n)" -> returns 0 for yes, 1 for no
confirm() {
  local prompt="$1" default="${2:-y}" reply
  if [[ "$ASSUME_YES" == 1 || ! -t 0 ]]; then
    [[ "$default" == "y" ]]; return
  fi
  read -r -p "$prompt [$([[ $default == y ]] && echo Y/n || echo y/N)]: " reply </dev/tty || true
  reply="${reply:-$default}"
  [[ "$reply" =~ ^[Yy] ]]
}

# --- arg parsing -----------------------------------------------------------
while [[ $# -gt 0 ]]; do
  case "$1" in
    --server)       SERVER="$2"; shift 2 ;;
    --token)        TOKEN="$2"; shift 2 ;;
    --state-dir)    STATE_DIR="$2"; shift 2 ;;
    --bin)          PREBUILT_BIN="$2"; shift 2 ;;
    --build)        FORCE_BUILD=1; shift ;;
    --channel)      CHANNEL="$2"; shift 2 ;;
    --install-dir)  INSTALL_DIR="$2"; shift 2 ;;
    --service)      WANT_SERVICE="yes"; shift ;;
    --no-service)   WANT_SERVICE="no"; shift ;;
    --service-name) SERVICE_NAME="$2"; shift 2 ;;
    --run-user)     RUN_USER="$2"; shift 2 ;;
    --skip-enroll)  SKIP_ENROLL=1; shift ;;
    --allow-insecure) ALLOW_INSECURE=1; shift ;;
    --yes|-y)       ASSUME_YES=1; shift ;;
    -h|--help)
      if [[ -n "$SELF" ]]; then sed -n '2,/^$/p' "$SELF" | sed 's/^# \{0,1\}//'
      else echo "usage: install-agent.sh [--server URL] [--token T] [--service] [--yes] [--channel stable|beta] ..."; fi
      exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

# --- privilege check -------------------------------------------------------
# Installing into system paths and writing /var/lib + systemd units needs
# root. Re-exec under sudo rather than failing late, unless the user clearly
# targeted user-writable paths.
if [[ "$(id -u)" != 0 ]]; then
  if have sudo; then
    warn "Not running as root — re-executing under sudo"
    [[ -n "$SELF" ]] || die "must run as root — pipe the script into 'sudo bash' instead of 'bash'"
    exec sudo -E "$BASH" "$SELF" ${ORIG_ARGS[@]+"${ORIG_ARGS[@]}"}
  else
    warn "Not running as root and sudo not found; install may fail on system paths"
  fi
fi

# --- 1. binary -------------------------------------------------------------
INSTALLED_BIN="$INSTALL_DIR/rmmagent"

# Map `uname -m` to the release arch names.
agent_arch() {
  case "$(uname -m)" in
    x86_64|amd64)   echo amd64 ;;
    aarch64|arm64)  echo arm64 ;;
    *) return 1 ;;
  esac
}

# download_agent DEST -> fetch the latest release for this host from
# $SERVER and verify it against the sha256 the server advertises.
download_agent() {
  local dest="$1" arch url hdrs expected actual version
  arch="$(agent_arch)" || { warn "unsupported architecture: $(uname -m)"; return 1; }
  url="${SERVER%/}/releases/latest/rmmagent-linux-${arch}?channel=${CHANNEL}"
  hdrs="$(mktemp)"
  log "Downloading agent: $url"
  if have curl; then
    curl -fsSL --proto '=https,http' -D "$hdrs" -o "$dest" "$url" || { rm -f "$hdrs"; return 1; }
  elif have wget; then
    wget -q -S -O "$dest" "$url" 2>"$hdrs" || { rm -f "$hdrs"; return 1; }
  else
    rm -f "$hdrs"; warn "neither curl nor wget is installed"; return 1
  fi
  expected="$(grep -i '^ *x-rmm-agent-sha256:' "$hdrs" | tail -1 | awk '{print $2}' | tr -d '\r' | tr 'A-F' 'a-f')"
  version="$(grep -i '^ *x-rmm-agent-version:' "$hdrs" | tail -1 | awk '{print $2}' | tr -d '\r')"
  rm -f "$hdrs"
  if [[ -n "$expected" ]]; then
    have sha256sum || die "sha256sum not found; cannot verify the download"
    actual="$(sha256sum "$dest" | awk '{print $1}')"
    [[ "$actual" == "$expected" ]] || { rm -f "$dest"; die "checksum mismatch: expected $expected, got $actual"; }
    log "Verified sha256 of agent ${version:-?}"
  else
    warn "server sent no checksum (external release URL); skipping verification"
  fi
}

# check_server URL -> dies unless URL is https://, http:// to a loopback
# host, or plain http with --allow-insecure (warned). Same rule as the
# agent itself, checked here before anything is downloaded over it.
check_server() {
  local url="$1" rest host
  case "$url" in
    https://*|HTTPS://*) return 0 ;;
    http://*|HTTP://*) ;;
    *) die "server URL must start with https:// (got: $url)" ;;
  esac
  rest="${url#*://}"; rest="${rest%%/*}"; rest="${rest##*@}"
  if [[ "$rest" == \[* ]]; then host="${rest%%]*}"; host="${host#[}"
  else host="${rest%%:*}"; fi
  host="$(printf '%s' "$host" | tr 'A-Z' 'a-z')"
  if [[ "$host" == localhost || "$host" == ::1 || "$host" =~ ^127\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    return 0
  fi
  if [[ "$ALLOW_INSECURE" == 1 ]]; then
    warn "INSECURE: plain-HTTP server $url allowed by --allow-insecure. The agent runs this"
    warn "server's commands as root; over http anyone on the network path can run code on"
    warn "this device. Use https:// outside of isolated test networks."
    return 0
  fi
  die "refusing plain-HTTP server URL $url: the agent runs the server's commands as root, so a
       remote server must be reached over https://. Use the server's https:// address, or, on a
       trusted test network only, add --allow-insecure (or RMM_ALLOW_INSECURE=1)."
}

in_checkout() { [[ -n "$REPO_ROOT" && -f "$REPO_ROOT/agent/go.mod" ]]; }

if [[ -n "$PREBUILT_BIN" ]]; then
  [[ -f "$PREBUILT_BIN" ]] || die "prebuilt binary not found: $PREBUILT_BIN"
  log "Installing prebuilt binary from $PREBUILT_BIN"
  install -D -m 0755 "$PREBUILT_BIN" "$INSTALLED_BIN"
  BIN_DONE=1
elif [[ "$FORCE_BUILD" == 0 ]]; then
  [[ -n "$SERVER" ]] || SERVER="$(ask "Server base URL (e.g. https://rmm.example.com)")"
  BIN_DONE=0
  if [[ -n "$SERVER" ]]; then
    check_server "$SERVER"
    tmpdl="$(mktemp)"
    if download_agent "$tmpdl"; then
      install -D -m 0755 "$tmpdl" "$INSTALLED_BIN"
      BIN_DONE=1
      log "Installed downloaded agent -> $INSTALLED_BIN"
    fi
    rm -f "$tmpdl"
  fi
  if [[ "$BIN_DONE" == 0 ]]; then
    in_checkout || die "could not download the agent from ${SERVER:-<no server>}. Register a linux/$(agent_arch || uname -m) release under Agent Updates in the dashboard, or pass --bin PATH."
    warn "download failed; falling back to building from this source checkout"
  fi
else
  BIN_DONE=0
fi

if [[ "${BIN_DONE:-0}" == 0 ]]; then
  in_checkout || die "--build needs a source checkout of rmmagic (agent/go.mod not found under $REPO_ROOT)"
  GO="$(find_go)" || die "go toolchain not found. (sudo resets PATH, so a go under /usr/local/go or your home may be hidden — try: sudo env \"PATH=\$PATH\" ./install-agent.sh). Install Go 1.27+, or pass --bin PATH to use a prebuilt binary."
  log "Building rmmagent from source (go: $GO)"

  VERSION="$(as_builder git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)"
  COMMIT="$(as_builder git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
  VPKG="github.com/codex666-cenotaph/rmmagic/shared/version"
  LDFLAGS="-X ${VPKG}.Version=${VERSION} -X ${VPKG}.Commit=${COMMIT}"

  tmpbin="$(mktemp)"
  # The build runs as the invoking user; make the output writable by them.
  [[ "$(id -u)" == 0 && -n "${SUDO_USER:-}" ]] && chown "$SUDO_USER" "$tmpbin"
  as_builder env CGO_ENABLED=0 "$GO" -C "$REPO_ROOT/agent" build -ldflags "$LDFLAGS" -o "$tmpbin" ./cmd/rmmagent
  install -D -m 0755 "$tmpbin" "$INSTALLED_BIN"
  rm -f "$tmpbin"
  log "Installed rmmagent ${VERSION} -> $INSTALLED_BIN"
fi

"$INSTALLED_BIN" version || true

# --- 2. enroll -------------------------------------------------------------
if [[ "$SKIP_ENROLL" == 0 ]]; then
  # Already enrolled? identity.json lives in the state dir.
  if [[ -f "$STATE_DIR/identity.json" ]]; then
    if confirm "Device already enrolled in $STATE_DIR. Re-enroll?" "n"; then
      :
    else
      log "Keeping existing enrollment"
      SKIP_ENROLL=1
    fi
  fi
fi

if [[ "$SKIP_ENROLL" == 0 ]]; then
  [[ -n "$SERVER" ]] || SERVER="$(ask "Server base URL (e.g. https://rmm.example.com)")"
  [[ -n "$SERVER" ]] || die "server URL is required to enroll (pass --server or set RMM_SERVER)"
  check_server "$SERVER"

  if [[ -z "$TOKEN" ]]; then
    if [[ "$ASSUME_YES" == 1 || ! -t 0 ]]; then
      die "enrollment token required (pass --token or set RMM_ENROLL_TOKEN)"
    fi
    # Read without echo so the token does not land on screen / in scrollback.
    read -r -s -p "Enrollment token (rmme_...): " TOKEN </dev/tty || true
    echo
  fi
  [[ -n "$TOKEN" ]] || die "enrollment token is required"

  log "Enrolling with $SERVER (state-dir $STATE_DIR)"
  install -d -m 0700 "$STATE_DIR"
  insecure_flag=()
  [[ "$ALLOW_INSECURE" == 1 ]] && insecure_flag=(--allow-insecure)
  "$INSTALLED_BIN" enroll --server "$SERVER" --token "$TOKEN" --state-dir "$STATE_DIR" ${insecure_flag[@]+"${insecure_flag[@]}"}
  log "Enrolled ✅"
fi

# --- 3. service ------------------------------------------------------------
case "$WANT_SERVICE" in
  ask)
    if have systemctl && confirm "Install and start a systemd service so the agent runs at boot?" "y"; then
      WANT_SERVICE="yes"
    else
      WANT_SERVICE="no"
    fi
    ;;
  yes)
    have systemctl || die "--service requested but systemctl not found (is this a systemd host?)"
    ;;
esac

if [[ "$WANT_SERVICE" == "yes" ]]; then
  unit="/etc/systemd/system/${SERVICE_NAME}.service"
  log "Writing systemd unit $unit"

  # As root the agent runs scripts and installs OS packages, and every child
  # inherits the unit's sandbox, so root installs get none (ProtectSystem
  # made /usr and /etc read-only for apt and installers). A non-root agent
  # can't install software anyway, so it keeps the hardening.
  hardening=""
  if [[ "$RUN_USER" != "root" ]]; then
    hardening="NoNewPrivileges=true
ProtectSystem=full
ProtectHome=true
PrivateTmp=true
ProtectKernelTunables=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
# The install dir must be writable for signed self-updates: the agent stages
# the new binary next to itself and renames it into place.
ReadWritePaths=${STATE_DIR} ${INSTALL_DIR}"
  fi

  cat >"$unit" <<EOF
[Unit]
Description=rmmagic endpoint agent
Documentation=https://github.com/codex666-cenotaph/rmmagic
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${RUN_USER}
ExecStart=${INSTALLED_BIN} run --state-dir ${STATE_DIR}
Restart=always
RestartSec=5s

${hardening}

[Install]
WantedBy=multi-user.target
EOF

  # Make sure the state dir is owned by the run user when it isn't root.
  if [[ "$RUN_USER" != "root" ]]; then
    chown -R "$RUN_USER" "$STATE_DIR" 2>/dev/null || \
      warn "could not chown $STATE_DIR to $RUN_USER — fix ownership manually"
  fi

  systemctl daemon-reload
  systemctl enable --now "${SERVICE_NAME}.service"
  log "Service ${SERVICE_NAME} enabled and started ✅"
  echo
  log "Follow logs with:  journalctl -u ${SERVICE_NAME} -f"
  log "Check status with: systemctl status ${SERVICE_NAME}"
else
  echo
  log "No service installed. Run the agent in the foreground with:"
  echo "    ${INSTALLED_BIN} run --state-dir ${STATE_DIR}"
fi

log "Agent setup complete."
