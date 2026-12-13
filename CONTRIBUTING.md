# Development and release flow

```
feature work ──push──▶ develop ──PR (all checks green)──▶ main ──tag vX.Y.Z──▶ release
  (any branch)        development       merge commit       production   approval gate
```

| Branch / ref | Role | Protection (`.github/rulesets/`) |
|---|---|---|
| `develop` | Development, and the default branch. Push to it directly or merge feature PRs into it. | No deletion, no force-push |
| `main` | Production. Every commit on it is releasable. | No deletion or force-push, changes only by pull request **from `develop`** with 9 required checks, merge commits only |
| `v*` tags | Releases | Can't be deleted or moved |

## Day to day

```sh
git switch develop && git pull
# hack, then:
make vet test            # same checks as CI's lint-test job
git commit -am "…" && git push
```

CI runs on every push to `develop`: lint and tests on Go 1.22 and stable, govulncheck,
CodeQL, and real `.deb`, `.rpm` and Arch builds. The `.deb` is installed and the service
started under real systemd on the runner.

Larger changes can go on a feature branch with a PR into `develop`. The default branch is
`develop`, so new PRs target it automatically.

## Promoting to production

1. On `develop`, bump the version if this is a release:
   `scripts/bump-version.sh 0.4.0 "What changed"`. Review the diff, commit, push.
2. Open a PR **`develop` → `main`** (`gh pr create --base main --head develop`).
   Besides CI, PRs into `main` also run the fuzzers and the `production-source` check,
   which rejects any PR into `main` from a branch other than `develop`.
3. When every required check is green, merge it (merge commit; squash and rebase are
   disabled for `main` so `develop` and `main` keep a shared history).

## Releasing

```sh
git switch main && git pull
git tag -s v0.4.0 -m "amdgpu_exporter 0.4.0"     # -s signs it; use -a if you don't sign
git push origin v0.4.0
```

The **Release** workflow then:
1. refuses the tag unless it is on `main` and matches the version in every file
   (`scripts/check-version.sh`), then reruns vet and race tests;
2. builds the `.deb` (Ubuntu), `.rpm` (Fedora container), Arch package (Arch container),
   static binaries for amd64 and arm64, and the source tarball;
3. **waits for your approval** in the `production` environment
   (Actions → the run → *Review deployments*);
4. publishes a GitHub release with `SHA256SUMS` and a signed build-provenance attestation.

Verify a downloaded artifact came from this repository's workflow:

```sh
gh attestation verify amdgpu-exporter_0.4.0-1_amd64.deb --repo o1crimsor1o/amd-collector
```

For the AUR: in `packaging/arch`, `updpkgsums && makepkg --printsrcinfo > .SRCINFO`, then
push `PKGBUILD` and `.SRCINFO` to `ssh://aur@aur.archlinux.org/amdgpu-exporter.git`.

## One-time repository setup

Already done if `develop` exists and Settings → Rules lists three rulesets.

1. Push both branches (before the rulesets exist):
   ```sh
   git push origin main develop
   ```
2. Apply settings, protection and security features (needs `gh` logged in as admin, and `jq`):
   ```sh
   DRY_RUN=1 scripts/setup-github.sh      # review what it will change
   scripts/setup-github.sh
   ```
   It sets `develop` as the default branch and turns on:
   - the three rulesets;
   - Dependabot alerts and security updates;
   - secret scanning with push protection;
   - private vulnerability reporting;
   - a read-only default Actions token, with only GitHub-owned actions (plus govulncheck) allowed to run;
   - the `production` environment, with you as required reviewer and only `v*.*.*` tags allowed to deploy.

   It is idempotent: re-run it after changing a ruleset file.
3. On your account: two-factor authentication. Optionally set up commit signing and re-run with
   `REQUIRE_SIGNED_COMMITS=1`.

## Changing CI

Required checks are matched **by job name**. Renaming a job in `.github/workflows/` means
updating `.github/rulesets/main.json` and re-running `scripts/setup-github.sh`, or every PR
into `main` will wait forever for a check that no longer exists. Actions are pinned to
commit SHAs, and Dependabot proposes updates to `develop` weekly. The Fedora and Arch build
images in `packages.yml` are pinned by digest; Dependabot doesn't update those, so refresh
them by hand before a release.

Checks that only apply to PRs into `main` belong in `production.yml`, not behind an `if:` in
`ci.yml`: GitHub counts a skipped job as a passing check.
