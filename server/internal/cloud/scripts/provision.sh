# provision: deploy a tenant from its environment template. Installs
# Docker if needed, writes the template's compose stack, .env and secret
# files, starts it, records the manifest, then runs the post-install hook.
# Idempotent: re-running it is a redeploy with the same secrets. Also the
# second half of a restore (after restore.sh) and a move's finalize.
#
# Inputs (all RMM_PARAM_*, nothing spliced into this script):
#   NAME, DATA_PATH, PUBLIC_HOST, ADMIN_EMAIL
#   BIND_ADDR         host address to publish tenant ports on (optional)
#   COMPOSE_B64       the template's docker-compose.yml, base64
#   PRE_START_B64     hook run before `up` (optional)
#   POST_INSTALL_B64  hook run after `up` (optional)
#   SPEC_B64          the template definition, kept as rmmagic-template.json
#   DATA_DIRS         space-separated folders to create in the tenant folder
#   VAR_<KEY>         ports, constants, inputs, images (written to .env)
#   SECRET_<KEY>      secrets (written to secrets/<key>, never to the compose file)
#   ENV_SECRETS       space-separated secret keys also written to .env
#   IMAGE_KEYS        image variables (recorded in the manifest, digests reported)
#   USE_MANIFEST_IMAGES=1  deploy the images the (restored) manifest records
#   MIGRATION_ID, STOP_AFTER  move/copy finalize
NAME=$(param NAME)
P=$(param DATA_PATH)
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
		(cd "$P" && docker compose stop 2>&1) || true
		cm stopped 1
	fi
}

step "Checking Docker"
ensure_docker

step "Writing stack to $P"
# Data dirs keep normal permissions: the containers' entrypoints chown
# them to their service users. Only secrets, .env and the compose file
# are root-only.
mkdir -p "$P"
chmod 755 "$P"
for d in $(param DATA_DIRS); do
	case "$d" in /* | *..*) die "refusing unsafe data folder: $d" ;; esac
	mkdir -p "$P/$d"
	chmod 755 "$P/$d"
done
umask 077
mkdir -p "$P"/secrets
chmod 700 "$P"/secrets
# Secrets go to files consumed through docker secrets / *_FILE variables,
# never into the compose file or the process list.
for v in $(compgen -A variable RMM_PARAM_SECRET_ || true); do
	key=${v#RMM_PARAM_SECRET_}
	printf '%s' "${!v}" >"$P/secrets/${key,,}"
done
chmod 600 "$P"/secrets/* 2>/dev/null || true

# Images: the tenant's pinned ones (name@digest once known). A restore
# deploys what the restored manifest says the data ran on, so older data
# never starts on newer images than it was saved with.
for key in $(param IMAGE_KEYS); do
	MF_IMG[$key]=$(param "VAR_$key")
	if [ "$(param USE_MANIFEST_IMAGES)" = 1 ] && [ -f "$P/$MANIFEST_FILE" ] && v=$(manifest_image "$P/$MANIFEST_FILE" "$key"); then
		MF_IMG[$key]=$v
		export "RMM_PARAM_VAR_$key=$v"
		echo "Using the image recorded with the restored data for $key: $v"
	fi
done

# Tenant ports go on the cluster's private address only (BIND_ADDR), for
# templates that publish them as ${BIND_ADDR:-0.0.0.0}:${PORT}:...
BIND=$(bind_addr)
[ -n "$BIND" ] && echo "Publishing tenant ports on $BIND"

# .env values are single-quoted: compose takes them literally (no $
# interpolation). The server refuses values containing quotes or newlines.
{
	printf "COMPOSE_PROJECT_NAME='%s'\n" "$NAME"
	printf "TENANT='%s'\n" "$NAME"
	printf "PUBLIC_HOST='%s'\n" "$(param PUBLIC_HOST)"
	printf "ADMIN_EMAIL='%s'\n" "$(param ADMIN_EMAIL)"
	[ -n "$BIND" ] && printf "BIND_ADDR='%s'\n" "$BIND"
	for v in $(compgen -A variable RMM_PARAM_VAR_ || true); do
		printf "%s='%s'\n" "${v#RMM_PARAM_VAR_}" "${!v}"
	done
	for key in $(param ENV_SECRETS); do
		printf "%s='%s'\n" "$key" "$(param "SECRET_$key")"
	done
} >"$P/.env"
chmod 600 "$P/.env"

{
	echo "# Managed by rmmagic CloudManager — changes are overwritten on redeploy."
	param COMPOSE_B64 | base64 -d || die "invalid compose file"
} >"$P/docker-compose.yml"
chmod 600 "$P/docker-compose.yml"
umask 022

cd "$P"
step "Pulling images"
docker compose pull --quiet 2>&1 || die "image pull failed"
# Bring down any previous stack first so a redeploy releases its ports.
docker compose down --remove-orphans >/dev/null 2>&1 || true
HOOK_SECRETS=1
run_hook "$P" pre-start "$(param PRE_START_B64)" || die "the template's pre-start hook failed"
step "Starting services"
docker compose up -d 2>&1 || die "docker compose up failed"
echo "PROVISIONED_OK"
write_manifest "$P"

if [ -z "$(param POST_INSTALL_B64)" ]; then
	cm post_install none
	finish
	echo "POST_INSTALL_OK"
	exit 0
fi
if run_hook "$P" post-install "$(param POST_INSTALL_B64)"; then
	cm post_install ok
else
	echo "WARNING: the post-install hook failed"
	cm post_install failed
fi
finish
echo "POST_INSTALL_OK"
