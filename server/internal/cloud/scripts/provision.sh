# provision: install Docker if needed, write the tenant's compose stack
# (MariaDB + Nextcloud + Euro-Office DocumentServer), start it, wait for
# Nextcloud to finish installing, then wire Euro-Office into Nextcloud.
# Idempotent: re-running it is a redeploy with the same secrets.
NAME=$(param NAME)
P=$(param DATA_PATH)
PUBLIC_HOST=$(param PUBLIC_HOST)
NC_PORT=$(param NC_PORT)
OO_PORT=$(param OO_PORT)
DB_PORT=$(param DB_PORT)
safe_tenant_path "$P" "$NAME"
step() { echo "==> $*"; }

# Migration finalize: the one-off transfer key is revoked first, whatever
# happens next.
if [ -n "$(param MIGRATION_ID)" ]; then
	revoke_migration_key "$(param MIGRATION_ID)"
fi
# finish runs on every successful exit: drop the migration marker and,
# when asked (a stopped tenant was moved, or a copy that shouldn't run),
# leave the stack stopped.
finish() {
	rm -f "$P/.rmmagic-migration"
	if [ -n "${RESTORE_OLD:-}" ]; then
		rm -rf -- "$RESTORE_OLD"
		RESTORE_DONE=1
	fi
	if [ "$(param STOP_AFTER)" = 1 ]; then
		step "Stopping the stack (it was not running before)"
		docker compose stop 2>&1 || true
		cm stopped 1
	fi
}

step "Checking Docker"
ensure_docker

step "Writing stack to $P"
# Data dirs keep normal permissions: the containers' entrypoints chown
# them to their service users (www-data, mysql, ds). Only secrets, .env
# and the compose file are root-only.
mkdir -p "$P"/nextcloud-data "$P"/db-data "$P"/onlyoffice-data "$P"/logs
chmod 755 "$P" "$P"/nextcloud-data "$P"/db-data "$P"/onlyoffice-data "$P"/logs
umask 077
mkdir -p "$P"/secrets
chmod 700 "$P"/secrets
# Secrets go to files consumed through docker secrets / *_FILE variables,
# never into the compose file or the process list.
printf '%s' "$(param SECRET_DB_PASSWORD)" >"$P/secrets/db_password"
printf '%s' "$(param SECRET_DB_PASSWORD)root" >"$P/secrets/db_root_password"
printf '%s' "$(param SECRET_ADMIN_PASSWORD)" >"$P/secrets/nc_admin_password"
chmod 600 "$P"/secrets/*

# Images: the tenant's pinned ones (name@digest once known). A restore
# deploys what the restored manifest says the data ran on, so older data
# never starts on newer images than it was saved with.
NCI=$(param NC_IMAGE)
OOI=$(param OO_IMAGE)
DBI=$(param DB_IMAGE)
if [ "$(param USE_MANIFEST_IMAGES)" = 1 ] && [ -f "$P/$MANIFEST_FILE" ]; then
	mimg() { # key -> ref[@digest] from the manifest, if valid
		local r d
		r=$(mf_get "$P/$MANIFEST_FILE" "${1}_image")
		d=$(mf_get "$P/$MANIFEST_FILE" "${1}_digest")
		case "$r" in "" | *[!A-Za-z0-9./:_-]*) return 1 ;; esac
		case "$d" in sha256:*) printf '%s@%s' "$r" "$d" ;; *) printf '%s' "$r" ;; esac
	}
	v=$(mimg nextcloud) && NCI=$v
	v=$(mimg onlyoffice) && OOI=$v
	v=$(mimg db) && DBI=$v
	echo "Using the images recorded with the restored data: $NCI, $OOI, $DBI"
fi

cat >"$P/.env" <<ENV
COMPOSE_PROJECT_NAME=$NAME
TENANT=$NAME
NC_PORT=$NC_PORT
OO_PORT=$OO_PORT
DB_PORT=$DB_PORT
NC_IMAGE=$NCI
OO_IMAGE=$OOI
DB_IMAGE=$DBI
OO_JWT_SECRET=$(param SECRET_JWT_SECRET)
ENV
chmod 600 "$P/.env"

cat >"$P/docker-compose.yml" <<'COMPOSE'
# Managed by rmmagic CloudManager — changes are overwritten on redeploy.
services:
  db:
    image: ${DB_IMAGE}
    container_name: ${TENANT}-db
    restart: unless-stopped
    environment:
      MARIADB_ROOT_PASSWORD_FILE: /run/secrets/db_root_password
      MARIADB_DATABASE: nextcloud
      # After an image upgrade, run mariadb-upgrade on the existing data.
      MARIADB_AUTO_UPGRADE: "1"
      MARIADB_USER: nextcloud
      MARIADB_PASSWORD_FILE: /run/secrets/db_password
    secrets: [db_password, db_root_password]
    volumes:
      - ./db-data:/var/lib/mysql
    ports:
      - "127.0.0.1:${DB_PORT}:3306"
    healthcheck:
      test: ["CMD", "healthcheck.sh", "--connect", "--innodb_initialized"]
      interval: 10s
      timeout: 5s
      retries: 10

  nextcloud:
    image: ${NC_IMAGE}
    container_name: ${TENANT}-nextcloud
    restart: unless-stopped
    depends_on:
      db:
        condition: service_healthy
    environment:
      MYSQL_HOST: db
      MYSQL_DATABASE: nextcloud
      MYSQL_USER: nextcloud
      MYSQL_PASSWORD_FILE: /run/secrets/db_password
      NEXTCLOUD_ADMIN_USER: admin
      NEXTCLOUD_ADMIN_PASSWORD_FILE: /run/secrets/nc_admin_password
      NEXTCLOUD_DATA_DIR: /var/www/html/data
      MAIL_FROM_ADDRESS: noreply
      MAIL_DOMAIN: ${TENANT}.local
    secrets: [db_password, nc_admin_password]
    volumes:
      - ./nextcloud-data:/var/www/html
    ports:
      - "${NC_PORT}:80"
    healthcheck:
      test: ["CMD", "curl", "-f", "http://localhost/status.php"]
      interval: 30s
      timeout: 10s
      retries: 5
      start_period: 90s

  onlyoffice:
    image: ${OO_IMAGE}
    container_name: ${TENANT}-onlyoffice
    restart: unless-stopped
    environment:
      JWT_ENABLED: "true"
      JWT_SECRET: ${OO_JWT_SECRET}
      JWT_HEADER: Authorization
      JWT_IN_BODY: "true"
      # The document server fetches files from Nextcloud over the internal
      # Docker network (private IPs), which it refuses by default.
      ALLOW_PRIVATE_IP_ADDRESS: "true"
    volumes:
      - ./onlyoffice-data:/var/www/onlyoffice/Data
      - ./logs:/var/log/onlyoffice
    ports:
      - "${OO_PORT}:80"
    healthcheck:
      test: ["CMD", "curl", "-f", "http://localhost/healthcheck"]
      interval: 30s
      timeout: 10s
      retries: 5
      start_period: 60s

secrets:
  db_password:
    file: ./secrets/db_password
  db_root_password:
    file: ./secrets/db_root_password
  nc_admin_password:
    file: ./secrets/nc_admin_password
COMPOSE
umask 022

cd "$P"
step "Pulling images"
docker compose pull --quiet 2>&1 || die "image pull failed"
# Bring down any previous stack first so a redeploy releases its ports.
docker compose down --remove-orphans >/dev/null 2>&1 || true
# A restored backup carries the database as a dump (db-data was left out
# of the snapshot): load it into a fresh MariaDB before Nextcloud starts.
if [ -f "$P/db-dump/nextcloud.sql" ] && [ -z "$(ls -A "$P/db-data" 2>/dev/null)" ]; then
	step "Loading the database dump from the backup"
	docker compose up -d db 2>&1 || die "could not start the database"
	for _ in $(seq 1 60); do
		[ "$(docker inspect -f '{{.State.Health.Status}}' "$NAME-db" 2>/dev/null)" = healthy ] && break
		sleep 2
	done
	docker compose exec -T db sh -c 'exec mariadb -uroot -p"$(cat /run/secrets/db_root_password)"' \
		<"$P/db-dump/nextcloud.sql" 2>&1 || die "database import failed"
	rm -rf -- "$P/db-dump"
	echo "Database restored."
fi
step "Starting services"
docker compose up -d 2>&1 || die "docker compose up failed"
echo "PROVISIONED_OK"
write_manifest "$P" "$NCI" "$OOI" "$DBI" "$NC_PORT" "$OO_PORT" "$DB_PORT"

step "Waiting for Nextcloud to finish installing"
NC="docker compose exec -T -u www-data nextcloud php occ"
ready=0
for _ in $(seq 1 120); do
	if $NC status --output=json 2>/dev/null | grep -q '"installed":true'; then ready=1; break; fi
	sleep 5
done
if [ "$ready" != 1 ]; then
	echo "WARNING: Nextcloud did not report installed within 10 minutes; skipping Euro-Office wiring"
	cm post_install failed
	finish
	exit 0
fi

step "Configuring Nextcloud"
fail=0
# Trusted domains: every address users may reach this server by - the
# configured public host, the server's own host names and its IPv4
# addresses - so opening Nextcloud by IP or short name doesn't hit
# "Access through untrusted domain". Rewritten on every (re)deploy.
# "nextcloud" is how the document server reaches Nextcloud internally.
domains="localhost nextcloud $PUBLIC_HOST $(hostname 2>/dev/null) $(hostname -f 2>/dev/null)"
for ip in $(hostname -I 2>/dev/null); do
	case "$ip" in *:*) ;; *) domains="$domains $ip" ;; esac  # IPv4 only
done
$NC config:system:delete trusted_domains >/dev/null 2>&1 || true
i=0
for d in $(printf '%s\n' $domains | awk 'NF && !seen[$0]++'); do
	$NC config:system:set trusted_domains "$i" --value="$d" >/dev/null || fail=1
	i=$((i + 1))
done
echo "Trusted domains: $(printf '%s\n' $domains | awk 'NF && !seen[$0]++' | paste -sd' ')"
$NC config:system:set overwrite.cli.url --value="http://$PUBLIC_HOST:$NC_PORT" || fail=1
$NC user:setting admin settings email "$(param ADMIN_EMAIL)" || true
if $NC app:enable onlyoffice 2>/dev/null; then
	echo "onlyoffice app enabled"
elif $NC app:install onlyoffice 2>&1; then
	echo "onlyoffice app installed from store"
else
	echo "WARNING: could not enable or install the onlyoffice app"
	fail=1
fi
# jwt_header must match JWT_HEADER on the Euro-Office container.
# Browsers load the editor from the public URL; server-to-server traffic
# stays on the stack's Docker network (service names), so it doesn't
# depend on the server resolving or reaching its own public address.
$NC config:app:set onlyoffice DocumentServerUrl --value="http://$PUBLIC_HOST:$OO_PORT/" || fail=1
$NC config:app:set onlyoffice DocumentServerInternalUrl --value="http://onlyoffice/" || fail=1
$NC config:app:set onlyoffice StorageUrl --value="http://nextcloud/" || fail=1
$NC config:app:set onlyoffice jwt_secret --value="$(param SECRET_JWT_SECRET)" >/dev/null || fail=1
$NC config:app:set onlyoffice jwt_header --value=Authorization || fail=1
$NC config:app:set onlyoffice sameTab --value=true || true
$NC config:app:set onlyoffice enableSharing --value=true || true
if [ "$fail" = 0 ]; then
	echo "Euro-Office integrated into Nextcloud."
	cm post_install ok
else
	cm post_install failed
fi
finish
echo "POST_INSTALL_OK"
