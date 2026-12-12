# Wait for Nextcloud to finish installing, then wire Euro-Office into it.
# Runs in the tenant folder after `docker compose up`; every template
# variable, port and generated secret is in the environment.
NC="docker compose exec -T -u www-data nextcloud php occ"
echo "==> Waiting for Nextcloud to finish installing"
ready=0
for _ in $(seq 1 120); do
	if $NC status --output=json 2>/dev/null | grep -q '"installed":true'; then ready=1; break; fi
	sleep 5
done
if [ "$ready" != 1 ]; then
	echo "WARNING: Nextcloud did not report installed within 10 minutes; skipping Euro-Office wiring"
	exit 1
fi

echo "==> Configuring Nextcloud"
fail=0
# How users reach the stack (set by the server on every deploy): the
# cluster proxy's https URLs, or http://<server>:<port> without a cluster.
NC_URL=${URL_NC_PORT:-http://$PUBLIC_HOST:$NC_PORT}
OO_URL=${URL_OO_PORT:-http://$PUBLIC_HOST:$OO_PORT}
# Trusted domains: every address users may reach this server by - the
# host names the cluster proxy serves, the configured public host, the
# server's own host names and its IPv4 addresses - so opening Nextcloud by
# IP or short name doesn't hit "Access through untrusted domain".
# Rewritten on every (re)deploy. "nextcloud" is how the document server
# reaches Nextcloud internally.
domains="localhost nextcloud ${PUBLIC_DOMAINS:-} $PUBLIC_HOST $(hostname 2>/dev/null) $(hostname -f 2>/dev/null)"
for ip in $(hostname -I 2>/dev/null); do
	case "$ip" in *:*) ;; *) domains="$domains $ip" ;; esac  # IPv4 only
done
$NC config:system:delete trusted_domains >/dev/null 2>&1 || true
i=0
for d in $(printf '%s\n' $domains | awk 'NF && !seen[$0]++'); do
	$NC config:system:set trusted_domains "$i" --value="$d" >/dev/null || fail=1
	i=$((i + 1))
done
echo "Trusted domains: $(printf '%s\n' $domains | awk 'NF && !seen[$0]++' | paste -sd' ')"
$NC config:system:set overwrite.cli.url --value="$NC_URL" || fail=1
# Behind the cluster proxy: trust its X-Forwarded-* headers (client
# address, https) and build https links; direct access keeps http.
$NC config:system:delete trusted_proxies >/dev/null 2>&1 || true
i=0
for p in ${TRUSTED_PROXIES:-}; do
	addrs=$p
	case "$p" in *[!0-9.:]*) addrs=$(getent ahosts "$p" 2>/dev/null | awk '{print $1}' | sort -u) ;; esac
	for a in $addrs; do
		$NC config:system:set trusted_proxies "$i" --value="$a" >/dev/null || fail=1
		i=$((i + 1))
	done
done
if [ "${PUBLIC_SCHEME:-http}" = https ]; then
	$NC config:system:set overwriteprotocol --value=https || fail=1
else
	$NC config:system:delete overwriteprotocol >/dev/null 2>&1 || true
fi
$NC user:setting admin settings email "$ADMIN_EMAIL" || true
if $NC app:enable onlyoffice 2>/dev/null; then
	echo "onlyoffice app enabled"
elif $NC app:install onlyoffice 2>&1; then
	echo "onlyoffice app installed from store"
else
	echo "WARNING: could not enable or install the onlyoffice app"
	fail=1
fi
# jwt_header must match JWT_HEADER on the Euro-Office container.
# Browsers load the editor from the public URL; server-to-server traffic
# stays on the stack's Docker network (service names), so it doesn't
# depend on the server resolving or reaching its own public address.
$NC config:app:set onlyoffice DocumentServerUrl --value="$OO_URL/" || fail=1
$NC config:app:set onlyoffice DocumentServerInternalUrl --value="http://onlyoffice/" || fail=1
$NC config:app:set onlyoffice StorageUrl --value="http://nextcloud/" || fail=1
$NC config:app:set onlyoffice jwt_secret --value="$JWT_SECRET" >/dev/null || fail=1
$NC config:app:set onlyoffice jwt_header --value=Authorization || fail=1
$NC config:app:set onlyoffice sameTab --value=true || true
$NC config:app:set onlyoffice enableSharing --value=true || true
# Single sign-on: with Single sign-on linked to a tenant of the same
# customer that provides OpenID Connect (e.g. the built-in Keycloak), log
# in through it ("Log in with SSO"; local accounts keep working). The
# server gives both ends the client ID and secret, and Keycloak registers
# this Nextcloud as a client. Unlinking removes the login provider.
if [ "${LINK_SSO_ENABLED:-0}" = 1 ] && [ -n "${LINK_SSO_URL:-}" ] && [ -n "${LINK_SSO_CLIENT_SECRET:-}" ]; then
	if $NC app:enable user_oidc >/dev/null 2>&1 || $NC app:install user_oidc >/dev/null 2>&1; then
		discovery="$LINK_SSO_URL/realms/${LINK_SSO_REALM:-main}/.well-known/openid-configuration"
		if $NC user_oidc:provider SSO --clientid="$LINK_SSO_CLIENT_ID" --clientsecret="$LINK_SSO_CLIENT_SECRET" \
			--discoveryuri="$discovery" --unique-uid=0 --mapping-uid=preferred_username \
			--mapping-display-name=name --mapping-email=email >/dev/null; then
			echo "Single sign-on through ${LINK_SSO_TENANT:-the linked tenant}: $discovery"
		else
			echo "WARNING: could not configure single sign-on"
			fail=1
		fi
	else
		echo "WARNING: could not enable or install the user_oidc app for single sign-on"
		fail=1
	fi
elif [ "$($NC config:app:get user_oidc enabled 2>/dev/null)" = yes ]; then
	$NC user_oidc:provider:delete SSO --force >/dev/null 2>&1 && echo "Single sign-on removed"
fi
if [ "$fail" != 0 ]; then
	echo "WARNING: some Nextcloud / Euro-Office settings could not be applied"
	exit 1
fi
echo "Euro-Office integrated into Nextcloud."
