#!/bin/sh
set -e

# RMM_DATABASE_URL is the owner (migration) connection. The server itself
# logs in as the restricted RMM_APP_ROLE (rmm_app) with RMM_APP_DB_PASSWORD,
# so row-level security binds every query it runs; see
# server/cmd/rmmserver/dbrole.go.
if [ -z "$RMM_DATABASE_URL" ]; then
  echo "ERROR: RMM_DATABASE_URL is required" >&2
  exit 1
fi

# Databases that ran the CloudManager branch before its migrations were
# renumbered get their recorded version rewound (no-op otherwise).
/app/rmmserver fix-migration-history

echo "Running database migrations..."
migrate -path /app/migrations -database "$RMM_DATABASE_URL" up

# Let the app role log in with RMM_APP_DB_PASSWORD (idempotent; warns and
# does nothing when the password is not set).
/app/rmmserver provision-app-role

echo "Starting rmmserver..."
exec /app/rmmserver "$@"
