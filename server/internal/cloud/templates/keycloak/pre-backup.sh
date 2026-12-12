# Consistent snapshot of a running stack: a dump of the Keycloak database
# into db-dump/ (db-data itself is excluded from the snapshot).
echo "==> Dumping the database"
umask 077
mkdir -p db-dump
docker compose exec -T db pg_dump -U keycloak --clean --if-exists keycloak \
	>db-dump/keycloak.sql 2>db-dump/err || { echo "ERROR: database dump failed: $(head -c 300 db-dump/err)" >&2; exit 1; }
rm -f db-dump/err
