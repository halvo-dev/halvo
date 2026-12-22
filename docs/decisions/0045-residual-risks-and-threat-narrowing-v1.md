# ADR-0045: Residual risks and threat narrowing for v1 (2026-12-04)

- **Status:** accepted
- **Date:** 2026-12-04
- **Decided by:** Claude (coordinator), delegated by Jonas, 2026-12-04 ("research the risks and the fixes, then decide by best judgement")

## Context

The threat-model walk-through left a handful of rows open that no further code would close before v1. Each needed a decision: accept the residual, narrow the countermeasure, or name the release condition. Jonas delegated these decisions to the coordinator on 2026-12-04. This record keeps them in one place, one section per threat. Rows that are accepted here appear as `accepted residual` in the walk-through. The release checklist still carries one row per residual; Jonas signs those rows at release, and this ADR does not stand in for his signature.

T-P02 keeps priority h. A leak of the signing key would make every token forgeable, and nothing decided here changes that.

## 1. T-D10: panel and node on one host name

**Context.** With a single-server `--local` install, an IP-only install or a NAT that forwards one address's ports to different machines, the panel and halvod share a host name. Browsers scope cookies by host and ignore the port, so requests to the node carry the panel's cookies. A malicious or compromised halvod on that host could replay a session from a non-browser client or toss a session cookie.

**Decision.** Accept the residual for v1. There is no browser mechanism that isolates cookies by port; RFC 6265bis §8.5 says so directly ("Cookies do not provide isolation by port"). The only real fix is a separate host name for the node, and Halvo already recommends one and warns when it is missing: halvod drops every cookie except its own at the HTTP edge and never logs request headers (TASK-0258), and the node page, the add-node dialog and the setup wizard warn when a node URL uses the panel's host (TASK-0328). For `--local`, the panel and node already share a host and an operator, so the trust levels K4 and K5 are the same there.

**Rejected alternatives.**
- Refuse a node on the panel's host name: this would break the default single-server install and every IP-only install, which are the most common small setups.
- Move the panel session out of cookies: a large change to authentication that would trade this residual for token storage in script, which is a worse exposure to XSS.

**Consequences.** The walk-through row T-D10 is `accepted residual`. The operator guide's advice to use separate host names stays the recommended path.

**Sources.** [RFC 6265bis-16 §8.5](https://datatracker.ietf.org/doc/html/draft-ietf-httpbis-rfc6265bis-16#section-8.5); [threat model T-D10](../architecture/threat-model.md); [G1 walk-through](../security/walkthrough/g1-daemon.md); [TLS and domains](../operator/tls-and-domains.md#panel-and-nodes-on-different-host-names).

## 2. T-K06: measured-mode backup quota overshoot

**Context.** On a node without enforced project quotas (`measured` mode), a `node_local` backup repository is stopped by a monitor that checks every 60 seconds. Between two checks it can write past its bound.

**Decision.** Accept. The overshoot is bounded by one 60 s monitor interval of writes, and only on nodes the operator has already been told enforce no hard limits: the node page shows that disk limits are measured, not enforced. Enforced XFS or ext4 project quotas are the documented path for hard limits.

**Rejected alternatives.**
- A shorter monitor interval: it narrows the window without closing it, and costs a filesystem scan per repository each time.
- Refuse `node_local` backups in `measured` mode: this removes the default backup target on common ext4 hosts to cap an overshoot that is already bounded.

**Consequences.** The walk-through row T-K06 is `accepted residual`. Operators who need hard limits switch the node to project quotas.

**Sources.** [threat model T-K06](../architecture/threat-model.md); [G4/G5 walk-through](../security/walkthrough/g4-g5-backups.md); [quota modes](../operator/nodes.md#quota-modes).

## 3. T-L05: outdated container images

**Context.** The threat model originally asked for a notice about outdated images. v1 instead narrows the countermeasure: images only come from the trusted image set, and every pull uses the checked digest. A tag that is already present on a node is not pulled again, and there is no notice when an image has gone stale.

**Decision.** Accept for v1 with the narrowed countermeasure (trusted image set, pull by checked digest). The residual is "no notice about outdated images in v1; a tag already present on a node is not re-pulled". A periodic digest-drift check with a notice for egg images is a post-v1 follow-up in the [roadmap](../roadmap-after-v1.md).

**Rejected alternatives.**
- Build the notice before v1: it needs a registry poll, a contract field and UI, which is feature work in a release that adds none.
- Re-pull tags on every start: this makes starts depend on the registry and replaces a checked image with whatever the tag points to now, which weakens the digest pinning.

**Consequences.** The walk-through row T-L05 is `accepted residual`. Operators update images by updating the egg.

**Sources.** [threat model T-L05](../architecture/threat-model.md); [G6 walk-through](../security/walkthrough/g6-supply-chain.md); OWASP Docker Security Cheat Sheet rules 9 and 13.

## 4. T-I04: self-signed certificate without a domain

**Context.** Without a domain the panel serves a self-signed certificate. On first login the user has to accept a browser warning, and a man in the middle could present its own certificate at that moment. Each node without its own certificate shows a similar warning for the data path.

**Decision.** Accept for v1. The warning is clear: the terminal prints the fingerprint and the setup page asks the user to compare it before entering the code. Node enrollment pins the panel certificate strictly (TASK-0186), so nodes are not exposed. The residual is "the user clicks the warning away", for the panel and for each node's self-signed data-path certificate.

Post-v1, publicly reachable IP-only installs get a Let's Encrypt IP address certificate through the existing `internal/panel/tlsacme`. Let's Encrypt made IP address certificates generally available on 2026-01-15, with the `shortlived` profile (160 hours, about six days). NAT and home installs cannot pass the ACME challenge and keep the warning.

**Rejected alternatives.**
- Require a domain: it shuts out the simplest install, which is what small operators use first.
- Ship IP certificates before v1: the ACME code exists, but the six-day renewal cycle, the challenge on a bare IP and the fallback for unreachable hosts need their own tests on real hosts.

**Consequences.** The walk-through row T-I04 is `accepted residual`. The roadmap lists Let's Encrypt IP certificates as a follow-up.

**Sources.** [Let's Encrypt: 6-day and IP address certificates are generally available](https://letsencrypt.org/2026/01/15/6day-and-ip-general-availability); [threat model T-I04](../architecture/threat-model.md); [G7 walk-through](../security/walkthrough/g7-installation.md); [TLS and domains](../operator/tls-and-domains.md).

## 5. T-P07: which command triggered what

**Context.** The threat model asked for "command IDs with actor, in the activity log of both sides". The panel now records the actor with the `command_id` in its activity log (commit `d11af2ce`), and halvod logs `command_id`, action and server. halvod never learns the actor, and the NodeLink `Command` message has no field for one.

**Decision.** Narrow the countermeasure to: "command IDs link panel activity (with actor) to the daemon log (`command_id`, action, server); the actor is resolved through the panel activity log". Nodes are trusted less than the panel (K4), so they should not receive user identities; keeping them on the panel is data minimisation. The panel-side link is implemented and proven by TestActivityLinksActorToCommand and TestG2CommandIDLink, which passed in CI run 47231170275. SPEC-0001 line 603 ("command IDs with actor on both sides") is superseded on this point by this ADR; the spec text itself is left unchanged.

**Rejected alternatives.**
- Add the actor to the NodeLink `Command` message: it changes the frozen contract and sends user identities to the less trusted node for no gain, since the command ID already joins both logs.

**Consequences.** The threat-model countermeasure for T-P07 is narrowed and the walk-through row is `mitigated`. Answering "who triggered this on the node" takes the `command_id` from the daemon log and looks it up in the panel activity log.

**Sources.** [threat model T-P07](../architecture/threat-model.md); [G2 walk-through](../security/walkthrough/g2-panel-daemon.md); CI run 47231170275.

## 6. T-L03: protection of `main`

**Context.** CODEOWNERS and the required CI checks only gate a merge when `main` is protected. The private repository `halvo-dev/halvo` is on GitHub Free, where the branch protection and rulesets API returns HTTP 403 for private repositories (verified 2026-12-04).

**Decision.** Apply the protection to the public repository created by the split, where it is free, and release from there. `scripts/split/branch-protection.sh` applies the settings of [Required protection of `main`](../release/branch-protection.md): pull request with one approving review from a code owner (solo mode since 2026-12-07, see the amendment below), stale approvals dismissed, the required status checks, signed commits, no force push, no deletion and no bypass. It does a dry run by default and changes settings only with `--apply`. T-L03 stays `gap` until the script has run on the public repository and Jonas has done the S-16 review.

**Rejected alternatives.**
- Upgrade the private repository to a paid plan: a running cost only to protect a repository that will not be the release source.
- Rely on the coordinator's local merges: they skip CI and code-owner review, which is the gap T-L03 describes.

**Consequences.** Release condition: run `scripts/split/branch-protection.sh --apply` on the public repository, then `cd tools/release && go run . protection` must report no problem; S-16 review by Jonas. See [Public repository: protect `main`](../dev/public-repository.md).

**Sources.** [threat model T-L03](../architecture/threat-model.md); [G6 walk-through](../security/walkthrough/g6-supply-chain.md); [Required protection of `main`](../release/branch-protection.md).

**Amendment (2026-12-07).** Jonas is the only code owner and GitHub does not let him approve his own pull requests, so the protection applied to the public repository runs in a solo mode: a pull request is required without an approval, and `acceptance-criteria coverage` and `release evidence` are not required until rc.1. Code-owner review and the two checks return in the [stricter mode](../release/branch-protection.md#stricter-mode) once a second maintainer can review, and the two checks at the latest with rc.1. Until then the code-owner review of T-L03 is a process rule, not a GitHub-enforced one.

**Amendment (2026-12-10, Jonas, TASK-0475, superseded below).** T-L03 is `mitigated` by the CI tests of S-16 ownership and task scope, the attack corpus and the `s16 review` gate (TASK-0475). In solo mode, `main` requires `s16 review`. For a change to an S-16 path or the gate's definition, a code owner of all affected paths must apply `s16-reviewed` after the latest push. The workflow runs on `pull_request_target` with a read-only token and no secrets. It executes only the checker from the `main` base SHA.

Agents use a separate GitHub machine user with Write access and no CODEOWNERS assignment. Jonas logs his account out of `gh` on the Mac and applies the label in the browser. The gate protects against agents only while the maintainer's credentials remain inaccessible on agent hosts. This is a release condition. The label records Jonas's own review until a second maintainer can give an independent CODEOWNERS approval in stricter mode. Jonas signs that residual in the release checklist. Enable the live required check after the gate merges.

Jonas keeps the check bound to the GitHub Actions app. GitHub does not document how two same-name check runs from that app on one head SHA are evaluated. The `.github/**` gate keeps the genuine run red for an unlabeled PR that adds a competing workflow. It blocks the merge only if every same-name run must pass. Jonas signs this residual in the release checklist. [GitHub required status checks](https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks).

**Amendment (2026-12-10, TASK-0477 machine-user plan, superseded below).** GitHub's native code-owner review supersedes the TASK-0475 label gate and its same-name check residual. Set the general approval count to zero and require code-owner review for owned paths, approval of the most recent reviewable push and dismissal of stale approvals. After merge, verify that GitHub blocks an owned-path pull request until a code owner approves and allows a pull request touching only unowned paths to merge without approval. Use an approval count of one if the owned-path check fails. Keep the S-16 ownership tests, scope checks and CI attack corpus. The two release-evidence checks become required at rc.1.

The GitHub machine user has Write access and no CODEOWNERS assignment. It opens pull requests and makes reviewable pushes so Jonas can approve as the sole code owner. Agents run under Jonas's macOS user, so this depends on his GitHub credentials being inaccessible to agent processes. Leave his account logged out of `gh`, load his SSH key only with confirmation and approve from a passkey-protected browser session inaccessible to agents. Apply and verify the live branch settings after merge.

**Amendment (2026-12-10, Jonas, TASK-0477 solo-mode decision).** This supersedes both earlier 2026-12-10 amendments. Agents continue to push and merge through Jonas's GitHub account. GitHub prevents authors from approving their own pull requests, so it cannot enforce a second review in solo mode. Remove the label gate and restore the core solo-mode settings. Code-owner review can become required when a second maintainer can review. The two release-evidence checks become required at rc.1. [Required protection of `main`](../release/branch-protection.md).

T-L03 becomes an `accepted residual`. CODEOWNERS records ownership. CI scope and S-16 checks, cross-agent review and Jonas's own S-16 review remain the controls. Jonas accepts this residual by signing the explicit D28 waiver (`D28-T-L03`; no separate D13 row) in his release checklist. The `D28-T-L03` entry remains open for him. [v1 release criteria](../release/v1-criteria.md#open-d28-waiver).

**Amendment (2026-12-22, Jonas).** Jonas may delegate the S-16 review of named pull requests to the coordinating agent. For v1.0.0-beta.1 he did so for #53, #54, #56 and #58; those reviews are recorded as agent reviews. For some earlier S-16 pull requests of this beta neither a delegation nor a review by Jonas is recorded. The remaining controls of T-L03 are therefore CODEOWNERS as a record of ownership, the CI scope and S-16 checks, the attack corpus, cross-agent review and an S-16 review by Jonas or, on his delegation, by the coordinating agent. No independent human review is guaranteed. This is part of the residual he accepts with the `D28-T-L03` waiver.

## 7. T-L02: compromised dependency

**Context.** The Renovate policy is in the repository with a 14-day waiting period, but no Renovate app runs for `halvo-dev`, so updates are not automated.

**Decision.** T-L02 stays `gap`, waiting for Jonas to install the Mend Renovate GitHub App for `halvo-dev` (decided 2026-12-04). Installing an app on the organisation is an account action that only Jonas takes.

**Consequences.** Once the app runs and opens its first pull request, the row can be re-checked.

**Sources.** [threat model T-L02](../architecture/threat-model.md); [G6 walk-through](../security/walkthrough/g6-supply-chain.md).

## 8. T-K06: gateway size counter after overlapping identical uploads (2026-12-08)

- **Decided by:** Jonas, 2026-12-08 (TASK-0471)

**Context.** The pinned rest-server (v0.14.0) checks that an object is absent and later renames its temporary file over the path without serializing the two steps. When two uploads of the same object overlap, both get 200. Integrity holds: rest-server verifies that the SHA-256 of every body matches the object ID before the rename (`repo/repo.go` lines 599-613), Halvo never passes `--no-verify-upload`, and `config` is created with `O_EXCL`. So the second writer can only write identical bytes, and a forged writer gets 400. Availability does not fully hold: both bodies are added to rest-server's `--max-size` counter (`quota/quota.go`), although only one file remains. The counter is recomputed only when the backend starts. The proxy reconciliation (SPEC-0006 D87) corrects the proxy's own counters, not rest-server's.

**Decision.** Accept. The overcount is at most the size of the duplicated object per overlap, at most 256 MiB because the proxy caps one upload. It needs two uploads of the same object at the same time, which a single restic client only produces when it retries after a lost response. It ends at the next backend restart. The worst effect is an early 507 for later uploads of that repository; no data is lost or replaced.

**Rejected alternatives.**
- Refuse a second concurrent upload of the same path in the gateway proxy (409): restic retries on 409, and a fence held after a lost upstream response would keep the path blocked until the backend restarts, which is a worse availability failure than the one it prevents.
- Restart or re-tally rest-server when the proxy detects drift: more runtime control of the backend for a bounded, rare overcount.

**Consequences.** The walk-through row T-K06 names this residual. `TestRestServerConcurrentPackUploadsKeepContent` pins the integrity part: overlapping identical uploads leave the bytes unchanged, and a forged writer is refused whichever finishes first.

**Sources.** [rest-server v0.14.0 repo.go](https://github.com/restic/rest-server/blob/v0.14.0/repo/repo.go); [rest-server v0.14.0 quota.go](https://github.com/restic/rest-server/blob/v0.14.0/quota/quota.go); [threat model T-K06](../architecture/threat-model.md).
