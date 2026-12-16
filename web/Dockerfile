FROM node:26-alpine AS builder

WORKDIR /web

COPY web/package.json web/package-lock.json ./
RUN npm ci

COPY web/ ./
RUN npm run build

# Hardware collector (rmmcollector), published at /install/ with
# install-collector.sh so a collector host needs nothing but curl. Built
# from shared/ and collector/ only (the module's replace directive).
FROM golang:1.27-alpine AS collector
ARG AGENT_VERSION=0.0.0-dev
ARG AGENT_COMMIT=unknown
WORKDIR /build
COPY shared/ ./shared/
COPY collector/ ./collector/
RUN set -eu; mkdir -p /out; cd collector; \
    VPKG=github.com/codex666-cenotaph/rmmagic/shared/version; \
    for arch in amd64 arm64; do \
      GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
        -ldflags "-s -w -X $VPKG.Version=$AGENT_VERSION -X $VPKG.Commit=$AGENT_COMMIT" \
        -o /out/rmmcollector-linux-$arch ./cmd/rmmcollector; \
    done; \
    cp packaging/rmmcollector.service packaging/rmmcollector.default /out/; \
    cd /out && sha256sum rmmcollector-linux-* > SHA256SUMS.collector

FROM nginx:alpine

COPY --from=builder /web/dist /usr/share/nginx/html
COPY web/nginx.conf /etc/nginx/conf.d/default.conf
COPY web/nginx/security-headers.conf /etc/nginx/snippets/security-headers.conf
COPY web/nginx/acme.conf /etc/nginx/rmm/acme.conf
# Picks plain HTTP or TLS at start, depending on whether a certificate is
# mounted at /etc/nginx/tls (docker-compose.prod.yml: ./deploy/tls).
COPY --chmod=0755 web/nginx/40-rmm-tls.sh /docker-entrypoint.d/40-rmm-tls.sh
# openssl: 40-rmm-tls.sh reads the served certificate's key type and
# signature algorithm for Settings → Post-quantum status. Which TLS groups
# nginx can offer is asked of nginx itself (nginx -t), not of this CLI.
# The tls-headers.conf written here is replaced at start by the script.
RUN apk add --no-cache openssl \
 && mkdir -p /var/www/acme /etc/nginx/tls \
 && echo "listen 80 default_server;" > /etc/nginx/rmm/listen.conf \
 && : > /etc/nginx/rmm/redirect.conf \
 && printf '%s\n' 'proxy_set_header X-RMM-TLS-Protocol $rmm_tls_protocol;' \
      'proxy_set_header X-RMM-TLS-Cipher $rmm_tls_cipher;' \
      'proxy_set_header X-RMM-TLS-Group $rmm_tls_group;' \
      'proxy_set_header X-RMM-Front-TLS "";' > /etc/nginx/rmm/tls-headers.conf
# Agent install scripts, published at /install/ for one-command installs.
COPY deploy/install-agent.sh deploy/install-agent.ps1 /usr/share/nginx/html/install/
COPY deploy/install-collector.sh /usr/share/nginx/html/install/
COPY --from=collector /out/ /usr/share/nginx/html/install/

EXPOSE 80 443

# 127.0.0.1, not localhost: in current alpine images localhost resolves to
# ::1 first, but nginx.conf listens on IPv4 only, so the check would fail.
# /nginx-health answers on port 80 with and without TLS (no redirect).
HEALTHCHECK --interval=10s --timeout=3s \
  CMD wget -qO- http://127.0.0.1/nginx-health || exit 1
