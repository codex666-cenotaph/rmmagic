# firewall_sync: install (or remove) the cluster's host firewall on this
# server: an nftables table "inet rmmagic" that
#   - lets only the cluster's proxies, its VIP and the cluster's extra
#     allowed sources reach the tenant ports (published by Docker, so the
#     check is on the forward path by the port before Docker's DNAT, and on
#     the input path for docker-proxy), and
#   - on a proxy of a cluster with a floating IP, accepts VRRP only from
#     the other proxies.
# Nothing else is touched: SSH, the agent and the server's own firewall
# stay as they are. The table survives reboots through the
# rmmagic-firewall unit. The ruleset is checked (nft -c) before it
# replaces the running one, atomically.
#
# Inputs (RMM_PARAM_*):
#   ENABLED      1 install, 0 remove
#   PORTS        tenant ports (space-separated)
#   ALLOW        sources let to them: IPs, CIDRs or host names
#   VRRP         1 to filter VRRP to VRRP_PEERS
#   VRRP_PEERS   the other proxies (IPs or host names)
#   LINKS        ports linked tenants may also reach: "port=src,src ..."; a
#                source is an IP, a host name or tenant:<slug> (that
#                tenant's Docker networks on this server)
#   CONFIG_HASH  reported back once applied
DIR=${CM_FIREWALL_DIR:-/etc/rmmagic} # tests point these elsewhere
UNIT=${CM_FIREWALL_UNIT:-/etc/systemd/system/rmmagic-firewall.service}
RULES="$DIR/firewall.nft"

remove_firewall() {
	if command -v nft >/dev/null 2>&1 && nft list table inet rmmagic >/dev/null 2>&1; then
		nft delete table inet rmmagic || die "could not remove the rmmagic nftables table"
	fi
	if [ -f "$UNIT" ]; then
		systemctl disable rmmagic-firewall.service >/dev/null 2>&1 || true
		rm -f "$UNIT"
		systemctl daemon-reload >/dev/null 2>&1 || true
	fi
	rm -f "$RULES"
}

if [ "$(param ENABLED)" != 1 ]; then
	echo "==> Removing the host firewall"
	remove_firewall
	cm firewall_hash ""
	echo "FIREWALL_SYNC_OK"
	exit 0
fi

ensure_pkg nft nftables

# resolve WORDS...: IPs and CIDRs as they are, host names as their
# addresses; one per line.
resolve() {
	local w
	for w in "$@"; do
		if [[ "$w" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$ ]] || [[ "$w" =~ ^[0-9a-fA-F:]*:[0-9a-fA-F:.]*(/[0-9]{1,3})?$ ]]; then
			printf '%s\n' "$w"
		elif [[ "$w" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
			getent ahosts "$w" 2>/dev/null | awk '{print $1}' | sort -u | grep . ||
				echo "WARNING: $w does not resolve; it is not allowed" >&2
		else
			echo "WARNING: ignoring invalid source $w" >&2
		fi
	done
}

# set_elems FAMILY: the v4 or v6 entries of stdin as an nft element list.
set_elems() {
	local f="$1"
	if [ "$f" = 4 ]; then grep -v ':' || true; else grep ':' || true; fi |
		sort -u | paste -sd, - | sed 's/,/, /g'
}

# shellcheck disable=SC2046
src=$(resolve $(param ALLOW))
A4=$(printf '%s\n' "$src" | grep . | set_elems 4)
A6=$(printf '%s\n' "$src" | grep . | set_elems 6)
PORTS=$(param PORTS | tr -cs '0-9' ' ' | xargs -n1 2>/dev/null | sort -un | paste -sd, - | sed 's/,/, /g')
V4=""
if [ "$(param VRRP)" = 1 ]; then
	# shellcheck disable=SC2046
	V4=$(resolve $(param VRRP_PEERS) | grep . | set_elems 4)
fi

elems() { [ -n "$1" ] && printf '\t\telements = { %s }\n' "$1"; return 0; }

# tenant_subnets SLUG: the subnets of a tenant's compose networks.
tenant_subnets() {
	command -v docker >/dev/null 2>&1 || return 0
	local n
	for n in $(docker network ls -q --filter "label=com.docker.compose.project=$1" 2>/dev/null); do
		docker network inspect -f '{{range .IPAM.Config}}{{println .Subnet}}{{end}}' "$n" 2>/dev/null
	done | grep . || true
}

# link_rules HOOK: accept rules for the linked consumers of each port
# (HOOK forward or input), before the tenant-port drop.
LINK_RULES_FWD=""
LINK_RULES_IN=""
for entry in $(param LINKS); do
	port=${entry%%=*}
	[[ "$port" =~ ^[0-9]{1,5}$ ]] || { echo "WARNING: ignoring link $entry" >&2; continue; }
	srcs=""
	IFS=, read -r -a words <<<"${entry#*=}"
	for w in "${words[@]}"; do
		if [[ "$w" == tenant:* ]]; then
			slug=${w#tenant:}
			[[ "$slug" =~ ^[a-z0-9][a-z0-9-]{1,40}$ ]] || continue
			srcs+=$(tenant_subnets "$slug")$'\n'
		else
			srcs+=$(resolve "$w")$'\n'
		fi
	done
	L4=$(printf '%s' "$srcs" | grep . | set_elems 4)
	L6=$(printf '%s' "$srcs" | grep . | set_elems 6)
	if [ -n "$L4" ]; then
		LINK_RULES_FWD+=$'\t\t'"ct status dnat meta l4proto tcp ct original proto-dst $port ip saddr { $L4 } accept comment \"rmmagic: linked tenant\""$'\n'
		LINK_RULES_IN+=$'\t\t'"tcp dport $port ip saddr { $L4 } accept comment \"rmmagic: linked tenant\""$'\n'
	fi
	if [ -n "$L6" ]; then
		LINK_RULES_FWD+=$'\t\t'"ct status dnat meta l4proto tcp ct original proto-dst $port ip6 saddr { $L6 } accept comment \"rmmagic: linked tenant\""$'\n'
		LINK_RULES_IN+=$'\t\t'"tcp dport $port ip6 saddr { $L6 } accept comment \"rmmagic: linked tenant\""$'\n'
	fi
done

mkdir -p "$DIR"
chmod 700 "$DIR"
new="$RULES.new"
{
	echo "# Managed by RMMagic (cluster host firewall). Changes are overwritten."
	echo "add table inet rmmagic"
	echo "delete table inet rmmagic"
	echo "table inet rmmagic {"
	printf '\tset tenant_ports {\n\t\ttype inet_service\n'
	elems "$PORTS"
	printf '\t}\n'
	for s in allow4:ipv4_addr:"$A4" allow6:ipv6_addr:"$A6" vrrp4:ipv4_addr:"$V4"; do
		name=${s%%:*}
		rest=${s#*:}
		type=${rest%%:*}
		printf '\tset %s {\n\t\ttype %s\n\t\tflags interval\n\t\tauto-merge\n' "$name" "$type"
		elems "${rest#*:}"
		printf '\t}\n'
	done
	cat <<'EOF'
	chain forward {
		type filter hook forward priority filter - 5; policy accept;
		ct state established,related accept
		ct status dnat meta l4proto tcp ct original proto-dst @tenant_ports ip saddr @allow4 accept
		ct status dnat meta l4proto tcp ct original proto-dst @tenant_ports ip6 saddr @allow6 accept
EOF
	printf '%s' "$LINK_RULES_FWD"
	cat <<'EOF'
		ct status dnat meta l4proto tcp ct original proto-dst @tenant_ports counter drop comment "rmmagic: tenant port, not from a cluster proxy"
	}
	chain input {
		type filter hook input priority filter - 5; policy accept;
		ct state established,related accept
		fib saddr type local accept
		tcp dport @tenant_ports ip saddr @allow4 accept
		tcp dport @tenant_ports ip6 saddr @allow6 accept
EOF
	printf '%s' "$LINK_RULES_IN"
	cat <<'EOF'
		tcp dport @tenant_ports counter drop comment "rmmagic: tenant port, not from a cluster proxy"
EOF
	if [ "$(param VRRP)" = 1 ]; then
		printf '\t\tip protocol vrrp ip saddr @vrrp4 accept\n'
		printf '\t\tip protocol vrrp counter drop comment "rmmagic: VRRP, not from a peer proxy"\n'
	fi
	printf '\t}\n}\n'
} >"$new"
chmod 600 "$new"

echo "==> Checking the ruleset"
if ! out=$(nft -c -f "$new" 2>&1); then
	echo "$out" | tail -n 5
	rm -f "$new"
	die "the host firewall ruleset does not load"
fi
mv -f "$new" "$RULES"
echo "==> Applying the host firewall"
nft -f "$RULES" || die "could not apply the host firewall"
echo "Tenant ports: ${PORTS:-none}"
echo "Allowed: $(printf '%s %s' "$A4" "$A6" | tr -s ', ' ' ')"
[ -n "$(param LINKS)" ] && echo "Linked tenants: $(param LINKS)"
[ "$(param VRRP)" = 1 ] && echo "VRRP from: ${V4:-nobody}"

# Load it again at boot (before Docker publishes the ports).
if [ -d /run/systemd/system ] || [ -n "${CM_FIREWALL_UNIT:-}" ]; then
	NFT=$(command -v nft)
	cat >"$UNIT.new" <<EOF
# Managed by RMMagic (cluster host firewall).
[Unit]
Description=RMMagic cluster host firewall
After=nftables.service
Before=docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=$NFT -f $RULES
ExecStop=-$NFT delete table inet rmmagic

[Install]
WantedBy=multi-user.target
EOF
	mv -f "$UNIT.new" "$UNIT"
	systemctl daemon-reload >/dev/null 2>&1 || true
	systemctl enable rmmagic-firewall.service >/dev/null 2>&1 ||
		echo "WARNING: could not enable rmmagic-firewall.service; the firewall is not reloaded after a reboot"
else
	echo "WARNING: no systemd; the host firewall is not reloaded after a reboot"
fi

cm firewall_hash "$(param CONFIG_HASH)"
echo "FIREWALL_SYNC_OK"
