# Releasing

Every change goes through the same four steps: a pull request into
`main`, a nightly build that the Azure test instance runs, a beta for pilot
sites, and a release for everyone. Each step takes **the exact commit
tested in the step before**, and nothing merged later sneaks in.

```
feature branch ──PR──▶ main ──Nightly (01:17 UTC, if main changed)──▶ v0.1.1-nightly.20261213
                                                                         │ Azure test instance deploys it by itself
                                                    Promote → beta       ▼
                                                                      v0.1.1-beta.1 ──▶ beta sites
                                                    Promote → release    │
                                                                         ▼
                                                                      v0.1.1 ──▶ all sites
                                                                         │
                                                                      release/0.1 ──▶ hotfixes v0.1.2 …
```

## Version numbers

The `VERSION` file on `main` holds the version being worked towards
(`X.Y.Z`). Tags carry it plus the stage:

| Stage | Tag | Images tagged | Agent channel |
|---|---|---|---|
| Nightly | `v0.1.1-nightly.20261213` (a second build that day: `.2`) | `0.1.1-nightly.20261213`, `nightly` | (bundled per server) |
| Beta | `v0.1.1-beta.1`, `-beta.2`, … | `0.1.1-beta.1`, `beta` | `beta` |
| Release | `v0.1.1` | `0.1.1`, `0.1`, `stable`, `latest` | `stable` |
| Any push to `main` | (none) | `main`, `sha-<commit>` | — |

Agents, servers and the dashboard order these as
`dev < nightly < beta < release` for the same X.Y.Z
(`shared/version/compare.go`). A device on `0.1.1-beta.2` is offered
`0.1.1`, and a site moving from nightly to beta is an upgrade, not a
downgrade. Builds without a release tag are stamped
`0.1.1-dev-<commits>-g<hash>`.

The portal shows the running version at the foot of the user menu;
clicking it opens **What's in this version**: the commits behind the
build, newest first, grouped by the release each first shipped in.
`scripts/changelog.sh` writes that list into the server binary
(`server/internal/changelog`) before the image is built; the Build
Images workflow, `deploy.sh --build` and `redeploy.sh --build` run it.
A server built without it shows the page without a list.

Which number to bump: **patch** (0.1.1 → 0.1.2) for fixes, **minor**
(0.1 → 0.2) for new features, **major** for breaking changes to agents,
the API or the deployment.

## Branch names

Branches are named `<type>/<version>/<topic>`. The version is the one the
change will ship in, from `VERSION` on the branch it starts from.

| Type | For | From → into | Example |
|---|---|---|---|
| `feature` | new functionality | `main` | `feature/0.1.1/customer-reports` |
| `fix` | bug fixes | `main` | `fix/0.1.1/alert-scope` |
| `chore` | build, CI, dependencies, refactoring | `main` | `chore/0.1.1/release-channels` |
| `docs` | documentation only | `main` | `docs/0.1.1/api-version` |
| `hotfix` | urgent fix to a released version | `release/X.Y` | `hotfix/0.1.2/login-crash` |
| `release/X.Y` | created by Promote, never by hand | — | `release/0.1` |

Topics are lower case, words joined by dashes. Create branches with:

```sh
scripts/new-branch.sh feature customer-reports     # or: make branch TYPE=feature NAME=customer-reports
scripts/new-branch.sh hotfix login-crash           # from the newest release/X.Y, bumps VERSION
```

Every pull request runs **CI / branch-name**. It fails when a branch
doesn't follow the pattern, or when a hotfix targets the wrong branch. It
only warns when the version in the name no longer matches `VERSION` (for
example after a version bump), because the name is a label and the build
number comes from `VERSION`. Claude Code cloud sessions are assigned a
branch named `claude/…`; `CLAUDE.md` tells them to create and push to a
conventional branch instead, and the check fails a pull request from a
`claude/…` branch.

## Day to day

1. Work on a branch named as above, open a pull request into `main`. CI runs every
   test (`.github/workflows/tests.yml`); merge once it is green.
2. Every night at 01:17 UTC, **Nightly** (`.github/workflows/nightly.yml`)
   checks whether `main` changed. If it did, it runs the tests on that
   commit, publishes images, and tags it `vX.Y.Z-nightly.YYYYMMDD`. To
   build one right away: Actions → Nightly → *Run workflow*.
3. The Azure test instance picks the new nightly up on its next timer run
   (03:30 by default) and deploys it. Test it there.

## Promoting to beta

When a nightly has been tested on Azure:

1. Actions → **Promote** → *Run workflow*.
2. *Promote to*: `beta`. *What to promote*: the nightly tag, e.g.
   `v0.1.1-nightly.20261213` (the list of tags is under Code → Tags).
3. The workflow tests that commit again, waits for approval if the `beta`
   environment requires it, builds `v0.1.1-beta.N`, tags it, and
   publishes the signed agents as a GitHub pre-release. Its summary page
   lists the changes since the previous beta.

Beta sites deploy it on their next timer run. Found a problem? Fix it on
`main`, wait for (or start) a nightly, and promote that one: it becomes
`-beta.2`.

## Promoting to release

When the beta has been accepted:

1. Actions → **Promote** → `release`, *What to promote*: the beta tag,
   e.g. `v0.1.1-beta.2`. Only a beta of the current VERSION is accepted.
2. It produces `v0.1.1`: images `0.1.1`, `0.1`, `stable`, `latest`, a
   GitHub release with the signed agents and generated release notes, and
   a `release/0.1` branch for hotfixes (the first time).
3. **Bump `VERSION` on `main`** with a small PR, e.g. to `0.1.2` or
   `0.2.0`. Until then, Nightly stops with "v0.1.1 is already released".

## Hotfixes

For a fix that must reach production without what is new on `main`:

1. `scripts/new-branch.sh hotfix <topic>` branches from `release/0.1` as
   `hotfix/0.1.2/<topic>` and sets `VERSION` to the next patch (`0.1.2`).
   Fix, open a PR into `release/0.1` and merge it.
2. Promote → `beta`, *What to promote*: `release/0.1` → `v0.1.2-beta.1`.
3. Promote → `release`, `v0.1.2-beta.1` → `v0.1.2`. It only moves
   `stable`/`latest` if 0.1.2 is the newest release.
4. Bring the fix to `main` too (cherry-pick or merge).

## Sites

Every installation follows one channel. It checks out that channel's
newest tag and deploys exactly that version's images
(`deploy/redeploy.sh --channel`), so the compose files and images always
match.

| Site | Channel |
|---|---|
| Azure test instance | `nightly` |
| Pilot / beta sites | `beta` (also takes a release once it is newer than the newest beta) |
| Everyone else | `stable` |

Set it up once on each host, from its checkout of this repository:

```sh
sudo deploy/install-auto-update.sh --channel nightly      # Azure test
sudo deploy/install-auto-update.sh --channel beta  --schedule "Sat 02:00"
sudo deploy/install-auto-update.sh --channel stable --schedule "Sun 02:00"
```

This installs the systemd timer `rmmagic-update`. It runs as the owner of
the checkout, so it uses that user's git and `docker login ghcr.io`
credentials. Each run does nothing unless the channel has a newer version.
It refuses downgrades (databases only migrate forward) and records the
running version in `deploy/.deployed-version`.

```sh
systemctl list-timers rmmagic-update    # next run
sudo systemctl start rmmagic-update     # deploy now
journalctl -u rmmagic-update            # what it did
```

Without the timer: `deploy/redeploy.sh --channel beta`, or set
`RMM_CHANNEL=beta` in the env file and run `deploy/redeploy.sh`.

## One-time GitHub setup

- **Signing key secret.** `RMM_UPDATE_SIGNING_KEY` (Settings → Secrets and
  variables → Actions) signs the agents of every build. It is a hybrid
  Ed25519 + ML-DSA-65 key (docs/CRYPTO.md, "Release signing keys"): a PEM
  block `RMM HYBRID PRIVATE KEY`, or the same key as one base64 line (the
  form `deploy.sh` stores in `.env`; both are accepted everywhere).
  Prebuilt images bundle agents that trust this key, and a server only
  registers them if its own `RMM_UPDATE_SIGNING_KEY` is the same key, so
  use one key for CI and every installation:

  ```sh
  cd shared
  go run ./cmd/rmmkey generate -pem > /tmp/update_key.pem   # once
  go run ./cmd/rmmkey fingerprint < /tmp/update_key.pem     # note it down
  ```

  Paste the contents of the file as the secret, and put the same key into
  each installation's `.env` as `RMM_UPDATE_SIGNING_KEY` (one line:
  `go run ./cmd/rmmkey generate` prints base64; or keep the PEM with
  literal `\n`), then delete the file and keep an offline backup. A
  classical Ed25519 PEM in the secret makes the release and image
  workflows fail with a message that says so; `deploy.sh` replaces a
  classical key in `.env` by itself (the old line is kept in
  `.env.classical-key.bak`).

  **Switching from Ed25519 (0.1.1):** agents built before the switch trust
  only the old Ed25519 key and verify only Ed25519 signatures, so no hybrid
  release reaches them; the test agents are reinstalled and re-enrolled
  instead (docs/CRYPTO.md, "Re-enrolling"). Steps for the owner: generate
  the key as above, replace the `RMM_UPDATE_SIGNING_KEY` repository secret,
  set the same key on the Azure test instance's `.env` (or delete the line
  and let `deploy.sh` generate one — then that instance only registers the
  agents it builds itself), and rebuild.

  To rotate later without a re-install: build agents that trust both the
  old and the new public key (`TRUSTED_UPDATE_KEYS` is a comma-separated
  list), roll that build out signed with the old key, then switch the
  secret to the new key.
- **Protect `main`.** Settings → Branches → add a rule for `main`: *Require a
  pull request before merging* and *Require status checks to pass*. Pick
  the `tests / …` checks.
- **Approvals (optional).** Settings → Environments → create `beta` and
  `release` and add yourself as a required reviewer. Promote then waits
  for your click before it tags anything. GitHub offers this for private
  repositories on paid plans only. Without it, running Promote is the
  approval.
- **Registry access.** If the GHCR packages are private, log every site in
  once as the checkout's owner, using a token with `read:packages`:
  `docker login ghcr.io`.

## Rolling back

Databases migrate forward only, so the safe rollback is the next build
with a fix. If a site must go back, it needs the database from before the
update as well as the older images. `deploy/redeploy.sh` (and `deploy.sh`)
save that database to `deploy/backups/` before every deploy
(`deploy/db-backup.sh`, see the README), so:

    deploy/db-backup.sh list
    deploy/db-backup.sh restore <file> --rollback

restores the backup, checks out the release tag of the version it was
taken on and deploys that version. Everything written since the backup is
lost. Right after a failed update the file is `latest`.

A site on the auto-update timer deploys the newest release again on its
next run: stop the timer first (`sudo systemctl disable --now
rmmagic-update.timer`) and start it again once a fixed build is out, or
delete the bad tag. `--rollback` does not cross a Postgres major-version
upgrade; the pre-upgrade volume is kept for that.

To deploy an older version by hand instead:
`git checkout v<version> && IMAGE_TAG=<version> deploy/redeploy.sh --no-sync`.
