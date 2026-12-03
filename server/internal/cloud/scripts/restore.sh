# restore: replace a tenant's stack with a restic snapshot. Runs before
# provision.sh (in the same task), which rewrites the stack for this
# server, runs the template's pre-start hook (e.g. loads the database dump
# the snapshot carries) and starts it.
#
# The snapshot is restored next to the stack first; the current folder is
# only swapped out once that worked, and kept until the end so a failed
# restore leaves the tenant as it was.
NAME=$(param NAME)
P=$(param DATA_PATH)
SNAP=$(param SNAPSHOT)
HOST_TAG=$(param HOST_TAG)
safe_tenant_path "$P" "$NAME"
case "$SNAP" in "" | *[!0-9a-f]*) die "bad snapshot id" ;; esac

restic_setup || die "could not set up restic"
restic_reachable || die "backup destination unreachable"

# The snapshot may come from another server (different data root).
SRC=$(rs snapshots --json "$SNAP" 2>/dev/null | sed -n 's/.*"paths":\["\([^"]*\)".*/\1/p' | head -n 1)
[ -n "$SRC" ] || die "snapshot $SNAP not found in $RESTIC_REPOSITORY"
case "$SRC" in /*/*) ;; *) die "unexpected snapshot path $SRC" ;; esac
echo "==> Restoring snapshot ${SNAP:0:8} (taken from $SRC)"

STAGE="$P.restore-$$"
rm -rf -- "$STAGE"
mkdir -p "$STAGE"
on_exit "rm -rf -- '$STAGE'"
rs restore "$SNAP" --target "$STAGE" 2>&1 | tail -n 5
[ -d "$STAGE$SRC" ] || die "restore produced no data"

if [ -f "$P/docker-compose.yml" ]; then
	echo "==> Stopping the current stack"
	(cd "$P" && docker compose down --remove-orphans 2>&1) || true
fi
OLD="$P.pre-restore"
rm -rf -- "$OLD"
[ -d "$P" ] && mv -- "$P" "$OLD"
# Until provisioning finishes (RESTORE_DONE), a failure puts the old
# folder back.
on_exit '[ "${RESTORE_DONE:-0}" = 1 ] || [ ! -d "$OLD" ] || { echo "==> Restore failed: putting the previous stack back"; (cd "$P" 2>/dev/null && docker compose down --remove-orphans >/dev/null 2>&1); rm -rf -- "$P"; mv -- "$OLD" "$P"; (cd "$P" && docker compose up -d >/dev/null 2>&1); }'
mv -- "$STAGE$SRC" "$P" || { [ -d "$OLD" ] && mv -- "$OLD" "$P"; die "could not move the restored files into place"; }
# Old data goes only once provisioning (appended below) has succeeded.
# Folders a running stack's snapshot left out (the template's backup
# excludes, e.g. a database it dumped instead) start empty; the
# template's pre-start hook loads the dump.
for d in $(param BACKUP_EXCLUDES); do
	case "$d" in /* | *..*) die "refusing unsafe backup exclude: $d" ;; esac
	mkdir -p "$P/$d"
done
chmod 755 "$P"
echo "Files restored."
cm restored "$SNAP"
RESTORE_OLD="$OLD"
# provision.sh follows.
