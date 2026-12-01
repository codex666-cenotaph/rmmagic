# provision: deploy a tenant from its environment template. Installs
# Docker if needed, writes the template's compose stack, .env and secret
# files, starts it, then runs the template's post-install hook.
# Idempotent: re-running it is a redeploy with the same secrets.
#
# Inputs (all RMM_PARAM_*, nothing spliced into this script):
#   NAME, DATA_PATH, PUBLIC_HOST, ADMIN_EMAIL
#   COMPOSE_B64       the template's docker-compose.yml, base64
#   POST_INSTALL_B64  the template's post-install hook (bash), base64; optional
#   DATA_DIRS         space-separated folders to create in the tenant folder
#   VAR_<KEY>         ports, constants and inputs (written to .env)
#   SECRET_<KEY>      secrets (written to secrets/<key>, never to the compose file)
#   ENV_SECRETS       space-separated secret keys also written to .env
NAME=$(param NAME)
P=$(param DATA_PATH)
safe_tenant_path "$P" "$NAME"
step() { echo "==> $*"; }

step "Checking Docker"
if ! command -v docker >/dev/null 2>&1; then
	step "Installing docker.io"
	apt-get update -qq || die "apt-get update failed"
	apt-get install -y -qq docker.io curl || die "docker install failed"
	systemctl enable --now docker || die "could not start docker"
fi
command -v curl >/dev/null 2>&1 || apt-get install -y -qq curl || true
if ! docker compose version >/dev/null 2>&1; then
	# docker-compose-plugin is only in Docker's own repo, so install the
	# pinned standalone plugin binary.
	step "Installing docker compose plugin"
	COMPOSE_VER=v2.27.1
	mkdir -p /usr/local/lib/docker/cli-plugins
	curl -fsSL "https://github.com/docker/compose/releases/download/$COMPOSE_VER/docker-compose-linux-$(uname -m)" \
		-o /usr/local/lib/docker/cli-plugins/docker-compose || die "compose download failed"
	chmod +x /usr/local/lib/docker/cli-plugins/docker-compose
fi

step "Writing stack to $P"
# Data dirs keep normal permissions: the containers' entrypoints chown
# them to their service users. Only secrets, .env, the compose file and
# the hook are root-only.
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

# .env values are single-quoted: compose takes them literally (no $
# interpolation). The server refuses values containing quotes or newlines.
{
	printf "COMPOSE_PROJECT_NAME='%s'\n" "$NAME"
	printf "TENANT='%s'\n" "$NAME"
	printf "PUBLIC_HOST='%s'\n" "$(param PUBLIC_HOST)"
	printf "ADMIN_EMAIL='%s'\n" "$(param ADMIN_EMAIL)"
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
HOOK="$P/.cm-post-install.sh"
rm -f "$HOOK"
if [ -n "$(param POST_INSTALL_B64)" ]; then
	param POST_INSTALL_B64 | base64 -d >"$HOOK" || die "invalid post-install hook"
	chmod 700 "$HOOK"
fi
umask 022

cd "$P"
step "Pulling images"
docker compose pull --quiet 2>&1 || die "image pull failed"
# Bring down any previous stack first so a redeploy releases its ports.
docker compose down --remove-orphans >/dev/null 2>&1 || true
step "Starting services"
docker compose up -d 2>&1 || die "docker compose up failed"
echo "PROVISIONED_OK"

if [ ! -f "$HOOK" ]; then
	cm post_install none
	echo "POST_INSTALL_OK"
	exit 0
fi

step "Running post-install hook"
# The hook sees the same values as the stack: tenant facts, ports,
# variables and secrets. Its output can't forge result lines.
(
	export TENANT="$NAME" DATA_PATH="$P" PUBLIC_HOST ADMIN_EMAIL
	PUBLIC_HOST=$(param PUBLIC_HOST)
	ADMIN_EMAIL=$(param ADMIN_EMAIL)
	for v in $(compgen -A variable RMM_PARAM_VAR_ || true); do export "${v#RMM_PARAM_VAR_}=${!v}"; done
	for v in $(compgen -A variable RMM_PARAM_SECRET_ || true); do export "${v#RMM_PARAM_SECRET_}=${!v}"; done
	for v in $(compgen -A variable RMM_PARAM_ || true); do unset "$v"; done
	exec bash "$HOOK"
) 2>&1 | sed -u 's/^CM:/CM_:/'
rc=${PIPESTATUS[0]}
rm -f "$HOOK"
if [ "$rc" = 0 ]; then
	cm post_install ok
else
	echo "WARNING: post-install hook exited with status $rc"
	cm post_install failed
fi
echo "POST_INSTALL_OK"
