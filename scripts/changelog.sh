#!/usr/bin/env bash
#
# changelog.sh — write the change list the portal shows under its version
# (user menu → version → Changes) to server/internal/changelog/data/
# changes.json, which the server binary embeds.
#
# The Docker build context has no .git, so whatever builds the server image
# runs this first: build-images.yml, deploy.sh --build and redeploy.sh
# --build. Without it the server still builds; the page then says the build
# carries no change list.
#
# Usage: scripts/changelog.sh [OUT]   (CHANGELOG_LIMIT commits, default 500)
#
# Each commit (merges left out) is labelled with the release tags of the
# first release that contains it; commits after the newest tag have none
# ("in this build, not in a release yet").
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
out=${1:-server/internal/changelog/data/changes.json}
limit=${CHANGELOG_LIMIT:-500}

# Release boundaries, newest first: one per tagged commit, with every
# release tag on that commit (a nightly promoted to beta carries both).
declare -a bound_sha=() bound_tags=()
while read -r tag; do
  sha=$(git rev-list -n 1 "$tag")
  found=""
  for i in "${!bound_sha[@]}"; do
    if [[ ${bound_sha[$i]} == "$sha" ]]; then
      bound_tags[i]="${bound_tags[$i]} $tag"
      found=1
      break
    fi
  done
  if [[ -z $found ]]; then
    bound_sha+=("$sha")
    bound_tags+=("$tag")
  fi
done < <(git tag --merged HEAD --list 'v[0-9]*' --sort=-creatordate \
  | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+(-(beta\.[0-9]+|nightly\.[0-9]{8}(\.[0-9]+)?))?$' || true)

# json_tags "a b" → ["a","b"] (tag names are plain [A-Za-z0-9.-]).
json_tags() {
  local t s="" first=1
  for t in $1; do
    [[ -n $first ]] || s+=","
    s+="\"$t\""
    first=""
  done
  printf '[%s]' "$s"
}

# emit RANGE... RELEASES-JSON MAX prints up to MAX commits of the range as
# JSON objects, each preceded by a comma.
emit() {
  local rel=$1 max=$2
  shift 2
  git log --no-merges -n "$max" --format='%H%x1f%h%x1f%aI%x1f%an%x1f%s%x1f%b%x1e' "$@" -- |
    awk -v rel="$rel" '
      BEGIN { RS = "\036"; FS = "\037" }
      function esc(s) {
        gsub(/\\/, "\\\\", s); gsub(/"/, "\\\"", s)
        gsub(/\t/, "\\t", s); gsub(/\r/, "", s); gsub(/\n/, "\\n", s)
        gsub(/[\001-\037]/, "", s)
        return s
      }
      NF >= 6 {
        sub(/^\n+/, "", $1)
        # The body without trailers that only say who or what wrote it.
        n = split($6, lines, "\n"); body = ""
        for (i = 1; i <= n; i++)
          if (lines[i] !~ /^(Co-Authored-By|Co-authored-by|Signed-off-by|Claude-Session):/)
            body = body lines[i] "\n"
        sub(/\n+$/, "", body); sub(/^\n+/, "", body)
        printf ",{\"hash\":\"%s\",\"short\":\"%s\",\"date\":\"%s\",\"author\":\"%s\",\"subject\":\"%s\",\"body\":\"%s\",\"releases\":%s}\n",
          $1, $2, $3, esc($4), esc($5), esc(body), rel
      }'
}

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
{
  # Not released yet: after the newest release boundary.
  if ((${#bound_sha[@]} > 0)); then
    emit '[]' "$limit" HEAD "^${bound_sha[0]}"
  else
    emit '[]' "$limit" HEAD
  fi
  for i in "${!bound_sha[@]}"; do
    args=("${bound_sha[$i]}")
    if ((i + 1 < ${#bound_sha[@]})); then args+=("^${bound_sha[$((i + 1))]}"); fi
    emit "$(json_tags "${bound_tags[$i]}")" "$limit" "${args[@]}"
  done
} | head -n "$limit" >"$tmp"

mkdir -p "$(dirname "$out")"
{
  printf '{"head":"%s","generated_at":"%s","commits":[' \
    "$(git rev-parse HEAD)" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  sed '1s/^,//' "$tmp"
  printf ']}\n'
} >"$out"
echo "changelog: $(grep -c '^' "$tmp" || true) commits → $out" >&2
