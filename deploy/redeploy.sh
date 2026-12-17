#!/usr/bin/env bash
#
# redeploy.sh — resync git and redeploy the rmmagic stack via Docker Compose.
#
# Stages (each can be skipped with a flag):
#   1. sync     git fetch + hard-reset to the tracked remote branch, or with
#               --channel, check out the newest release tag of that channel
#               (docs/RELEASING.md)
#   2. pull     docker compose pull (fetches the latest images from GHCR)
#   3. restart  docker compose up -d --wait (migrations run inside the container);
#               first backs up the database to deploy/backups (deploy/db-backup.sh;
#               restore it with `deploy/db-backup.sh restore latest --rollback`)
#               and moves the Postgres data to a new major version if needed
#
# Configuration comes from the environment, optionally via an env file
# (default: deploy/rmmagic.env — see deploy/rmmagic.env.example). Secrets
# (RMM_MASTER_KEY, POSTGRES_PASSWORD, MINIO_ROOT_PASSWORD, RMM_APP_DB_PASSWORD)
# belong in that file, never in args. RMM_APP_DB_PASSWORD is generated and
# stored there when missing. Set IMAGE_TAG to pin a specific release (default: latest).
#
# Following a release channel (nightly, beta or stable): --channel, or
# RMM_CHANNEL in the env file, checks out the newest tag on that channel and
# deploys exactly that version's images (IMAGE_TAG=<version>). When that
# version is already deployed it does nothing, so it is safe to run from a
# timer (deploy/install-auto-update.sh). The deployed version is recorded
# in deploy/.deployed-version.
#
# Usage:
#   deploy/redeploy.sh [options]
#     --channel NAME    follow nightly | beta | stable instead of a branch
#     --force           with --channel: redeploy even if already on the newest version
#     --branch NAME     branch to sync to        (default: current branch)
#     --env-file PATH   env file to source       (default: deploy/rmmagic.env)
#     --allow-dirty     stash local changes instead of aborting
#     --build           build images from source instead of pulling from registry
#     --no-sync         skip the git resync
#     --no-restart      skip docker compose up
#     --no-backup       don't back up the database first (or RMM_BACKUP_BEFORE_DEPLOY=0)
#     -h, --help        show this help

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

# --- defaults --------------------------------------------------------------
BRANCH=""
CHANNEL=""
FORCE=0
ORIG_ARGS=("$@")
STATE_FILE="$REPO_ROOT/deploy/.deployed-version"
ENV_FILE="${ENV_FILE:-deploy/rmmagic.env}"
COMPOSE_FILE="${COMPOSE_FILE:-docker-compose.prod.yml}"
ALLOW_DIRTY=0
DO_BUILD=0
DO_SYNC=1
DO_RESTART=1
DO_BACKUP=1

# --- arg parsing -----------------------------------------------------------
while [[ $# -gt 0 ]]; do
  case "$1" in
    --branch)      BRANCH="$2"; shift 2 ;;
    --channel)     CHANNEL="$2"; shift 2 ;;
    --force)       FORCE=1; shift ;;
    --env-file)    ENV_FILE="$2"; shift 2 ;;
    --allow-dirty) ALLOW_DIRTY=1; shift ;;
    --build)       DO_BUILD=1; shift ;;
    --no-sync)     DO_SYNC=0; shift ;;
    --no-restart)  DO_RESTART=0; shift ;;
    --no-backup)   DO_BACKUP=0; shift ;;
    -h|--help)     sed -n '2,39p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

# --- helpers ---------------------------------------------------------------
log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mWARN\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mERROR\033[0m %s\n' "$*" >&2; exit 1; }

# --- load env file ---------------------------------------------------------
if [[ -f "$ENV_FILE" ]]; then
  log "Loading environment from $ENV_FILE"
  set -a; # shellcheck disable=SC1090
  source "$ENV_FILE"; set +a
else
  warn "No env file at $ENV_FILE — relying on the current environment"
fi

CHANNEL="${CHANNEL:-${RMM_CHANNEL:-}}"
[[ -n "$CHANNEL" && -n "$BRANCH" ]] && die "--channel and --branch are mutually exclusive"

# Re-run of this script after a channel checkout (below): deploy exactly
# that version, whatever IMAGE_TAG the env file says.
if [[ -n "${RMM_DEPLOY_VERSION:-}" ]]; then
  export IMAGE_TAG="$RMM_DEPLOY_VERSION"
fi

# --- 1. git resync ---------------------------------------------------------
if [[ "$DO_SYNC" == 1 && -n "$CHANNEL" ]]; then
  # shellcheck source=lib/release-tags.sh
  source "$REPO_ROOT/deploy/lib/release-tags.sh"
  channel_tags "$CHANNEL" >/dev/null || die "unknown channel '$CHANNEL' (nightly, beta or stable)"

  if [[ -n "$(git status --porcelain --untracked-files=no)" ]]; then
    die "Working tree has uncommitted changes; a channel deploy checks out release tags. Commit or discard them first."
  fi
  n=0
  until git fetch --quiet --force --prune --prune-tags --tags origin; do
    n=$((n + 1)); [[ $n -ge 4 ]] && die "git fetch failed after $n attempts"
    sleep $((2 ** n)); warn "fetch failed, retrying ($n)…"
  done

  TAG="$(latest_tag "$CHANNEL")"
  [[ -n "$TAG" ]] || die "No $CHANNEL release yet (no matching tags on origin)"
  VERSION="${TAG#v}"
  DEPLOYED="$(cat "$STATE_FILE" 2>/dev/null || true)"
  if [[ "$VERSION" == "$DEPLOYED" && "$FORCE" == 0 ]]; then
    log "Already on $VERSION, the newest $CHANNEL release; nothing to do (--force redeploys)"
    exit 0
  fi
  git cat-file -e "$TAG:deploy/lib/release-tags.sh" 2>/dev/null || \
    die "$TAG predates release channels and can't be deployed with --channel; deploy it with --branch or IMAGE_TAG instead"
  if [[ -n "$DEPLOYED" && "$FORCE" == 0 ]] && version_gt "$(tag_base "$DEPLOYED")" "$(tag_base "$TAG")"; then
    die "$DEPLOYED is deployed; $TAG would be a downgrade (databases only migrate forward). Use --force to deploy it anyway."
  fi
  log "Deploying $TAG (channel $CHANNEL; was ${DEPLOYED:-unknown})"
  git checkout --quiet --detach "$TAG"
  log "Now at $(git rev-parse --short HEAD) — $TAG"

  # Continue with this release's own copy of the script and compose files.
  export RMM_DEPLOY_VERSION="$VERSION"
  exec "$REPO_ROOT/deploy/redeploy.sh" "${ORIG_ARGS[@]}" --no-sync
fi

if [[ "$DO_SYNC" == 1 ]]; then
  [[ -z "$BRANCH" ]] && BRANCH="$(git rev-parse --abbrev-ref HEAD)"
  log "Syncing to origin/$BRANCH"

  if [[ -n "$(git status --porcelain)" ]]; then
    if [[ "$ALLOW_DIRTY" == 1 ]]; then
      warn "Working tree dirty — stashing local changes"
      git stash push -u -m "redeploy-autostash-$(date +%s)" >/dev/null
    else
      die "Working tree has uncommitted changes. Commit them, or pass --allow-dirty to stash."
    fi
  fi

  # Retry fetch a few times to ride out transient network failures.
  n=0
  until git fetch origin "$BRANCH"; do
    n=$((n + 1)); [[ $n -ge 4 ]] && die "git fetch failed after $n attempts"
    sleep $((2 ** n)); warn "fetch failed, retrying ($n)…"
  done
  git reset --hard "origin/$BRANCH"
  log "Now at $(git rev-parse --short HEAD) — $(git log -1 --pretty=%s)"
fi

# --- database app-role password ---------------------------------------------
# The server logs in to Postgres as the restricted rmm_app role (row-level
# security binds it), with a password the container entrypoint sets on each
# start. Installs from before this existed get one generated and stored here,
# so they switch over on this redeploy without manual steps. Without it the
# server still starts, on the old owner connection + SET ROLE, and warns.
if [[ -z "${RMM_APP_DB_PASSWORD:-}" ]] && ! grep -q '^RMM_APP_DB_PASSWORD=.' .env 2>/dev/null; then
  RMM_APP_DB_PASSWORD="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  export RMM_APP_DB_PASSWORD
  # Store it where this host keeps its secrets: the env file, else the .env
  # that docker compose reads by itself (deploy.sh's).
  pw_file=""
  if [[ -f "$ENV_FILE" ]]; then pw_file="$ENV_FILE"; elif [[ -f .env ]]; then pw_file=".env"; fi
  if [[ -n "$pw_file" ]]; then
    [[ -s "$pw_file" && -n "$(tail -c1 "$pw_file")" ]] && echo >>"$pw_file"
    printf "RMM_APP_DB_PASSWORD='%s'\n" "$RMM_APP_DB_PASSWORD" >>"$pw_file"
    log "Generated the rmm_app database password (saved to $pw_file)"
  else
    warn "Generated an rmm_app database password for this run only: no env file to store it in."
    warn "Add RMM_APP_DB_PASSWORD to $ENV_FILE to keep it stable."
  fi
fi

# --- 2. pull or build images -----------------------------------------------
if [[ "$DO_BUILD" == 1 ]]; then
  # Same agent build args as deploy.sh: without them the bundled agents are
  # stamped 0.0.0-dev and don't trust the update key, so the server won't
  # register them and devices are never offered the new agent.
  # shellcheck source=lib/agent-build.sh
  source "$REPO_ROOT/deploy/lib/agent-build.sh"
  export_agent_build_args || warn "Bundled agents won't be registered as a release (see above)"
  log "Building images from source (agent ${AGENT_VERSION}, commit ${AGENT_COMMIT})"
  # The portal's version page lists the commits behind this build.
  "$REPO_ROOT/scripts/changelog.sh" || warn "No change list: the portal's version page will be empty"
  docker compose -f "$COMPOSE_FILE" -f docker-compose.build.yml build --pull
else
  log "Pulling updated images (tag: ${IMAGE_TAG:-latest})"
  docker compose -f "$COMPOSE_FILE" pull
fi

# --- 3. restart ------------------------------------------------------------
if [[ "$DO_RESTART" == 1 ]]; then
  # The new version's migrations can't be undone, so keep a way back: a
  # compressed dump of the database as the running version leaves it
  # (nothing to do on a first install, when Postgres isn't running yet).
  if [[ "$DO_BACKUP" == 1 && "${RMM_BACKUP_BEFORE_DEPLOY:-1}" != 0 ]]; then
    "$REPO_ROOT/deploy/db-backup.sh" backup --if-running \
      --note "before deploying ${RMM_DEPLOY_VERSION:-$(git rev-parse --short HEAD)}" \
      --env-file "$ENV_FILE" --compose-file "$COMPOSE_FILE" \
      || die "Database backup failed (see above); nothing was changed. Fix it, or skip the backup with --no-backup."
  fi

  # A Postgres major-version bump can't reuse the old data volume; copy it
  # to the new version first (no-op when there is nothing to migrate).
  # shellcheck source=lib/postgres-upgrade.sh
  source "$REPO_ROOT/deploy/lib/postgres-upgrade.sh"
  pg_upgrade_if_needed "$COMPOSE_FILE" || die "Postgres upgrade failed (see above); services were left stopped"

  log "Restarting services"
  docker compose -f "$COMPOSE_FILE" up -d --wait
fi

if [[ -n "${RMM_DEPLOY_VERSION:-}" && "$DO_RESTART" == 1 ]]; then
  printf '%s\n' "$RMM_DEPLOY_VERSION" >"$STATE_FILE"
  log "Redeploy complete: $RMM_DEPLOY_VERSION is running."
else
  log "Redeploy complete."
fi
