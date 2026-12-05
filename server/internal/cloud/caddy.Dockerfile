# Cluster proxy image: Caddy with the acme-dns DNS provider (DNS-01 for
# customers' own domains) and S3 certificate storage with locking (shared
# by a cluster's proxies), plus keepalived for the cluster's floating IP.
# Built by CI and, when it can't be pulled or is out of date, on the proxy
# server itself (proxy_sync); both label it rmmagic.build=<hash of this
# file> so proxies can tell a current image from an old one.
ARG CADDY_VERSION=2.11
FROM caddy:${CADDY_VERSION}-builder AS build
RUN xcaddy build \
	--with github.com/caddy-dns/acmedns \
	--with github.com/techknowlogick/certmagic-s3@v1.5.0

FROM caddy:${CADDY_VERSION}
RUN apk add --no-cache keepalived
COPY --from=build /usr/bin/caddy /usr/bin/caddy
RUN caddy list-modules | grep -q '^dns.providers.acmedns$' && \
	caddy list-modules | grep -q '^caddy.storage.s3$' && \
	keepalived --version
