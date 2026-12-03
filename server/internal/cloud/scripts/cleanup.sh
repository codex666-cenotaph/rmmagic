# cleanup: tear down what no live tenant or migration owns any more:
#  - tenant stacks under the data root without a tenant record (left by a
#    force-delete or an unreachable server)
#  - partial migration copies (folders with a .rmmagic-migration marker)
#    of migrations that have ended
#  - one-off migration transfer keys and their forced-command wrappers of
#    migrations that have ended
# KEEP: folder names still in use (tenants on this server and targets of
# migrations in flight); ACTIVE_MIGRATIONS: IDs of migrations in flight.
ROOT=$(param DATA_ROOT)
KEEP=" $(param KEEP) "
ACTIVE=" $(param ACTIVE_MIGRATIONS) "
case "$ROOT" in /*/*) ;; *) die "refusing unsafe data root: $ROOT" ;; esac
if [ -d "$ROOT" ]; then
	for dir in "$ROOT"/*/; do
		[ -d "$dir" ] || continue
		name=$(basename "$dir")
		case "$KEEP" in *" $name "*) continue ;; esac
		marker=$(cat "$dir/.rmmagic-migration" 2>/dev/null || true)
		if [ -n "$marker" ]; then
			case "$ACTIVE" in *" $marker "*) continue ;; esac  # copy in progress
			echo "Removing partial copy $name (migration $marker has ended)"
		else
			[ -f "$dir/docker-compose.yml" ] || continue  # only touch our stacks
			echo "Removing orphaned stack $name"
		fi
		if [ -f "$dir/docker-compose.yml" ]; then
			(cd "$dir" && docker compose down -v --remove-orphans 2>&1) || true
		fi
		rm -rf -- "$dir"
		cm removed "$name"
	done
fi

# Transfer keys of migrations that have ended.
ids=""
if [ -f /root/.ssh/authorized_keys ]; then
	ids=$(grep -o 'rmmagic-migrate-[0-9a-f-]*' /root/.ssh/authorized_keys | sed 's/^rmmagic-migrate-//' || true)
fi
for w in /usr/local/lib/rmmagic/migrate-*.sh; do
	[ -e "$w" ] || continue
	w=$(basename "$w" .sh)
	ids="$ids ${w#migrate-}"
done
for id in $(printf '%s\n' $ids | sort -u); do
	case "$id" in *[!0-9a-f-]* | "") continue ;; esac
	case "$ACTIVE" in *" $id "*) continue ;; esac
	revoke_migration_key "$id" >/dev/null
	echo "Revoked the transfer key of migration $id"
	cm revoked "$id"
done
echo "CLEANUP_OK"
