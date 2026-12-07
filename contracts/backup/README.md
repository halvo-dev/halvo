# Backup file contracts (SPEC-0006)

- `recovery-file.v1.schema.json`: the closed `halvo.recovery/v1` sidecar,
  at most 4 KiB of UTF-8 JSON. `enc` and `ciphertext` use unpadded base64url;
  HPKE base mode uses info `halvo restic recovery v1` and repository ID as AAD.
- `server-description.v1.schema.json`: the closed snapshot metadata file,
  at most 256 KiB; only visible variable values enter it. Limits retain their
  explicit unlimited flags. OpenAPI calls this object `BackupServerDescription`
  to preserve the existing textual `ServerDescription` schema.
- `panel-profile.v1.schema.json`: the closed `halvo.panel-profile/v1`
  envelope (D116), at most 12 MiB. HPKE base mode with the D10 suite, info
  `halvo panel profile v1` and AAD `instance_id` + LF + `created_at`.
- `panel-profile-content.v1.schema.json`: the closed plaintext (D117), at most
  8 MiB: settings, roles, eggs, schedules and users, never a secret. An
  integer major `profile_version`; a reader refuses a newer one.
- `repository-paths.v1.yaml`: canonical repository roots, REST URLs and
  recovery sidecars for disk, S3 and node-local targets (D59). Sidecars always
  live outside the repository's writable prefix, below `.halvo-recovery`.
  Each vector also names the panel profile file below `.halvo-profile` (D118).
- `recovery-kat.v1.json`: deliberately public fixture entropy and password,
  from BIP-39 words through HKDF, RFC 9180 DeriveKeyPair, fingerprint and a
  deterministic HPKE wrap. Never use these values for a real repository.
- `schema-fixtures.v1.json`: positive and rejecting fixtures for all four schemas,
  including unknown fields, malformed encodings, bounds and total file size.

`task gen` validates every file in the bounded catalog subprocess before
publishing any output. It generates Go types and immutable schema/vector
constants in `gen/backup`, and TypeScript types/vectors in
`web/api-client/src/backup.ts`. The KAT's deterministic reference encryption
is cross-checked with Go 1.27's independent `crypto/hpke` recipient.
