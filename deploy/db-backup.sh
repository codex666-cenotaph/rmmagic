#!/usr/bin/env bash
#
# db-backup.sh — compressed backups of the rmmagic database on this host's
# disk, and restoring one, e.g. to go back to the version it was taken on.
#
# A backup is one file, deploy/backups/rmm-<UTC time>-<version>.tar, holding
#   db.dump         pg_dump custom format, compressed (gzip level 9)
#   globals.sql.gz  the cluster's roles (pg_dumpall --globals-only)
#   manifest        the rmmagic version, schema migration and Postgres
#                   version it was taken on, and a checksum of the dump
# It is taken from the running stack without stopping it. The files contain
# password hashes and all tenant data: the directory is mode 700, the files
# 600. They do not hold the secrets of the env file (RMM_MASTER_KEY, …) or
# the MinIO volume; keep a copy of the env file elsewhere.
#
# deploy.sh and deploy/redeploy.sh take one before every deploy (database
# migrations only go forward), unless RMM_BACKUP_BEFORE_DEPLOY=0.
#
# Usage:
#   deploy/db-backup.sh backup [--note TEXT] [--if-running]
#   deploy/db-backup.sh list
#   deploy/db-backup.sh restore FILE|latest [--rollback | --start] [--yes]
#                                           [--no-safety-backup]
#   deploy/db-backup.sh prune [--keep N]
#
#   backup    write a backup, then prune. --if-running: do nothing (exit 0)
#             when the postgres container is not running.
#   list      the backups, oldest first.
#   restore   replace the database with a backup ("latest": the newest).
#             Stops the server, backs up the current database first, restores
#             next to it and only then drops it: a failed restore leaves the
#             database as it was.
#             --rollback  afterwards check out the release the backup was
#                         taken on (git tag v<version>) and deploy it.
#             --start     afterwards start the version that is checked out
#                         now; it migrates an older backup forward again.
#             With neither, the stack is started only when the backup's
#             schema is the one this checkout expects; otherwise the server
#             stays stopped and the two choices are printed.
#   prune     delete all but the newest N backups (default RMM_BACKUP_KEEP).
#
# Common options:
#     --env-file PATH       env file to source     (default: deploy/rmmagic.env)
#     --compose-file PATH   compose file           (default: docker-compose.prod.yml)
#     --dir PATH            backup directory       (default: deploy/backups)
#
# Environment (also read from the env file):
#     RMM_BACKUP_DIR    backup directory                       (deploy/backups)
#     RMM_BACKUP_KEEP   backups to keep; 0 keeps them all      (10)

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

ENV_FILE="${ENV_FILE:-deploy/rmmagic.env}"
COMPOSE_FILE="${COMPOSE_FILE:-docker-compose.prod.yml}"
DIR_OPT=""
KEEP_OPT=""
NOTE=""
IF_RUNNING=0
ASSUME_YES=0
ROLLBACK=0
START=0
SAFETY_BACKUP=1
ARGS=()

# Postgres superuser and database the compose files initialise.
PG_USER=rmm
PG_DB=rmm
# The live database is parked under this name while a backup is restored.
PG_PARKED="${PG_DB}_before_restore"

usage() { sed -n '2,49p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file)         ENV_FILE="$2"; shift 2 ;;
    --compose-file)     COMPOSE_FILE="$2"; shift 2 ;;
    --dir)              DIR_OPT="$2"; shift 2 ;;
    --keep)             KEEP_OPT="$2"; shift 2 ;;
    --note)             NOTE="$2"; shift 2 ;;
    --if-running)       IF_RUNNING=1; shift ;;
    --yes|-y)           ASSUME_YES=1; shift ;;
    --rollback)         ROLLBACK=1; shift ;;
    --start)            START=1; shift ;;
    --no-safety-backup) SAFETY_BACKUP=0; shift ;;
    -h|--help)          usage; exit 0 ;;
    -*)                 echo "unknown option: $1" >&2; exit 2 ;;
    *)                  ARGS+=("$1"); shift ;;
  esac
done
CMD="${ARGS[0]:-}"

log()  { printf '\033[1;34m==>\033[0m [db-backup] %s\n' "$*"; }
warn() { printf '\033[1;33mWARN\033[0m [db-backup] %s\n' "$*" >&2; }
die()  { printf '\033[1;31mERROR\033[0m [db-backup] %s\n' "$*" >&2; exit 1; }

# Scratch directories, removed however the script ends.
SCRATCH=()
trap '[[ ${#SCRATCH[@]} -eq 0 ]] || rm -rf "${SCRATCH[@]}"' EXIT

if [[ -f "$ENV_FILE" ]]; then
  set -a; # shellcheck disable=SC1090
  source "$ENV_FILE"; set +a
fi

BACKUP_DIR="${DIR_OPT:-${RMM_BACKUP_DIR:-deploy/backups}}"
KEEP="${KEEP_OPT:-${RMM_BACKUP_KEEP:-10}}"
[[ "$KEEP" =~ ^[0-9]+$ ]] || die "the number of backups to keep must be a whole number, not '$KEEP'"

dc()  { docker compose -f "$COMPOSE_FILE" "$@"; }
pgx() { dc exec -T postgres "$@"; }
# sql DB STATEMENT — run as the superuser, print bare values.
sql() { pgx psql -U "$PG_USER" -d "$1" -XAtq -v ON_ERROR_STOP=1 -c "$2"; }

# Stop or start the services that hold database connections.
app_services() {  # app_services stop|start
  local svc
  for svc in web server; do
    dc "$1" "$svc" >/dev/null 2>&1 || true
  done
}

postgres_running() { [[ -n "$(dc ps -q postgres 2>/dev/null)" ]]; }
db_exists() { [[ "$(sql postgres "SELECT 1 FROM pg_database WHERE datname = '$1'")" == 1 ]]; }

# "<version>" or "<version>-dirty" of the schema, "none" before the first migration.
migration_of() {  # migration_of DB
  local v=""
  if [[ "$(sql "$1" "SELECT to_regclass('public.schema_migrations') IS NOT NULL")" == t ]]; then
    v="$(sql "$1" "SELECT version || CASE WHEN dirty THEN '-dirty' ELSE '' END FROM schema_migrations LIMIT 1")"
  fi
  printf '%s\n' "${v:-none}"
}

# The rmmagic version that is running: what the server reports, else its
# image tag, else "unknown". Asked once: a restore stops the server before
# it backs up the database it replaces.
RUNNING_VERSION=""
running_version() {
  local v="" cid img
  if [[ -n "$RUNNING_VERSION" ]]; then printf '%s\n' "$RUNNING_VERSION"; return; fi
  cid="$(dc ps -q server 2>/dev/null || true)"
  if [[ -n "$cid" ]]; then
    v="$(dc exec -T server wget -qO- http://127.0.0.1:8080/version 2>/dev/null \
           | sed -n 's/.*"version":"\([^"]*\)".*/\1/p' || true)"
    if [[ -z "$v" ]]; then
      img="$(docker inspect -f '{{.Config.Image}}' "$cid" 2>/dev/null || true)"
      [[ "$img" == *:* && "${img##*:}" != latest ]] && v="${img##*:}"
    fi
  fi
  printf '%s\n' "${v:-unknown}"
}

manifest_get() {  # manifest_get FILE KEY
  tar -xOf "$1" manifest 2>/dev/null | sed -n "s/^$2=//p" | head -1 || true
}

backup_files() {  # oldest first; the UTC timestamp in the name sorts
  [[ -d "$BACKUP_DIR" ]] || return 0
  find "$BACKUP_DIR" -maxdepth 1 -type f -name 'rmm-*.tar' | sort
}

human_size() { du -h "$1" | cut -f1; }

# ── backup ───────────────────────────────────────────────────────────────────

cmd_backup() {
  if ! postgres_running; then
    if [[ "$IF_RUNNING" == 1 ]]; then
      log "Postgres is not running; no backup taken"
      return 0
    fi
    die "the postgres container is not running (docker compose -f $COMPOSE_FILE up -d postgres)"
  fi
  db_exists "$PG_DB" || die "there is no '$PG_DB' database to back up"

  mkdir -p "$BACKUP_DIR"
  chmod 700 "$BACKUP_DIR"
  umask 077

  local version migration pgver stamp name tmp out
  version="$(running_version)"
  migration="$(migration_of "$PG_DB")"
  pgver="$(sql postgres 'SHOW server_version')"
  stamp="$(date -u +%Y%m%dT%H%M%SZ)"
  name="rmm-${stamp}-$(printf '%s' "$version" | tr -c 'A-Za-z0-9._-' '_').tar"
  out="$BACKUP_DIR/$name"
  tmp="$(mktemp -d "$BACKUP_DIR/.tmp.XXXXXX")"
  SCRATCH+=("$tmp")

  log "Backing up database $PG_DB (rmmagic $version, migration $migration, Postgres $pgver)"
  pgx pg_dump -U "$PG_USER" -Fc -Z 9 "$PG_DB" >"$tmp/db.dump"
  pgx pg_dumpall -U "$PG_USER" --globals-only | gzip -9 >"$tmp/globals.sql.gz"

  # A dump that pg_restore can't list is not a backup.
  pgx pg_restore -l <"$tmp/db.dump" >/dev/null || die "the dump is not readable; no backup written"

  {
    echo "format=1"
    echo "created=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "version=$version"
    echo "migration=$migration"
    echo "postgres=$pgver"
    echo "database=$PG_DB"
    echo "dump_sha256=$(sha256sum "$tmp/db.dump" | cut -d' ' -f1)"
    echo "note=${NOTE//$'\n'/ }"
  } >"$tmp/manifest"

  tar -cf "$tmp/$name" -C "$tmp" manifest db.dump globals.sql.gz
  mv "$tmp/$name" "$out"
  rm -rf "$tmp"
  log "Wrote $out ($(human_size "$out"))"

  cmd_prune
}

# ── list / prune ─────────────────────────────────────────────────────────────

cmd_list() {
  local f found=0
  printf '%-52s %6s  %-20s %-22s %-10s %s\n' FILE SIZE CREATED VERSION MIGRATION NOTE
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    found=1
    printf '%-52s %6s  %-20s %-22s %-10s %s\n' "$(basename "$f")" "$(human_size "$f")" \
      "$(manifest_get "$f" created)" "$(manifest_get "$f" version)" \
      "$(manifest_get "$f" migration)" "$(manifest_get "$f" note)"
  done < <(backup_files)
  [[ "$found" == 1 ]] || echo "(no backups in $BACKUP_DIR)"
}

cmd_prune() {
  [[ "$KEEP" -gt 0 ]] || return 0
  local f
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    rm -f -- "$f"
    log "Removed old backup $(basename "$f") (keeping the newest $KEEP)"
  done < <(backup_files | head -n "-$KEEP")
}

# ── restore ──────────────────────────────────────────────────────────────────

# Highest migration this checkout's server would apply.
checkout_migration() {
  find server/migrations -name '*.up.sql' -printf '%f\n' 2>/dev/null \
    | sed 's/_.*//' | sort -n | tail -1 | sed 's/^0*//'
}

confirm() {  # confirm PROMPT
  [[ "$ASSUME_YES" == 1 ]] && return 0
  [[ -t 0 ]] || die "not a terminal: pass --yes to restore without being asked"
  local reply
  read -rp "$1 [y/N] " reply
  [[ "$reply" == y || "$reply" == Y || "$reply" == yes ]]
}

# The roles of the backup, made safe to replay on a cluster that has them:
# an existing role is kept and then altered to the backup's attributes. The
# superuser is left alone, so its password stays the one in the env file.
globals_sql() {  # globals_sql WORKDIR
  # shellcheck disable=SC2016 # $do$ is a Postgres dollar quote
  gzip -dc "$1/globals.sql.gz" | sed -E \
    -e "/^(CREATE|ALTER) ROLE \"?${PG_USER}\"?( |;)/d" \
    -e 's/^CREATE ROLE (.+);$/DO $do$ BEGIN CREATE ROLE \1; EXCEPTION WHEN duplicate_object THEN NULL; END $do$;/'
}

cmd_restore() {
  local file="${ARGS[1]:-}"
  [[ -n "$file" ]] || die "restore needs a backup file, or 'latest' (see: $0 list)"
  [[ "$ROLLBACK" == 1 && "$START" == 1 ]] && die "--rollback and --start are mutually exclusive"
  if [[ "$file" == latest ]]; then
    file="$(backup_files | tail -1)"
    [[ -n "$file" ]] || die "no backups in $BACKUP_DIR"
  elif [[ ! -f "$file" && -f "$BACKUP_DIR/$file" ]]; then
    file="$BACKUP_DIR/$file"
  fi
  [[ -f "$file" ]] || die "no such backup: $file"

  # ── read and check the backup before touching anything ──
  local work version migration pgver sum
  umask 077
  mkdir -p "$BACKUP_DIR"
  work="$(mktemp -d "$BACKUP_DIR/.tmp.XXXXXX")"
  SCRATCH+=("$work")
  tar -xf "$file" -C "$work" manifest db.dump globals.sql.gz 2>/dev/null \
    || die "$file is not an rmmagic database backup"
  [[ "$(manifest_get "$file" format)" == 1 ]] || die "$file has an unknown backup format; use a newer db-backup.sh"
  version="$(manifest_get "$file" version)"
  migration="$(manifest_get "$file" migration)"
  pgver="$(manifest_get "$file" postgres)"
  sum="$(manifest_get "$file" dump_sha256)"
  [[ "$(sha256sum "$work/db.dump" | cut -d' ' -f1)" == "$sum" ]] \
    || die "$file is damaged: the dump does not match its checksum"

  postgres_running || { log "Starting postgres"; dc up -d --wait postgres; }
  local cur_pg cur_major
  cur_pg="$(sql postgres 'SHOW server_version')"
  cur_major="${cur_pg%%.*}"
  if [[ "${pgver%%.*}" -gt "$cur_major" ]]; then
    die "the backup is from Postgres ${pgver%%.*}, newer than the running Postgres $cur_major, which can't read it"
  fi
  pgx pg_restore -l <"$work/db.dump" >/dev/null || die "Postgres $cur_pg can't read the dump in $file"

  local tag="v$version"
  if [[ "$ROLLBACK" == 1 ]]; then
    [[ "$version" != unknown ]] || die "the backup does not say which version it was taken on; deploy that version by hand and restore without --rollback"
    git rev-parse -q --verify "refs/tags/$tag" >/dev/null \
      || git fetch --quiet origin "refs/tags/$tag:refs/tags/$tag" 2>/dev/null \
      || die "there is no release tag $tag to roll back to; deploy that version by hand and restore without --rollback"
    [[ -z "$(git status --porcelain --untracked-files=no)" ]] \
      || die "the working tree has uncommitted changes; --rollback checks out $tag. Commit or discard them first."
    git cat-file -e "$tag:deploy/redeploy.sh" 2>/dev/null || die "$tag has no deploy/redeploy.sh to deploy it with"
    # The restore goes into the running Postgres; the old release has to be
    # able to open that data directory.
    local old_major
    old_major="$(git show "$tag:$COMPOSE_FILE" 2>/dev/null | sed -n 's/^ *image: *postgres:\([0-9]*\).*/\1/p' | head -1 || true)"
    if [[ -n "$old_major" && "$old_major" != "$cur_major" ]]; then
      die "$tag runs Postgres $old_major but the data is now on Postgres $cur_major; it can't be rolled back to with --rollback (the pre-upgrade volume is kept, see README: Upgrading Postgres)"
    fi
  fi

  local cur_migration="none" have_db=0
  if db_exists "$PG_DB"; then
    have_db=1
    cur_migration="$(migration_of "$PG_DB")"
  elif db_exists "$PG_PARKED"; then
    warn "an earlier restore was interrupted: the previous database is still parked as $PG_PARKED"
  fi

  echo
  echo "  Backup    : $file"
  echo "  Taken     : $(manifest_get "$file" created)  $(manifest_get "$file" note)"
  echo "  Version   : rmmagic $version, migration $migration, Postgres $pgver"
  echo "  Replaces  : database $PG_DB (migration $cur_migration) on Postgres $cur_pg"
  if [[ "$ROLLBACK" == 1 ]]; then
    echo "  Afterwards: check out $tag and deploy it"
    if systemctl is-enabled --quiet rmmagic-update.timer 2>/dev/null; then
      warn "the auto-update timer is enabled and will deploy the newest release again on its next run."
      warn "Stop it first to stay on $version:  sudo systemctl disable --now rmmagic-update.timer"
    fi
  fi
  echo
  confirm "Stop the server and replace the database with this backup?" || die "aborted; nothing was changed"

  # ── stop what uses the database, keep a way back ──
  RUNNING_VERSION="$(running_version)"
  log "Stopping the server"
  app_services stop

  if [[ "$have_db" == 1 && "$SAFETY_BACKUP" == 1 ]]; then
    local note="$NOTE" keep="$KEEP"
    NOTE="before restoring $(basename "$file")"
    # The safety backup must not push the backup being restored out.
    KEEP=0
    cmd_backup
    NOTE="$note" KEEP="$keep"
  fi

  if [[ "$have_db" == 1 ]]; then
    db_exists "$PG_PARKED" && die "both $PG_DB and $PG_PARKED exist; drop the one you don't need and run this again"
    sql postgres "SELECT pg_terminate_backend(pid) FROM pg_stat_activity
                   WHERE datname = '$PG_DB' AND pid <> pg_backend_pid()" >/dev/null
    sql postgres "ALTER DATABASE \"$PG_DB\" RENAME TO \"$PG_PARKED\""
  fi

  # ── restore; on failure put the parked database back ──
  log "Restoring roles and database $PG_DB"
  local ok=1 restored=""
  globals_sql "$work" | pgx psql -U "$PG_USER" -d postgres -Xq -v ON_ERROR_STOP=1 >/dev/null || ok=0
  if [[ "$ok" == 1 ]]; then
    pgx pg_restore -U "$PG_USER" -d postgres --create --exit-on-error <"$work/db.dump" || ok=0
  fi
  if [[ "$ok" == 1 ]]; then
    restored="$(migration_of "$PG_DB" || true)"
    [[ "$restored" == "$migration" ]] || { warn "restored schema is at migration '$restored', the backup says '$migration'"; ok=0; }
  fi
  if [[ "$ok" != 1 ]]; then
    sql postgres "DROP DATABASE IF EXISTS \"$PG_DB\" WITH (FORCE)" || true
    if db_exists "$PG_PARKED"; then
      sql postgres "ALTER DATABASE \"$PG_PARKED\" RENAME TO \"$PG_DB\""
      app_services start
      die "the restore failed (see above). The database is as it was before, and the server was started again."
    fi
    die "the restore failed (see above) and there was no previous database to go back to."
  fi
  sql postgres "DROP DATABASE IF EXISTS \"$PG_PARKED\" WITH (FORCE)"
  sql postgres CHECKPOINT
  rm -rf "$work"
  log "Database restored: rmmagic $version, migration $migration"

  # ── bring a server back that fits the restored schema ──
  if [[ "$ROLLBACK" == 1 ]]; then
    log "Checking out $tag and deploying it"
    git checkout --quiet --detach "$tag"
    # Its own copy of the script and compose files; the database it finds
    # is the backup just restored, so it needs no backup of its own.
    export RMM_DEPLOY_VERSION="$version" RMM_BACKUP_BEFORE_DEPLOY=0 ENV_FILE COMPOSE_FILE
    exec "$REPO_ROOT/deploy/redeploy.sh" --no-sync --env-file "$ENV_FILE"
  fi

  local want
  want="$(checkout_migration)"
  if [[ "$START" == 1 || "$migration" == "$want" ]]; then
    log "Starting the stack"
    dc up -d --wait
    log "Restore complete."
    return 0
  fi

  warn "The server is stopped: the backup's schema (migration $migration) is not the one this checkout runs (migration ${want:-unknown})."
  if [[ "$migration" =~ ^[0-9]+$ && -n "$want" && "$migration" -lt "$want" ]]; then
    echo "  Go back to rmmagic $version (the version the backup was taken on):"
    echo "      git checkout $tag && RMM_BACKUP_BEFORE_DEPLOY=0 IMAGE_TAG=$version deploy/redeploy.sh --no-sync"
    echo "  Or keep the version checked out now, which migrates the restored data forward again:"
    echo "      docker compose -f $COMPOSE_FILE up -d --wait"
  else
    echo "  Deploy rmmagic $version, the version the backup was taken on:"
    echo "      git checkout $tag && RMM_BACKUP_BEFORE_DEPLOY=0 IMAGE_TAG=$version deploy/redeploy.sh --no-sync"
  fi
}

case "$CMD" in
  backup)  cmd_backup ;;
  list)    cmd_list ;;
  restore) cmd_restore ;;
  prune)   cmd_prune ;;
  "")      usage; exit 2 ;;
  *)       echo "unknown command: $CMD" >&2; usage >&2; exit 2 ;;
esac
