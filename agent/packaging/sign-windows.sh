#!/bin/sh
#
# sign-windows.sh — Authenticode-sign Windows agent binaries with a code
# signing certificate held in Azure Key Vault (the same certificate/app setup
# ScreenConnect's "Configure Azure Certificate" uses).
#
# Signing happens inside Key Vault: jsign sends only the file digest to the
# vault's sign operation, so the private key never leaves the vault (HSM-held
# keys, as GlobalSign requires, work). POSIX sh so it runs in the Alpine
# image builder and on CI runners.
#
# Usage: sign-windows.sh FILE.exe [FILE.exe ...]
#
# Configuration (environment):
#   CODESIGN_AZURE_VAULT          Key Vault name or URL (https://NAME.vault.azure.net)
#   CODESIGN_AZURE_CERT           certificate name in the vault
#   CODESIGN_AZURE_TENANT_ID      Entra ID tenant of the app registration
#   CODESIGN_AZURE_CLIENT_ID      app (client) ID
#   CODESIGN_AZURE_CLIENT_SECRET  client secret, or
#   CODESIGN_AZURE_CLIENT_SECRET_FILE  file containing it (BuildKit secret)
#   JSIGN_JAR                     path to jsign-<version>.jar
# Optional:
#   CODESIGN_TSA_URL     RFC 3161 timestamp server (default: GlobalSign's);
#                        "none" disables timestamping (signatures then expire
#                        with the certificate — not for releases)
#   CODESIGN_CHAIN_FILE  PEM with the full chain (leaf first) to embed instead
#                        of only the leaf the vault returns
#   CODESIGN_NAME        program name in the signature (default: rmmagic agent)
#   CODESIGN_URL         program URL in the signature
#   AZURE_AUTHORITY_HOST Entra ID endpoint (default https://login.microsoftonline.com;
#                        set for sovereign clouds)
#
# With CODESIGN_AZURE_VAULT unset the script does nothing (exit 0), so builds
# without signing configured keep working and ship an unsigned .exe.
#
# The app registration needs certificate "get" and key "sign" on the vault
# (RBAC: Key Vault Certificate User + Key Vault Crypto User).

set -eu

log() { printf '==> %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

[ "$#" -gt 0 ] || die "usage: $0 FILE.exe [FILE.exe ...]"

if [ -z "${CODESIGN_AZURE_VAULT:-}" ]; then
  log "Windows code signing not configured (CODESIGN_AZURE_VAULT unset); leaving agent unsigned"
  exit 0
fi

secret="${CODESIGN_AZURE_CLIENT_SECRET:-}"
if [ -z "$secret" ] && [ -n "${CODESIGN_AZURE_CLIENT_SECRET_FILE:-}" ] && [ -s "$CODESIGN_AZURE_CLIENT_SECRET_FILE" ]; then
  # Command substitution drops a trailing newline from the file.
  secret="$(cat "$CODESIGN_AZURE_CLIENT_SECRET_FILE")"
fi

missing=""
[ -n "${CODESIGN_AZURE_CERT:-}" ] || missing="$missing CODESIGN_AZURE_CERT"
[ -n "${CODESIGN_AZURE_TENANT_ID:-}" ] || missing="$missing CODESIGN_AZURE_TENANT_ID"
[ -n "${CODESIGN_AZURE_CLIENT_ID:-}" ] || missing="$missing CODESIGN_AZURE_CLIENT_ID"
[ -n "$secret" ] || missing="$missing CODESIGN_AZURE_CLIENT_SECRET"
[ -n "${JSIGN_JAR:-}" ] && [ -f "${JSIGN_JAR:-}" ] || missing="$missing JSIGN_JAR"
[ -z "$missing" ] || die "Windows code signing is partly configured; missing:$missing"
command -v java >/dev/null 2>&1 || die "java not found (needed for jsign)"
command -v curl >/dev/null 2>&1 || die "curl not found"

authority="${AZURE_AUTHORITY_HOST:-https://login.microsoftonline.com}"
tsa="${CODESIGN_TSA_URL:-http://timestamp.globalsign.com/tsa/r6advanced1}"

# --- access token (OAuth2 client credentials) -------------------------------
# The secret goes in on stdin, never on a command line.
log "Requesting Key Vault access token for app $CODESIGN_AZURE_CLIENT_ID"
resp="$(printf '%s' "$secret" | curl -sS -X POST \
  "${authority%/}/${CODESIGN_AZURE_TENANT_ID}/oauth2/v2.0/token" \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode "grant_type=client_credentials" \
  --data-urlencode "client_id=${CODESIGN_AZURE_CLIENT_ID}" \
  --data-urlencode "scope=https://vault.azure.net/.default" \
  --data-urlencode "client_secret@-" \
  -w '\n%{http_code}')" || die "token request failed (network?)"
status="$(printf '%s\n' "$resp" | tail -n 1)"
body="$(printf '%s\n' "$resp" | sed '$d')"
token="$(printf '%s' "$body" | sed -n 's/.*"access_token" *: *"\([^"]*\)".*/\1/p')"
if [ "$status" != 200 ] || [ -z "$token" ]; then
  reason="$(printf '%s' "$body" | sed -n 's/.*"error_description" *: *"\([^"]*\)".*/\1/p')"
  die "could not get an access token (HTTP $status): ${reason:-$body}"
fi
unset secret
CODESIGN_AZURE_TOKEN="$token"
export CODESIGN_AZURE_TOKEN

# --- sign ---------------------------------------------------------------------
for f in "$@"; do
  [ -f "$f" ] || die "no such file: $f"
  before="$(wc -c <"$f")"
  log "Signing $(basename "$f") with $CODESIGN_AZURE_CERT from $CODESIGN_AZURE_VAULT"
  set -- --storetype AZUREKEYVAULT \
    --keystore "$CODESIGN_AZURE_VAULT" \
    --storepass env:CODESIGN_AZURE_TOKEN \
    --alias "$CODESIGN_AZURE_CERT" \
    --alg SHA-256 \
    --name "${CODESIGN_NAME:-rmmagic agent}" \
    --replace
  [ -n "${CODESIGN_URL:-}" ] && set -- "$@" --url "$CODESIGN_URL"
  [ -n "${CODESIGN_CHAIN_FILE:-}" ] && set -- "$@" --certfile "$CODESIGN_CHAIN_FILE"
  if [ "$tsa" != none ]; then
    set -- "$@" --tsaurl "$tsa" --tsmode RFC3161 --tsretries 5 --tsretrywait 5
  fi
  java -jar "$JSIGN_JAR" "$@" "$f" || die "jsign failed for $f"
  after="$(wc -c <"$f")"
  # An Authenticode signature is appended to the PE; an unchanged size means
  # nothing was written.
  [ "$after" -gt "$before" ] || die "$f was not modified by signing"
  log "Signed $(basename "$f") ($before -> $after bytes)"
done
