# health: per-tenant HTTP + container checks, run on the server itself so
# the control plane never needs network reach into the tenant ports.
# CHECKS: one "id key port path" line per HTTP check (from the template's
#         ports with a health path).
# STACKS: one "id data_path" line per tenant, for container state.
DR=$(param DATA_ROOT)
check() { # url -> "code seconds"
	curl -s -o /dev/null -w '%{http_code} %{time_total}' --max-time 5 "$1" 2>/dev/null || echo "000 0"
}
while read -r id key port path; do
	[ -n "${id:-}" ] || continue
	cm "$id.http.$key" "$(check "http://127.0.0.1:$port$path")"
done <<<"$(param CHECKS)"
while read -r id path; do
	[ -n "${id:-}" ] || continue
	if [ -d "$path" ]; then
		(cd "$path" && docker compose ps -a --format '{{.Service}}={{.State}}' 2>/dev/null) |
			while IFS= read -r line; do cm "$id.ct" "$line"; done
	fi
done <<<"$(param STACKS)"
if command -v docker >/dev/null 2>&1; then
	cm docker_containers "$(docker ps -q 2>/dev/null | wc -l)"
fi
if [ -n "$DR" ]; then
	df -Pk "$(existing_ancestor "$DR")" 2>/dev/null | awk 'NR==2{print "CM:disk_total_kb=" $2; print "CM:disk_used_kb=" $3}'
fi
echo "HEALTH_OK"
