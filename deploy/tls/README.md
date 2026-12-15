# TLS certificate for the web container

`docker-compose.prod.yml` mounts this folder into the `web` (nginx)
container. When it holds

- `fullchain.pem`: the certificate followed by its intermediates, and
- `privkey.pem`: the private key,

nginx serves the dashboard, the API and the agent channel over HTTPS on
port 443. Port 80 then only redirects to HTTPS and answers ACME HTTP-01
challenges from `acme/`. Without them nginx serves plain HTTP on port 80.
Agents refuse a plain-HTTP server unless they were enrolled with
`--allow-insecure`.

TLS 1.2 is limited to ECDHE with AES-GCM or ChaCha20-Poly1305, TLS 1.3
is always on, and session tickets are off (`web/nginx/40-rmm-tls.sh`).

Everything in this folder except this file is gitignored.

## Publishing 443

Set these in `.env` (or `deploy/rmmagic.env` for `deploy/redeploy.sh`).
`deploy.sh` writes them when you choose HTTPS:

```sh
HTTPS_BIND=0.0.0.0
HTTPS_PORT=443
RMM_COOKIE_SECURE=true
```

Without them, port 443 is only bound to `127.0.0.1:8443`, so an install
whose own reverse proxy already holds 443 keeps starting.

## Let's Encrypt (certbot, webroot)

The stack must already be running. Port 80 must be reachable from the
internet under the name you request:

```sh
certbot certonly --webroot -w deploy/tls/acme -d rmm.example.com
cp -L /etc/letsencrypt/live/rmm.example.com/fullchain.pem deploy/tls/
cp -L /etc/letsencrypt/live/rmm.example.com/privkey.pem deploy/tls/
docker compose -f docker-compose.prod.yml up -d --force-recreate web
```

For renewals, copy the files again in a certbot deploy hook and reload
nginx. A reload is enough once TLS is on:

```sh
docker compose -f docker-compose.prod.yml exec web nginx -s reload
```

The first switch from plain HTTP to TLS needs the `--force-recreate`,
because the listener is chosen when the container starts.

## Own certificate or a reverse proxy in front

Any certificate works: copy it here under the two names above. If TLS
ends at your own reverse proxy instead, leave this folder empty. Set
`RMM_COOKIE_SECURE=true` and send HSTS from that proxy. It must pass
WebSocket upgrades on `/agent/v1/connect` and allow an idle time of at
least one hour.

## Self-signed certificate

`deploy.sh` creates a self-signed certificate if you choose HTTPS and
none is here, so the dashboard works over HTTPS straight away. Agents
verify the server certificate against the system trust store, so they
cannot enroll against a self-signed certificate. Replace it with a real
one (above) before you enroll devices.
