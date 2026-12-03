# discover: list the tenant stacks under the data root, so they can be
# imported (e.g. after the host was decommissioned and added back).
#
# Per stack with a manifest:
#   CM:stack=<folder>|<running 0/1>|<base64 manifest>|<base64 template definition, or empty>
#   CM:stack_secret=<folder>|<KEY>|<base64 value>   one per secrets/<key> file
# The secrets are sealed by the server when it applies the result, and
# these lines are removed from the stored output in the same transaction.
# Stacks without a manifest: CM:stack_legacy=<folder>
ROOT=$(param DATA_ROOT)
case "$ROOT" in /*/*) ;; *) die "refusing unsafe data root: $ROOT" ;; esac
b64() { base64 | tr -d '\n'; }
n=0
if [ -d "$ROOT" ]; then
	for dir in "$ROOT"/*/; do
		[ -d "$dir" ] || continue
		dir=${dir%/}
		name=$(basename "$dir")
		[ -f "$dir/docker-compose.yml" ] || continue
		if [ ! -f "$dir/$MANIFEST_FILE" ]; then
			cm stack_legacy "$name"
			continue
		fi
		running=0
		stack_running "$dir" && running=1
		tpl=""
		[ -f "$dir/$TEMPLATE_FILE" ] && tpl=$(b64 <"$dir/$TEMPLATE_FILE")
		cm stack "$name|$running|$(b64 <"$dir/$MANIFEST_FILE")|$tpl"
		for f in "$dir"/secrets/*; do
			[ -f "$f" ] || continue
			k=$(basename "$f" | tr 'a-z' 'A-Z')
			case "$k" in *[!A-Z0-9_]*) continue ;; esac
			cm stack_secret "$name|$k|$(b64 <"$f")"
		done
		# Stacks from before templates kept the Euro-Office JWT secret in .env.
		jw=$(sed -n "s/^OO_JWT_SECRET=//p" "$dir/.env" 2>/dev/null | head -n 1)
		[ -n "$jw" ] && cm stack_secret "$name|OO_JWT_SECRET|$(printf '%s' "$jw" | b64)"
		n=$((n + 1))
	done
fi
echo "Found $n stack(s) with a manifest under $ROOT."
echo "DISCOVER_OK"
