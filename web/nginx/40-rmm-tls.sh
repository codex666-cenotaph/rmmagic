#!/bin/sh
# Chooses how nginx listens, at container start (run by the nginx image's
# /docker-entrypoint.sh). With a certificate mounted at
# /etc/nginx/tls/fullchain.pem + privkey.pem, the dashboard, API and agent
# channel are served over HTTPS on 443 and port 80 only redirects (and
# answers ACME HTTP-01 challenges). Without one, everything is served on
# plain HTTP port 80 as before.
#
# TLS policy (docs/CRYPTO.md, "TLS"): TLS 1.3 only. Key exchange: the
# hybrid post-quantum group X25519MLKEM768 first, then X25519 and P-256 —
# but only if the OpenSSL nginx is linked against knows X25519MLKEM768
# (OpenSSL 3.5 or newer). Naming a group OpenSSL does not know makes
# nginx refuse to start, so this script asks nginx itself: it runs
# `nginx -t` on a throw-away config with the hybrid group list and falls
# back to the classical list if that fails. The outcome is passed to the
# server on every proxied request (X-RMM-Front-TLS, see rmm/tls-headers.conf)
# for Settings → Post-quantum status, and logged.
#
# Paths can be overridden for testing outside the container.
set -eu

TLS_DIR=${RMM_TLS_DIR:-/etc/nginx/tls}
OUT=${RMM_NGINX_OUT:-/etc/nginx/rmm}
NGINX=${RMM_NGINX_BIN:-nginx}
OPENSSL=${RMM_OPENSSL_BIN:-openssl}
HYBRID_GROUPS="X25519MLKEM768:X25519:prime256v1"
CLASSICAL_GROUPS="X25519:prime256v1"
mkdir -p "$OUT"

# fact VALUE: one header-safe value (no ';', quotes, backslashes or
# control characters; at most 160 characters).
fact() { printf '%s' "$1" | tr -d '";\\\000-\037' | cut -c1-160; }

# The OpenSSL nginx runs with: "running with" when it differs from the
# build, else "built with".
nginx_openssl() {
  v=$("$NGINX" -V 2>&1 | sed -n 's/^.*running with \(OpenSSL [^ ]* [^(]*\).*$/\1/p' | head -n1)
  [ -n "$v" ] || v=$("$NGINX" -V 2>&1 | sed -n 's/^built with \(OpenSSL [^ ]*\( [0-9]* [A-Za-z]* [0-9]*\)\{0,1\}\).*$/\1/p' | head -n1)
  [ -n "$v" ] || v=$("$NGINX" -V 2>&1 | sed -n 's/^built with \(.*\)$/\1/p' | head -n1)
  printf '%s' "$v"
}

# groups_supported LIST: does nginx (its linked OpenSSL) accept LIST? The
# throw-away config names "user root" so the check does not depend on the
# image's default worker user existing; -t starts no workers. On failure
# nginx's own message is left in $GROUPS_ERR for the log.
GROUPS_ERR=""
groups_supported() {
  tmp=$(mktemp -d)
  cat >"$tmp/nginx.conf" <<CONF
user root;
pid $tmp/nginx.pid;
error_log $tmp/error.log;
events {}
http {
    access_log off;
    client_body_temp_path $tmp; proxy_temp_path $tmp; fastcgi_temp_path $tmp; uwsgi_temp_path $tmp; scgi_temp_path $tmp;
    server {
        listen 127.0.0.1:1 ssl;
        ssl_certificate     $TLS_DIR/fullchain.pem;
        ssl_certificate_key $TLS_DIR/privkey.pem;
        ssl_protocols       TLSv1.3;
        ssl_ecdh_curve      $1;
    }
}
CONF
  if out=$("$NGINX" -t -q -c "$tmp/nginx.conf" -e "$tmp/error.log" 2>&1); then
    rm -rf "$tmp"; return 0
  fi
  GROUPS_ERR=$(printf '%s' "$out" | grep -v 'test failed' | head -n 3 | tr '\n' ' ')
  rm -rf "$tmp"; return 1
}

# Certificate facts (key type, signature algorithm, issuer, expiry), when
# the openssl CLI is available.
cert_facts() {
  command -v "$OPENSSL" >/dev/null 2>&1 || return 0
  text=$("$OPENSSL" x509 -in "$TLS_DIR/fullchain.pem" -noout -text 2>/dev/null) || return 0
  alg=$(printf '%s\n' "$text" | sed -n 's/^ *Public Key Algorithm: *//p' | head -n1)
  bits=$(printf '%s\n' "$text" | sed -n 's/^ *Public-Key: *(\([0-9]*\) bit).*/\1/p' | head -n1)
  curve=$(printf '%s\n' "$text" | sed -n 's/^ *NIST CURVE: *//p' | head -n1)
  case "$alg" in
    rsaEncryption) key="RSA ${bits}" ;;
    id-ecPublicKey) key="EC ${curve:-${bits} bit}" ;;
    ED25519) key="Ed25519" ;;
    *) key="$alg" ;;
  esac
  sig=$(printf '%s\n' "$text" | sed -n 's/^ *Signature Algorithm: *//p' | head -n1)
  issuer=$("$OPENSSL" x509 -in "$TLS_DIR/fullchain.pem" -noout -issuer -nameopt RFC2253 2>/dev/null | sed 's/^issuer= *//')
  until=$("$OPENSSL" x509 -in "$TLS_DIR/fullchain.pem" -noout -enddate 2>/dev/null | sed 's/^notAfter=//')
  printf '; cert_key=%s; cert_sig=%s; cert_issuer=%s; cert_not_after=%s' \
    "$(fact "$key")" "$(fact "$sig")" "$(fact "$(printf '%s' "$issuer" | tr ',' ' ')")" "$(fact "$until")"
}

if [ -s "$TLS_DIR/fullchain.pem" ] && [ -s "$TLS_DIR/privkey.pem" ]; then
  # Port clients use for https://, for the redirect (HTTPS_PORT in .env).
  port="${RMM_HTTPS_PORT:-443}"
  suffix=""
  [ "$port" = "443" ] || suffix=":$port"

  if groups_supported "$HYBRID_GROUPS"; then
    groups=$HYBRID_GROUPS; hybrid=available
    echo "rmm-tls: key exchange $groups (hybrid post-quantum X25519MLKEM768 offered first)"
  else
    groups=$CLASSICAL_GROUPS; hybrid=unavailable
    echo "rmm-tls: WARNING the OpenSSL nginx uses ($(nginx_openssl)) has no X25519MLKEM768:" \
         "key exchange stays classical ($groups). Update the web image (OpenSSL 3.5 or newer)." \
         "nginx -t said: $GROUPS_ERR"
  fi

  cat >"$OUT/listen.conf" <<CONF
listen 443 ssl;
http2 on;
ssl_certificate     $TLS_DIR/fullchain.pem;
ssl_certificate_key $TLS_DIR/privkey.pem;
# TLS 1.3 only: every suite is AEAD with forward secrecy, and the
# key exchange can be the hybrid post-quantum X25519MLKEM768. Clients
# choose the cipher (they know their hardware: AES-NI or ChaCha20).
ssl_protocols       TLSv1.3;
ssl_prefer_server_ciphers off;
# Key exchange groups, hybrid first when this OpenSSL has it (decided by
# 40-rmm-tls.sh at start: "$hybrid").
ssl_ecdh_curve      $groups;
# Session tickets reuse one ticket key for the container's lifetime, which
# would undo forward secrecy; the session cache resumes sessions instead.
ssl_session_tickets off;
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
  facts="tls=on; protocols=TLSv1.3; groups=$(fact "$groups"); hybrid=$hybrid; openssl=$(fact "$(nginx_openssl)")$(cert_facts)"
  echo "rmm-tls: certificate found in $TLS_DIR, serving HTTPS on 443 (port 80 redirects)"
else
  echo "listen 80 default_server;" >"$OUT/listen.conf"
  : >"$OUT/redirect.conf"
  facts="tls=off; openssl=$(fact "$(nginx_openssl)")"
  echo "rmm-tls: WARNING no certificate in $TLS_DIR (fullchain.pem, privkey.pem): serving plain HTTP on port 80." \
       "Agents refuse plain-HTTP servers unless enrolled with --allow-insecure."
fi

# Headers every proxied location sends the server (included by nginx.conf):
# what this connection negotiated with the client, and the facts above.
# proxy_set_header replaces any copy a client sent; the server believes
# them only from a trusted proxy (RMM_TRUSTED_PROXIES).
cat >"$OUT/tls-headers.conf" <<CONF
proxy_set_header X-RMM-TLS-Protocol \$rmm_tls_protocol;
proxy_set_header X-RMM-TLS-Cipher   \$rmm_tls_cipher;
proxy_set_header X-RMM-TLS-Group    \$rmm_tls_group;
proxy_set_header X-RMM-Front-TLS    "$facts";
CONF
echo "rmm-tls: $facts"
