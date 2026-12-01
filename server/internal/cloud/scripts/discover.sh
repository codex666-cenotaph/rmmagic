# discover: list the tenant stacks under the data root, so they can be
# imported (e.g. after the host was decommissioned and added back).
#
# Per stack with a manifest:
#   CM:stack=<folder>|<running 0/1>|<base64 manifest>
#   CM:stack_secret=<folder>|<b64 db password>|<b64 admin password>|<b64 JWT secret>
# The secrets are sealed by the server when it applies the result, and
# these lines are removed from the stored output in the same transaction.
# Stacks without a manifest: CM:stack_legacy=<folder>
ROOT=$(param DATA_ROOT)
case "$ROOT" in /*/*) ;; *) die "refusing unsafe data root: $ROOT" ;; esac
b64() { printf '%s' "$1" | base64 | tr -d '\n'; }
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
		cm stack "$name|$running|$(base64 <"$dir/$MANIFEST_FILE" | tr -d '\n')"
		db=$(cat "$dir/secrets/db_password" 2>/dev/null || true)
		ad=$(cat "$dir/secrets/nc_admin_password" 2>/dev/null || true)
		jw=$(sed -n 's/^OO_JWT_SECRET=//p' "$dir/.env" 2>/dev/null | head -n 1)
		cm stack_secret "$name|$(b64 "$db")|$(b64 "$ad")|$(b64 "$jw")"
		n=$((n + 1))
	done
fi
echo "Found $n stack(s) with a manifest under $ROOT."
echo "DISCOVER_OK"
