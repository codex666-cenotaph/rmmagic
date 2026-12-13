# proxy_sync: run the cluster's reverse proxy (Caddy, in the container
# rmm-proxy on the host network, ports 80 and 443) with the config the
# server built. The config is validated with the image before it replaces
# the running one; a bad config leaves the proxy as it was. Certificates
# and ACME accounts live in /opt/rmmagic-proxy/data and survive restarts.
#
# Inputs (RMM_PARAM_*):
#   SECRET_CONFIG_B64  Caddy JSON config, base64 (holds acme-dns credentials)
#   CADDY_IMAGE        proxy image (Caddy with the acmedns DNS provider)
#   CONFIG_HASH        reported back once the config is live
#   CADDY_BUILD_ID     label rmmagic.build the image must carry ("" = any)
#   VIP, SECRET_VRRP_CONF_B64  the cluster's floating IP and this proxy's
#                      keepalived config (both empty: no floating IP)
DIR=${CM_PROXY_DIR:-/opt/rmmagic-proxy} # tests point it elsewhere
NAME=rmm-proxy
IMAGE=$(param CADDY_IMAGE)
[ -n "$IMAGE" ] || die "no proxy image given"
command -v docker >/dev/null 2>&1 || die "Docker is not installed on the proxy server (install it, or deploy a tenant there first)"
docker info >/dev/null 2>&1 || die "the Docker daemon is not running on the proxy server"

mkdir -p "$DIR/etc" "$DIR/data" "$DIR/config"
chmod 700 "$DIR"
umask 077
new="$DIR/etc/caddy.json.new"
param SECRET_CONFIG_B64 | base64 -d >"$new" 2>/dev/null || { rm -f "$new"; die "invalid proxy config"; }
umask 022

# The image must be built from the current caddy.Dockerfile (CADDY_BUILD_ID,
# the label rmmagic.build): an older published image lacks what this
# config needs (S3 storage, keepalived). Without the label check (a custom
# image) whatever pulls is used.
BUILD=$(param CADDY_BUILD_ID)
build_label() { docker image inspect -f '{{index .Config.Labels "rmmagic.build"}}' "$1" 2>/dev/null || true; }
build_here() { # tag [label]: build from the Dockerfile the server sent
	df=$(param CADDY_DOCKERFILE_B64 | base64 -d 2>/dev/null || true)
	[ -n "$df" ] || return 1
	echo "==> Building the proxy image $1 on this server (first time only, takes a few minutes)"
	set -- -q -t "$1" ${2:+--label "rmmagic.build=$2"}
	if ! out=$(printf '%s\n' "$df" | docker build "$@" - 2>&1); then
		echo "$out" | tail -n 10
		return 1
	fi
}

echo "==> Pulling $IMAGE"
pulled=0
docker pull -q "$IMAGE" >/dev/null 2>&1 && pulled=1
if [ -n "$BUILD" ]; then
	if docker image inspect "$IMAGE" >/dev/null 2>&1 && [ "$(build_label "$IMAGE")" = "$BUILD" ]; then
		[ "$pulled" = 1 ] || echo "WARNING: could not pull $IMAGE; using the local copy"
	else
		LOCAL="rmmagic-caddy:$BUILD"
		if docker image inspect "$LOCAL" >/dev/null 2>&1; then
			echo "==> $IMAGE is not the current build; using the local build $LOCAL"
		else
			echo "==> $IMAGE is not available in the current build"
			build_here "$LOCAL" "$BUILD" || { rm -f "$new"; die "could not pull or build the proxy image"; }
		fi
		IMAGE=$LOCAL
	fi
elif [ "$pulled" != 1 ]; then
	if docker image inspect "$IMAGE" >/dev/null 2>&1; then
		echo "WARNING: could not pull $IMAGE; using the local copy"
	else
		# Not published (yet) or registry unreachable: build it here under
		# the same tag, so later syncs use this copy until a pull succeeds.
		echo "==> Could not pull $IMAGE"
		build_here "$IMAGE" || { rm -f "$new"; die "could not pull or build the proxy image $IMAGE"; }
	fi
fi

echo "==> Validating the config"
if ! out=$(docker run --rm -v "$DIR/etc:/etc/caddy:ro" "$IMAGE" caddy validate --config /etc/caddy/caddy.json.new 2>&1); then
	rm -f "$new"
	echo "$out" | tail -n 5
	die "the proxy config does not validate"
fi
mv -f "$new" "$DIR/etc/caddy.json"

running=$(docker inspect -f '{{.State.Running}}' "$NAME" 2>/dev/null || echo none)
have=$(docker inspect -f '{{.Image}}' "$NAME" 2>/dev/null || true)
want=$(docker image inspect -f '{{.Id}}' "$IMAGE" 2>/dev/null || true)
if [ "$running" = true ] && [ -n "$have" ] && [ "$have" = "$want" ]; then
	echo "==> Reloading the proxy"
	docker exec "$NAME" caddy reload --config /etc/caddy/caddy.json --force 2>&1 || die "the proxy did not accept the new config"
else
	echo "==> (Re)starting the proxy"
	docker rm -f "$NAME" >/dev/null 2>&1 || true
	docker run -d --name "$NAME" --restart unless-stopped --network host \
		-v "$DIR/etc:/etc/caddy:ro" -v "$DIR/data:/data" -v "$DIR/config:/config" \
		"$IMAGE" caddy run --config /etc/caddy/caddy.json >/dev/null || die "could not start the proxy container"
	sleep 3
	if [ "$(docker inspect -f '{{.State.Running}}' "$NAME" 2>/dev/null)" != true ] ||
		[ "$(docker inspect -f '{{.RestartCount}}' "$NAME" 2>/dev/null || echo 0)" != 0 ]; then
		docker logs --tail 10 "$NAME" 2>&1 | sed 's/^CM:/CM_:/'
		die "the proxy does not stay up (are ports 80 and 443 free on this server?)"
	fi
fi

# --- floating IP (keepalived) ---
# rmm-vrrp holds the cluster's VIP on the healthiest, highest-priority
# proxy. The VIP's network decides the interface; it must be a network
# this server is directly on.
VNAME=rmm-vrrp
VIP=$(param VIP)
# SECRET_: it carries the VRRP secret (tasks queued before that used the
# plain name)
vconf=$( { param SECRET_VRRP_CONF_B64; [ -n "$(param SECRET_VRRP_CONF_B64)" ] || param VRRP_CONF_B64; } | base64 -d 2>/dev/null || true)
if [ -n "$VIP" ] && [ -n "$vconf" ]; then
	command -v ip >/dev/null 2>&1 || die "the ip command (iproute2) is missing on the proxy server"
	iface=$(ip -o -4 addr show 2>/dev/null | awk -v vip="$VIP" '{split($4, a, "/"); if (a[1] == vip) {print $2; exit}}')
	if [ -z "$iface" ]; then
		route=$(ip -o route get "$VIP" 2>/dev/null || true)
		case "$route" in
		"" | *" via "*) die "the floating IP $VIP is not on a network this server is directly on" ;;
		esac
		iface=$(printf '%s\n' "$route" | sed -n 's/.* dev \([^ ]*\).*/\1/p')
		[ -n "$iface" ] && [ "$iface" != lo ] || die "could not find the network interface for $VIP"
	fi
	mkdir -p "$DIR/vrrp"
	printf '%s\n' "$vconf" | sed "s/__IFACE__/$iface/g" >"$DIR/vrrp/keepalived.conf.new"
	# host network: the check needs to see the interface
	if ! out=$(docker run --rm --network host -v "$DIR/vrrp:/etc/keepalived:ro" "$IMAGE" keepalived -t -f /etc/keepalived/keepalived.conf.new 2>&1); then
		rm -f "$DIR/vrrp/keepalived.conf.new"
		echo "$out" | tail -n 5
		die "the keepalived config does not validate"
	fi
	changed=1
	cmp -s "$DIR/vrrp/keepalived.conf.new" "$DIR/vrrp/keepalived.conf" 2>/dev/null && changed=0
	mv -f "$DIR/vrrp/keepalived.conf.new" "$DIR/vrrp/keepalived.conf"
	vrunning=$(docker inspect -f '{{.State.Running}}' "$VNAME" 2>/dev/null || echo none)
	vhave=$(docker inspect -f '{{.Image}}' "$VNAME" 2>/dev/null || true)
	want=$(docker image inspect -f '{{.Id}}' "$IMAGE" 2>/dev/null || true)
	# VRRP_RESTART=1: the floating IP monitor found no proxy holding the
	# VIP; restart keepalived even though it runs (it re-adds the address).
	if [ "$(param VRRP_RESTART)" = 1 ]; then
		echo "==> Restarting keepalived: no proxy of the cluster holds the floating IP $VIP"
		vrunning=restart
	fi
	if [ "$vrunning" = true ] && [ -n "$vhave" ] && [ "$vhave" = "$want" ]; then
		if [ "$changed" = 1 ]; then
			echo "==> Reloading keepalived ($iface, VIP $VIP)"
			docker kill -s HUP "$VNAME" >/dev/null 2>&1 || die "could not reload keepalived"
			# new priorities: a proxy that now outranks the holder takes the
			# VIP after ~3 adverts; report the settled state, not the old one
			sleep 5
		fi
	else
		echo "==> (Re)starting keepalived ($iface, VIP $VIP)"
		# stop first: keepalived hands the VIP over before it exits
		docker stop -t 10 "$VNAME" >/dev/null 2>&1 || true
		docker rm -f "$VNAME" >/dev/null 2>&1 || true
		rm -f "$DIR/vrrp/state"
		docker run -d --name "$VNAME" --restart unless-stopped --network host \
			--cap-add NET_ADMIN --cap-add NET_BROADCAST --cap-add NET_RAW \
			-v "$DIR/vrrp:/etc/keepalived" "$IMAGE" \
			keepalived --dont-fork --log-console -f /etc/keepalived/keepalived.conf >/dev/null ||
			die "could not start keepalived"
		# BACKUP waits ~3 adverts before it takes the VIP as MASTER
		i=0
		while [ $i -lt 8 ]; do
			sleep 1
			i=$((i + 1))
			case "$(cat "$DIR/vrrp/state" 2>/dev/null)" in MASTER | FAULT) break ;; esac
		done
		if [ "$(docker inspect -f '{{.State.Running}}' "$VNAME" 2>/dev/null)" != true ]; then
			docker logs --tail 10 "$VNAME" 2>&1 | sed 's/^CM:/CM_:/'
			die "keepalived does not stay up"
		fi
	fi
	cm vrrp_state "$(cat "$DIR/vrrp/state" 2>/dev/null || echo BACKUP)"
	cm vip_held "$(vip_held "$VIP")"
elif docker inspect "$VNAME" >/dev/null 2>&1 || [ -d "$DIR/vrrp" ]; then
	echo "==> The cluster has no floating IP (any more); removing keepalived"
	docker stop -t 10 "$VNAME" >/dev/null 2>&1 || true
	docker rm -f "$VNAME" >/dev/null 2>&1 || true
	rm -rf "$DIR/vrrp"
fi

cm caddy_version "$(docker exec "$NAME" caddy version 2>/dev/null | awk 'NR==1{print $1}')"
cm config_hash "$(param CONFIG_HASH)"
echo "PROXY_SYNC_OK"
