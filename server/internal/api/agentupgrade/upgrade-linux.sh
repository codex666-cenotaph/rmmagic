#!/usr/bin/env bash
#
# rmmagic one-time agent upgrade (Linux).
#
# Agents installed before update signing was set up have no trusted update
# keys and refuse every update offer. The server sends them this script as a
# job instead, once. It runs as a child of the agent, inside the agent's
# systemd sandbox, where the binary's directory and /etc are read-only. So it
# downloads and verifies the new binary here (reporting any problem as the
# job result) and hands the swap and restart to a transient systemd unit,
# which runs outside the sandbox and survives the agent restart.
#
# Parameters (set by the server):
#   RMM_PARAM_SHA256         expected sha256 of the new binary
#   RMM_PARAM_VERSION        version being installed
#   RMM_PARAM_DOWNLOAD_PATH  path on the server, e.g. /releases/latest/rmmagent-linux-amd64?version=...
set -euo pipefail

say() { printf '%s\n' "$*"; }
fail() { printf 'ERROR: %s\n' "$*"; exit 1; }

want="${RMM_PARAM_SHA256:-}"
version="${RMM_PARAM_VERSION:-}"
dlpath="${RMM_PARAM_DOWNLOAD_PATH:-}"
[[ "$want" =~ ^[0-9a-f]{64}$ ]] || fail "missing or invalid SHA256 parameter"
[[ "$dlpath" == /* ]] || fail "missing or invalid DOWNLOAD_PATH parameter"
[[ -n "$version" ]] || fail "missing VERSION parameter"

proc="${RMM_UPGRADE_PROC:-/proc}"
agent_pid="${RMM_UPGRADE_AGENT_PID:-$PPID}"

if [[ "$(id -u)" != 0 ]]; then
  fail "the agent runs as $(id -un), not root, so it can't replace itself. Reinstall it with the install command on the Enrollment page."
fi

# --- the running agent: binary, state dir, systemd unit ------------------------
bin="$(readlink "$proc/$agent_pid/exe" || true)"
bin="${bin% (deleted)}"
[[ -n "$bin" && "$(basename "$bin")" == rmmagent* ]] || fail "could not find the agent binary (parent process $agent_pid is '${bin:-unknown}')"

state=""
argv=()
while IFS= read -r a; do argv+=("$a"); done < <(tr '\0' '\n' <"$proc/$agent_pid/cmdline" 2>/dev/null || true)
for ((i = 0; i < ${#argv[@]}; i++)); do
  case "${argv[i]}" in
    --state-dir) state="${argv[i + 1]:-}" ;;
    --state-dir=*) state="${argv[i]#--state-dir=}" ;;
  esac
done
state="${state:-/var/lib/rmmagent}"
[[ -f "$state/identity.json" ]] || fail "no identity.json in $state"

unit="$(sed -n 's#^0::.*/\([^/]*\.service\)$#\1#p' "$proc/$agent_pid/cgroup" | tail -n 1)"
if [[ -z "$unit" ]]; then
  unit="$(sed -n 's#^[0-9]*:[^:]*:.*/\([^/]*\.service\)$#\1#p' "$proc/$agent_pid/cgroup" | tail -n 1)"
fi
[[ -n "$unit" ]] || fail "the agent isn't running as a systemd service, so it can't be upgraded remotely. Reinstall it with the install command on the Enrollment page."
command -v systemd-run >/dev/null 2>&1 || fail "systemd-run not found"

server="$(sed -n 's/.*"server_url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$state/identity.json" | head -n 1)"
server="${server%/}"
[[ "$server" == http://* || "$server" == https://* ]] || fail "no usable server_url in $state/identity.json"

say "Agent:    $bin (unit $unit, state $state)"
say "Upgrade:  version $version from $server"

# --- download and verify (the state dir is writable inside the sandbox) -------
work="$state/upgrade"
mkdir -p "$work"
chmod 700 "$work"
new="$work/rmmagent-$want"
rm -f "$new"
url="$server$dlpath"
if command -v curl >/dev/null 2>&1; then
  curl -fsSL --retry 3 -o "$new" "$url" || fail "download failed: $url"
elif command -v wget >/dev/null 2>&1; then
  wget -q -O "$new" "$url" || fail "download failed: $url"
else
  fail "neither curl nor wget is installed"
fi

if command -v sha256sum >/dev/null 2>&1; then
  got="$(sha256sum "$new" | cut -d' ' -f1)"
else
  got="$(shasum -a 256 "$new" | cut -d' ' -f1)"
fi
if [[ "$got" != "$want" ]]; then
  rm -f "$new"
  fail "sha256 mismatch: expected $want, got $got"
fi
chmod 755 "$new"
# Make sure it runs on this machine (right architecture, not truncated).
"$new" version >/dev/null 2>&1 || fail "the downloaded agent doesn't run on this machine"
say "Verified: sha256 $got"

# --- hand the swap to a transient unit outside the sandbox --------------------
# It waits a few seconds so this job's result reaches the server first.
apply="$work/apply.sh"
cat >"$apply" <<'APPLY'
#!/usr/bin/env bash
set -u
unit="$1" bin="$2" new="$3"
sleep 5
# Let future signed self-updates write next to the binary.
dropin="/etc/systemd/system/$unit.d"
mkdir -p "$dropin"
printf '[Service]\nReadWritePaths=%s\n' "$(dirname "$bin")" >"$dropin/10-rmmagic-self-update.conf"
# Lift the old unit's sandbox when the agent runs as root: every job
# inherits it, so apt and installers hit a read-only /usr and /etc.
run_user="$(systemctl show -p User --value "$unit" 2>/dev/null)"
if [ -z "$run_user" ] || [ "$run_user" = "root" ]; then
  printf '%s\n' '[Service]' 'ProtectSystem=no' 'ProtectHome=no' 'PrivateTmp=no' \
    'ProtectKernelTunables=no' 'ProtectControlGroups=no' 'RestrictSUIDSGID=no' \
    >"$dropin/20-rmmagic-unsandbox.conf"
fi
cp -f "$bin" "$bin.prev"
cp -f "$new" "$bin.upgrade" && chmod 755 "$bin.upgrade" && mv -f "$bin.upgrade" "$bin"
systemctl daemon-reload
systemctl restart "$unit"
sleep 20
if systemctl is-active --quiet "$unit"; then
  echo "rmmagic agent upgraded"
  rm -f "$new"
else
  echo "new agent didn't stay up; restoring the previous binary" >&2
  mv -f "$bin.prev" "$bin"
  systemctl restart "$unit"
  exit 1
fi
APPLY
chmod 700 "$apply"

name="rmmagent-upgrade-$(date +%s)"
if ! systemd-run --unit "$name" --collect --quiet /bin/bash "$apply" "$unit" "$bin" "$new" 2>/dev/null; then
  systemd-run --unit "$name" --quiet /bin/bash "$apply" "$unit" "$bin" "$new" ||
    fail "systemd-run failed; reinstall the agent with the install command on the Enrollment page"
fi
say "Upgrade scheduled: the agent restarts as version $version in a few seconds."
say "Log on the device: journalctl -u $name"
