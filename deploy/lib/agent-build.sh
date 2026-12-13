# shellcheck shell=bash
#
# Shared by deploy.sh and deploy/redeploy.sh: the build arguments for the
# agent binaries compiled into the server image. Both scripts must set
# these whenever they build images, otherwise the bundled agents
#   - carry the default version "0.0.0-dev", and
#   - don't trust RMM_UPDATE_SIGNING_KEY, so the server refuses to register
#     them on startup ("bundled agents not registered: they do not trust
#     RMM_UPDATE_SIGNING_KEY") and Agent Updates keeps offering whatever
#     agent was registered last — the server updates, the agents never do.
#
# Usage: source this file, then call export_agent_build_args before
# `docker compose ... build`.

# shellcheck source=release-tags.sh
source "$(dirname "${BASH_SOURCE[0]}")/release-tags.sh"

# Version stamped into the bundled agents (docs/RELEASING.md):
#   - the release tag on this exact commit ("0.1.1", "0.1.1-beta.2",
#     "0.1.1-nightly.20261213"), else
#   - git describe from the nearest release tag ("0.1.1-nightly.20261213-3-gabc1234"), else
#   - the VERSION file plus commit count and hash ("0.1.1-dev-57-g2c4c811").
# Dirty trees get a timestamp so each rebuild registers as a new release
# instead of colliding.
agent_version() {
  local raw="" dirty=""
  [[ -n "$(git status --porcelain --untracked-files=no 2>/dev/null)" ]] && dirty=1
  [[ -z "$dirty" ]] && raw=$(exact_release_tag HEAD)
  [[ -z "$raw" ]] && raw=$(git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null || true)
  if [[ -z "$raw" ]]; then
    raw="$(repo_version 2>/dev/null || echo 0.0.0)-dev-$(git rev-list --count HEAD 2>/dev/null || echo 0)-g$(git rev-parse --short HEAD 2>/dev/null || echo 0)"
    [[ -n "$dirty" ]] && raw="${raw}-dirty"
  fi
  raw="${raw#v}"
  [[ "$raw" =~ ^[0-9]+\.[0-9]+ ]] || raw="0.0.0-$raw"
  [[ "$raw" == *-dirty ]] && raw="${raw}.$(date -u +%Y%m%d%H%M%S)"
  printf '%s' "$raw"
}

# Public half of an Ed25519 update-signing key (PEM, or base64 PKCS#8
# DER as deploy.sh generates), as the raw base64 the agent embeds.
update_public_key() {
  local k="$1"
  if [[ "$k" == *"-----BEGIN"* ]]; then
    printf '%b' "$k" | openssl pkey -pubout -outform DER
  else
    printf '%s' "$k" | base64 -d | openssl pkey -inform DER -pubout -outform DER
  fi | tail -c 32 | base64 | tr -d '\n'
}

# export_agent_build_args sets AGENT_VERSION, AGENT_COMMIT and
# TRUSTED_UPDATE_KEYS for docker-compose.build.yml. RMM_UPDATE_SIGNING_KEY
# is taken from the environment; when unset it is read from ./.env, the
# file Docker Compose itself loads for the running server — so the agents
# always trust the key the server will sign them with. Returns non-zero
# (after a warning) if the key is missing or invalid; the build can still
# proceed, but the bundled agents won't be registered.
export_agent_build_args() {
  AGENT_VERSION=$(agent_version)
  AGENT_COMMIT=$(git rev-parse --short HEAD 2>/dev/null || echo unknown)
  export AGENT_VERSION AGENT_COMMIT

  local key="${RMM_UPDATE_SIGNING_KEY:-}"
  if [[ -z "$key" && -f .env ]]; then
    key=$( (set -a; # shellcheck disable=SC1091
            source ./.env >/dev/null 2>&1; printf '%s' "${RMM_UPDATE_SIGNING_KEY:-}") )
  fi
  TRUSTED_UPDATE_KEYS=""
  export TRUSTED_UPDATE_KEYS
  if [[ -z "$key" ]]; then
    printf '\033[1;33mWARN\033[0m %s\n' "RMM_UPDATE_SIGNING_KEY is not set: the bundled agents (${AGENT_VERSION}) will refuse updates and won't be registered as a release" >&2
    return 1
  fi
  if ! command -v openssl >/dev/null 2>&1; then
    printf '\033[1;33mWARN\033[0m %s\n' "openssl not found: can't derive the update public key; bundled agents won't be registered" >&2
    return 1
  fi
  if ! TRUSTED_UPDATE_KEYS=$(update_public_key "$key") || [[ -z "$TRUSTED_UPDATE_KEYS" ]]; then
    TRUSTED_UPDATE_KEYS=""
    printf '\033[1;31mERROR\033[0m %s\n' "RMM_UPDATE_SIGNING_KEY is not a valid Ed25519 key" >&2
    return 1
  fi
  export TRUSTED_UPDATE_KEYS
}
