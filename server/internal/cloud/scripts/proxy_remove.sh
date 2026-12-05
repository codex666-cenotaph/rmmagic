# proxy_remove: this server is no longer a cluster proxy. Stop keepalived
# first (it hands the floating IP to a standby), then Caddy, and remove
# their config, certificates and images. Nothing else on the server is
# touched.
DIR=${CM_PROXY_DIR:-/opt/rmmagic-proxy} # tests point it elsewhere
if command -v docker >/dev/null 2>&1; then
	for c in rmm-vrrp rmm-proxy; do
		if docker inspect "$c" >/dev/null 2>&1; then
			echo "==> Removing $c"
			docker stop -t 10 "$c" >/dev/null 2>&1 || true
			docker rm -f "$c" >/dev/null 2>&1 || die "could not remove $c"
		fi
	done
	docker image ls --format '{{.Repository}}:{{.Tag}}' 2>/dev/null | grep '^rmmagic-caddy:' |
		while read -r img; do docker rmi "$img" >/dev/null 2>&1 || true; done
fi
if [ -d "$DIR" ]; then
	echo "==> Removing $DIR"
	rm -rf "$DIR" || die "could not remove $DIR"
fi
echo "PROXY_REMOVE_OK"
