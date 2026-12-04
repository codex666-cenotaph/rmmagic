# Cluster proxy image: Caddy with the acme-dns DNS provider, so customers
# can authorize certificates with a one-time _acme-challenge CNAME
# (DNS-01) besides the default HTTP-01. Run on a cluster's proxy server by
# the proxy_sync cloud task (server/internal/cloud/scripts/proxy_sync.sh).
ARG CADDY_VERSION=2.10
FROM caddy:${CADDY_VERSION}-builder AS build
RUN xcaddy build --with github.com/caddy-dns/acmedns

FROM caddy:${CADDY_VERSION}
COPY --from=build /usr/bin/caddy /usr/bin/caddy
RUN caddy list-modules | grep -q '^dns.providers.acmedns$'
