# cleanup: tear down tenant stacks under the data root that no live tenant
# owns any more (orphans left by a force-delete or an unreachable server).
ROOT=$(param DATA_ROOT)
KEEP=" $(param KEEP) "
case "$ROOT" in /*/*) ;; *) die "refusing unsafe data root: $ROOT" ;; esac
if [ -d "$ROOT" ]; then
	for dir in "$ROOT"/*/; do
		[ -d "$dir" ] || continue
		name=$(basename "$dir")
		case "$KEEP" in *" $name "*) continue ;; esac
		[ -f "$dir/docker-compose.yml" ] || continue  # only touch our stacks
		echo "Removing orphaned stack $name"
		(cd "$dir" && docker compose down -v --remove-orphans 2>&1) || true
		rm -rf -- "$dir"
		cm removed "$name"
	done
fi
echo "CLEANUP_OK"
