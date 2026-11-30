# migrate_sync / migrate_final (source server): copy the tenant folder to
# the target server over SSH with rsync, using the migration's one-off key
# (the target only lets it run "rsync --server" into the target folder).
#
# MODE=live   copy while the tenant keeps running (repeatable; each pass
#             only moves what changed since the last one)
# MODE=final  freeze: stop the stack, copy the last delta. A copy (KIND=copy)
#             restarts the source right after; a move leaves it stopped for
#             the target to take over. If the delta fails, a stack we
#             stopped is started again.
NAME=$(param NAME)
P=$(param DATA_PATH)
MODE=$(param MODE)
KIND=$(param KIND)
TP=$(param TARGET_PATH)
TPORT=$(param TARGET_PORT)
safe_tenant_path "$P" "$NAME"
case "$TP" in /*/*) ;; *) die "bad target path" ;; esac
case "$TP" in *[!A-Za-z0-9._/-]* | *..*) die "bad target path" ;; esac
HOSTS=$(param TARGET_HOSTS)
[ -n "$HOSTS" ] || die "bad target host"
for h in $HOSTS; do
	case "$h" in -* | *[!A-Za-z0-9.:-]*) die "bad target host" ;; esac
done
case "$TPORT" in "" | *[!0-9]*) die "bad target port" ;; esac
case "$MODE" in live | final) ;; *) die "unknown mode $MODE" ;; esac
[ -d "$P" ] || die "no tenant folder at $P"

ensure_pkg rsync rsync
command -v ssh >/dev/null 2>&1 || ensure_pkg ssh openssh-client

d=$(mktemp -d /tmp/rmmagic-migrate.XXXXXX)
chmod 700 "$d"
on_exit "rm -rf -- '$d'"
printf '%s\n' "$(param SECRET_SSH_KEY)" >"$d/key"
chmod 600 "$d/key"
printf 'rmmagic-target %s\n' "$(param HOST_KEY)" >"$d/known_hosts"

SSH="ssh -i $d/key -p $TPORT -o HostKeyAlias=rmmagic-target -o UserKnownHostsFile=$d/known_hosts -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=15"

# Why ssh to a host failed, in words an operator can act on.
ssh_hint() {
	case "$1" in
		*"Could not resolve hostname"* | *"Name or service not known"*) echo "the name does not resolve from this server" ;;
		*"Connection refused"*) echo "nothing listens on port $TPORT there" ;;
		*"timed out"* | *"No route to host"* | *"Network is unreachable"*) echo "port $TPORT is not reachable from this server (firewall/routing?)" ;;
		*"Host key verification failed"* | *"IDENTIFICATION HAS CHANGED"*) echo "a different machine answers at that address (host key mismatch)" ;;
		*"Permission denied"*) echo "sshd refused the transfer key for root (PermitRootLogin, AllowUsers/AllowGroups, a Match block, or AuthorizedKeysFile)" ;;
		*) printf '%s' "$1" | grep -v '^Warning' | tail -n 1 ;;
	esac
}

# Pick the first address that connects and accepts the key. The target's
# forced command refuses this probe command ("rmmagic: ..."), which still
# proves the login worked; ssh itself fails with 255.
TH=""
why=""
for h in $HOSTS; do
	out=$($SSH "root@$h" rmmagic-probe 2>&1 </dev/null)
	if [ $? != 255 ]; then
		TH=$h
		break
	fi
	echo "ssh to $h:$TPORT failed: $(printf '%s' "$out" | tail -n 2 | tr '\n' ' ')"
	why="$why; $h: $(ssh_hint "$out")"
done
[ -n "$TH" ] || die "cannot reach the target over SSH from this server — ${why#; }. Set the move's transfer address to one this server can reach."
cm transfer_host "$TH"

sync_once() { # extra rsync args...
	local start rc
	start=$(date +%s)
	rsync -aHAX --numeric-ids --delete --partial --stats \
		--exclude=/.rmmagic-migration \
		-e "$SSH -o ServerAliveInterval=30 -o ServerAliveCountMax=6" \
		"$@" "$P/" "root@$TH:$TP/" >"$d/out" 2>&1
	rc=$?
	grep -E '^(Number of|Total|sent|total size|rsync|ERROR|ssh|Host key|Permission)' "$d/out" | head -n 40
	cm pass_seconds "$(($(date +%s) - start))"
	cm bytes "$(awk -F': ' '/^Total bytes sent/{gsub(/[^0-9]/,"",$2); print $2}' "$d/out")"
	return $rc
}

if [ "$MODE" = live ]; then
	echo "==> Live copy of $P to $TH:$TP (tenant stays online)"
	sync_once
	rc=$?
	# 24: files vanished while copying (expected on a live stack);
	# 23: partial transfer (files changed under us). The final pass,
	# with the stack stopped, must be clean.
	case $rc in
		0 | 23 | 24) ;;
		*) die "rsync to $TH failed (exit $rc): $(grep -E '^(rsync|rmmagic|ssh)' "$d/out" | tail -n 2 | tr '\n' ' ')" ;;
	esac
	echo "SYNC_OK"
	exit 0
fi

# --- final: freeze, delta, (copy) unfreeze ---
cd "$P"
stopped=0
if [ "$(param WAS_RUNNING)" = 1 ] && stack_running "$P"; then
	echo "==> Freezing: stopping the stack"
	# Nextcloud first so no request writes after the database stops.
	docker compose stop -t 60 nextcloud 2>&1 || true
	docker compose stop -t 60 2>&1 || die "could not stop the stack"
	stopped=1
	on_exit '[ "$stopped" = 1 ] && [ "${unfreeze_done:-0}" != 1 ] && { echo "==> Restarting the source stack"; docker compose start 2>&1; }'
fi
cm frozen_at "$(date +%s)"
echo "==> Copying the final delta"
sync_once
rc=$?
[ $rc = 0 ] || die "final rsync to $TH failed (exit $rc): $(grep -E '^(rsync|rmmagic|ssh)' "$d/out" | tail -n 2 | tr '\n' ' ') — the source stack is started again"

if [ "$KIND" = copy ] && [ "$stopped" = 1 ]; then
	echo "==> Unfreezing: starting the source stack again"
	docker compose start 2>&1 || echo "WARNING: could not restart the source stack"
	cm unfrozen_at "$(date +%s)"
fi
unfreeze_done=1
echo "FINAL_SYNC_OK"
