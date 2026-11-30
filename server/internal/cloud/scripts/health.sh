# health: per-tenant HTTP + container checks, run on the server itself so
# the control plane never needs network reach into the tenant ports.
# TENANTS is a space-separated list of id:nextcloud_port:onlyoffice_port:data_path.
DR=$(param DATA_ROOT)
check() { # url -> "code seconds"
	curl -s -o /dev/null -w '%{http_code} %{time_total}' --max-time 5 "$1" 2>/dev/null || echo "000 0"
}
for entry in $(param TENANTS); do
	IFS=: read -r id ncp oop path <<<"$entry"
	cm "$id.nc" "$(check "http://127.0.0.1:$ncp/status.php")"
	cm "$id.oo" "$(check "http://127.0.0.1:$oop/healthcheck")"
	if [ -d "$path" ]; then
		(cd "$path" && docker compose ps -a --format '{{.Service}}={{.State}}' 2>/dev/null) |
			while IFS= read -r line; do cm "$id.ct" "$line"; done
	fi
done
if command -v docker >/dev/null 2>&1; then
	cm docker_containers "$(docker ps -q 2>/dev/null | wc -l)"
fi
if [ -n "$DR" ]; then
	df -Pk "$(existing_ancestor "$DR")" 2>/dev/null | awk 'NR==2{print "CM:disk_total_kb=" $2; print "CM:disk_used_kb=" $3}'
fi
echo "HEALTH_OK"
