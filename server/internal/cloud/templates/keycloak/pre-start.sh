# A restored backup carries the database as a dump (db-data was left out
# of the snapshot): load it into a fresh PostgreSQL before Keycloak starts.
if [ -f db-dump/keycloak.sql ] && [ -z "$(ls -A db-data 2>/dev/null)" ]; then
	echo "==> Loading the database dump from the backup"
	docker compose up -d db 2>&1 || exit 1
	for _ in $(seq 1 60); do
		[ "$(docker inspect -f '{{.State.Health.Status}}' "$TENANT-kc-db" 2>/dev/null)" = healthy ] && break
		sleep 2
	done
	docker compose exec -T db psql -q -U keycloak -d keycloak <db-dump/keycloak.sql 2>&1 ||
		{ echo "ERROR: database import failed" >&2; exit 1; }
	rm -rf -- db-dump
	echo "Database restored."
fi
