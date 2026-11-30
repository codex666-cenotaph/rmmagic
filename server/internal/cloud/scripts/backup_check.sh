# backup_check: can this server reach the backup destination? Opens (or
# creates) a small check repository next to the tenant repositories, which
# proves the path / credentials and write access.
if restic_setup && restic_reachable; then
	cm reachable 1
else
	cm reachable 0
fi
echo "CHECK_OK"
