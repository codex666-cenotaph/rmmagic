# migrate_prepare (target server): get ready to receive a tenant.
#  - the target folder must be new (or a leftover of this same migration)
#  - rsync + sshd present, root key login possible
#  - a one-off SSH key is authorized for root with a forced command that
#    only allows "rsync --server" receiving into the target folder
#  - the stack's images are pulled now so the cutover doesn't wait for them
#  - optionally: the tenant's backup destination is checked from here
# Reports the host key and sshd port the source needs.
NAME=$(param NAME)
P=$(param DATA_PATH)
ID=$(param MIGRATION_ID)
KEY=$(param AUTH_KEY)
safe_tenant_path "$P" "$NAME"
case "$ID" in *[!0-9a-f-]*|"") die "bad migration id" ;; esac
case "$KEY" in "ssh-ed25519 "*) ;; *) die "bad transfer key" ;; esac
case "$KEY" in *[!A-Za-z0-9+/=\ -]*) die "bad transfer key" ;; esac

MARK="$P/.rmmagic-migration"
if [ -f "$P/docker-compose.yml" ] && [ "$(cat "$MARK" 2>/dev/null)" != "$ID" ]; then
	die "$P already holds a tenant stack on this server; remove it (Clean up) or pick another server"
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
[ -x "$SSHD" ] || die "openssh-server could not be installed"
[ -f /etc/ssh/ssh_host_ed25519_key ] || ssh-keygen -A >/dev/null 2>&1
systemctl enable --now ssh >/dev/null 2>&1 || systemctl enable --now sshd >/dev/null 2>&1 || true
# sshd -T needs its privilege separation dir, which socket-activated
# setups (Ubuntu 22.10+) only create while a connection is being served.
mkdir -p /run/sshd && chmod 755 /run/sshd
CFG=$("$SSHD" -T -C user=root,host=localhost,addr=127.0.0.1 2>/dev/null || "$SSHD" -T 2>/dev/null || true)
[ -n "$CFG" ] || echo "WARNING: could not read the effective sshd configuration (sshd -T failed); relying on the login test below"
PRL=$(printf '%s\n' "$CFG" | awk '$1=="permitrootlogin"{print $2; exit}')
case "$PRL" in
	no) die "sshd on this server does not allow root logins (PermitRootLogin no); the transfer needs a forced-command root key" ;;
esac
PORT=$(printf '%s\n' "$CFG" | awk '$1=="port"{print $2; exit}')
# Other sshd settings that would refuse the transfer key for root.
cfgval() { printf '%s\n' "$CFG" | awk -v k="$1" '$1==k{$1=""; sub(/^ /,""); print; exit}'; }
[ "$(cfgval pubkeyauthentication)" = no ] && die "sshd on this server has PubkeyAuthentication no; the transfer needs a key login"
AU=$(cfgval allowusers)
if [ -n "$AU" ] && ! printf ' %s ' "$AU" | grep -Eq ' root(@[^ ]*)? '; then
	die "sshd on this server only allows users '$AU' (AllowUsers); add root for the transfer"
fi
DU=$(cfgval denyusers)
if [ -n "$DU" ] && printf ' %s ' "$DU" | grep -Eq ' root(@[^ ]*)? '; then
	die "sshd on this server denies root (DenyUsers $DU)"
fi
AG=$(cfgval allowgroups)
if [ -n "$AG" ]; then
	ok=0
	for g in $(id -Gn root 2>/dev/null); do printf ' %s ' "$AG" | grep -q " $g " && ok=1; done
	[ "$ok" = 1 ] || die "sshd on this server only allows groups '$AG' (AllowGroups); root is in none of them"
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
cm ssh_port "${PORT:-22}"
HK=$(awk '{print $1" "$2}' /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null)
[ -n "$HK" ] || die "no ed25519 host key in /etc/ssh"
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
printf 'restrict,command="%s" %s rmmagic-migrate-%s\n' "$W" "$KEY" "$ID" >>/root/.ssh/authorized_keys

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
else
	case "$out" in
		*"Permission denied"*)
			sleep 1
			why=$(sshd_log_since "$t0" | tr '\n' ' ')
			die "sshd on this server refuses the transfer key for root: ${why:-$out}"
			;;
		*) echo "WARNING: local login test inconclusive ($(printf '%s' "$out" | tail -n 1)); continuing" ;;
	esac
fi

echo "==> Checking Docker and pre-pulling images"
ensure_docker
for img in "$(param NC_IMAGE)" "$(param OO_IMAGE)" "$(param DB_IMAGE)"; do
	[ -n "$img" ] || continue
	docker pull --quiet "$img" >/dev/null 2>&1 && echo "pulled $img" || echo "WARNING: could not pre-pull $img"
done

df -Pk "$(existing_ancestor "$P")" 2>/dev/null | awk 'NR==2{print "CM:free_kb=" $4}'

if [ -n "$(param BACKUP_KIND)" ]; then
	echo "==> Checking the backup destination from this server"
	if restic_setup && restic_reachable; then
		cm backup_ok 1
	else
		cm backup_ok 0
	fi
fi
echo "PREPARE_OK"
