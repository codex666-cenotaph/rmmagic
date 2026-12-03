# Consistent snapshot of a running stack: Nextcloud into maintenance
# mode, then a --single-transaction dump of MariaDB into db-dump/ (db-data
# itself is excluded from the snapshot). post-backup.sh undoes both.
NC="docker compose exec -T -u www-data nextcloud php occ"
if $NC maintenance:mode --on >/dev/null 2>&1; then
	echo "==> Nextcloud maintenance mode on"
fi
echo "==> Dumping the database"
umask 077
mkdir -p db-dump
docker compose exec -T db sh -c \
	'exec mariadb-dump -uroot -p"$(cat /run/secrets/db_root_password)" --single-transaction --routines --events --all-databases' \
	>db-dump/nextcloud.sql 2>db-dump/err || { echo "ERROR: database dump failed: $(head -c 300 db-dump/err)" >&2; exit 1; }
rm -f db-dump/err
