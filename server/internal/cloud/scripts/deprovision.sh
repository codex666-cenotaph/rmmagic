# deprovision: stop the stack, drop its volumes and delete its files.
NAME=$(param NAME)
P=$(param DATA_PATH)
safe_tenant_path "$P" "$NAME"
echo "Stopping and removing containers..."
if [ -f "$P/docker-compose.yml" ]; then
	(cd "$P" && docker compose down -v --remove-orphans 2>&1) || true
fi
rm -rf -- "$P"
echo "Tenant files removed."
echo "DEPROVISIONED_OK"
