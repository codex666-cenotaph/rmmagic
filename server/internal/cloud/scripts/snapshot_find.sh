# snapshot_find: search a tenant snapshot by file or folder name
# (case-insensitive, part of the name). Each match is restic's JSON node,
# unparsed: the server reads it.
SNAP=$(param SNAPSHOT)
Q=$(param QUERY)
case "$SNAP" in "" | *[!0-9a-f]*) die "bad snapshot id" ;; esac
case "$Q" in "" | *[\*\?\[\]\\/]*) die "bad search term" ;; esac
[[ "$Q" =~ [[:cntrl:]] ]] && die "bad search term"

restic_setup || die "could not set up restic"
restic_reachable || die "backup destination unreachable"
snapshot_src "$SNAP"
cm src "$SRC"

MAX=200
echo "==> Searching snapshot ${SNAP:0:8} for \"$Q\""
# --json prints one array per snapshot with all matches on one line, each
# a node that starts with its path (and has no name): split it into one
# node per line. The last keeps the array's tail; the server ignores it.
rs find --json --ignore-case --snapshot "$SNAP" "*$Q*" 2>"$RESTIC_TMP/find.err" |
	sed 's/},{"path"/}\n{"path"/g' | grep -o '{"path".*' | head -n $((MAX + 1)) >"$RESTIC_TMP/find.out"
[ -s "$RESTIC_TMP/find.err" ] && tail -n 3 "$RESTIC_TMP/find.err" | sed 's/^CM:/CM_:/'
n=0
while IFS= read -r line; do
	n=$((n + 1))
	if [ "$n" -gt "$MAX" ]; then cm truncated 1; break; fi
	cm match "$line"
done <"$RESTIC_TMP/find.out"
echo "Found $((n > MAX ? MAX : n)) matches."
