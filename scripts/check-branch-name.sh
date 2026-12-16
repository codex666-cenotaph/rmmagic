#!/usr/bin/env bash
#
# check-branch-name.sh HEAD_BRANCH BASE_BRANCH [VERSION]
#
# Checks a pull request's branch name against the convention in
# docs/RELEASING.md ("Branch names"):
#   feature|fix|chore|docs/X.Y.Z/topic   into main
#   hotfix/X.Y.Z/topic                   into release/X.Y
# X.Y.Z should be the VERSION the change ships in (default: the VERSION
# file in the current directory, i.e. the pull request's merge result).
#
# Exit 0: fine (warnings are printed as GitHub annotations). Exit 1: the
# name doesn't follow the convention.

set -uo pipefail

HEAD="${1:?head branch}"; BASE="${2:?base branch}"
VERSION="${3:-$(tr -d ' \t\r\n' < VERSION 2>/dev/null)}"

note()  { echo "::notice::$*"; }
warn()  { echo "::warning::$*"; }
fail()  { echo "::error::$*"; exit 1; }

case "$HEAD" in
  claude/*)
    fail "Branch '$HEAD' was named by a Claude Code session. Sessions must push to a <type>/<version>/<topic> branch instead (CLAUDE.md), e.g. $([ "${BASE%%/*}" = release ] && echo hotfix || echo feature)/$VERSION/<topic>. To rename this one: git branch -m <new-name>, push it and open the pull request again." ;;
  dependabot/*|renovate/*)
    exit 0 ;;
  release/*)
    # A release branch merged back into main (bringing hotfixes along).
    [ "$BASE" = main ] || warn "$HEAD is normally only merged into main."
    exit 0 ;;
esac

re='^(feature|fix|chore|docs|hotfix)/([0-9]+\.[0-9]+\.[0-9]+)/[a-z0-9][a-z0-9._-]*$'
if [[ ! "$HEAD" =~ $re ]]; then
  fail "Branch '$HEAD' doesn't follow <type>/<version>/<topic>, e.g. feature/$VERSION/customer-reports. Types: feature, fix, chore, docs (into main), hotfix (into release/X.Y). Create branches with scripts/new-branch.sh; to rename this one: git branch -m <new-name>, push it and open the pull request again."
fi
type="${BASH_REMATCH[1]}"; ver="${BASH_REMATCH[2]}"

if [ "$type" = hotfix ]; then
  [[ "$BASE" == release/* ]] || fail "hotfix branches go into a release/X.Y branch, not $BASE. For main use fix/$VERSION/<topic>."
  [ "release/${ver%.*}" = "$BASE" ] || fail "$HEAD is for ${ver%.*}.x but targets $BASE."
else
  [ "$BASE" = main ] || warn "$type branches normally go into main, not $BASE."
fi

if [ -n "$VERSION" ] && [ "$ver" != "$VERSION" ]; then
  warn "$HEAD is named for $ver, but this change will ship in $VERSION (VERSION file). Fine to merge; the name is only a label."
fi
echo "Branch name OK: $HEAD → $BASE (ships in ${VERSION:-?})"
