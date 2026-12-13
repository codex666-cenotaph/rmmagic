#!/usr/bin/env bash
#
# postgres-upgrade.sh — move an existing Postgres data volume to the major
# version the compose file now uses.
#
# Postgres cannot open a data directory from another major version, so a new
# postgres image on the old volume refuses to start. This copies the data
# instead: it starts the old version on the old volume and the new version on
# a new, empty volume, copies roles and every database across with
# pg_dumpall/pg_dump/pg_restore, and checks that every table has the same row
# count on both sides. The old volume is never modified and is kept as a
# backup; remove it by hand once you are happy with the upgrade.
#
#   old volume: <project>_pgdata    mounted at /var/lib/postgresql/data (<= 17)
#   new volume: <project>_postgres  mounted at /var/lib/postgresql      (18+)
#
# Sourced by deploy.sh and deploy/redeploy.sh, which call
# pg_upgrade_if_needed before starting the stack. It can also be run on its
# own, e.g. for a local dev stack:
#
#   deploy/lib/postgres-upgrade.sh [compose-file]   (default: docker-compose.prod.yml)
#
# It does nothing when there is no old volume, when the old volume is empty,
# or when the new volume already holds data for the target version.

_pgup_log()  { printf '\033[1;34m==>\033[0m [postgres-upgrade] %s\n' "$*"; }
_pgup_err()  { printf '\033[1;31mERROR\033[0m [postgres-upgrade] %s\n' "$*" >&2; }

# Absolute path of this file, to run the copy step in a child bash.
_PGUP_SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"

# Postgres superuser and database the compose files initialise.
_PGUP_USER=rmm
_PGUP_DB=rmm

_pgup_wait_ready() {  # _pgup_wait_ready CONTAINER — wait for the real (TCP) server
  local c="$1" i
  for i in $(seq 1 120); do
    # The entrypoint's init-time server listens on the socket only, so
    # checking TCP waits for the final server rather than the bootstrap one.
    if docker exec "$c" pg_isready -q -h 127.0.0.1 -U "$_PGUP_USER" 2>/dev/null; then
      return 0
    fi
    if [[ "$(docker inspect -f '{{.State.Running}}' "$c" 2>/dev/null)" != "true" ]]; then
      _pgup_err "container $c stopped while starting:"
      docker logs --tail 30 "$c" >&2 || true
      return 1
    fi
    sleep 1
  done
  _pgup_err "timed out waiting for $c to accept connections"
  return 1
}

# Row count of every table in every non-template database, one line each.
# Run as the superuser, which bypasses row-level security.
_pgup_row_counts() {  # _pgup_row_counts CONTAINER DB...
  local c="$1"; shift
  local db
  for db in "$@"; do
    docker exec "$c" psql -U "$_PGUP_USER" -d "$db" -XAt -v ON_ERROR_STOP=1 -c "
      SELECT current_database() || '.' || n.nspname || '.' || c.relname || '=' ||
             (xpath('/row/c/text()', query_to_xml(
               format('SELECT count(*) AS c FROM %I.%I', n.nspname, c.relname),
               false, true, '')))[1]::text
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
       WHERE c.relkind IN ('r', 'p')
         AND n.nspname NOT IN ('pg_catalog', 'information_schema')
         AND n.nspname NOT LIKE 'pg_toast%'
       ORDER BY 1" || return 1
  done
}

_pgup_copy() {  # _pgup_copy OLD_VOL NEW_VOL NEW_IMG OLD_MAJOR OLD_C NEW_C
  # Runs in its own bash process (see pg_upgrade_if_needed), so set -e holds
  # here whatever context the caller invoked pg_upgrade_if_needed from.
  # Not local: the EXIT trap reads them after this function has returned.
  old_vol="$1" new_vol="$2" new_img="$3" old_major="$4" old_c="$5" new_c="$6"
  counts="$(mktemp -d)"
  trap 'docker rm -f "$old_c" "$new_c" >/dev/null 2>&1 || true; rm -rf "$counts"' EXIT
  local dbs_raw db
  local -a dbs=()

  docker run -d --name "$old_c" \
    -v "$old_vol:/var/lib/postgresql/data" \
    "postgres:${old_major}-alpine" >/dev/null
  # The init password only lives until the roles are restored below, which
  # bring back the old cluster's own password hashes.
  docker run -d --name "$new_c" \
    -e POSTGRES_USER="$_PGUP_USER" \
    -e POSTGRES_PASSWORD="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
    -e POSTGRES_DB="$_PGUP_DB" \
    -v "$new_vol:/var/lib/postgresql" \
    "$new_img" >/dev/null
  _pgup_wait_ready "$old_c"
  _pgup_wait_ready "$new_c"

  _pgup_log "Copying roles"
  # The superuser already exists in the new cluster; everything else about
  # it (attributes, password) comes from the ALTER ROLE that follows.
  # The other roles come across whole, including rmm_app's LOGIN and
  # password hash (the server logs in as it; the entrypoint re-applies both
  # from RMM_APP_DB_PASSWORD on every start anyway).
  docker exec "$old_c" pg_dumpall -U "$_PGUP_USER" --globals-only \
    | grep -vx "CREATE ROLE ${_PGUP_USER};" \
    | docker exec -i "$new_c" psql -U "$_PGUP_USER" -d postgres -Xq -v ON_ERROR_STOP=1 >/dev/null

  dbs_raw="$(docker exec "$old_c" psql -U "$_PGUP_USER" -d postgres -XAt -c \
    "SELECT datname FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres' ORDER BY 1")"
  [[ -n "$dbs_raw" ]] && mapfile -t dbs <<<"$dbs_raw"

  # Recreate each database from its dump (--create) so its owner,
  # encoding, settings and grants come across too.
  docker exec "$new_c" psql -U "$_PGUP_USER" -d postgres -Xq -v ON_ERROR_STOP=1 \
    -c "DROP DATABASE IF EXISTS \"$_PGUP_DB\""
  for db in "${dbs[@]}"; do
    _pgup_log "Copying database $db"
    docker exec "$old_c" pg_dump -U "$_PGUP_USER" -Fc --create "$db" \
      | docker exec -i "$new_c" pg_restore -U "$_PGUP_USER" -d postgres --create --exit-on-error
  done

  _pgup_log "Checking row counts"
  _pgup_row_counts "$old_c" "${dbs[@]}" >"$counts/old"
  _pgup_row_counts "$new_c" "${dbs[@]}" >"$counts/new"
  [[ -s "$counts/old" ]] || { echo "no tables found in the old cluster" >&2; exit 1; }
  if ! diff "$counts/old" "$counts/new" >&2; then
    echo "row counts differ (< old, > new)" >&2
    exit 1
  fi
  _pgup_log "$(wc -l <"$counts/old") tables match"
  docker exec "$new_c" psql -U "$_PGUP_USER" -d postgres -Xq -c CHECKPOINT
  docker stop "$new_c" >/dev/null
}

pg_upgrade_if_needed() {  # pg_upgrade_if_needed COMPOSE_FILE
  local file="${1:-docker-compose.prod.yml}"
  local project new_img new_major old_major old_vol new_vol

  project="$(docker compose -f "$file" config 2>/dev/null | sed -n 's/^name: //p' | head -1)"
  if [[ -z "$project" ]]; then
    _pgup_err "could not work out the compose project name from $file"
    return 1
  fi
  old_vol="${project}_pgdata"
  new_vol="${project}_postgres"

  docker volume inspect "$old_vol" >/dev/null 2>&1 || return 0

  new_img="$(docker compose -f "$file" config --images 2>/dev/null | grep -E '(^|/)postgres:' | head -1)"
  if [[ -z "$new_img" ]]; then
    _pgup_err "no postgres image found in $file"
    return 1
  fi
  docker image inspect "$new_img" >/dev/null 2>&1 || docker pull -q "$new_img" >/dev/null || return 1
  new_major="$(docker image inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$new_img" | sed -n 's/^PG_MAJOR=//p')"

  old_major="$(docker run --rm --entrypoint cat -v "$old_vol:/old:ro" "$new_img" /old/PG_VERSION 2>/dev/null || true)"
  [[ -n "$old_major" ]] || return 0   # old volume holds no cluster

  if docker volume inspect "$new_vol" >/dev/null 2>&1; then
    if docker run --rm --entrypoint test -v "$new_vol:/new:ro" "$new_img" -f "/new/$new_major/docker/PG_VERSION"; then
      return 0   # already migrated; the old volume is the backup
    fi
  fi

  if [[ "$old_major" == "$new_major" ]]; then
    _pgup_err "$old_vol already holds Postgres $old_major data but $new_vol is empty."
    _pgup_err "Not touching anything; move the data by hand."
    return 1
  fi

  _pgup_log "Upgrading Postgres $old_major -> $new_major ($old_vol -> $new_vol)"
  _pgup_log "The stack is stopped while the data is copied."

  local old_c="${project}-pgupgrade-old" new_c="${project}-pgupgrade-new"
  docker rm -f "$old_c" "$new_c" >/dev/null 2>&1 || true

  docker compose -f "$file" stop || return 1

  # A volume left by an earlier, failed attempt has no PG_VERSION (checked
  # above), so it holds nothing worth keeping.
  docker volume rm "$new_vol" >/dev/null 2>&1 || true
  # Label it as compose would, so compose adopts it without a warning.
  docker volume create \
    --label "com.docker.compose.project=$project" \
    --label "com.docker.compose.volume=postgres" \
    "$new_vol" >/dev/null || return 1

  # The copy runs as a separate bash process rather than a subshell: when the
  # caller wrote `pg_upgrade_if_needed ... || die`, bash ignores set -e in this
  # function and in any subshell of it, so a failed step would not stop the copy.
  if ! bash "$_PGUP_SELF" --copy "$old_vol" "$new_vol" "$new_img" "$old_major" "$old_c" "$new_c"; then
    docker volume rm "$new_vol" >/dev/null 2>&1 || true
    _pgup_err "Upgrade failed. $old_vol is unchanged and still holds all your data."
    _pgup_err "Fix the cause and run this again, or go back to the previous release"
    _pgup_err "(Postgres $old_major) and start the stack."
    return 1
  fi

  _pgup_log "Postgres $new_major is ready in $new_vol."
  _pgup_log "The old data is kept in $old_vol as a backup. Once you are happy, remove it with:"
  _pgup_log "  docker volume rm $old_vol"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  set -euo pipefail
  if [[ "${1:-}" == "--copy" ]]; then
    shift
    _pgup_copy "$@"
  else
    pg_upgrade_if_needed "${1:-docker-compose.prod.yml}"
  fi
fi
