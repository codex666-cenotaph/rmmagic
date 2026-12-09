# migrate_prepare (target server): get ready to receive a tenant.
#  - the target folder must be new (or a leftover of this same migration)
#  - rsync + sshd present, root key login possible
#  - a one-off SSH key is authorized for root with a forced command that
#    only allows "rsync --server" receiving into the target folder (and,
#    within a cluster, only from the source's addresses: SOURCE_FROM)
#  - the stack's images are pulled now so the cutover doesn't wait for them
#  - optionally: the tenant's backup destination is checked from here
# Reports the host key and sshd port the source needs.
#
# PREFLIGHT=1: a test run. DATA_PATH is a scratch folder for the test
# payload; CHECK_PATH is where the tenant would go. Nothing is installed
# beyond rsync/sshd, no images are pulled, and problems with the real
# target folder are reported as checks instead of stopping.
PREFLIGHT=$(param PREFLIGHT)
NAME=$(param NAME)
P=$(param DATA_PATH)
ID=$(param MIGRATION_ID)
KEY=$(param AUTH_KEY)
safe_tenant_path "$P" "$NAME"
case "$ID" in *[!0-9a-f-]*|"") die "bad migration id" ;; esac
case "$KEY" in "ssh-ed25519 "*) ;; *) die "bad transfer key" ;; esac
case "$KEY" in *[!A-Za-z0-9+/=\ -]*) die "bad transfer key" ;; esac
FROM=$(param SOURCE_FROM)
case "$FROM" in *[!0-9a-fA-F.:,]*) die "bad source address list" ;; esac

MARK="$P/.rmmagic-migration"
CP=$P
[ "$PREFLIGHT" = 1 ] && CP=$(param CHECK_PATH)
if [ -f "$CP/docker-compose.yml" ] && [ "$(cat "$CP/.rmmagic-migration" 2>/dev/null)" != "$ID" ]; then
	msg="$CP already holds a tenant stack on this server; remove it (Clean up) or pick another server"
	[ "$PREFLIGHT" = 1 ] && check target_folder fail "Target folder" "$msg" || fatal target_folder "Target folder" "$msg"
elif [ -e "$CP" ] && [ "$PREFLIGHT" = 1 ] && [ -n "$(ls -A "$CP" 2>/dev/null)" ]; then
	check target_folder warn "Target folder" "$CP exists and is not empty (files there are replaced by the copy)"
else
	check target_folder ok "Target folder" "$CP is free"
fi
mkdir -p "$P"
chmod 755 "$P"
printf '%s' "$ID" >"$MARK"

echo "==> Checking rsync and SSH server"
ensure_pkg rsync rsync
if ! command -v sshd >/dev/null 2>&1 && [ ! -x /usr/sbin/sshd ]; then
	ensure_pkg ssh-keygen openssh-server
	command -v apt-get >/dev/null 2>&1 && apt-get install -y -qq openssh-server >/dev/null
fi
SSHD=$(command -v sshd || echo /usr/sbin/sshd)
[ -x "$SSHD" ] || fatal sshd "SSH server" "openssh-server could not be installed"
[ -f /etc/ssh/ssh_host_ed25519_key ] || ssh-keygen -A >/dev/null 2>&1
systemctl enable --now ssh >/dev/null 2>&1 || systemctl enable --now sshd >/dev/null 2>&1 || true
# sshd -T needs its privilege separation dir, which socket-activated
# setups (Ubuntu 22.10+) only create while a connection is being served.
mkdir -p /run/sshd && chmod 755 /run/sshd
CFG=$("$SSHD" -T -C user=root,host=localhost,addr=127.0.0.1 2>/dev/null || "$SSHD" -T 2>/dev/null || true)
[ -n "$CFG" ] || echo "WARNING: could not read the effective sshd configuration (sshd -T failed); relying on the login test below"
PRL=$(printf '%s\n' "$CFG" | awk '$1=="permitrootlogin"{print $2; exit}')
case "$PRL" in
	no) fatal sshd "SSH server" "sshd on this server does not allow root logins (PermitRootLogin no); the transfer needs a forced-command root key" ;;
esac
PORT=$(printf '%s\n' "$CFG" | awk '$1=="port"{print $2; exit}')
# Other sshd settings that would refuse the transfer key for root.
cfgval() { printf '%s\n' "$CFG" | awk -v k="$1" '$1==k{$1=""; sub(/^ /,""); print; exit}'; }
[ "$(cfgval pubkeyauthentication)" = no ] && fatal sshd "SSH server" "sshd on this server has PubkeyAuthentication no; the transfer needs a key login"
AU=$(cfgval allowusers)
if [ -n "$AU" ] && ! printf ' %s ' "$AU" | grep -Eq ' root(@[^ ]*)? '; then
	fatal sshd "SSH server" "sshd on this server only allows users '$AU' (AllowUsers); add root for the transfer"
fi
DU=$(cfgval denyusers)
if [ -n "$DU" ] && printf ' %s ' "$DU" | grep -Eq ' root(@[^ ]*)? '; then
	fatal sshd "SSH server" "sshd on this server denies root (DenyUsers $DU)"
fi
AG=$(cfgval allowgroups)
if [ -n "$AG" ]; then
	ok=0
	for g in $(id -Gn root 2>/dev/null); do printf ' %s ' "$AG" | grep -q " $g " && ok=1; done
	[ "$ok" = 1 ] || fatal sshd "SSH server" "sshd on this server only allows groups '$AG' (AllowGroups); root is in none of them"
fi
case " $(cfgval authorizedkeysfile) " in
	*" .ssh/authorized_keys "* | *" %h/.ssh/authorized_keys "* | *" /root/.ssh/authorized_keys "* | "  ") ;;
	*) echo "WARNING: sshd AuthorizedKeysFile is '$(cfgval authorizedkeysfile)'; the transfer key goes to /root/.ssh/authorized_keys" ;;
esac
# The source tries the transfer address first, then these.
addrs=""
for ip in $(hostname -I 2>/dev/null); do
	case "$ip" in *:* | 127.* | 169.254.*) ;; *) addrs="$addrs $ip" ;; esac
done
cm addresses "${addrs# }"
if [ -n "$CFG" ]; then
	check sshd ok "SSH server" "sshd on port ${PORT:-22}; root key logins allowed"
else
	check sshd warn "SSH server" "sshd configuration unreadable; assuming port 22 (the login test below decides)"
fi
cm ssh_port "${PORT:-22}"
HK=$(awk '{print $1" "$2}' /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null)
[ -n "$HK" ] || fatal sshd "SSH server" "no ed25519 host key in /etc/ssh"
cm host_key "$HK"

echo "==> Authorizing the one-off transfer key"
# A retried prepare must not leave a duplicate key line behind.
revoke_migration_key "$ID" >/dev/null
mkdir -p /usr/local/lib/rmmagic
W="/usr/local/lib/rmmagic/migrate-$ID.sh"
case "$P" in *[!A-Za-z0-9._/-]*) die "unsupported characters in $P" ;; esac
{
	echo '#!/bin/sh'
	echo "# rmmagic migration $ID: only \"rsync --server\" receiving into $P/ is allowed."
	echo "DEST='$P/'"
	cat <<'WRAP'
c="$SSH_ORIGINAL_COMMAND"
deny() { echo "rmmagic: $1" >&2; exit 1; }
# Whitelisted characters only: no quoting, expansion or chaining possible.
[ "$(printf '%s' "$c" | tr -cd 'A-Za-z0-9 ._/=,+-')" = "$c" ] || deny "command not allowed"
case "$c" in "rsync --server "*) ;; *) deny "command not allowed" ;; esac
case "$c" in *--sender*|*..*) deny "command not allowed" ;; esac
case "$c" in *" $DEST") ;; *) deny "destination not allowed" ;; esac
exec $c
WRAP
} >"$W"
chmod 755 "$W"
mkdir -p /root/.ssh
chmod 700 /root/.ssh
touch /root/.ssh/authorized_keys
chmod 600 /root/.ssh/authorized_keys
# Within a cluster the key only works from the source's addresses (and
# from here, for the login test below).
OPTS="restrict"
if [ -n "$FROM" ]; then
	OPTS="from=\"$FROM,127.0.0.1,::1\",restrict"
	check key_from ok "Transfer key" "accepted only from $FROM"
fi
printf '%s,command="%s" %s rmmagic-migrate-%s\n' "$OPTS" "$W" "$KEY" "$ID" >>/root/.ssh/authorized_keys
grep -q "rmmagic-migrate-$ID" /root/.ssh/authorized_keys 2>/dev/null ||
	fatal key_login "Transfer key" "could not write /root/.ssh/authorized_keys on this server (read-only or sandboxed agent?)"

# Why sshd refuses the key, from what can be inspected directly.
key_diag() {
	local f=/root/.ssh/authorized_keys spid v
	# The file as sshd sees it (its own mount namespace).
	spid=$(pgrep -o -x sshd 2>/dev/null)
	[ -n "$spid" ] || spid=1
	if [ -r "/proc/$spid/root$f" ] && ! grep -q "rmmagic-migrate-$ID" "/proc/$spid/root$f" 2>/dev/null; then
		echo "sshd does not see the key in $f: this task runs in a different filesystem view than sshd (agent sandbox; update the agent or run deploy/scripts/lift-agent-sandbox.sh)."
	fi
	v=$(cfgval authorizedkeysfile)
	case " $v " in "  " | *" .ssh/authorized_keys "* | *" %h/.ssh/authorized_keys "* | *" /root/.ssh/authorized_keys "*) ;;
		*) echo "sshd reads keys from '$v' (AuthorizedKeysFile), not /root/.ssh/authorized_keys." ;;
	esac
	v=$(cfgval pubkeyacceptedalgorithms)
	[ -n "$v" ] || v=$(cfgval pubkeyacceptedkeytypes)
	if [ -n "$v" ] && ! printf '%s' "$v" | grep -q 'ssh-ed25519'; then
		echo "sshd does not accept ed25519 keys (PubkeyAcceptedAlgorithms $v; FIPS mode?)."
	fi
	for p in / /root /root/.ssh "$f"; do
		set -- $(stat -c '%u %a' "$p" 2>/dev/null)
		[ -n "${1:-}" ] || continue
		[ "$1" = 0 ] || echo "$p is not owned by root (sshd StrictModes)."
		case "${2: -2:1}${2: -1}" in *[2367]*) echo "$p is writable by group or others (sshd StrictModes rejects that)." ;; esac
	done
}

# Definitive answer: a one-shot debug sshd (same config, spare local port)
# says why it refuses the key, or accepts it - which means only the
# running sshd's view differs.
sshd_debug() {
	local dport dlog rc
	dport=$((20000 + RANDOM % 20000))
	dlog="$kd/sshd-debug.log"
	timeout 25 "$SSHD" -d -e -p "$dport" -o ListenAddress=127.0.0.1 >"$dlog" 2>&1 &
	sleep 1
	ssh -i "$kd/key" -p "$dport" -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=no \
		-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR root@127.0.0.1 rmmagic-probe </dev/null >/dev/null 2>&1
	rc=$?
	wait 2>/dev/null
	if [ $rc != 255 ]; then
		echo "a debug sshd with the same configuration accepts the key, so the running sshd sees different files or settings (agent sandbox, or sshd not restarted after a config change)."
		return
	fi
	grep -E 'Authentication refused|bad ownership|not allowed|Could not open|bad options|key type|not in Pubkey|ROOT LOGIN|refusing|User root|disabled|not permitted|AuthorizedKeys' "$dlog" |
		grep -v 'authorized_keys2' | sed 's/^debug[0-9]: //; s/ \[preauth\]//' | awk '!seen[$0]++' | head -n 3
}

# Prove the key works here: log in over local sshd as the source will.
# The forced command refusing the probe means the login itself worked.
echo "==> Testing the transfer key against this server's sshd"
kd=$(mktemp -d /tmp/rmmagic-keytest.XXXXXX)
on_exit "rm -rf -- '$kd'"
printf '%s\n' "$(param SECRET_SSH_KEY)" >"$kd/key"
chmod 600 "$kd/key"
t0=$(date +%s)
sleep 1
out=$(ssh -i "$kd/key" -p "${PORT:-22}" -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=no \
	-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR root@127.0.0.1 rmmagic-probe 2>&1 </dev/null)
rc=$?
if [ $rc != 255 ]; then
	echo "Key login works locally."
	cm key_test ok
	check key_login ok "Transfer key" "accepted by this server's sshd, restricted to rsync into the target folder"
else
	case "$out" in
		*"Permission denied"*)
			sleep 1
			oneline() { tr '\n' ' ' | sed 's/  */ /g; s/ *$//'; }
			why=$(sshd_log_since "$t0" | oneline)
			diag=$(key_diag | oneline)
			dbg=$(sshd_debug | oneline)
			echo "sshd log: ${why:-nothing relevant}"
			echo "inspection: ${diag:-nothing wrong found}"
			echo "debug sshd: ${dbg:-no reason given}"
			msg="sshd on this server refuses the transfer key for root."
			[ -n "$why" ] && msg="$msg sshd logged: ${why%.}."
			[ -n "$diag" ] && msg="$msg $diag"
			[ -n "$dbg" ] && msg="$msg Debug sshd: $dbg"
			[ -z "$why$diag$dbg" ] && msg="$msg ($out)"
			fatal key_login "Transfer key" "$msg"
			;;
		*) check key_login warn "Transfer key" "local login test inconclusive ($(printf '%s' "$out" | tail -n 1)); the source's login decides" ;;
	esac
fi

if [ "$PREFLIGHT" = 1 ]; then
	dv=$(docker version --format '{{.Server.Version}}' 2>/dev/null | head -n1)
	if [ -n "$dv" ] && docker compose version >/dev/null 2>&1; then
		check docker ok "Docker" "Docker $dv with compose"
	elif [ -n "$dv" ]; then
		check docker warn "Docker" "Docker $dv; the compose plugin is installed during the move"
	else
		check docker warn "Docker" "not installed or not running; installed during the move"
	fi
else
	echo "==> Checking Docker and pre-pulling images"
	ensure_docker
	for img in $(param IMAGES); do
		[ -n "$img" ] || continue
		docker pull --quiet "$img" >/dev/null 2>&1 && echo "pulled $img" || echo "WARNING: could not pre-pull $img"
	done
fi

df -Pk "$(existing_ancestor "$CP")" 2>/dev/null | awk 'NR==2{print "CM:free_kb=" $4}'

if [ -n "$(param BACKUP_KIND)" ]; then
	echo "==> Checking the backup destination from this server"
	if restic_setup && restic_reachable; then
		cm backup_ok 1
		check backup ok "Backup destination" "reachable from this server; the backup policy moves with the tenant"
	else
		cm backup_ok 0
		check backup warn "Backup destination" "not reachable from this server; the tenant's backup policy would be detached"
	fi
fi
echo "PREPARE_OK"
