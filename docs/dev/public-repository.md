# Public repository: protect `main`

The private repository is on GitHub Free, where the branch protection and
rulesets API returns HTTP 403 for private repositories (checked
2026-12-04). `main` is therefore protected on the public repository created
by the split, and releases come from there
([ADR-0045](../decisions/0045-residual-risks-and-threat-narrowing-v1.md)
section 6, threat model T-L03).

`scripts/split/branch-protection.sh` applies the settings of
[Required protection of `main`](../release/branch-protection.md). The
export keeps `scripts/split/`, so the script has the same path in the
private and the public repository.

## When Jonas runs it

Once, right after the public repository exists on GitHub and its first
commit is pushed, and before the first pull request or release there. Run
it again whenever the required checks change (a CI job is renamed, or
`mainProtection` in `tools/release/protection.go` changes).

1. Dry run. It sends nothing and prints the requests:

   ```sh
   scripts/split/branch-protection.sh --repo halvo-dev/halvo
   ```

2. Read the printed settings, then apply them with an account that is an
   administrator of the repository:

   ```sh
   scripts/split/branch-protection.sh --repo halvo-dev/halvo --apply
   ```

   The script refuses a private repository.

3. Check the result read-only. It must report no problem:

   ```sh
   cd tools/release && go run . protection --repo halvo-dev/halvo
   ```

Solo mode requires a pull request with zero approving reviews and dismissal
of stale approvals. GitHub Actions must provide `lint and test`, `web checks`,
`task scope` and `in-repo branch`. `main` also requires signed commits and
blocks force pushes, deletion and bypass, including for administrators.

Agents use Jonas's account and GitHub prevents authors from approving their
own pull requests. S-16 changes are reviewed as a process rule, by Jonas or,
where he delegates it, by the coordinating agent. T-L03 is an accepted
residual and its D28 waiver awaits his sign-off. The stricter mode
covers code-owner review when a second maintainer can review and adds the
release-evidence checks at rc.1. [Required protection of `main`](../release/branch-protection.md).

## Release settings

Before the first release, Jonas configures the `release` environment and
the `v*` tag ruleset and turns off pull request creation and approval by
GitHub Actions. The ruleset grants bypass to the repository admin role, so
keep Jonas as the sole repository administrator. See the
[repository prerequisites](../release.md#repository-prerequisites-check-before-the-first-release).

1. Replace `YOUR_GITHUB_LOGIN` with Jonas's login and inspect the requests.
   The dry run works offline.

   ```sh
   scripts/split/release-settings.sh --reviewer YOUR_GITHUB_LOGIN
   ```

2. Jonas runs the same command with `--apply` from his administrator account
   using `gh` authenticated to GitHub.com. The script refuses private repositories
   and removes any extra deployment branch or tag patterns from `release`.

   ```sh
   scripts/split/release-settings.sh --apply --reviewer YOUR_GITHUB_LOGIN
   ```

   Once the image name is decided, pass `--image-repository ghcr.io/OWNER/NAME`
   to set `HALVO_IMAGE_REPOSITORY`. Use lowercase owner and image names.

3. Once the GHCR package exists, open **Package settings** → **Manage Actions access**
   and limit Actions access to `halvo-dev/halvo`. Give it write access for the
   publish job in `release.yml`.
