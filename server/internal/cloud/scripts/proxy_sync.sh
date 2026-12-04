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

echo "==> Pulling $IMAGE"
if ! docker pull -q "$IMAGE" >/dev/null 2>&1; then
	if docker image inspect "$IMAGE" >/dev/null 2>&1; then
		echo "WARNING: could not pull $IMAGE; using the local copy"
	else
		# Not published (yet) or registry unreachable: build it here from the
		# Dockerfile the server sent, under the same tag, so later syncs use
		# this copy until a pull succeeds.
		df=$(param CADDY_DOCKERFILE_B64 | base64 -d 2>/dev/null || true)
		[ -n "$df" ] || { rm -f "$new"; die "could not pull the proxy image $IMAGE"; }
		echo "==> Could not pull $IMAGE; building it on this server (first time only, takes a few minutes)"
		if ! out=$(printf '%s\n' "$df" | docker build -q -t "$IMAGE" - 2>&1); then
			rm -f "$new"
			echo "$out" | tail -n 10
			die "could not pull or build the proxy image $IMAGE"
		fi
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
cm caddy_version "$(docker exec "$NAME" caddy version 2>/dev/null | awk 'NR==1{print $1}')"
cm config_hash "$(param CONFIG_HASH)"
echo "PROXY_SYNC_OK"
