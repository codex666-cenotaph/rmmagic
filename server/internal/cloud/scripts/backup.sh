# backup: snapshot a tenant into its restic repository on the policy's
# destination, then apply the policy's retention.
#
# Consistency: with the stack running, the template's pre-backup hook
# makes it consistent (the built-in Nextcloud template: maintenance mode +
# a --single-transaction MariaDB dump) and BACKUP_EXCLUDES (its raw
# db-data) are left out of the snapshot; post-backup undoes the hook
# whatever happens. A stopped stack is copied as-is.
# Snapshots are tagged with the tenant ID as restic "host", so a tenant's
# history continues across servers after a move.
NAME=$(param NAME)
P=$(param DATA_PATH)
HOST_TAG=$(param HOST_TAG)
safe_tenant_path "$P" "$NAME"
[ -f "$P/docker-compose.yml" ] || die "no stack at $P"
case "$HOST_TAG" in "" | *[!0-9a-f-]*) die "bad host tag" ;; esac

restic_setup || die "could not set up restic"
restic_reachable || die "backup destination unreachable"

cd "$P"
# A running stack is made consistent by the template's pre-backup hook
# (e.g. maintenance mode + database dump); the folders it covers are left
# out of the snapshot. post-backup runs once afterwards, whatever happens.
hooked=0
post_done=0
post_backup() {
	[ "$hooked" = 1 ] && [ "$post_done" = 0 ] || return 0
	post_done=1
	run_hook "$P" post-backup "$(param POST_BACKUP_B64)" || echo "WARNING: the post-backup hook failed"
}
on_exit post_backup
excludes=()
if stack_running "$P"; then
	if [ -n "$(param PRE_BACKUP_B64)" ]; then
		hooked=1
		run_hook "$P" pre-backup "$(param PRE_BACKUP_B64)" || die "the template's pre-backup hook failed"
		for d in $(param BACKUP_EXCLUDES); do
			case "$d" in /* | *..*) die "refusing unsafe backup exclude: $d" ;; esac
			excludes+=(--exclude "$P/$d")
		done
		cm consistency dump
	else
		echo "==> The template has no pre-backup hook: copying the running stack's files as they are"
		cm consistency live
	fi
else
	echo "==> Stack is stopped: copying files as they are"
	cm consistency stopped
fi

echo "==> Backing up $P"
start=$(date +%s)
rs backup --json --host "$HOST_TAG" --tag rmmagic --tag "tenant:$NAME" "${excludes[@]}" \
	--exclude "$P/logs" "$P" >"$RESTIC_TMP/backup.json" 2>"$RESTIC_TMP/backup.err"
rc=$?
summary=$(grep '"message_type":"summary"' "$RESTIC_TMP/backup.json" | tail -n 1)
tail -n 5 "$RESTIC_TMP/backup.err"
rm -f "$RESTIC_TMP/backup.json" "$RESTIC_TMP/backup.err"
# 3: some files could not be read (snapshot still made).
case $rc in 0 | 3) ;; *) die "restic backup failed (exit $rc)" ;; esac
num() { printf '%s' "$summary" | sed -n "s/.*\"$1\":\\([0-9]*\\).*/\\1/p"; }
snap=$(printf '%s' "$summary" | sed -n 's/.*"snapshot_id":"\([0-9a-f]*\)".*/\1/p')
cm snapshot "$snap"
cm added_bytes "$(num data_added)"
cm total_bytes "$(num total_bytes_processed)"
cm seconds "$(($(date +%s) - start))"
echo "Snapshot ${snap:0:8} saved."

# The tenant is back to normal before retention runs.
post_backup

echo "==> Applying retention"
keep=()
for k in LAST DAILY WEEKLY MONTHLY; do
	v=$(param "KEEP_$k")
	[ -n "$v" ] && [ "$v" != 0 ] && keep+=("--keep-$(echo "$k" | tr 'A-Z' 'a-z')" "$v")
done
if [ ${#keep[@]} -gt 0 ]; then
	rs forget --host "$HOST_TAG" --group-by host,tags "${keep[@]}" --prune 2>&1 | tail -n 5 ||
		echo "WARNING: retention failed"
fi
# Report what is left, so the server can mark pruned snapshots.
rs snapshots --host "$HOST_TAG" --json 2>/dev/null | tr '{' '\n' |
	sed -n 's/.*"time":"\([^"]*\)".*"id":"\([0-9a-f]*\)".*/\2|\1/p' |
	while IFS= read -r line; do cm snap "$line"; done
echo "BACKUP_OK"
