# Contributing to Halvo

Thank you for considering a contribution. Halvo is a self-hosted game server platform (panel + daemon); tenants run untrusted code on shared hosts, so correctness and isolation come first. Read [AGENTS.md](AGENTS.md) before you start: its rules apply to people and coding agents alike.

## Before you start

- Open an issue first for anything larger than a small fix, so a maintainer can confirm the direction before you spend time on it.
- Report security problems privately as described in [SECURITY.md](SECURITY.md), never in a public issue.
- Halvo v1 aims at parity with Pelican 1.0 (see `docs/parity/v1-parity-list.md`). Features beyond that usually wait for v2.

## License and CLA

Halvo is licensed under the [AGPL-3.0](LICENSE). Contributions are accepted only under a Contributor License Agreement (ADR-0015, `docs/decisions/0015-license-agpl-with-cla.md`). Your first pull request asks you to accept it; a pull request without an accepted CLA cannot be merged.

Do not copy code from the Pelican panel (AGPL, third-party authors, no CLA). Code from Pterodactyl or Wings (MIT) needs its license notice and a maintainer's agreement in the issue (AGENTS.md §5).

## Development setup

You need Go (version in `go.mod`), Node.js (version in `.nvmrc`) with pnpm (version in `package.json`), [Task](https://taskfile.dev) and Docker.

```bash
task web:install   # frontend workspace from the lockfile
task gen           # generated code from contracts/
task build         # SPA, halvo and halvod into bin/
task lint          # linters, import boundaries, repository checks
task test          # unit and integration tests (needs Docker)
task web:check     # SPA build, type-check, lint, tests
```

Some repository checks verify the maintainers' internal notes (specs, task files, release evidence). In this repository they print `internal notes not present: <check> skipped` and pass; that is expected. They pass only because the file `.halvo-public` at the root marks this tree as the public repository: keep it, without it those checks fail.

## Pull requests

- One change per pull request, with tests. Bugs get a failing test first.
- Keep commits small; use [Conventional Commits](https://www.conventionalcommits.org/).
- Never edit generated code (`gen/`, `web/api-client/`, `web/ws-types/`, `web/permissions/`); change `contracts/` and run `task gen`.
- Describe what changed, which tests cover it and which security rules (AGENTS.md §6) it touches.
- Changes to the security-critical paths (AGENTS.md §6) need a maintainer's review and a green `task attack`.

## Continuous integration

Every pull request runs `.github/workflows/ci.yml`. Its jobs choose their runner through repository variables (`HALVO_LINUX_RUNNER`, `HALVO_ROOT_RUNNER`). The upstream repository points them at self-hosted runners; in a fork those variables are unset, so pushes to your fork run every job on GitHub-hosted runners (`ubuntu-24.04`). Jobs that need the maintainers' internal notes (task scope, acceptance-criteria coverage) print the "internal notes not present" line and pass. The fresh-VM job runs only on demand or for a release candidate tag; release workflows run only in the upstream repository.

### Pull requests from forks

Code from a fork never runs on the upstream self-hosted runners. The runners themselves refuse any job that is not a push, schedule or manual run of the upstream repository or a pull request from one of its own branches. Before the first step, the installed start hook terminates the job's worker with SIGKILL, preventing even `always()` steps from running; if worker identity is uncertain, it stops the runner service and its remaining processes for operator intervention. Editing workflow files in a pull request does not change that. The workflows also skip those jobs for fork pull requests, and the required `in-repo branch` check fails with a note that a maintainer has to take the branch over. You do not need to fix that.

1. Push your branch to your fork. The full suite runs there on GitHub-hosted runners; please make it green before you open the pull request.
2. Open the pull request. A maintainer has to approve each workflow run of a fork pull request before it starts (repository setting "Require approval for all external contributors"). Runs of pull requests that change `.github/` are not approved; propose workflow changes in an issue first.
3. After review, a maintainer pushes your commits to a branch of the upstream repository and opens a pull request from it that links yours. The full suite runs on that branch, and that pull request is the one that gets merged. `main` requires signed commits, so unsigned commits are squash-merged with a `Co-authored-by:` line for you (or re-signed by the maintainer).

Changes to `Taskfile.yml`, `tools/`, `scripts/` and the test harness get the closest look, because they run on the maintainers' machines once the branch is pushed upstream.

## Language

Everything in the repository is written in English (AGENTS.md §10). UI translations are the only exception.

## Translations

The panel speaks 32 languages. English and German are reviewed by people. All others are machine translations, and the panel marks them as such wherever a language is chosen. Corrections by people who speak the language are welcome:

- The texts of the web interface are in `web/app/src/locales/<language>/messages.po`. Change only the `msgstr` lines. Names in braces such as `{name}`, tags such as `<0>` and the keywords of plural forms stay as they are. The comment above an entry names the files that show the text; one entry can appear in several places and has to fit all of them.
- The mails are in `internal/panel/i18n/<language>/mail.txt.tmpl` and `mail.html.tmpl`. Everything in `{{ }}` stays as it is, and both files say the same.
- Check the result with `pnpm --dir web/app i18n:check` and `go run ./tools/i18ncheck`. Both report a missing text and a broken placeholder or plural form.

Open a pull request with your corrections, or an [issue](https://github.com/halvo-dev/halvo/issues) with the language, the text and your proposal if you do not want to edit files. A new English text needs the German one in the same pull request; the other languages show it in English until it is translated.
