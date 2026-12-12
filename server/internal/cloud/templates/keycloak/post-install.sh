# Keycloak: make sure the customer's realm exists and has an OpenID
# Connect client for every tenant linked to this one (e.g. a Nextcloud
# whose Single sign-on is linked here). The server passes those as
# LINKED_OIDC_CLIENTS, one "client-id url secret" line each; the same
# secret reaches the linked tenant, so neither end is configured by hand.
# Runs after every (re)deploy and whenever the links change.
KC="docker compose exec -T keycloak /opt/keycloak/bin/kcadm.sh"
REALM=${REALM:-main}
echo "==> Waiting for Keycloak"
ready=0
for _ in $(seq 1 90); do
	if $KC config credentials --server http://localhost:8080 --realm master --user admin \
		--password "$ADMIN_PASSWORD" >/dev/null 2>&1; then
		ready=1
		break
	fi
	sleep 5
done
if [ "$ready" != 1 ]; then
	echo "WARNING: could not log in to Keycloak within 7.5 minutes; realm and clients not configured"
	exit 1
fi

fail=0
if $KC get "realms/$REALM" >/dev/null 2>&1; then
	echo "Realm $REALM exists"
else
	if $KC create realms -s "realm=$REALM" -s enabled=true -s "displayName=${CUSTOMER_NAME:-$REALM}" >/dev/null; then
		echo "Created realm $REALM"
	else
		echo "WARNING: could not create realm $REALM"
		fail=1
	fi
fi
# Without the cluster proxy users arrive over plain http.
if [ "${PUBLIC_SCHEME:-http}" = https ]; then
	$KC update "realms/$REALM" -s sslRequired=EXTERNAL >/dev/null 2>&1 || true
else
	echo "Served over http (no cluster proxy): allowing logins without https"
	$KC update "realms/$REALM" -s sslRequired=NONE >/dev/null 2>&1 || true
	$KC update realms/master -s sslRequired=NONE >/dev/null 2>&1 || true
fi

n=0
while read -r cid url secret; do
	[ -n "$cid" ] && [ -n "$url" ] && [ -n "$secret" ] || continue
	case "$cid" in *[!a-z0-9-]*) echo "WARNING: skipping client $cid"; continue ;; esac
	case "$url" in http://* | https://*) ;; *) echo "WARNING: skipping $cid (no URL)"; continue ;; esac
	case "$url$secret" in *[\"\\\ \']*) echo "WARNING: skipping $cid"; continue ;; esac
	id=$($KC get clients -r "$REALM" -q "clientId=$cid" --fields id --format csv --noquotes 2>/dev/null | head -n 1 | tr -d '\r')
	set -- -s "clientId=$cid" -s enabled=true -s protocol=openid-connect -s publicClient=false \
		-s clientAuthenticatorType=client-secret -s "secret=$secret" -s standardFlowEnabled=true \
		-s directAccessGrantsEnabled=false -s "rootUrl=$url" -s "redirectUris=[\"$url/*\"]" \
		-s "webOrigins=[\"$url\"]" -s "attributes.\"post.logout.redirect.uris\"=$url/*" \
		-s 'attributes."rmmagic.managed"=true'
	if [ -n "$id" ]; then
		if $KC update "clients/$id" -r "$REALM" "$@" >/dev/null; then echo "Updated client $cid ($url)"; else fail=1; fi
	else
		if $KC create clients -r "$REALM" "$@" >/dev/null; then echo "Created client $cid ($url)"; else fail=1; fi
	fi
	n=$((n + 1))
done <<<"${LINKED_OIDC_CLIENTS:-}"
echo "Linked tenants: $n"
echo "Sign-in: ${PUBLIC_URL}/realms/$REALM/account"

if [ "$fail" != 0 ]; then
	echo "WARNING: some Keycloak settings could not be applied"
	exit 1
fi
