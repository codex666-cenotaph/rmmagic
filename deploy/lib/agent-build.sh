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

# rmmkey ARGS...: run the repository's key tool (shared/cmd/rmmkey: hybrid
# Ed25519 + ML-DSA-65 update keys, docs/CRYPTO.md) with the Go toolchain
# when the host has one, else in the golang image the server build uses
# anyway. The private key only ever travels on stdin.
rmmkey() {
  local root
  root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
  if command -v go >/dev/null 2>&1; then
    (cd "$root/shared" && GOWORK=off go run ./cmd/rmmkey "$@")
  elif command -v docker >/dev/null 2>&1; then
    docker run --rm -i -v "$root/shared:/src:ro" -w /src \
      -e GOWORK=off -e GOCACHE=/tmp/gocache -e GOPATH=/tmp/gopath \
      golang:1.27-alpine go run ./cmd/rmmkey "$@"
  else
    printf '\033[1;31mERROR\033[0m %s\n' "neither go nor docker found: cannot run rmmkey" >&2
    return 1
  fi
}

# Public half of a hybrid update-signing key (base64 or PEM, as `rmmkey
# generate` prints it), as the base64 the agent embeds.
update_public_key() {
  printf '%s' "$1" | rmmkey public
}

# is_classical_update_key KEY: true for an Ed25519 key in one of the forms
# this variable held before the switch to hybrid keys (PKCS#8 PEM, base64
# PKCS#8 DER, base64 raw seed or key).
is_classical_update_key() {
  local k="$1" n
  [[ "$k" == *"-----BEGIN PRIVATE KEY-----"* ]] && return 0
  [[ "$k" == *"-----BEGIN"* ]] && return 1
  n=$(printf '%s' "$k" | base64 -d 2>/dev/null | wc -c)
  [[ "$n" == 48 || "$n" == 32 || "$n" == 64 ]]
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
  if is_classical_update_key "$key"; then
    printf '\033[1;31mERROR\033[0m %s\n' "RMM_UPDATE_SIGNING_KEY is a classical Ed25519 key; agents now verify only hybrid Ed25519 + ML-DSA-65 signatures. Generate a new one (deploy.sh replaces it for you, or: (cd shared && go run ./cmd/rmmkey generate)) and store it in .env" >&2
    return 1
  fi
  if ! TRUSTED_UPDATE_KEYS=$(update_public_key "$key") || [[ -z "$TRUSTED_UPDATE_KEYS" ]]; then
    TRUSTED_UPDATE_KEYS=""
    printf '\033[1;31mERROR\033[0m %s\n' "RMM_UPDATE_SIGNING_KEY is not a valid hybrid update key (rmmkey generate)" >&2
    return 1
  fi
  export TRUSTED_UPDATE_KEYS
}
