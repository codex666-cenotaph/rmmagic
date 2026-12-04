# snapshot_ls: list one folder of a tenant snapshot (its direct children)
# for the snapshot browser. REL is relative to the tenant folder ("" is the
# tenant folder itself). With FALLBACK_ROOT=1 an empty or missing REL
# lists the tenant folder instead (the template's browser root may not
# exist in an old snapshot). Each entry is restic's JSON node, unparsed:
# the server reads it.
SNAP=$(param SNAPSHOT)
REL=$(param REL)
case "$SNAP" in "" | *[!0-9a-f]*) die "bad snapshot id" ;; esac
[ -z "$REL" ] || valid_rel "$REL" || die "bad path"

restic_setup || die "could not set up restic"
restic_reachable || die "backup destination unreachable"
snapshot_src "$SNAP"
cm src "$SRC"

MAX=1500
list() { # REL -> entries on stdout, at most MAX+1
	local dir="$SRC${1:+/$1}" pre
	# restic writes paths as JSON strings, with <, >, & and " escaped.
	pre=$(printf '%s' "$dir" | sed 's/\\/\\\\/g; s/"/\\"/g; s/&/\\u0026/g; s/</\\u003c/g; s/>/\\u003e/g')
	# Direct children only (older restic versions list recursively).
	rs ls --json "$SNAP" "$dir" 2>"$RESTIC_TMP/ls.err" |
		PRE="\"path\":\"$pre/" awk 'BEGIN { pre = ENVIRON["PRE"] }
			{ i = index($0, pre); if (!i) next
			  rest = substr($0, i + length(pre)); j = index(rest, "\"")
			  if (j > 1 && index(substr(rest, 1, j - 1), "/") == 0) print }' |
		head -n $((MAX + 1))
}
entries=$(list "$REL")
if [ -z "$entries" ] && [ -n "$REL" ] && [ "$(param FALLBACK_ROOT)" = 1 ]; then
	REL=""
	entries=$(list "")
fi
[ -s "$RESTIC_TMP/ls.err" ] && tail -n 3 "$RESTIC_TMP/ls.err" | sed 's/^CM:/CM_:/'
cm listed "$REL"
n=0
while IFS= read -r line; do
	[ -n "$line" ] || continue
	n=$((n + 1))
	if [ "$n" -gt "$MAX" ]; then cm truncated 1; break; fi
	cm node "$line"
done <<<"$entries"
echo "Listed $((n > MAX ? MAX : n)) entries."
