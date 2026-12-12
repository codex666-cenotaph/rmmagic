# reconfigure: tell a running stack how users reach it now (a new host
# name, its server joined or left a cluster): rewrites .env with the
# deploy parameters (URL_<KEY>, PUBLIC_URL, PUBLIC_DOMAINS,
# TRUSTED_PROXIES, ...) and runs the template's post-install hook again.
# Nothing is pulled; services are only recreated when the address the
# ports are published on (BIND_ADDR) or the customer and link values
# (CUSTOMER_*, LINK_*) changed, and then only those whose configuration
# uses them.
#
# Inputs: the same as provision.sh (only NAME, DATA_PATH, PUBLIC_HOST,
# ADMIN_EMAIL, VAR_*, SECRET_*, ENV_SECRETS and POST_INSTALL_B64 are used).
NAME=$(param NAME)
P=$(param DATA_PATH)
safe_tenant_path "$P" "$NAME"
[ -f "$P/docker-compose.yml" ] || die "no stack at $P"
[ -f "$P/.env" ] || die "no .env at $P"

old_bind=$(sed -n "s/^BIND_ADDR='\(.*\)'$/\1/p" "$P/.env" | head -n 1)
old_links=$(grep -E '^(LINK|CUSTOMER)_' "$P/.env" | sort || true)
BIND=$(bind_addr)
echo "==> Updating $P/.env"
umask 077
tmp="$P/.env.rmmagic-new"
{
	printf "COMPOSE_PROJECT_NAME='%s'\n" "$NAME"
	printf "TENANT='%s'\n" "$NAME"
	printf "PUBLIC_HOST='%s'\n" "$(param PUBLIC_HOST)"
	printf "ADMIN_EMAIL='%s'\n" "$(param ADMIN_EMAIL)"
	[ -n "$BIND" ] && printf "BIND_ADDR='%s'\n" "$BIND"
	for v in $(compgen -A variable RMM_PARAM_VAR_ || true); do
		printf "%s='%s'\n" "${v#RMM_PARAM_VAR_}" "${!v}"
	done
	for key in $(param ENV_SECRETS); do
		printf "%s='%s'\n" "$key" "$(param "SECRET_$key")"
	done
} >"$tmp" || die "could not write .env"
chmod 600 "$tmp"
mv -f "$tmp" "$P/.env"
umask 022
# A new bind address moves the published ports: recreate the services
# whose ports changed (compose leaves the others running).
if [ "$old_bind" != "$BIND" ] && grep -q 'BIND_ADDR' "$P/docker-compose.yml"; then
	echo "==> Publishing tenant ports on ${BIND:-every address}"
	(cd "$P" && docker compose up -d 2>&1) || die "could not move the tenant ports to ${BIND:-every address}"
elif [ "$old_links" != "$(grep -E '^(LINK|CUSTOMER)_' "$P/.env" | sort)" ]; then
	# compose recreates only the services whose resolved config changed.
	echo "==> Applying changed links and customer settings"
	(cd "$P" && docker compose up -d 2>&1) || die "could not apply the changed links"
fi
echo "Public URL: $(param VAR_PUBLIC_URL)"
echo "Host names: $(param VAR_PUBLIC_DOMAINS)"

if [ -z "$(param POST_INSTALL_B64)" ]; then
	cm post_install none
	echo "RECONFIGURED_OK"
	exit 0
fi
HOOK_SECRETS=1
run_hook "$P" post-install "$(param POST_INSTALL_B64)" || die "the post-install hook failed"
cm post_install ok
echo "RECONFIGURED_OK"
