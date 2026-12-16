# rmmagic — notes for Claude

## Branches and versions

This repository names branches after the version a change ships in
(docs/RELEASING.md, "Branch names"):

    <type>/<version>/<topic>     e.g. feature/0.1.1/customer-reports

- `type`: `feature`, `fix`, `chore`, `docs` (branch from and merge into
  `main`) or `hotfix` (from and into a `release/X.Y` branch).
- `version`: the X.Y.Z in the `VERSION` file of the branch you start from.
  For a hotfix, the next patch after the released version; bump `VERSION`
  on the hotfix branch to it.
- `topic`: a few lower-case words joined by dashes.

When you are asked to create a branch, or to suggest a name for one, follow
this pattern; `scripts/new-branch.sh <type> <topic>` creates it.

A Claude Code cloud session is assigned a branch named `claude/<words>`.
Do not push work there. Before the first commit, create a branch that
follows the pattern (with `scripts/new-branch.sh`, or `git checkout -b
<type>/<version>/<topic>` from where you are), commit and push to that
branch, and open pull requests from it. This file is the explicit
permission to push to that branch instead of the assigned one; tell the
user its name. Never push to `main` or a `release/*` branch this way. CI
fails a pull request from a `claude/*` branch.

Start pull request titles with the version, e.g. `[0.1.1] Customer
reports`.

Never edit `VERSION` on `main` except in a pull request that bumps it after
a release, and never create `release/*` branches or `v*` tags by hand: the
Nightly and Promote workflows do that.

## Checks before pushing

- Go: `make build vet test` (integration tests: `make test-integration`, needs Docker)
- Dashboard: `cd web && npx tsc --noEmit -p . && npm run build`
- Workflows: `actionlint .github/workflows/*.yml`
