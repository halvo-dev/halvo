# Install script signatures

Every release includes these files next to `manifest.json`:

```text
releases/<version>/
  install.sh
  install.sh.sigs
  install.sh.minisig
  node.sh
  node.sh.sigs
  node.sh.minisig
```

`release:assemble` lists the unchanged scripts as `script` artifacts in the
unsigned manifest. Detached signatures are sidecars, outside the manifest;
assembly cannot sign because CI never holds the offline key.

After the normal local rebuild, artifact comparison and production key-ID
checks, Jonas's `release:sign` signs the checked script bytes with the same
offline key and prehashed minisign Ed25519 format (`ED`, BLAKE2b-512) as the
manifest, channel index and runtime advisory list. It writes both the JSON
`.sigs` document and the standard four-line `.minisig` file to its
`signatures/` output and includes both in the existing draft-upload command.
Without `-upload`, the command is printed for Jonas to run. No CI job signs
with the offline key.

`release:verify` requires and independently verifies both formats for every
script artifact, including the trusted-comment signature. Missing, malformed,
legacy, foreign-key or invalid signatures fail the publish gate. The scripts
also have to match the manifest's size and SHA-256 and the tagged source.
Only sidecars of listed scripts are allowed; an unrelated `.minisig` is not
an artifact exception. The workflow explicitly requires both script sidecars
before verification, retains them in the draft and compares the draft again
before publishing.

During key rotation, `.sigs` accumulates signatures from both accepted keys
as for the index. A standard `.minisig` holds one signature: the key used in
the latest signing run. Operators must use that accepted public key for the
standard minisign command. Re-signing updates the sidecar in the draft;
the workflow checks the files it actually downloaded before publication.

The exact verification and execution command is documented in the
[operator installation guide](../operator/install.md#verify-the-script-first-recommended)
and [installer README](../../deploy/install/README.md#checking-a-script-before-running-it-d7).
Those examples use HTTPS-only downloads and stop before execution on any
download or verification failure. Obtain the public key through an
independent trusted channel; downloading a key beside an untrusted script
does not authenticate it. The production key slots remain Jonas's release
prerequisite; tests use generated throwaway keys only.
