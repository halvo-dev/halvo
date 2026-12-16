<!-- release-notes-template: copy this file to docs/release/notes/<version>.md (for example 1.0.0-rc.1.md), replace every <…> and delete this comment. release.yml and task release:check refuse a tag without that file, and they refuse a copy that still has this comment, any placeholder of this template or no change at all. The publish job publishes the file as the body of the GitHub release (TASK-0516). -->

# Halvo <version>

<One paragraph: what this release is for and who should install it. For a release candidate, say how long the soak runs and where to report problems.>

## Highlights

- <user- or admin-visible change>

## Upgrading

<Supported start versions, steps, and anything an operator must do before or after the update. Write "No manual steps." if there are none.>

## Security

<External review status: either the review that was done, or the waiver Jonas signed for this candidate, in his words (external review decision, SPEC-0015 D9). Signed vulnerability exceptions under the [vulnerability policy](../vuln-policy.md), if any.>

How to report a vulnerability: see [SECURITY.md](../../../SECURITY.md).

## Verification

Every artifact is signed with the [release key](../release-keys.md) and keyless with cosign. To check a download before you install it, see [install script signatures](../install-script-signatures.md).

## Known issues

- <issue, or "None known.">
