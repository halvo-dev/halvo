# ADR-0048: Egg export in three formats, and opt-in rules for third-party integrations (2026-12-15)

- **Status:** accepted (2026-12-16: Jonas accepted the security points, the coordinator the rest under ADR-0046)
- **Date:** 2026-12-15
- **Decided by:** draft by the coordinator's spec task TASK-0506 under ADR-0046; open for review. Q1 below needs Jonas.
- **Amends:** ADR-0012 (export is no longer deferred). **Applies:** ADR-0046 §7 to the integrations named below. **Keeps:** ADR-0002 (fully local by default), ADR-0006 (no plugin API).

## Context

ADR-0012 gave Halvo its own structured egg format, with import of Pterodactyl (`PTDL_v1`, `PTDL_v2`) and Pelican (`PLCN_v3`) eggs, and deferred export into foreign formats. ADR-0046 makes v1 cover every user- or admin-visible feature of Pelican 1.0 and Pterodactyl 1.x. Both panels export eggs: Pelican through `GET /api/application/eggs/{egg}/export` and its admin page (JSON or YAML, `PLCN_v3`), Pterodactyl from its admin egg page (`PTDL_v2` JSON). An admin who edits an egg in Halvo cannot take it back to another panel or share it with a community that uses one.

ADR-0046 §7 also brings back upstream integrations that ADR-0002 had left out, on condition that they are available but off by default: Gravatar and UI Avatars, panel log upload, the diagnostics paste upload, reCAPTCHA, telemetry, and the remaining OAuth providers. Upstream turns several of them on by default. Pelican loads Gravatar images in the browser and uploads logs to `logs.pelican.dev` with one click. Pterodactyl enables reCAPTCHA with shipped public keys and sends telemetry to `telemetry.pterodactyl.io` every day unless the operator opts out. Halvo needs one rule for all of them so that the fully local default holds and every outbound flow can be reviewed the same way.

## Decision

### 1. Egg export

1. **Formats.** `GET /api/application/eggs/{egg_id}/export` with `format` ∈ `halvo` (default), `ptdl_v2`, `plcn_v3` and `encoding` ∈ `json` (default), `yaml`; `ptdl_v2` is JSON only. It needs `admin.eggs.read`. The response is a file download of at most 2 MiB. A companion report operation lists, before the download, every field the chosen format cannot carry.
2. **What is exported.** Only egg-level data: name, author, description, tags, features, images, startup commands, stop, started detection, config files, install script and image, variables with their rules and user access, file denylist, the update URL, the egg's `uuid` (the imported `source_uuid`, or a random UUID kept from the egg's first export, so re-exports upsert at the destination), and the egg icon as a data URI where the format has a field for it (`halvo`, `plcn_v3`).
3. **What is never exported.** Server variable values and any other server data, row IDs and timestamps other than `exported_at`, the panel's URL or instance identity, node data, import provenance other than `uuid` and `update_url`, and settings. Defaults of variables with `user_access: hidden` are exported empty unless the admin explicitly asks for them (`include_hidden_defaults=true`); the report names each blanked variable. Hidden variables are where operators put values tenants must not see, so leaving them out is the default.
4. **Mapping into foreign formats.** The export is the inverse of the importer of ADR-0012:
   - placeholders `{{var.ENV}}` and Halvo's server placeholders back to the upstream forms;
   - structured variable rules back to Laravel rule strings (`PTDL_v2`, pipe-separated) or rule arrays (`PLCN_v3`);
   - `user_access` back to `user_viewable` and `user_editable`;
   - stop signals back to `^C`, `^SIGINT`, `^SIGTERM`, or the stop command;
   - started substrings back to `config.startup.done`;
   - config files back to the upstream `config.files` JSON;
   - images back to `docker_images`;
   - the startup commands back to `startup` (`PTDL_v2`, the default command only) or `startup_commands` (`PLCN_v3`).

   Whatever has no upstream form, such as additional startup commands in `PTDL_v2`, a rule pattern that contains `|` in a pipe string, a parser or edit type the target lacks, or Halvo-only fields like runtime, timeouts and Java major hints, is left out and listed in the report. The export never drops data silently.
5. **Round trip.** Exporting `halvo` and importing the file gives back the same canonical definition. Exporting `ptdl_v2` or `plcn_v3` and importing it through Halvo's importer gives back the original except for exactly the fields in the report. A property test over the bundled eggs and the community egg corpus proves both.
6. **Bounds and audit.** The export is bounded (S-07) and is a read, so it records no activity event. The download file name is derived from the egg name as `[a-z0-9-]{1,64}` (S-12).

### 2. Opt-in rules for third-party integrations

An integration is any feature that makes the panel, or the browser on a panel page, contact a service outside the instance. For v1 these are: Cloudflare Turnstile (existing), Google reCAPTCHA v2, the identity providers (OIDC, Discord, GitHub, Steam, Facebook, X, Bitbucket), Gravatar, UI Avatars, the paste target for panel log and diagnostics uploads, and telemetry. Each one follows these rules:

1. **Off by default.** Install, upgrade, the setup wizard and a restore never turn it on.
2. **Root-only switch.** The switch and every key that decides where data goes or which credentials are used need a human root admin session in sudo mode; API keys and delegated admin roles cannot change them.
3. **No shipped keys or targets.** Halvo ships no site key, secret, client ID, URL or endpoint for any integration; it cannot be enabled until the operator provides them. Pterodactyl's shipped reCAPTCHA keys are not adopted.
4. **One HTTP path.** All outbound traffic goes through `internal/shared/safehttp`, HTTPS only, with stated timeouts and size bounds. Fixed upstream endpoints (reCAPTCHA verification, Gravatar, UI Avatars) are not configurable.
5. **Nothing while off.** With the switch off the panel makes no request to the service and the page loads nothing from it; the Content Security Policy names a service's origins only while it is on.
6. **The browser contacts only what the visitor needs.** Avatars are fetched and re-encoded by the panel, so the browser never contacts Gravatar or UI Avatars; Gravatar receives a SHA-256 of the address, never MD5, and UI Avatars receives only the initials. Only the captcha widgets run in the visitor's browser, because they cannot work otherwise, and the settings page says so.
7. **Preview before data leaves.** Where instance data leaves on an admin action or a schedule (log upload, diagnostics upload, telemetry), the admin sees the exact content first, and the panel refuses to send anything other than what was previewed. Telemetry contains only a fixed allowlist of counts and versions, never names, addresses, hosts or row IDs.
8. **Audit and secrets.** Every switch change and every send creates an activity event without content or credentials; keys and tokens are secrets in the sense of S-13; a share link a paste service returns is shown once and not stored.

Upload and telemetry targets: v1 accepts an operator-configured URL. Whether Halvo also runs its own endpoint is question Q1.

## Open question

- **Q1 (Jonas).** Target of uploads and telemetry: (a) operator-configured URL only; (b) a Halvo-operated endpoint as a selectable preset; (c) (a) in v1 and (b) later as an additive preset. Recommendation: (a). Option (b) makes the project a data controller for what it receives and means running a service before the release. The contract keeps room for (b) without a breaking change.

## Rejected alternatives

- **Keep export deferred (ADR-0012 as is).** It fails ADR-0046 §1: both upstream panels export eggs, and admins moving or sharing edited eggs would lose them.
- **Export only the Halvo format.** It is lossless but does not let an egg go back to Pterodactyl or Pelican, which is the visible upstream feature.
- **Export everything including hidden defaults.** It matches upstream, but hidden variables are where operators keep values tenants must not see; an explicit choice is safer, and the report keeps it visible.
- **Upstream defaults for integrations (Gravatar on, telemetry opt-out, shipped reCAPTCHA keys).** They contradict ADR-0002 and ADR-0046 §7.
- **Let the browser load Gravatar or UI Avatars directly.** It sends every visitor's IP address and the avatar hash to the third party on every page view; the panel proxy sends one request per user per day from the panel's address.
- **A configurable reCAPTCHA verification URL (Pterodactyl's `RECAPTCHA_DOMAIN`).** It is a knob to bypass verification or reach internal hosts; the endpoint is fixed.

## Consequences

- The egg contract gains the export and report operations and a report code enum. The export reuses the importer's mapping tables in reverse, so both are tested against the same corpus.
- Every new integration after v1 has to satisfy section 2 and be added to the integrations list of SPEC-0010; a reviewer can check one list instead of each feature's own rules.
- The settings page gains an "Integrations" group with one card pattern for all of them.
- The threat model gains one row for outbound integrations (data leaving without consent) and one for the Hytale device-sign-in prompt, and amends the identity-provider and image-decoding rows.
- Until Q1 is decided, uploads and telemetry work only with an operator-configured target.

## Sources

[ADR-0002](0002-v1-fully-local.md), [ADR-0006](0006-no-plugin-api-in-v1.md), [ADR-0012](0012-own-egg-format-with-import.md), ADR-0046 (v1 scope, pending in PR #29). Upstream (read for behaviour only, AGENTS.md §5): Pelican 1.0 `app/Services/Eggs/Sharing/EggExporterService.php`, `routes/api-application.php`, `app/Extensions/Avatar/`, `app/Extensions/OAuth/Schemas/`, `app/Filament/Admin/Pages/ViewLogs.php`; Pterodactyl 1.12 `app/Services/Eggs/Sharing/EggExporterService.php`, `config/recaptcha.php`, `app/Http/Middleware/VerifyReCaptcha.php`, `app/Services/Telemetry/TelemetryCollectionService.php`; Wings `cmd/diagnostics.go`. Specs: SPEC-0009 D99–D103, SPEC-0010 D56–D61, SPEC-0013 D35–D37.
