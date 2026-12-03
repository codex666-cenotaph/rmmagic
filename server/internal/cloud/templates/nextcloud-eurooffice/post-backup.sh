# Runs after every backup attempt of a running stack.
rm -rf -- db-dump
if docker compose exec -T -u www-data nextcloud php occ maintenance:mode --off >/dev/null 2>&1; then
	echo "==> Nextcloud maintenance mode off"
else
	echo "WARNING: could not switch Nextcloud maintenance mode off"
fi
