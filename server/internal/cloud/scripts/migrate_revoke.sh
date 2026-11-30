# migrate_revoke (target server): end a migration that did not complete.
# Revokes the one-off transfer key and, with PURGE=1, removes what the
# migration left in the target folder — but only a folder carrying this
# migration's marker, never an unrelated stack.
NAME=$(param NAME)
P=$(param DATA_PATH)
ID=$(param MIGRATION_ID)
safe_tenant_path "$P" "$NAME"
revoke_migration_key "$ID"
# Failed transfer: what this server's sshd said about the source's logins.
if [ -n "$(param SSHD_LOG_SINCE)" ]; then
	sshd_log_since "$(param SSHD_LOG_SINCE)" | while IFS= read -r l; do
		echo "sshd: $l"
		cm sshd_log "$l"
	done
fi
if [ "$(param PURGE)" = 1 ] && [ -d "$P" ]; then
	if [ "$(cat "$P/.rmmagic-migration" 2>/dev/null)" = "$ID" ]; then
		echo "Removing the partial copy at $P"
		if [ -f "$P/docker-compose.yml" ]; then
			(cd "$P" && docker compose down -v --remove-orphans 2>&1) || true
		fi
		rm -rf -- "$P"
	else
		echo "Leaving $P in place (not created by this migration)"
	fi
fi
echo "REVOKE_OK"
