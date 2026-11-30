# start / stop a tenant stack.
NAME=$(param NAME)
P=$(param DATA_PATH)
OP=$(param OP)
safe_tenant_path "$P" "$NAME"
[ -f "$P/docker-compose.yml" ] || die "no stack at $P (provision the tenant first)"
cd "$P"
case "$OP" in
	start) docker compose up -d 2>&1 || die "docker compose up failed" ;;
	stop) docker compose stop 2>&1 || die "docker compose stop failed" ;;
	*) die "unknown operation $OP" ;;
esac
echo "LIFECYCLE_OK"
