#!/usr/bin/env bash
#
# install-auto-update.sh — make this host deploy new builds of a release
# channel by itself (docs/RELEASING.md).
#
# Installs a systemd timer that runs
#   deploy/redeploy.sh --channel <channel>
# from this checkout. Each run fetches the release tags and, when the
# channel has a newer version than the one deployed, checks it out and
# deploys exactly that version's images. Nothing is pushed to this host:
# it only connects out to GitHub and GHCR, so it needs no inbound access.
#
# The service runs as the owner of this checkout, so it uses that user's
# git credentials and Docker registry login (docker login ghcr.io), the
# same as running redeploy.sh by hand. That user must be in the docker group.
#
# Usage:
#   sudo deploy/install-auto-update.sh [options]
#     --channel NAME    nightly | beta | stable          (default: nightly)
#     --schedule SPEC   systemd OnCalendar expression     (default: daily 03:30)
#                       e.g. "*:0/30" every 30 minutes, "Sat 02:00" weekly
#     --env-file PATH   env file for redeploy.sh          (default: deploy/rmmagic.env)
#     --build           build the images on this host instead of pulling them,
#                       so the bundled agents trust this host's own
#                       RMM_UPDATE_SIGNING_KEY (each site its own key)
#     --uninstall       remove the timer
#     -h, --help        show this help
#
# Afterwards:
#   systemctl list-timers rmmagic-update     next run
#   sudo systemctl start rmmagic-update      deploy now
#   journalctl -u rmmagic-update             what each run did

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
UNIT=rmmagic-update
CHANNEL=nightly
SCHEDULE="*-*-* 03:30:00"
ENV_FILE="deploy/rmmagic.env"
UNINSTALL=0
BUILD=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --channel)   CHANNEL="$2"; shift 2 ;;
    --schedule)  SCHEDULE="$2"; shift 2 ;;
    --env-file)  ENV_FILE="$2"; shift 2 ;;
    --uninstall) UNINSTALL=1; shift ;;
    --build)     BUILD=" --build"; shift ;;
    -h|--help)   sed -n '2,34p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31mERROR\033[0m %s\n' "$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "run as root (sudo $0 $*)"
command -v systemctl >/dev/null || die "systemd is required"

if [[ "$UNINSTALL" == 1 ]]; then
  systemctl disable --now "$UNIT.timer" 2>/dev/null || true
  rm -f "/etc/systemd/system/$UNIT.service" "/etc/systemd/system/$UNIT.timer"
  systemctl daemon-reload
  log "Removed $UNIT; this host no longer updates by itself"
  exit 0
fi

case "$CHANNEL" in nightly|beta|stable) ;; *) die "--channel must be nightly, beta or stable" ;; esac
systemd-analyze calendar "$SCHEDULE" >/dev/null 2>&1 || die "invalid --schedule '$SCHEDULE' (see man systemd.time)"

OWNER="$(stat -c %U "$REPO_ROOT")"
if [[ "$OWNER" != root ]] && ! id -nG "$OWNER" | tr ' ' '\n' | grep -qx docker; then
  die "$OWNER (owner of $REPO_ROOT) is not in the docker group: sudo usermod -aG docker $OWNER"
fi
[[ -f "$REPO_ROOT/$ENV_FILE" || -f "$ENV_FILE" ]] || \
  log "Note: $ENV_FILE does not exist; redeploy.sh will rely on .env in $REPO_ROOT"

cat >"/etc/systemd/system/$UNIT.service" <<EOF
[Unit]
Description=rmmagic: deploy the newest $CHANNEL build
Documentation=file://$REPO_ROOT/docs/RELEASING.md
Wants=network-online.target
After=network-online.target docker.service

[Service]
Type=oneshot
User=$OWNER
WorkingDirectory=$REPO_ROOT
Environment=ENV_FILE=$ENV_FILE
ExecStart=$REPO_ROOT/deploy/redeploy.sh --channel $CHANNEL$BUILD
TimeoutStartSec=2h
EOF

cat >"/etc/systemd/system/$UNIT.timer" <<EOF
[Unit]
Description=rmmagic: check for a new $CHANNEL build ($SCHEDULE)

[Timer]
OnCalendar=$SCHEDULE
RandomizedDelaySec=5min
Persistent=true

[Install]
WantedBy=timers.target
EOF

systemctl daemon-reload
systemctl enable --now "$UNIT.timer" >/dev/null
log "Installed: $REPO_ROOT follows the $CHANNEL channel (as $OWNER, schedule: $SCHEDULE${BUILD:+, builds images here})"
systemctl list-timers "$UNIT.timer" --no-pager || true
echo
echo "  Deploy now : sudo systemctl start $UNIT"
echo "  Logs       : journalctl -u $UNIT"
echo "  Remove     : sudo $0 --uninstall"
