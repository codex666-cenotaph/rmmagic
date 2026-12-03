# migrate_revoke (target server): end a migration that did not complete.
# Revokes the one-off transfer key and, with PURGE=1, removes what the
# migration left in the target folder — but only a folder carrying this
# migration's marker, never an unrelated stack.
NAME=$(param NAME)
P=$(param DATA_PATH)
ID=$(param MIGRATION_ID)
safe_tenant_path "$P" "$NAME"
# Pre-flight: verify what the test copy delivered and that the tenant
# fits, before the scratch folder goes.
if [ -n "$(param VERIFY_SHA)" ]; then
	got=$(sha256sum "$P/rmmagic-test.bin" 2>/dev/null | awk '{print $1}')
	owner=$(stat -c %u "$P/rmmagic-owner.txt" 2>/dev/null)
	if [ "$got" != "$(param VERIFY_SHA)" ]; then
		check integrity fail "Copy integrity" "the test payload arrived ${got:+corrupted}${got:-missing}"
	elif [ "$owner" != 33 ]; then
		check integrity warn "Copy integrity" "content intact, but file ownership was not preserved (uid ${owner:-?} instead of 33)"
	else
		check integrity ok "Copy integrity" "checksum and file ownership preserved"
	fi
fi
if [ -n "$(param NEED_KB)" ]; then
	need=$(param NEED_KB)
	free=$(df -Pk "$(existing_ancestor "$(param CHECK_PATH)")" 2>/dev/null | awk 'NR==2{print $4}')
	want=$((need + need / 10 + 1048576))  # +10% and 1 GB for images/growth
	if [ -z "$free" ]; then
		check disk warn "Disk space" "could not read free space at $(param CHECK_PATH)"
	elif [ "$free" -lt "$need" ]; then
		check disk fail "Disk space" "needs $(human_kb "$need"), only $(human_kb "$free") free"
	elif [ "$free" -lt "$want" ]; then
		check disk warn "Disk space" "$(human_kb "$free") free for $(human_kb "$need"): tight"
	else
		check disk ok "Disk space" "$(human_kb "$free") free for $(human_kb "$need")"
	fi
fi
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
		[ -n "$(param VERIFY_SHA)" ] && check cleanup ok "Clean-up" "transfer key revoked, test folder removed"
	else
		echo "Leaving $P in place (not created by this migration)"
	fi
fi
echo "REVOKE_OK"
