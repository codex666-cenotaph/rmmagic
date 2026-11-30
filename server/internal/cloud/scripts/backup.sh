# backup: snapshot a tenant into its restic repository on the policy's
# destination, then apply the policy's retention.
#
# Consistency: with the stack running, Nextcloud goes into maintenance
# mode and MariaDB is dumped (--single-transaction); the raw db-data is
# left out of the snapshot. A stopped stack is copied as-is (its files are
# consistent). Maintenance mode is switched off again whatever happens.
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
NC="docker compose exec -T -u www-data nextcloud php occ"
maint_on=0
# Leaves maintenance mode (once): right after the snapshot, or on exit.
maint_off() {
	[ "$maint_on" = 1 ] || return 0
	maint_on=0
	(cd "$P" && $NC maintenance:mode --off >/dev/null 2>&1) && echo "==> Nextcloud maintenance mode off" ||
		echo "WARNING: could not switch Nextcloud maintenance mode off"
}
on_exit maint_off
excludes=()
if stack_running "$P"; then
	if $NC maintenance:mode --on >/dev/null 2>&1; then
		echo "==> Nextcloud maintenance mode on"
		maint_on=1
	fi
	echo "==> Dumping the database"
	umask 077
	mkdir -p "$P/db-dump"
	on_exit "rm -rf -- '$P/db-dump'"
	docker compose exec -T db sh -c \
		'exec mariadb-dump -uroot -p"$(cat /run/secrets/db_root_password)" --single-transaction --routines --events --all-databases' \
		>"$P/db-dump/nextcloud.sql" 2>"$P/db-dump/err" || die "database dump failed: $(head -c 300 "$P/db-dump/err")"
	rm -f "$P/db-dump/err"
	umask 022
	excludes=(--exclude "$P/db-data")
	cm consistency dump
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

# The tenant is back online before retention runs.
maint_off
rm -rf -- "$P/db-dump"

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
