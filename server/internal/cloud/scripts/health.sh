# health: per-tenant HTTP + container checks, run on the server itself so
# the control plane never needs network reach into the tenant ports.
# CHECKS: one "id key port path" line per HTTP check (from the template's
#         ports with a health path).
# STACKS: one "id data_path" line per tenant, for container state.
DR=$(param DATA_ROOT)
check() { # url -> "code seconds"
	curl -s -o /dev/null -w '%{http_code} %{time_total}' --max-time 5 "$1" 2>/dev/null || echo "000 0"
}
# Ports published on the server's private address (BIND_ADDR) aren't on
# 127.0.0.1; ports on every address answer on both.
BIND=$(bind_addr)
case "$BIND" in "" | 0.0.0.0) BIND=127.0.0.1 ;; esac
while read -r id key port path; do
	[ -n "${id:-}" ] || continue
	r=$(check "http://$BIND:$port$path")
	if [ "${r%% *}" = 000 ] && [ "$BIND" != 127.0.0.1 ]; then
		r=$(check "http://127.0.0.1:$port$path")
	fi
	cm "$id.http.$key" "$r"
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
# Cluster proxy with a floating IP: who holds it (see proxy_sync).
VD=${CM_PROXY_DIR:-/opt/rmmagic-proxy}/vrrp
if [ -f "$VD/keepalived.conf" ]; then
	if [ "$(docker inspect -f '{{.State.Running}}' rmm-vrrp 2>/dev/null)" = true ]; then
		cm vrrp_state "$(cat "$VD/state" 2>/dev/null || echo BACKUP)"
	else
		cm vrrp_state STOPPED
	fi
	# Whether the VIP is really on an interface here: keepalived's own
	# state can say MASTER while the address is gone (e.g. after the
	# network was reconfigured underneath it).
	vip=$(awk '/virtual_ipaddress/ {f=1; next} f && NF {split($1, a, "/"); print a[1]; exit}' "$VD/keepalived.conf" 2>/dev/null)
	if [ -n "$vip" ]; then
		cm vip_held "$(vip_held "$vip")"
	fi
fi
if [ -n "$DR" ]; then
	df -Pk "$(existing_ancestor "$DR")" 2>/dev/null | awk 'NR==2{print "CM:disk_total_kb=" $2; print "CM:disk_used_kb=" $3}'
fi
echo "HEALTH_OK"
