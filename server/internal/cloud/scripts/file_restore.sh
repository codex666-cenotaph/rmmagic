# file_restore: put single files or folders from a snapshot back into a
# live tenant folder; the stack keeps running.
#   PATHS  one path per line, relative to the tenant folder
#   MODE   beside: into "Restored <STAMP>" in the folder each item was in,
#                  so nothing is overwritten
#          overwrite: over the original; files added since stay
# Afterwards the template's post-file-restore hook (e.g. Nextcloud's
# files:scan) runs with RESTORED_PATHS (where the items ended up).
NAME=$(param NAME)
P=$(param DATA_PATH)
SNAP=$(param SNAPSHOT)
MODE=$(param MODE)
STAMP=$(param STAMP)
safe_tenant_path "$P" "$NAME"
[ -d "$P" ] || die "the tenant folder $P does not exist"
case "$SNAP" in "" | *[!0-9a-f]*) die "bad snapshot id" ;; esac
case "$MODE" in beside | overwrite) ;; *) die "bad mode" ;; esac
case "$STAMP" in "" | *[!0-9.\ -]*) die "bad stamp" ;; esac
mapfile -t RELS < <(param PATHS | sed '/^$/d')
[ "${#RELS[@]}" -gt 0 ] || die "nothing to restore"
[ "${#RELS[@]}" -le 100 ] || die "at most 100 paths at a time"
for r in "${RELS[@]}"; do
	valid_rel "$r" || die "refusing unsafe path: $r"
	managed_rel "$r" && die "$r is managed by the deploy and can't be restored on its own"
done

restic_setup || die "could not set up restic"
restic_reachable || die "backup destination unreachable"
snapshot_src "$SNAP"

# Staged next to the tenant folder (same filesystem: moves are cheap).
STAGE="$P.filerestore-$$"
rm -rf -- "$STAGE"
mkdir -p "$STAGE" && chmod 700 "$STAGE" || die "could not create $STAGE"
on_exit "rm -rf -- '$STAGE'"
includes=()
for r in "${RELS[@]}"; do includes+=(--include "$(glob_escape "$SRC/$r")"); done
echo "==> Restoring ${#RELS[@]} item(s) from snapshot ${SNAP:0:8} ($MODE)"
rs restore "$SNAP" --target "$STAGE" "${includes[@]}" 2>&1 | tail -n 5 | sed 's/^CM:/CM_:/'

# mkdir -p, with the owner and mode of the nearest existing folder above
# (so e.g. Nextcloud's www-data can use a new "Restored ..." folder).
make_dirs() {
	local d="$1" a x
	[ -d "$d" ] && return 0
	a=$(existing_ancestor "$d")
	mkdir -p -- "$d" || die "could not create $d"
	x="$d"
	while [ "$x" != "$a" ] && [ "$x" != / ]; do
		chown --reference="$a" -- "$x" 2>/dev/null || true
		chmod --reference="$a" -- "$x" 2>/dev/null || true
		x=$(dirname -- "$x")
	done
}

FINAL=()
missing=0
for r in "${RELS[@]}"; do
	src="$STAGE$SRC/$r"
	if [ ! -e "$src" ] && [ ! -L "$src" ]; then
		echo "WARNING: $r is not in the snapshot"
		missing=$((missing + 1))
		continue
	fi
	if [ "$MODE" = beside ]; then
		parent=$(dirname -- "$r")
		[ "$parent" = . ] && parent=""
		base=$(basename -- "$r")
		into="$P${parent:+/$parent}/Restored $STAMP"
		make_dirs "$into"
		dest="$into/$base"
		n=2
		while [ -e "$dest" ] || [ -L "$dest" ]; do dest="$into/$base ($n)"; n=$((n + 1)); done
		mv -- "$src" "$dest" || die "could not move $r into place"
	else
		dest="$P/$r"
		make_dirs "$(dirname -- "$dest")"
		if [ -d "$src" ] && [ ! -L "$src" ]; then
			if [ -e "$dest" ] && { [ ! -d "$dest" ] || [ -L "$dest" ]; }; then rm -f -- "$dest"; fi
			mkdir -p -- "$dest" || die "could not create $dest"
			cp -a -- "$src/." "$dest/" || die "could not copy $r into place"
			chown --reference="$src" -- "$dest" 2>/dev/null || true
			chmod --reference="$src" -- "$dest" 2>/dev/null || true
		else
			if [ -d "$dest" ] && [ ! -L "$dest" ]; then
				echo "WARNING: $r is a folder now, not a file: left alone"
				missing=$((missing + 1))
				continue
			fi
			rm -f -- "$dest"
			cp -a -- "$src" "$dest" || die "could not copy $r into place"
		fi
	fi
	rel=${dest#"$P"/}
	FINAL+=("$rel")
	cm restored_path "$rel"
	echo "Restored: $rel"
done
[ "${#FINAL[@]}" -gt 0 ] || die "none of the selected items are in the snapshot"
cm restored_count "${#FINAL[@]}"
[ "$missing" -gt 0 ] && cm missing "$missing"

running=0
stack_running "$P" && running=1
RESTORED_PATHS=$(printf '%s\n' "${FINAL[@]}")
export RESTORED_PATHS STACK_RUNNING=$running
hook=$(param POST_FILE_RESTORE_B64)
if [ -z "$hook" ]; then
	cm post_file_restore none
elif run_hook "$P" post-file-restore "$hook"; then
	cm post_file_restore ok
else
	echo "WARNING: the template's post-file-restore hook failed"
	cm post_file_restore failed
fi
echo "FILE_RESTORE_OK"
