#!/usr/bin/env bash
set -euo pipefail

COMPOSE_FILE="docker-compose.prod.yml"
ENV_FILE=".env"
BUILD=false
BOOTSTRAP=false
SETUP_CODESIGN=false
DOMAIN_ARG=""

usage() {
  cat <<EOF
Usage: $0 [OPTIONS]

Options:
  --build       rebuild Docker images from source before deploying
  --bootstrap   re-run tenant bootstrap (use when database was wiped)
  --domain=NAME set the public domain served over HTTPS (free Let's Encrypt
                certificate, renewed automatically). Can also be set later
                in the dashboard: Settings → Domain & HTTPS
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
    --domain=*)  DOMAIN_ARG="${arg#--domain=}" ;;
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
  echo "  HTTPS: rmmagic gets a free Let's Encrypt certificate for your domain."
  echo "  Point an A record for it at this server and open ports 80 and 443."
  echo "  You can also leave this empty and set it later in the dashboard"
  echo "  (Settings → Domain & HTTPS)."
  read -rp "Public domain (e.g. rmm.example.com) [none]: " DOMAIN_ARG_PROMPT
  [[ -z "$DOMAIN_ARG" ]] && DOMAIN_ARG="${DOMAIN_ARG_PROMPT:-}"

  GENERATED_KEY=$(gen_key)
  echo ""
  echo "  Generated RMM_MASTER_KEY: $GENERATED_KEY"
  echo "  Save this key! You need it every time the server starts."
  echo ""

  {
    printf "POSTGRES_PASSWORD='%s'\n"    "${POSTGRES_PASSWORD}"
    printf "MINIO_ROOT_PASSWORD='%s'\n"  "${MINIO_ROOT_PASSWORD}"
    printf "RMM_MASTER_KEY='%s'\n"       "${GENERATED_KEY}"
  } > "$ENV_FILE"
  ok ".env created"
  BUILD=true

  # Guard against a stale Postgres volume from an earlier deploy. POSTGRES_PASSWORD
  # only takes effect when the data directory is first initialised; a pre-existing
  # volume keeps its original password, so the freshly generated credentials above
  # won't match and migrations fail with "password authentication failed for user
  # rmm". Since we just created new credentials, any existing volume is stale.
  PROJECT="${COMPOSE_PROJECT_NAME:-$(basename "$PWD" | tr '[:upper:]' '[:lower:]' | tr -cd 'a-z0-9_-')}"
  PG_VOLUME="${PROJECT}_pgdata"
  if docker volume inspect "$PG_VOLUME" >/dev/null 2>&1; then
    echo ""
    info "Found an existing Postgres volume '$PG_VOLUME' from a previous deploy."
    echo "  Its password won't match the credentials just generated, so the server"
    echo "  would fail to start (password authentication failed)."
    echo ""
    prompt WIPE_VOLUME "Remove the old volume and start clean? (destroys existing DB data)" "yes"
    if [[ "$WIPE_VOLUME" =~ ^[Yy] ]]; then
      docker compose -f "$COMPOSE_FILE" down -v >/dev/null 2>&1 || true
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

if [[ -z "${RMM_UPDATE_SIGNING_KEY:-}" ]]; then
  if command -v openssl >/dev/null 2>&1; then
    RMM_UPDATE_SIGNING_KEY=$(openssl genpkey -algorithm ed25519 -outform DER | base64 | tr -d '\n')
    printf "RMM_UPDATE_SIGNING_KEY='%s'\n" "$RMM_UPDATE_SIGNING_KEY" >> "$ENV_FILE"
    export RMM_UPDATE_SIGNING_KEY
    ok "Generated agent update-signing key (saved to $ENV_FILE — back it up; agents trust only this key)"
    BUILD=true
  else
    info "openssl not found: skipping agent signing key (agents won't be auto-registered)"
  fi
fi

# Agent build args (version, commit, update public key) — shared with
# deploy/redeploy.sh so both build identical, registrable agents.
# shellcheck source=deploy/lib/agent-build.sh
source "$(dirname "${BASH_SOURCE[0]}")/deploy/lib/agent-build.sh"

# ── build or pull ─────────────────────────────────────────────────────────────

if $BUILD; then
  if ! export_agent_build_args && [[ -n "${RMM_UPDATE_SIGNING_KEY:-}" ]]; then
    die "RMM_UPDATE_SIGNING_KEY in $ENV_FILE is not a valid Ed25519 key"
  fi
  info "Building images from source (agent ${AGENT_VERSION})..."
  if [[ -n "${CODESIGN_AZURE_VAULT:-}" ]]; then
    info "Windows agent will be Authenticode-signed with '${CODESIGN_AZURE_CERT}' from ${CODESIGN_AZURE_VAULT}"
  else
    info "Windows agent code signing not configured (./deploy.sh --setup-codesign); it will be unsigned"
  fi
  [[ -z "${TRUSTED_UPDATE_KEYS:-}" ]] && \
    info "No update key: bundled agents will refuse updates and won't be auto-registered"
  docker compose -f "$COMPOSE_FILE" -f docker-compose.build.yml build --pull
else
  info "Pulling pre-built images from registry..."
  info "(Pre-built images bundle agents that trust the CI update key; they are only"
  info " auto-registered if RMM_UPDATE_SIGNING_KEY is that same key. Use --build to"
  info " build agents that trust this server's key.)"
  docker compose -f "$COMPOSE_FILE" pull
fi

# ── start services ────────────────────────────────────────────────────────────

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

# ── public domain (HTTPS) ─────────────────────────────────────────────────────

public_ip() {
  curl -fsS --max-time 5 https://api.ipify.org 2>/dev/null \
    || hostname -I | awk '{print $1}'
}

if [[ -n "$DOMAIN_ARG" ]]; then
  DOMAIN_ARG="${DOMAIN_ARG#http://}"; DOMAIN_ARG="${DOMAIN_ARG#https://}"; DOMAIN_ARG="${DOMAIN_ARG%%/*}"
  info "Setting public domain: $DOMAIN_ARG"
  PUB_IP=$(public_ip)
  DNS_IPS=$(getent ahostsv4 "$DOMAIN_ARG" 2>/dev/null | awk '{print $1}' | sort -u | tr '\n' ' ')
  if [[ -z "$DNS_IPS" ]]; then
    echo "  Warning: $DOMAIN_ARG has no DNS record yet. Add an A record pointing to"
    echo "           ${PUB_IP:-the public IP of this server}; the certificate is issued once it resolves."
  elif [[ -n "$PUB_IP" && " $DNS_IPS" != *" $PUB_IP "* ]]; then
    echo "  Warning: $DOMAIN_ARG points to ${DNS_IPS}but this server is $PUB_IP."
    echo "           Fix the A record; the certificate is issued once it points here."
  fi
  docker compose -f "$COMPOSE_FILE" run --rm --no-deps \
    -e RMM_DATABASE_URL="postgres://rmm:${POSTGRES_PASSWORD}@postgres:5432/rmm?sslmode=disable" \
    --entrypoint /app/rmmserver \
    server set-domain "$DOMAIN_ARG"
  ok "Domain set — Caddy requests the certificate on the first HTTPS visit"
  # First visit now, so the certificate is ready when the operator logs in.
  if curl -fsS --max-time 60 -o /dev/null --resolve "$DOMAIN_ARG:443:127.0.0.1" \
       "https://$DOMAIN_ARG/" 2>/dev/null; then
    ok "Certificate active for https://$DOMAIN_ARG"
  else
    echo "  Certificate not issued yet: check the DNS record and that ports 80/443"
    echo "  are open (Azure: Network Security Group). Status and a re-check are in"
    echo "  Settings → Domain & HTTPS; logs: docker compose -f $COMPOSE_FILE logs caddy"
  fi
fi

# ── summary ───────────────────────────────────────────────────────────────────

HOST=$(public_ip)
PORT_SUFFIX=""
[[ "${HTTP_PORT:-80}" != "80" ]] && PORT_SUFFIX=":${HTTP_PORT}"

echo ""
docker compose -f "$COMPOSE_FILE" ps
echo ""
if [[ -n "$DOMAIN_ARG" ]]; then
  echo "  Dashboard    : https://${DOMAIN_ARG}"
else
  echo "  Dashboard    : http://${HOST}${PORT_SUFFIX}"
  echo "  HTTPS        : log in, then Settings → Domain & HTTPS to add your domain"
  echo "                 (free Let's Encrypt certificate, renewed automatically)."
fi
echo "  Agent install: create a token on the Enrollment page and run the install"
echo "                 command it shows on the device (agents built by this deploy"
echo "                 are registered automatically — see Agent Updates)."
echo ""
if [[ -z "$DOMAIN_ARG" ]]; then
  echo "  Note: until a domain is set the dashboard is plain HTTP. On a public"
  echo "        server, limit port 80 to your own IP until HTTPS is active, or"
  echo "        re-run with --domain=rmm.example.com."
  echo ""
fi
