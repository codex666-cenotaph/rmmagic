#!/usr/bin/env bash
#
# new-branch.sh — start a branch named after the version it is for
# (docs/RELEASING.md, "Branch names").
#
#   scripts/new-branch.sh feature reports          → feature/0.1.1/reports  (from main)
#   scripts/new-branch.sh fix alert-scope          → fix/0.1.1/alert-scope  (from main)
#   scripts/new-branch.sh hotfix login-crash       → hotfix/0.1.2/login-crash
#                                                    (from the newest release/X.Y;
#                                                    bumps VERSION to the next patch)
#   scripts/new-branch.sh hotfix login-crash release/0.1
#
# Types: feature, fix, chore, docs (from main) and hotfix (from release/X.Y).
# The version is the one in VERSION on the branch it starts from: the
# version the change will ship in.

set -euo pipefail

TYPES="feature fix chore docs hotfix"
usage() { sed -n '2,15p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit "${1:-0}"; }
die() { printf '\033[1;31mERROR\033[0m %s\n' "$*" >&2; exit 1; }
log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }

[[ "${1:-}" == -h || "${1:-}" == --help ]] && usage
[[ $# -ge 2 && $# -le 3 ]] || usage 2
TYPE="$1"; TOPIC="$2"; BASE="${3:-}"
[[ " $TYPES " == *" $TYPE "* ]] || die "type must be one of: $TYPES"

# Topic: lower case, words joined by dashes ("Login crash" → login-crash).
TOPIC=$(printf '%s' "$TOPIC" | tr '[:upper:]' '[:lower:]' | sed -E 's/[^a-z0-9._-]+/-/g; s/^-+|-+$//g')
[[ -n "$TOPIC" ]] || die "topic is empty"

cd "$(git rev-parse --show-toplevel)"
source deploy/lib/release-tags.sh
[[ -z "$(git status --porcelain --untracked-files=no)" ]] || die "commit or stash your changes first"

git fetch --quiet --tags origin
if [[ "$TYPE" == hotfix ]]; then
  if [[ -z "$BASE" ]]; then
    BASE=$(git ls-remote --heads origin 'release/*' | sed 's|.*refs/heads/||' | sort -V | tail -n1)
    [[ -n "$BASE" ]] || die "no release/X.Y branch yet: hotfixes start from a released version"
  fi
  [[ "$BASE" == release/* ]] || die "hotfixes start from a release/X.Y branch, not $BASE"
else
  BASE="${BASE:-main}"
fi
git fetch --quiet origin "$BASE" || die "can't fetch $BASE from origin"

VERSION=$(git show "FETCH_HEAD:VERSION" | tr -d ' \t\r\n')
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "VERSION on $BASE is '$VERSION', not X.Y.Z"
BUMP=""
if tag_exists "v$VERSION"; then
  if [[ "$TYPE" == hotfix ]]; then
    IFS=. read -r ma mi pa <<<"$VERSION"
    VERSION="$ma.$mi.$((pa + 1))"; BUMP=1
  else
    die "v$VERSION is already released; bump VERSION on $BASE first (docs/RELEASING.md)"
  fi
fi

BRANCH="$TYPE/$VERSION/$TOPIC"
git rev-parse -q --verify "refs/heads/$BRANCH" >/dev/null && die "$BRANCH already exists"
git checkout --quiet -b "$BRANCH" FETCH_HEAD
log "Created $BRANCH from $BASE"
if [[ -n "$BUMP" ]]; then
  printf '%s\n' "$VERSION" > VERSION
  git commit --quiet -m "Start $VERSION (hotfix)" VERSION
  log "VERSION set to $VERSION (committed)"
fi
echo "  Push it with: git push -u origin $BRANCH"
echo "  Then open a pull request into $BASE."
