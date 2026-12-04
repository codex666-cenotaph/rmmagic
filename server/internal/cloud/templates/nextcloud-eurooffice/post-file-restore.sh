# Runs after single files or folders were restored from a snapshot.
# Nextcloud only shows files it has indexed, so rescan what came back:
# the restored item itself and, shallowly, the folder it landed in.
if [ "${STACK_RUNNING:-0}" != 1 ]; then
	echo "The stack is stopped: after starting it, run 'occ files:scan --all' to show the restored files."
	exit 0
fi
NC="docker compose exec -T -u www-data nextcloud php occ"
declare -A seen=()
rc=0
scan() { # occ arguments...
	local key="$*"
	[ -n "${seen[$key]:-}" ] && return 0
	seen[$key]=1
	echo "==> occ $*"
	$NC "$@" || rc=1
}
while IFS= read -r p; do
	[ -n "$p" ] || continue
	case "$p" in
		nextcloud-data/data/__groupfolders/*)
			id=${p#nextcloud-data/data/__groupfolders/}
			id=${id%%/*}
			case "$id" in *[!0-9]* | "") echo "Not a group folder: $p"; continue ;; esac
			scan groupfolders:scan "$id"
			;;
		nextcloud-data/data/*/files | nextcloud-data/data/*/files/*)
			rel=${p#nextcloud-data/data/}
			parent=${rel%/*}
			# The folder it landed in learns about the new entry, then the
			# entry itself is indexed (recursively for a folder).
			case "$parent" in */files | */files/*)
				# A new "Restored <date>" folder is announced to its parent too.
				case "${parent##*/}" in "Restored "*) scan files:scan --shallow --path="${parent%/*}" ;; esac
				scan files:scan --shallow --path="$parent" ;;
			esac
			scan files:scan --path="$rel"
			;;
		*) echo "Outside the users' files, nothing to index: $p" ;;
	esac
done <<<"${RESTORED_PATHS:-}"
exit $rc
