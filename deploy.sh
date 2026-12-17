#!/usr/bin/env bash
set -euo pipefail

COMPOSE_FILE="docker-compose.prod.yml"
ENV_FILE=".env"
BUILD=false
BOOTSTRAP=false
SETUP_CODESIGN=false

usage() {
  cat <<EOF
Usage: $0 [OPTIONS]

Options:
  --build       rebuild Docker images from source before deploying
  --bootstrap   re-run tenant bootstrap (use when database was wiped)
  --setup-codesign
                configure Authenticode signing of the Windows agent with a
                code-signing certificate in Azure Key Vault (same values as
                ScreenConnect's "Configure Azure Certificate"); implies --build
  --help        show this help

On first run this script will:
  1. Create a .env file with generated secrets (interactive), including the
     agent update-signing key used to sign the agents it builds
  2. Build images
  3. Start all services
  4. Run database migrations
  5. Bootstrap the first tenant (interactive)

On subsequent runs it just brings services up (add --build to rebuild).
Use --bootstrap to create a new tenant after wiping the database.
EOF
  exit 0
}

for arg in "$@"; do
  case "$arg" in
    --build)     BUILD=true ;;
    --bootstrap) BOOTSTRAP=true ;;
    --setup-codesign) SETUP_CODESIGN=true; BUILD=true ;;
    --help|-h)   usage ;;
    *) echo "Unknown argument: $arg"; usage ;;
  esac
done

# ── helpers ───────────────────────────────────────────────────────────────────

info()  { printf '\e[1;34m==>\e[0m %s\n' "$*"; }
ok()    { printf '\e[1;32m ok\e[0m %s\n' "$*"; }
die()   { printf '\e[1;31mERROR:\e[0m %s\n' "$*" >&2; exit 1; }

prompt() {
  local var="$1" label="$2" default="${3:-}" secret="${4:-false}"
  local value=""
  if [[ -n "$default" ]]; then
    read -rp "$label [$default]: " value
    value="${value:-$default}"
  elif [[ "$secret" == "true" ]]; then
    while [[ -z "$value" ]]; do
      read -rsp "$label: " value
      echo
    done
  else
    while [[ -z "$value" ]]; do
      read -rp "$label: " value
    done
  fi
  printf -v "$var" '%s' "$value"
}

warn_plain_http() {
  printf '\e[1;33mWARNING:\e[0m %s\n' "Plain HTTP without TLS." >&2
  cat >&2 <<'EOF'
  Logins, session cookies and the agent channel travel unencrypted. Agents run
  the server's commands as root and refuse a plain-HTTP server unless enrolled
  with --allow-insecure, which lets anyone on the network path run code on
  them. Only use this on an isolated test network.
EOF
}

gen_key() {
  head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'
}

# ── create .env if missing ────────────────────────────────────────────────────

FIRST_RUN=false

if [[ ! -f "$ENV_FILE" ]]; then
  FIRST_RUN=true
  info "No .env found — let's set one up."
  echo ""

  GENERATED_PG_PASS=$(head -c 18 /dev/urandom | od -An -tx1 | tr -d ' \n')
  GENERATED_MINIO_PASS=$(head -c 18 /dev/urandom | od -An -tx1 | tr -d ' \n')
  echo "  Generated Postgres password : $GENERATED_PG_PASS"
  echo "  Generated MinIO password    : $GENERATED_MINIO_PASS"
  echo "  (hex-only passwords avoid URL encoding issues)"
  echo ""
  prompt POSTGRES_PASSWORD   "Postgres password" "$GENERATED_PG_PASS"
  prompt MINIO_ROOT_PASSWORD "MinIO password"    "$GENERATED_MINIO_PASS"
  prompt HTTP_PORT          "HTTP port" "80"

  # HTTPS is the default: agents run the server's commands as root and
  # refuse a plain-HTTP server unless explicitly told otherwise.
  echo ""
  echo "  HTTPS: put a certificate in deploy/tls/ (fullchain.pem, privkey.pem) and"
  echo "  nginx serves HTTPS on 443 (see deploy/tls/README.md). Choose 'no' only if"
  echo "  your own reverse proxy terminates TLS or for an isolated test network."
  prompt USE_TLS "Serve HTTPS from this stack? (yes/no)" "yes"
  if [[ "$USE_TLS" =~ ^[Yy] ]]; then
    prompt HTTPS_PORT "HTTPS port" "443"
    HTTPS_BIND=0.0.0.0
    RMM_COOKIE_SECURE=true
  else
    HTTPS_PORT=8443
    HTTPS_BIND=127.0.0.1
    echo ""
    prompt BEHIND_PROXY "Does your own reverse proxy serve this over HTTPS? (yes/no)" "yes"
    if [[ "$BEHIND_PROXY" =~ ^[Yy] ]]; then
      RMM_COOKIE_SECURE=true
    else
      warn_plain_http
      prompt CONFIRM_PLAIN "Type 'plain-http' to continue without TLS" ""
      [[ "$CONFIRM_PLAIN" == "plain-http" ]] || die "Aborted; re-run and choose HTTPS"
      RMM_COOKIE_SECURE=false
    fi
  fi

  GENERATED_KEY=$(gen_key)
  echo ""
  echo "  Generated RMM_MASTER_KEY: $GENERATED_KEY"
  echo "  Save this key! You need it every time the server starts."
  echo ""

  {
    printf "POSTGRES_PASSWORD='%s'\n"    "${POSTGRES_PASSWORD}"
    printf "MINIO_ROOT_PASSWORD='%s'\n"  "${MINIO_ROOT_PASSWORD}"
    printf "RMM_APP_DB_PASSWORD='%s'\n"  "$(gen_key)"
    printf "RMM_MASTER_KEY='%s'\n"       "${GENERATED_KEY}"
    printf "RMM_COOKIE_SECURE='%s'\n"    "${RMM_COOKIE_SECURE}"
    printf "HTTP_PORT='%s'\n"            "${HTTP_PORT}"
    printf "HTTPS_PORT='%s'\n"           "${HTTPS_PORT}"
    printf "HTTPS_BIND='%s'\n"           "${HTTPS_BIND}"
  } > "$ENV_FILE"
  ok ".env created"
  BUILD=true

  # Guard against a stale Postgres volume from an earlier deploy. POSTGRES_PASSWORD
  # only takes effect when the data directory is first initialised; a pre-existing
  # volume keeps its original password, so the freshly generated credentials above
  # won't match and migrations fail with "password authentication failed for user
  # rmm". Since we just created new credentials, any existing volume is stale.
  PROJECT="${COMPOSE_PROJECT_NAME:-$(basename "$PWD" | tr '[:upper:]' '[:lower:]' | tr -cd 'a-z0-9_-')}"
  PG_VOLUME="${PROJECT}_postgres"
  PG_OLD_VOLUME="${PROJECT}_pgdata"   # pre-Postgres-18 layout
  docker volume inspect "$PG_VOLUME" >/dev/null 2>&1 || PG_VOLUME="$PG_OLD_VOLUME"
  if docker volume inspect "$PG_VOLUME" >/dev/null 2>&1; then
    echo ""
    info "Found an existing Postgres volume '$PG_VOLUME' from a previous deploy."
    echo "  Its password won't match the credentials just generated, so the server"
    echo "  would fail to start (password authentication failed)."
    echo ""
    prompt WIPE_VOLUME "Remove the old volume and start clean? (destroys existing DB data)" "yes"
    if [[ "$WIPE_VOLUME" =~ ^[Yy] ]]; then
      docker compose -f "$COMPOSE_FILE" down -v >/dev/null 2>&1 || true
      # down -v only removes volumes the compose file still declares.
      docker volume rm "$PG_OLD_VOLUME" >/dev/null 2>&1 || true
      ok "Old volumes removed — Postgres will re-initialise with the new password"
    else
      echo ""
      echo "  Keeping it. If the server fails to start, reset the password to match"
      echo "  .env, or re-run after: docker compose -f $COMPOSE_FILE down -v"
      echo ""
    fi
  fi
fi

# ── load .env ────────────────────────────────────────────────────────────────

# shellcheck source=.env
set -a; source "$ENV_FILE"; set +a

# ── validate required vars ───────────────────────────────────────────────────

missing=()
for var in POSTGRES_PASSWORD MINIO_ROOT_PASSWORD RMM_MASTER_KEY; do
  [[ -z "${!var:-}" ]] && missing+=("$var")
done
[[ ${#missing[@]} -gt 0 ]] && die "Missing required variables in $ENV_FILE: ${missing[*]}"

[[ ${#RMM_MASTER_KEY} -ne 64 ]] && \
  die "RMM_MASTER_KEY must be exactly 64 hex characters. Regenerate with: head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \\n'"

# ── TLS certificate ──────────────────────────────────────────────────────────
#
# nginx serves HTTPS when deploy/tls/ holds fullchain.pem + privkey.pem
# (docker-compose.prod.yml mounts it). With 443 published (HTTPS_BIND set
# by the first run) and no certificate yet, offer a self-signed one so the
# dashboard works over HTTPS at once; agents need a real one to enroll.

TLS_DIR="$(dirname "${BASH_SOURCE[0]}")/deploy/tls"
mkdir -p "$TLS_DIR/acme"
HAVE_CERT=false
[[ -s "$TLS_DIR/fullchain.pem" && -s "$TLS_DIR/privkey.pem" ]] && HAVE_CERT=true
TLS_PUBLISHED=false
[[ "${HTTPS_BIND:-127.0.0.1}" != "127.0.0.1" ]] && TLS_PUBLISHED=true
if ! $HAVE_CERT && $TLS_PUBLISHED; then
  info "No TLS certificate in $TLS_DIR"
  echo "  Agents only trust a certificate from a public CA (e.g. Let's Encrypt, see"
  echo "  deploy/tls/README.md). A self-signed one makes the dashboard work over HTTPS"
  echo "  now; replace it before enrolling devices."
  prompt TLS_NAME "Host name for a self-signed certificate ('-' to skip)" "$(hostname -f 2>/dev/null || hostname)"
  if [[ "$TLS_NAME" != "-" ]]; then
    command -v openssl >/dev/null 2>&1 || die "openssl not found; install it or add a certificate to $TLS_DIR"
    openssl req -x509 -newkey rsa:2048 -nodes -days 365 -subj "/CN=${TLS_NAME}" \
      -addext "subjectAltName=DNS:${TLS_NAME}" \
      -keyout "$TLS_DIR/privkey.pem" -out "$TLS_DIR/fullchain.pem" 2>/dev/null \
      || die "openssl could not create a self-signed certificate"
    chmod 600 "$TLS_DIR/privkey.pem"
    HAVE_CERT=true
    ok "Self-signed certificate for ${TLS_NAME} in $TLS_DIR (replace it with a real one)"
  else
    info "HTTPS is configured but $TLS_DIR has no certificate: the stack serves plain HTTP"
    info "and secure cookies are not sent over it, so logins fail until a certificate is added."
  fi
fi

# ── database app-role password ───────────────────────────────────────────────
#
# The server logs in to Postgres as the restricted rmm_app role, not as the
# owner, so row-level security binds every query it runs. The container
# entrypoint gives rmm_app this password on each start; .env files from
# before this existed get one here.

if [[ -z "${RMM_APP_DB_PASSWORD:-}" ]]; then
  RMM_APP_DB_PASSWORD=$(gen_key)
  [[ -s "$ENV_FILE" && -n "$(tail -c1 "$ENV_FILE")" ]] && echo >> "$ENV_FILE"
  printf "RMM_APP_DB_PASSWORD='%s'\n" "$RMM_APP_DB_PASSWORD" >> "$ENV_FILE"
  export RMM_APP_DB_PASSWORD
  ok "Generated the rmm_app database password (saved to $ENV_FILE)"
fi

# ── Windows code signing (Azure Key Vault) ───────────────────────────────────
#
# Optional. The server image build Authenticode-signs the Windows agent with
# a certificate in Azure Key Vault via agent/packaging/sign-windows.sh. The
# app registration needs certificate "get" + key "sign" on the vault.

set_env_var() {  # set_env_var NAME VALUE — replace or append in .env
  local name="$1" value="$2" tmp
  tmp=$(mktemp)
  grep -v "^${name}=" "$ENV_FILE" >"$tmp" || true
  printf "%s='%s'\n" "$name" "$value" >>"$tmp"
  cat "$tmp" >"$ENV_FILE"; rm -f "$tmp"
  printf -v "$name" '%s' "$value"; export "${name?}"
}

if $SETUP_CODESIGN; then
  info "Windows agent code signing (Azure Key Vault)"
  echo "  Use the values from ScreenConnect's \"Configure Azure Certificate\"."
  prompt CS_VAULT  "Key Vault name or URL" "${CODESIGN_AZURE_VAULT:-}"
  prompt CS_CERT   "Certificate name in the vault" "${CODESIGN_AZURE_CERT:-}"
  prompt CS_TENANT "Tenant (directory) ID" "${CODESIGN_AZURE_TENANT_ID:-}"
  prompt CS_CLIENT "Application (client) ID" "${CODESIGN_AZURE_CLIENT_ID:-}"
  prompt CS_SECRET "Client secret" "" "true"
  set_env_var CODESIGN_AZURE_VAULT "$CS_VAULT"
  set_env_var CODESIGN_AZURE_CERT "$CS_CERT"
  set_env_var CODESIGN_AZURE_TENANT_ID "$CS_TENANT"
  set_env_var CODESIGN_AZURE_CLIENT_ID "$CS_CLIENT"
  set_env_var CODESIGN_AZURE_CLIENT_SECRET "$CS_SECRET"
  chmod 600 "$ENV_FILE"
  ok "Code signing configured in $ENV_FILE"
fi

if [[ -n "${CODESIGN_AZURE_VAULT:-}" ]]; then
  for var in CODESIGN_AZURE_CERT CODESIGN_AZURE_TENANT_ID CODESIGN_AZURE_CLIENT_ID CODESIGN_AZURE_CLIENT_SECRET; do
    [[ -n "${!var:-}" ]] || die "CODESIGN_AZURE_VAULT is set but $var is missing in $ENV_FILE (run --setup-codesign)"
  done
  export CODESIGN_AZURE_VAULT CODESIGN_AZURE_CERT CODESIGN_AZURE_TENANT_ID CODESIGN_AZURE_CLIENT_ID
  export CODESIGN_TSA_URL="${CODESIGN_TSA_URL:-}" CODESIGN_URL="${CODESIGN_URL:-}"
  # Hand the secret to the build as a BuildKit secret via a private file.
  CODESIGN_SECRET_FILE=$(mktemp)
  chmod 600 "$CODESIGN_SECRET_FILE"
  trap 'rm -f "$CODESIGN_SECRET_FILE"' EXIT
  printf '%s' "$CODESIGN_AZURE_CLIENT_SECRET" >"$CODESIGN_SECRET_FILE"
  export CODESIGN_SECRET_FILE
fi

# ── agent update-signing key ─────────────────────────────────────────────────
#
# The server image compiles the agent too. On startup the server signs those
# binaries with RMM_UPDATE_SIGNING_KEY and registers them as releases, so the
# Enrollment page can hand them out and Agent Updates can roll them out.
# Agents only accept updates signed by the key they were built to trust, so
# the key is generated once and kept: changing it orphans installed agents.

# Agent build args (version, commit, update public key) and the rmmkey
# helper — shared with deploy/redeploy.sh so both build identical,
# registrable agents.
# shellcheck source=deploy/lib/agent-build.sh
source "$(dirname "${BASH_SOURCE[0]}")/deploy/lib/agent-build.sh"

# The key is a hybrid Ed25519 + ML-DSA-65 key (docs/CRYPTO.md). A classical
# Ed25519 key from before the switch is replaced: agents built from this
# version verify only hybrid signatures, so it could sign nothing they accept.
if [[ -n "${RMM_UPDATE_SIGNING_KEY:-}" ]] && is_classical_update_key "$RMM_UPDATE_SIGNING_KEY"; then
  info "RMM_UPDATE_SIGNING_KEY in $ENV_FILE is a classical Ed25519 key: replacing it with a hybrid Ed25519 + ML-DSA-65 key"
  sed -i.classical-key.bak '/^RMM_UPDATE_SIGNING_KEY=/d' "$ENV_FILE"
  unset RMM_UPDATE_SIGNING_KEY
fi
if [[ -z "${RMM_UPDATE_SIGNING_KEY:-}" ]]; then
  if RMM_UPDATE_SIGNING_KEY=$(rmmkey generate) && [[ -n "$RMM_UPDATE_SIGNING_KEY" ]]; then
    printf "RMM_UPDATE_SIGNING_KEY='%s'\n" "$RMM_UPDATE_SIGNING_KEY" >> "$ENV_FILE"
    export RMM_UPDATE_SIGNING_KEY
    ok "Generated agent update-signing key (hybrid Ed25519 + ML-DSA-65; saved to $ENV_FILE — back it up; agents trust only this key)"
    BUILD=true
  else
    unset RMM_UPDATE_SIGNING_KEY
    info "could not run rmmkey (needs go or docker): skipping agent signing key (agents won't be auto-registered)"
  fi
fi

# ── build or pull ─────────────────────────────────────────────────────────────

if $BUILD; then
  if ! export_agent_build_args && [[ -n "${RMM_UPDATE_SIGNING_KEY:-}" ]]; then
    die "RMM_UPDATE_SIGNING_KEY in $ENV_FILE is not a valid hybrid update key (see the error above)"
  fi
  info "Building images from source (agent ${AGENT_VERSION})..."
  if [[ -n "${CODESIGN_AZURE_VAULT:-}" ]]; then
    info "Windows agent will be Authenticode-signed with '${CODESIGN_AZURE_CERT}' from ${CODESIGN_AZURE_VAULT}"
  else
    info "Windows agent code signing not configured (./deploy.sh --setup-codesign); it will be unsigned"
  fi
  [[ -z "${TRUSTED_UPDATE_KEYS:-}" ]] && \
    info "No update key: bundled agents will refuse updates and won't be auto-registered"
  # The portal's version page lists the commits behind this build.
  "$(dirname "${BASH_SOURCE[0]}")/scripts/changelog.sh" || info "No change list: the portal's version page will be empty"
  docker compose -f "$COMPOSE_FILE" -f docker-compose.build.yml build --pull
else
  info "Pulling pre-built images from registry..."
  info "(Pre-built images bundle agents that trust the CI update key; they are only"
  info " auto-registered if RMM_UPDATE_SIGNING_KEY is that same key. Use --build to"
  info " build agents that trust this server's key.)"
  docker compose -f "$COMPOSE_FILE" pull
fi

# ── start services ────────────────────────────────────────────────────────────

# On a re-run, back up the database before the new version migrates it
# (deploy/db-backup.sh; nothing to do while Postgres isn't running yet).
if [[ "${RMM_BACKUP_BEFORE_DEPLOY:-1}" != 0 ]]; then
  "$(dirname "${BASH_SOURCE[0]}")/deploy/db-backup.sh" backup --if-running \
    --note "before deploy.sh" --env-file "$ENV_FILE" --compose-file "$COMPOSE_FILE" \
    || die "Database backup failed (see above); nothing was changed. Fix it, or skip the backup with RMM_BACKUP_BEFORE_DEPLOY=0."
fi

# A Postgres major-version bump can't reuse the old data volume; copy it to
# the new version first (no-op on fresh installs and once migrated).
# shellcheck source=deploy/lib/postgres-upgrade.sh
source "$(dirname "${BASH_SOURCE[0]}")/deploy/lib/postgres-upgrade.sh"
pg_upgrade_if_needed "$COMPOSE_FILE" || die "Postgres upgrade failed (see above); services were left stopped"

info "Starting services..."
docker compose -f "$COMPOSE_FILE" up -d --wait
ok "All services healthy"

# ── bootstrap first tenant ────────────────────────────────────────────────────

if $FIRST_RUN || $BOOTSTRAP; then
  echo ""
  info "Bootstrap first tenant"
  echo ""
  prompt BOOTSTRAP_TENANT   "Organisation name" "My MSP"
  prompt BOOTSTRAP_SLUG     "Slug (URL-safe, no spaces)" "my-msp"
  prompt BOOTSTRAP_EMAIL    "Admin email" ""
  prompt BOOTSTRAP_PASSWORD "Admin password (min 12 chars)" "" "true"

  docker compose -f "$COMPOSE_FILE" run --rm \
    -e RMM_DATABASE_URL="postgres://rmm:${POSTGRES_PASSWORD}@postgres:5432/rmm?sslmode=disable" \
    -e RMM_BOOTSTRAP_PASSWORD="${BOOTSTRAP_PASSWORD}" \
    --entrypoint /app/rmmserver \
    server bootstrap \
      --tenant "$BOOTSTRAP_TENANT" \
      --slug "$BOOTSTRAP_SLUG" \
      --email "$BOOTSTRAP_EMAIL"

  ok "Tenant bootstrapped — you can now log in"
fi

# ── summary ───────────────────────────────────────────────────────────────────

PORT="${HTTP_PORT:-80}"
HOST=$(hostname -I | awk '{print $1}')
if $HAVE_CERT && $TLS_PUBLISHED; then
  SPORT="${HTTPS_PORT:-443}"
  DASHBOARD_URL="https://${TLS_NAME:-$HOST}$([[ "$SPORT" == 443 ]] || echo ":$SPORT")"
else
  DASHBOARD_URL="http://${HOST}:${PORT}"
fi

echo ""
docker compose -f "$COMPOSE_FILE" ps
echo ""
echo "  Dashboard    : ${DASHBOARD_URL}"
echo "  Agent install: create a token on the Enrollment page and run the install"
echo "                 command it shows on the device (agents built by this deploy"
echo "                 are registered automatically — see Agent Updates)."
echo ""
if [[ "${RMM_COOKIE_SECURE:-true}" != "true" ]]; then
  warn_plain_http
  echo "  RMM_COOKIE_SECURE=false. Add a certificate (deploy/tls/README.md), set"
  echo "  RMM_COOKIE_SECURE=true, HTTPS_BIND=0.0.0.0 and HTTPS_PORT=443 in $ENV_FILE,"
  echo "  and re-run ./deploy.sh before exposing this to untrusted networks."
  echo ""
elif ! $TLS_PUBLISHED; then
  echo "  TLS: not served by this stack (443 not published). Your own reverse proxy"
  echo "       must serve it over HTTPS; agents refuse plain HTTP to a remote server."
  echo ""
fi
