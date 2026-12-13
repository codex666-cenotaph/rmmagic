# shellcheck shell=bash
#
# Release tags and channels (docs/RELEASING.md). Shared by the Nightly and
# Promote workflows and by deploy/redeploy.sh --channel.
#
#   vX.Y.Z-nightly.YYYYMMDD[.N]   nightly build of main (test instance)
#   vX.Y.Z-beta.N                 promoted nightly, for beta sites
#   vX.Y.Z                        promoted beta: the release
#
# X.Y.Z comes from the VERSION file of the commit being built.

RELEASE_STABLE_RE='^v[0-9]+\.[0-9]+\.[0-9]+$'
RELEASE_BETA_RE='^v[0-9]+\.[0-9]+\.[0-9]+-beta\.[0-9]+$'
RELEASE_NIGHTLY_RE='^v[0-9]+\.[0-9]+\.[0-9]+-nightly\.[0-9]{8}(\.[0-9]+)?$'

# repo_version prints X.Y.Z from the VERSION file at the top of the checkout.
repo_version() {
  local top v
  top=$(git rev-parse --show-toplevel) || return 1
  v=$(tr -d ' \t\r\n' <"$top/VERSION" 2>/dev/null) || true
  if [[ ! "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "VERSION file must hold X.Y.Z (got '${v}')" >&2
    return 1
  fi
  printf '%s' "$v"
}

# channel_tags CHANNEL lists the tags of one channel (nightly|beta|stable),
# oldest first.
channel_tags() {
  local re
  case "$1" in
    stable)  re=$RELEASE_STABLE_RE ;;
    beta)    re=$RELEASE_BETA_RE ;;
    nightly) re=$RELEASE_NIGHTLY_RE ;;
    *) echo "unknown channel '$1' (nightly, beta or stable)" >&2; return 2 ;;
  esac
  git tag --list 'v*' | grep -E "$re" | sort -V || true
}

newest_tag() { channel_tags "$1" | tail -n1; }

# tag_base v0.1.1-beta.2 → 0.1.1
tag_base() { local t="${1#v}"; printf '%s' "${t%%-*}"; }

# version_gt A B: X.Y.Z A is strictly newer than B.
version_gt() {
  [[ "$1" != "$2" && "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -n1)" == "$1" ]]
}

# latest_tag CHANNEL prints the tag a site following CHANNEL should run.
# Beta sites also take a release once it is newer than the newest beta.
latest_tag() {
  local b s
  case "$1" in
    nightly|stable) newest_tag "$1" ;;
    beta)
      b=$(newest_tag beta); s=$(newest_tag stable)
      if [[ -z "$b" ]]; then printf '%s' "$s"
      elif [[ -z "$s" ]] || version_gt "$(tag_base "$b")" "$(tag_base "$s")"; then printf '%s' "$b"
      else printf '%s' "$s"; fi ;;
    *) channel_tags "$1" ;;  # prints the error
  esac
}

# exact_release_tag REV prints the release tag on commit REV, preferring
# release over beta over nightly when a commit carries several.
exact_release_tag() {
  local tags t re
  tags=$(git tag --points-at "${1:-HEAD}" --list 'v*' 2>/dev/null) || return 0
  for re in "$RELEASE_STABLE_RE" "$RELEASE_BETA_RE" "$RELEASE_NIGHTLY_RE"; do
    t=$(grep -E "$re" <<<"$tags" | sort -V | tail -n1 || true)
    [[ -n "$t" ]] && { printf '%s' "$t"; return 0; }
  done
}

tag_exists() { git rev-parse -q --verify "refs/tags/$1" >/dev/null; }

# next_nightly_tag X.Y.Z → vX.Y.Z-nightly.<today UTC>, with .2, .3… for
# further builds on the same day.
next_nightly_tag() {
  local base n=2
  base="v$1-nightly.$(date -u +%Y%m%d)"
  tag_exists "$base" || { printf '%s' "$base"; return; }
  while tag_exists "$base.$n"; do n=$((n + 1)); done
  printf '%s' "$base.$n"
}

# next_beta_tag X.Y.Z → vX.Y.Z-beta.<N+1>
next_beta_tag() {
  local n
  n=$(git tag --list "v$1-beta.*" | grep -E "$RELEASE_BETA_RE" | sed 's/.*-beta\.//' | sort -n | tail -n1)
  printf 'v%s-beta.%s' "$1" "$(( ${n:-0} + 1 ))"
}
