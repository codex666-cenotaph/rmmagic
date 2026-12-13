#!/bin/sh
# Chooses how nginx listens, at container start (run by the nginx image's
# /docker-entrypoint.sh). With a certificate mounted at
# /etc/nginx/tls/fullchain.pem + privkey.pem, the dashboard, API and agent
# channel are served over HTTPS on 443 and port 80 only redirects (and
# answers ACME HTTP-01 challenges). Without one, everything is served on
# plain HTTP port 80 as before.
set -eu

TLS_DIR=/etc/nginx/tls
OUT=/etc/nginx/rmm
mkdir -p "$OUT"

if [ -s "$TLS_DIR/fullchain.pem" ] && [ -s "$TLS_DIR/privkey.pem" ]; then
  # Port clients use for https://, for the redirect (HTTPS_PORT in .env).
  port="${RMM_HTTPS_PORT:-443}"
  suffix=""
  [ "$port" = "443" ] || suffix=":$port"
  cat >"$OUT/listen.conf" <<CONF
listen 443 ssl;
http2 on;
ssl_certificate     $TLS_DIR/fullchain.pem;
ssl_certificate_key $TLS_DIR/privkey.pem;
ssl_protocols       TLSv1.2 TLSv1.3;
ssl_session_cache   shared:rmm_tls:10m;
ssl_session_timeout 1d;
CONF
  cat >"$OUT/redirect.conf" <<CONF
server {
    listen 80 default_server;
    server_name _;
    include /etc/nginx/rmm/acme.conf;
    location = /nginx-health { access_log off; default_type text/plain; return 200 "ok\n"; }
    location / { return 301 https://\$host$suffix\$request_uri; }
}
CONF
  echo "rmm-tls: certificate found in $TLS_DIR, serving HTTPS on 443 (port 80 redirects)"
else
  echo "listen 80 default_server;" >"$OUT/listen.conf"
  : >"$OUT/redirect.conf"
  echo "rmm-tls: WARNING no certificate in $TLS_DIR (fullchain.pem, privkey.pem): serving plain HTTP on port 80." \
       "Agents refuse plain-HTTP servers unless enrolled with --allow-insecure."
fi
