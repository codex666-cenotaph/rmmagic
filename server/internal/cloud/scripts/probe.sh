# probe: hardware/OS facts and Docker availability (replaces the SSH
# "test connection" + server info discovery).
DR=$(param DATA_ROOT)
[ -n "$DR" ] || DR=/
P=$(existing_ancestor "$DR")

cm cpu_cores "$(nproc 2>/dev/null || echo)"
cm ram_kb "$(awk '/^MemTotal:/{print $2}' /proc/meminfo)"
df -Pk "$P" 2>/dev/null | awk 'NR==2{print "CM:disk_total_kb=" $2; print "CM:disk_used_kb=" $3}'
cm os "$( (. /etc/os-release 2>/dev/null && echo "${PRETTY_NAME:-}") || uname -s)"
cm kernel "$(uname -r)"
if command -v docker >/dev/null 2>&1; then
	# Server version needs a running daemon; "unavailable" = CLI without daemon.
	dv=$(docker version --format '{{.Server.Version}}' 2>/dev/null | head -n1) || dv=""
	cm docker_version "${dv:-unavailable}"
	cm docker_containers "$(docker ps -q 2>/dev/null | wc -l)"
	if docker compose version >/dev/null 2>&1; then cm compose 1; else cm compose 0; fi
else
	cm docker_version ""
fi
echo "PROBE_OK"
