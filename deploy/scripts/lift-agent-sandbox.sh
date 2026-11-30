#!/usr/bin/env bash
# Lift the systemd sandbox from an installed rmmagic agent (Linux).
#
# Agents installed before this fix run under a hardened unit
# (ProtectSystem=full, PrivateTmp, ...). Every job the agent runs inherits
# it, so apt/dnf, Docker installs and vendor installers fail with
# "Read-only file system" on /usr and /etc. New installs no longer set
# these; this script fixes existing ones.
#
# Run it from the dashboard: Scripts -> New script (language: bash), paste
# this file, then dispatch it to the affected devices (e.g. target OS =
# linux). It writes a systemd drop-in and restarts the agent a few seconds
# later, so the device shows offline briefly. Safe to run more than once.
#
# The job itself is still sandboxed (it can't write /etc), so the change is
# handed to a transient unit outside the sandbox via systemd-run - the same
# way the built-in agent upgrade swaps the binary.
set -euo pipefail

unit=rmmagent.service
command -v systemctl >/dev/null || { echo "ERROR: not a systemd host" >&2; exit 1; }
systemctl cat "$unit" >/dev/null 2>&1 || { echo "ERROR: $unit not found" >&2; exit 1; }

run_user="$(systemctl show -p User --value "$unit")"
if [ -n "$run_user" ] && [ "$run_user" != "root" ]; then
  echo "Agent runs as '$run_user', not root: keeping its sandbox (it can't install software anyway)."
  exit 0
fi

# ProtectHome counts too: with it, files a job writes under /root (e.g. a
# migration's authorized key) are invisible to the rest of the system.
if [ "$(systemctl show -p ProtectSystem --value "$unit")" = "no" ] &&
   [ "$(systemctl show -p PrivateTmp --value "$unit")" = "no" ] &&
   [ "$(systemctl show -p ProtectHome --value "$unit")" = "no" ]; then
  echo "Agent is not sandboxed; nothing to do."
  exit 0
fi

apply='set -eu
dropin=/etc/systemd/system/rmmagent.service.d
mkdir -p "$dropin"
printf "%s\n" "[Service]" "ProtectSystem=no" "ProtectHome=no" "PrivateTmp=no" \
  "ProtectKernelTunables=no" "ProtectControlGroups=no" "RestrictSUIDSGID=no" \
  >"$dropin/20-rmmagic-unsandbox.conf"
systemctl daemon-reload
sleep 5
systemctl restart rmmagent.service'

systemd-run --unit "rmmagent-unsandbox-$(date +%s)" --collect --quiet /bin/bash -c "$apply"
echo "Sandbox lift scheduled: the agent restarts in ~5 seconds without ProtectSystem/PrivateTmp."
