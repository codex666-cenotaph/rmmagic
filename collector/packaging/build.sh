#!/usr/bin/env bash
#
# build.sh — build static rmmcollector binaries (linux amd64/arm64) and
# package them as .deb/.rpm.
#
# Usage:
#   collector/packaging/build.sh [--targets "linux/amd64"] [--bin-only]
#
# Env overrides: VERSION, TARGETS, DIST (default collector/packaging/dist)
# Requires: go, and (unless --bin-only) nfpm
#   go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest
set -euo pipefail

PKG_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MOD_DIR="$(cd "$PKG_DIR/.." && pwd)"
REPO_ROOT="$(cd "$MOD_DIR/.." && pwd)"
TARGETS="${TARGETS:-linux/amd64 linux/arm64}"
DIST="${DIST:-$PKG_DIR/dist}"
BIN_ONLY=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --targets)  TARGETS="$2"; shift 2 ;;
    --bin-only) BIN_ONLY=1; shift ;;
    -h|--help)  sed -n '2,12p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31mERROR\033[0m %s\n' "$*" >&2; exit 1; }
command -v go >/dev/null || die "go toolchain not found in PATH"
[[ "$BIN_ONLY" == 1 ]] || command -v nfpm >/dev/null || die "nfpm not found (or pass --bin-only)"

if [[ -z "${VERSION:-}" ]]; then
  raw="$(git -C "$REPO_ROOT" describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)"
  raw="${raw#v}"
  if [[ "$raw" =~ ^[0-9]+\.[0-9]+ ]]; then VERSION="$raw"; else VERSION="0.0.0-$raw"; fi
fi
COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
VPKG="github.com/codex666-cenotaph/rmmagic/shared/version"
LDFLAGS="-s -w -X ${VPKG}.Version=${VERSION} -X ${VPKG}.Commit=${COMMIT}"

rm -rf "$DIST"; mkdir -p "$DIST"
log "Version ${VERSION} (commit ${COMMIT}); targets: ${TARGETS}"
for target in $TARGETS; do
  goos="${target%/*}"; goarch="${target#*/}"
  [[ "$goos" == linux ]] || die "rmmcollector is Linux-only (got $target)"
  out="$DIST/rmmcollector-${goos}-${goarch}"
  log "Building rmmcollector for ${goos}/${goarch}"
  ( cd "$MOD_DIR" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/rmmcollector )
  [[ "$BIN_ONLY" == 1 ]] && continue
  mkdir -p "$PKG_DIR/.staging"
  cp "$out" "$PKG_DIR/.staging/rmmcollector"
  for packager in deb rpm; do
    log "Packaging .${packager} for ${goarch}"
    ( cd "$PKG_DIR" && PKG_VERSION="$VERSION" PKG_ARCH="$goarch" \
        nfpm package --config nfpm.yaml --packager "$packager" --target "$DIST" )
  done
  rm -rf "$PKG_DIR/.staging"
done
log "Artifacts in $DIST:"
ls -1 "$DIST"
