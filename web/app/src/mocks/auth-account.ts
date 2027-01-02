// SPEC-0009 (TASK-0088): the sign-in steps, sudo, account security, API keys
// and identity providers of the mock panel. It follows the contract closely
// enough to drive every page and state of the UI, not to replace the panel's
// tests: codes are fixed fixtures, and passkeys are checked by credential ID
// only (Chromium's virtual authenticator creates them in the e2e suite).
// The mock state is kept in sessionStorage, so it never holds a secret the UI
// must not store: generated keys, recovery codes and TOTP secrets are returned
// once and forgotten, like the panel keeps only their hashes (T-B07).
import { delay, type HttpHandler } from "msw";
import type {
  Account,
  AccountSession,
  ApiKey,
  FieldError,
  Identity,
  IdentityProvider,
  MfaFactorKind,
  Passkey,
  Schemas,
  User,
} from "@/lib/api";
import { isLocale } from "@/lib/i18n";
import { compatKeyParts, compatScopesAccepted } from "@/mocks/api-keys-compat";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { MOCK_SSH_KEYS, parseMockSshKey, sshFingerprint } from "@/mocks/ssh-keys";

/** The fixed codes of the mock panel (fixtures, not credentials). */
export const MOCK_TOTP_CODE = "123456";
export const MOCK_LOCKED_CODE = "000000";
export const MOCK_EMAIL_CODE = "12345678";
export const MOCK_RECOVERY_CODE = "abcde-fgh23";
export const MOCK_RECOVERY_TICKET = "mock-recovery-ticket-0123456789abcdefghijklmnopqrst";
/** The token of the email change link (TASK-0176, D46); the mock "mails" no link. */
export const MOCK_EMAIL_CHANGE_TOKEN = "mock-email-change-token-0123456789abcdefghijklmn";
/** A link token the mock answers with the D80 IP limit (429 with a wait). */
export const MOCK_EMAIL_LIMITED_TOKEN = "mock-email-limited-token-0123456789abcdefghijklm";
/** Addresses and usernames of other mock users: a username change to them is a conflict; an email change to them answers like any other (D98). */
const TAKEN_EMAILS = ["admin@example.com", "player@example.com"];
const TAKEN_USERNAMES = ["admin", "player"];

/** A 1×1 PNG: the mock's stand-in for the panel-rendered QR code. */
const MOCK_QR_PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

type PendingState = "mfa_pending" | "mfa_setup_required";
type StoredPasskey = Passkey & { credential_id: string };

export interface AuthMockState {
  pending: PendingState | null;
  pendingExpiresAt: string | null;
  /** auth.mfa_required covers the mock user (D8). */
  enforced: boolean;
  /** TOTP and email; passkeys count when there is one. */
  factors: Exclude<MfaFactorKind, "passkey">[];
  recoveryRemaining: number;
  emailVerified: boolean;
  hasPassword: boolean;
  sudoUntil: string | null;
  passkeys: StoredPasskey[];
  identities: Identity[];
  sessions: AccountSession[];
  accountKeys: ApiKey[];
  appKeys: ApiKey[];
  /** SPEC-0009 D21, D23 (TASK-0153); optional in states saved before it. */
  sshKeys?: Schemas["SshKey"][];
  sftpPasswordLogin?: boolean;
  idps: IdentityProvider[];
  /** "loading" or "error" for the account security lists. */
  lists: "ok" | "loading" | "error";
  /** TASK-0176 (D25, D33): profile changes; optional in states saved before it. */
  usernameChanges?: number;
  emailChangeRequests?: number;
  /** The target address of the open email change ticket (D46). */
  pendingEmail?: string | null;
  /** TASK-0177 (D25, D77): saved account settings; optional in states saved before it. */
  settings?: AccountSettings;
}

/** The account settings outside D9 (`account_settings` in contracts/access.yaml). */
type AccountSettings = Pick<Account, "timezone" | "language" | "preferences" | "security_notices">;

/**
 * The mock account speaks the browser's language (German for a de-* browser,
 * another language of the panel for its exact tag), so the runs in a language
 * stay in it now that the account's language wins at session start
 * (SPEC-0013 D16, TASK-0125). The pseudo-locales read English.
 */
function browserLanguage(): AccountSettings["language"] {
  if (typeof navigator === "undefined") return "en";
  const spoken = navigator.language;
  if (spoken.toLowerCase().startsWith("de")) return "de";
  return isLocale(spoken) ? spoken : "en";
}

const DEFAULT_SETTINGS: AccountSettings = {
  timezone: "Europe/Berlin",
  language: browserLanguage(),
  preferences: {
    navigation: "sidebar",
    console_font_family: "system",
    console_font_size: 14,
    console_scrollback: 5000,
    graph_period_minutes: 5,
    units: null,
  },
  security_notices: true,
};

const ADMIN_ID = "usr_01jd0000000000000000000001";

function session(overrides: Partial<AccountSession>): AccountSession {
  return {
    id: "ses_01jd0000000000000000000001",
    device_label: "Firefox on Linux",
    ip: "203.0.113.24",
    created_at: "2026-11-24T08:00:00Z",
    last_seen_at: "2026-11-24T10:00:00Z",
    remember: false,
    current: false,
    state: "authenticated",
    auth_method: "password",
    ...overrides,
  };
}

function apiKey(overrides: Partial<ApiKey>): ApiKey {
  return {
    id: "key_01jd0000000000000000000001",
    kind: "account",
    prefix: "abcdefgh",
    description: "Deploy-Skript",
    allowed_ips: [],
    expires_at: "2027-11-24T00:00:00Z",
    last_used_at: "2026-11-24T09:58:00Z",
    last_used_ip: "198.51.100.7",
    created_at: "2026-11-01T12:00:00Z",
    ...overrides,
  };
}

function provider(overrides: Partial<IdentityProvider>): IdentityProvider {
  return {
    id: "idp_01jd0000000000000000000001",
    kind: "oidc",
    name: "Firmen-Login",
    client_id: "halvo-panel",
    has_client_secret: true,
    issuer: "https://sso.example.com/realms/halvo",
    discovery_url: null,
    scopes: ["openid", "email", "profile"],
    allowed_algs: ["RS256", "ES256", "EdDSA"],
    azp_required: true,
    allow_private_network: false,
    create_users: false,
    link_by_email: false,
    enabled: true,
    ca_pem: null,
    redirect_uri:
      "https://panel.example.com/api/client/auth/oauth/idp_01jd0000000000000000000001/callback",
    identity_count: 2,
    created_at: "2026-11-01T12:00:00Z",
    updated_at: "2026-11-01T12:00:00Z",
    ...overrides,
  };
}

/** The seed of a scenario: `filled` for the populated pages, else an account without extras. */
export function initialAuth(
  kind: "plain" | "filled" | "mfa" | "mfa-setup" | "loading" | "error",
): AuthMockState {
  const base: AuthMockState = {
    pending: null,
    pendingExpiresAt: null,
    enforced: false,
    factors: [],
    recoveryRemaining: 0,
    emailVerified: true,
    hasPassword: true,
    sudoUntil: null,
    passkeys: [],
    identities: [],
    sessions: [session({ current: true, device_label: "Chrome on macOS" })],
    accountKeys: [],
    appKeys: [],
    sshKeys: [],
    sftpPasswordLogin: true,
    idps: [],
    lists: kind === "loading" || kind === "error" ? kind : "ok",
  };
  switch (kind) {
    case "mfa":
      return {
        ...base,
        factors: ["totp", "email"],
        recoveryRemaining: 10,
        passkeys: [
          {
            id: "pk_01jd0000000000000000000001",
            credential_id: "bW9jay1jcmVkZW50aWFs",
            name: "Laptop",
            created_at: "2026-11-02T12:00:00Z",
            last_used_at: null,
            backup_eligible: true,
            backup_state: true,
            suspect: false,
          },
        ],
      };
    case "mfa-setup":
      return { ...base, enforced: true };
    case "filled":
      return {
        ...base,
        factors: ["totp"],
        recoveryRemaining: 7,
        passkeys: [
          {
            id: "pk_01jd0000000000000000000001",
            credential_id: "bW9jay1jcmVkZW50aWFs",
            name: "Passwort-Manager-auf-dem-Arbeitsrechner-im-Büro-mit-langem-Namen",
            created_at: "2026-11-02T12:00:00Z",
            last_used_at: "2026-11-24T08:00:00Z",
            backup_eligible: true,
            backup_state: true,
            suspect: false,
          },
          {
            id: "pk_01jd0000000000000000000002",
            credential_id: "bW9jay1jcmVkZW50aWFsLTI",
            name: "Alter Sicherheitsschlüssel",
            created_at: "2026-10-02T12:00:00Z",
            last_used_at: "2026-10-20T08:00:00Z",
            backup_eligible: false,
            backup_state: false,
            suspect: true,
          },
        ],
        identities: [
          {
            id: "ido_01jd0000000000000000000001",
            idp_id: "idp_01jd0000000000000000000001",
            idp_name: "Firmen-Login",
            kind: "oidc",
            external_name: "admin@firma-mit-sehr-langem-domainnamen.example.com",
            created_at: "2026-11-03T12:00:00Z",
          },
        ],
        sessions: [
          session({ current: true, device_label: "Chrome on macOS", remember: true }),
          session({
            id: "ses_01jd0000000000000000000002",
            device_label: "Firefox auf dem Arbeitsrechner im Büro (Linux)",
            ip: "2001:db8:85a3:0000:0000:8a2e:0370:7334",
            auth_method: "oidc",
          }),
          session({
            id: "ses_01jd0000000000000000000003",
            device_label: "Safari on iPhone",
            auth_method: "passkey",
            ip: null,
          }),
        ],
        accountKeys: [
          apiKey({}),
          apiKey({
            id: "key_01jd0000000000000000000002",
            prefix: "qrstuvwx",
            description: "Backup-Automatisierung für den Survival-Weltenbummler-Hauptserver",
            scopes: ["server.backups.create", "server.backups.read"],
            allowed_ips: ["203.0.113.0/24", "2001:db8::/48"],
            expires_at: null,
            last_used_at: null,
            last_used_ip: null,
          }),
          // TASK-0296: expires in under 14 days (warning mark) and has more
          // addresses than the table shows inline (popover).
          apiKey({
            id: "key_01jd0000000000000000000004",
            prefix: "ijklmnop",
            description: "Monitoring",
            scopes: ["server.details.read"],
            allowed_ips: ["192.0.2.10", "192.0.2.11", "2001:db8:42::/64"],
            created_at: "2026-10-12T08:00:00Z",
            expires_at: new Date(Date.now() + 9 * 86_400_000).toISOString(),
            last_used_at: new Date(Date.now() - 2 * 3_600_000).toISOString(),
            last_used_ip: "192.0.2.10",
          }),
        ],
        sshKeys: [
          {
            id: "sshk_01jd0000000000000000000001",
            name: "Arbeitsrechner im Büro mit einem besonders langen Gerätenamen (Linux)",
            type: "ssh-ed25519",
            fingerprint: MOCK_SSH_KEYS.ed25519Fingerprint,
            created_at: "2026-11-04T12:00:00Z",
          },
          {
            id: "sshk_01jd0000000000000000000002",
            name: "CI",
            type: "ecdsa-sha2-nistp256",
            fingerprint: MOCK_SSH_KEYS.ecdsaFingerprint,
            created_at: "2026-11-05T12:00:00Z",
          },
        ],
        appKeys: [
          apiKey({
            id: "key_01jd0000000000000000000003",
            kind: "application",
            prefix: "mnopqrst",
            description: "Abrechnung",
            scopes: ["admin.servers.read", "admin.users.read"],
            created_by: ADMIN_ID,
          }),
        ],
        idps: [
          provider({}),
          provider({
            id: "idp_01jd0000000000000000000002",
            kind: "github",
            name: "GitHub",
            client_id: "Iv1.0123456789abcdef",
            issuer: null,
            scopes: [],
            identity_count: 0,
            enabled: false,
            redirect_uri:
              "https://panel.example.com/api/client/auth/oauth/idp_01jd0000000000000000000002/callback",
          }),
        ],
      };
    default:
      return base;
  }
}

export interface AuthAccountContext {
  /** SPEC-0014 D40: the instance's app.units as the account carries it (read-only). */
  instanceUnits?: () => "binary" | "decimal" | undefined;
  auth: () => AuthMockState;
  user: () => User;
  signedIn: () => boolean;
  setSignedIn: (value: boolean) => void;
  checkPassword: (password: string) => boolean;
  setPassword: (password: string) => void;
  nextId: (prefix: string) => string;
  save: () => void;
  /** TASK-0176 (D26): the mock user owns a server (409 account_owns_servers). */
  ownsServers?: () => boolean;
  /** TASK-0490: one attempt of the export budget shared with the admin export, or its 429. */
  spendExport?: () => Response | undefined;
}

const BASE32 = "abcdefghijklmnopqrstuvwxyz234567";

function randomBase32(length: number, alphabet = BASE32): string {
  const bytes = crypto.getRandomValues(new Uint8Array(length));
  return Array.from(bytes, (byte) => alphabet[byte % 32]).join("");
}

function randomChallenge(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes))
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replace(/=+$/, "");
}

function recoveryCodes(): { codes: string[] } {
  return { codes: Array.from({ length: 10 }, () => `${randomBase32(5)}-${randomBase32(5)}`) };
}

const inMinutes = (minutes: number) => new Date(Date.now() + minutes * 60_000).toISOString();

export function createAuthAccountHandlers(ctx: AuthAccountContext): HttpHandler[] {
  const auth = () => ctx.auth();
  const factorKinds = (): MfaFactorKind[] => [
    ...auth().factors,
    ...(auth().passkeys.some((key) => !key.suspect) ? (["passkey"] as const) : []),
  ];
  const inSudo = () => {
    const until = auth().sudoUntil;
    return until !== null && Date.parse(until) > Date.now();
  };
  const grantSudo = () => {
    auth().sudoUntil = inMinutes(15);
    ctx.save();
    return json({ sudo_until: auth().sudoUntil ?? inMinutes(15) });
  };
  const pendingIs = (state: PendingState) => auth().pending === state;
  const finishPending = () => {
    auth().pending = null;
    auth().pendingExpiresAt = null;
    ctx.setSignedIn(true);
    ctx.save();
    return json({ state: "authenticated" as const, user: ctx.user() });
  };
  const completeSetup = () => {
    auth().recoveryRemaining = 10;
    const result = finishPending();
    void result;
    return json({
      state: "authenticated" as const,
      user: ctx.user(),
      recovery_codes: recoveryCodes(),
    });
  };
  /** The checks of an authenticated account route; sudo when `sensitive`. */
  const guard = (sensitive: boolean) => {
    if (auth().pending !== null) return problem("mfa_required");
    if (!ctx.signedIn()) return problem("unauthorized");
    if (sensitive && !inSudo()) return problem("sudo_required");
    return undefined;
  };
  const lists = () => {
    if (auth().lists === "loading") return new Promise<never>(() => {});
    if (auth().lists === "error") return problem("internal");
    return undefined;
  };
  const checkCode = (code: string, valid: string) => {
    if (code === MOCK_LOCKED_CODE) return problem("mfa_locked", { retryAfterSeconds: 60 });
    return code === valid ? undefined : problem("mfa_invalid");
  };
  const assertionOptions = (userVerification: "required" | "preferred", withAllowList: boolean) =>
    json({
      challenge_id: ctx.nextId("wac"),
      expires_at: inMinutes(5),
      public_key: {
        challenge: randomChallenge(),
        rpId: window.location.hostname,
        timeout: 60_000,
        userVerification,
        ...(withAllowList
          ? {
              allowCredentials: auth().passkeys.map((key) => ({
                id: key.credential_id,
                type: "public-key" as const,
              })),
            }
          : {}),
      },
    });
  const registrationOptions = () =>
    json({
      challenge_id: ctx.nextId("wac"),
      expires_at: inMinutes(5),
      public_key: {
        rp: { id: window.location.hostname, name: "Halvo" },
        user: {
          id: btoa(ctx.user().id).replaceAll("=", ""),
          name: ctx.user().username,
          displayName: ctx.user().username,
        },
        challenge: randomChallenge(),
        pubKeyCredParams: [
          { type: "public-key" as const, alg: -7 },
          { type: "public-key" as const, alg: -257 },
        ],
        timeout: 60_000,
        excludeCredentials: auth().passkeys.map((key) => ({
          id: key.credential_id,
          type: "public-key" as const,
        })),
        authenticatorSelection: {
          residentKey: "required" as const,
          userVerification: "required" as const,
        },
        attestation: "none" as const,
      },
    });
  const knownPasskey = (credentialId: string) => {
    const passkey = auth().passkeys.find((key) => key.credential_id === credentialId);
    if (passkey === undefined) return { error: problem("invalid_credentials") };
    if (passkey.suspect) return { error: problem("passkey_suspect") };
    passkey.last_used_at = new Date().toISOString();
    return { passkey };
  };
  const addPasskey = (credentialId: string, name: string): Passkey => {
    const stored: StoredPasskey = {
      id: ctx.nextId("pk"),
      credential_id: credentialId,
      name,
      created_at: new Date().toISOString(),
      last_used_at: null,
      backup_eligible: true,
      backup_state: false,
      suspect: false,
    };
    auth().passkeys.push(stored);
    const { credential_id: _credential, ...passkey } = stored;
    return passkey;
  };
  const publicPasskey = ({ credential_id: _credential, ...passkey }: StoredPasskey): Passkey =>
    passkey;
  /** The field errors of the account settings in a PATCH body (TASK-0177). */
  const settingsErrors = (body: Schemas["AccountUpdate"]): FieldError[] => {
    const errors: FieldError[] = [];
    if (body.timezone !== undefined && !/^[A-Za-z0-9_+/-]{1,64}$/.test(body.timezone)) {
      errors.push({ pointer: "/timezone", code: "validation_failed" });
    }
    const limits = {
      console_font_size: [10, 24],
      console_scrollback: [500, 100_000],
      graph_period_minutes: [1, 60],
    } as const;
    for (const [key, [min, max]] of Object.entries(limits)) {
      const value = body.preferences?.[key as keyof typeof limits];
      if (value !== undefined && (!Number.isInteger(value) || value < min || value > max)) {
        errors.push({ pointer: `/preferences/${key}`, code: "validation_failed" });
      }
    }
    return errors;
  };
  const applySettings = (body: Schemas["AccountUpdate"]) => {
    const { username: _username, ...changes } = body;
    if (Object.keys(changes).length === 0) return;
    const current = auth().settings ?? DEFAULT_SETTINGS;
    auth().settings = {
      timezone: changes.timezone ?? current.timezone,
      language: changes.language ?? current.language,
      preferences: { ...current.preferences, ...changes.preferences },
      security_notices: changes.security_notices ?? current.security_notices,
    };
  };
  const account = (): Account => {
    const settings = auth().settings ?? DEFAULT_SETTINGS;
    const instanceUnits = ctx.instanceUnits?.();
    return {
      ...ctx.user(),
      email_verified: auth().emailVerified,
      has_password: auth().hasPassword,
      ...settings,
      preferences: {
        ...settings.preferences,
        ...(instanceUnits !== undefined ? { instance_units: instanceUnits } : {}),
      },
      sftp: { password_login: auth().sftpPasswordLogin ?? true },
      created_at: "2026-11-01T12:00:00Z",
    };
  };
  const makeKey = (
    kind: "account" | "application",
    body: {
      description: string;
      format?: Schemas["ApiKeyFormat"];
      scopes?: string[];
      allowed_ips?: string[];
      expires_at?: string | null;
    },
  ) => {
    const format = body.format ?? "halvo";
    const start = `halvo_${kind === "account" ? "k" : "a"}_`;
    const random = randomBase32(32);
    const { secret, ...parts } =
      format === "halvo"
        ? {
            format,
            identifier: `${start}${random.slice(0, 8)}`,
            prefix: random.slice(0, 8),
            secret: `${start}${random}_${randomBase32(7)}`,
          }
        : compatKeyParts(kind, format);
    const key: ApiKey = {
      id: ctx.nextId("key"),
      kind,
      ...parts,
      description: body.description,
      ...(body.scopes !== undefined ? { scopes: body.scopes } : {}),
      allowed_ips: body.allowed_ips ?? [],
      expires_at: body.expires_at ?? null,
      last_used_at: null,
      last_used_ip: null,
      created_at: new Date().toISOString(),
      ...(kind === "application" ? { created_by: ctx.user().id } : {}),
    };
    return { key, created: { ...key, key: secret } };
  };

  return [
    // --- State probe and the second step -------------------------------------------------
    onGet("/api/client/auth/state", () => {
      const pending = auth().pending;
      if (pending === null && !ctx.signedIn()) {
        return new Response(JSON.stringify({ state: "none" }), {
          status: 401,
          headers: { "Content-Type": "application/json" },
        });
      }
      const body = {
        state: pending ?? ("authenticated" as const),
        factors: factorKinds(),
        pending_expires_at: auth().pendingExpiresAt,
        sudo_until: inSudo() ? auth().sudoUntil : null,
      };
      // The panel's clock: the SPA compares sudo_until with it, not with its own.
      return new Response(JSON.stringify(body), {
        headers: { "Content-Type": "application/json", Date: new Date().toUTCString() },
      });
    }),
    onPost("/api/client/auth/mfa/totp", async ({ request }) => {
      if (!pendingIs("mfa_pending")) return problem("unauthorized");
      const { code } = await request.json();
      return checkCode(code, MOCK_TOTP_CODE) ?? finishPending();
    }),
    onPost("/api/client/auth/mfa/recovery", async ({ request }) => {
      if (!pendingIs("mfa_pending")) return problem("unauthorized");
      const { code } = await request.json();
      const failure = checkCode(code.toLowerCase(), MOCK_RECOVERY_CODE);
      if (failure !== undefined) return failure;
      auth().recoveryRemaining = Math.max(0, auth().recoveryRemaining - 1);
      return finishPending();
    }),
    onPost("/api/client/auth/mfa/email/request", async () => {
      if (!pendingIs("mfa_pending")) return problem("unauthorized");
      await delay(300);
      return new Response(null, { status: 202 });
    }),
    onPost("/api/client/auth/mfa/email/verify", async ({ request }) => {
      if (!pendingIs("mfa_pending")) return problem("unauthorized");
      const { code } = await request.json();
      return checkCode(code, MOCK_EMAIL_CODE) ?? finishPending();
    }),
    onPost("/api/client/auth/mfa/passkey/options", () =>
      pendingIs("mfa_pending") ? assertionOptions("preferred", true) : problem("unauthorized"),
    ),
    onPost("/api/client/auth/mfa/passkey/verify", async ({ request }) => {
      if (!pendingIs("mfa_pending")) return problem("unauthorized");
      const { credential } = await request.json();
      const found = knownPasskey(credential.id);
      return found.error ?? finishPending();
    }),
    onPost("/api/client/auth/passkey/options", () => assertionOptions("required", false)),
    onPost("/api/client/auth/passkey/verify", async ({ request }) => {
      const { credential } = await request.json();
      await delay(300);
      const found = knownPasskey(credential.id);
      if (found.error !== undefined) return found.error;
      return finishPending();
    }),
    // --- First-factor setup (mfa_setup_required) -------------------------------------------
    onPost("/api/client/auth/setup/totp", () => {
      if (!pendingIs("mfa_setup_required")) return problem("unauthorized");
      const secret = randomBase32(32, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567");
      return json({
        secret,
        otpauth_uri: `otpauth://totp/Halvo:${ctx.user().username}?secret=${secret}&issuer=Halvo`,
        qr_png: MOCK_QR_PNG,
      });
    }),
    onPost("/api/client/auth/setup/totp/confirm", async ({ request }) => {
      if (!pendingIs("mfa_setup_required")) return problem("unauthorized");
      const { code } = await request.json();
      const failure = checkCode(code, MOCK_TOTP_CODE);
      if (failure !== undefined) return failure;
      auth().factors.push("totp");
      return completeSetup();
    }),
    onPost("/api/client/auth/setup/email", async () => {
      if (!pendingIs("mfa_setup_required")) return problem("unauthorized");
      if (!auth().emailVerified) return problem("conflict");
      await delay(300);
      return new Response(null, { status: 202 });
    }),
    onPost("/api/client/auth/setup/email/confirm", async ({ request }) => {
      if (!pendingIs("mfa_setup_required")) return problem("unauthorized");
      const { code } = await request.json();
      const failure = checkCode(code, MOCK_EMAIL_CODE);
      if (failure !== undefined) return failure;
      auth().factors.push("email");
      return completeSetup();
    }),
    onPost("/api/client/auth/setup/passkey/options", () =>
      pendingIs("mfa_setup_required") ? registrationOptions() : problem("unauthorized"),
    ),
    onPost("/api/client/auth/setup/passkey", async ({ request }) => {
      if (!pendingIs("mfa_setup_required")) return problem("unauthorized");
      const body = await request.json();
      addPasskey(body.credential.id, body.name);
      return completeSetup();
    }),
    onPost("/api/client/auth/recover", async ({ request }) => {
      const body = await request.json();
      if (body.ticket !== MOCK_RECOVERY_TICKET) return problem("recovery_ticket_invalid");
      if ([...body.new_password].length < 15) {
        return problem("validation_failed", {
          errors: [{ pointer: "/new_password", code: "validation_failed" }],
        });
      }
      ctx.setPassword(body.new_password);
      auth().factors = [];
      auth().passkeys = [];
      auth().recoveryRemaining = 0;
      if (auth().enforced) {
        auth().pending = "mfa_setup_required";
        auth().pendingExpiresAt = inMinutes(10);
        ctx.setSignedIn(false);
        ctx.save();
        return json({ state: "mfa_setup_required" as const, factors: [] });
      }
      return finishPending();
    }),
    // --- Sudo ------------------------------------------------------------------------------
    onPost("/api/client/auth/sudo", async ({ request }) => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      const body = await request.json();
      switch (body.method) {
        case "password":
          return ctx.checkPassword(body.password ?? "")
            ? grantSudo()
            : problem("invalid_credentials");
        case "totp":
          return checkCode(body.code ?? "", MOCK_TOTP_CODE) ?? grantSudo();
        case "recovery_code":
          return checkCode((body.code ?? "").toLowerCase(), MOCK_RECOVERY_CODE) ?? grantSudo();
        case "passkey": {
          const found = knownPasskey(body.credential?.id ?? "");
          return found.error ?? grantSudo();
        }
      }
    }),
    onPost(
      "/api/client/auth/sudo/passkey/options",
      () => guard(false) ?? assertionOptions("required", true),
    ),
    onPost("/api/client/auth/sudo/email/request", async () => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      await delay(300);
      return new Response(null, { status: 202 });
    }),
    onPost("/api/client/auth/sudo/email/verify", async ({ request }) => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      const { code } = await request.json();
      return checkCode(code, MOCK_EMAIL_CODE) ?? grantSudo();
    }),
    onGet("/api/client/auth/oauth/providers", () =>
      json({
        data: auth()
          .idps.filter((idp) => idp.enabled)
          .map((idp) => ({ id: idp.id, kind: idp.kind, name: idp.name })),
      }),
    ),
    // --- Account reads and factors ---------------------------------------------------------
    onGet("/api/client/account", () => guard(false) ?? json(account())),
    // --- Profile, email change and deletion (TASK-0176; D25, D26, D33, D46, D88) -----------
    onPatch("/api/client/account", async ({ request }) => {
      const body = await request.json();
      const blocked = guard(body.username !== undefined);
      if (blocked !== undefined) return blocked;
      // The whole update is checked before anything changes (no partial update).
      const renaming = body.username !== undefined && body.username !== ctx.user().username;
      const errors = settingsErrors(body);
      if (renaming && !/^[a-z0-9][a-z0-9_.-]{2,31}$/.test(body.username ?? "")) {
        errors.unshift({ pointer: "/username", code: "validation_failed" });
      }
      if (errors.length > 0) return problem("validation_failed", { errors });
      const changes = auth().usernameChanges ?? 0;
      if (renaming) {
        if (TAKEN_USERNAMES.includes(body.username ?? "")) return problem("conflict");
        if (changes >= 3) return problem("username_change_limited", { retryAfterSeconds: 86_400 });
      }
      if (renaming && body.username !== undefined) {
        auth().usernameChanges = changes + 1;
        ctx.user().username = body.username;
      }
      // TASK-0177: the account settings outside D9 (no sudo).
      applySettings(body);
      ctx.save();
      return json(account());
    }),
    onPost("/api/client/account/email", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const { email } = await request.json();
      if (!/^[^\s@]+@[^\s@]+$/.test(email)) {
        return problem("validation_failed", {
          errors: [{ pointer: "/email", code: "validation_failed" }],
        });
      }
      const requests = auth().emailChangeRequests ?? 0;
      if (requests >= 3) return problem("email_change_limited", { retryAfterSeconds: 3_600 });
      auth().emailChangeRequests = requests + 1;
      // SPEC-0009 D98: a taken address answers like a free one, but no link
      // goes to it (the older pending change stays).
      if (!TAKEN_EMAILS.includes(email.toLowerCase())) auth().pendingEmail = email;
      ctx.save();
      return new Response(null, { status: 202 });
    }),
    onPost("/api/client/account/email/confirm", async ({ request }) => {
      // The link works with or without a session and never needs sudo (D46, D63).
      const { token } = await request.json();
      if (token === MOCK_EMAIL_LIMITED_TOKEN) {
        return problem("rate_limited", { retryAfterSeconds: 1_800 });
      }
      const target = auth().pendingEmail;
      if (token !== MOCK_EMAIL_CHANGE_TOKEN || target === undefined || target === null) {
        return problem("token_invalid");
      }
      ctx.user().email = target;
      auth().emailVerified = true;
      auth().pendingEmail = null;
      // RevokeUser: every session of the account signs in again.
      auth().sudoUntil = null;
      ctx.setSignedIn(false);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onDelete("/api/client/account", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const body = await request.json();
      // D26: the password or a passkey assertion is re-entered; without a
      // password the sudo ticket suffices (D88).
      if (body.challenge_id !== undefined && body.credential !== undefined) {
        const { error } = knownPasskey(body.credential.id);
        if (error !== undefined) return error;
      } else if (auth().hasPassword && !ctx.checkPassword(body.password ?? "")) {
        return problem("invalid_credentials");
      }
      if (ctx.ownsServers?.() === true) return problem("account_owns_servers");
      // The mock has a single root admin: the signed-in admin.
      if (ctx.user().root_admin) return problem("last_root_admin");
      auth().sudoUntil = null;
      auth().sessions = [];
      ctx.setSignedIn(false);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onGet(
      "/api/client/account/mfa",
      () =>
        guard(false) ??
        lists() ??
        json({
          factors: factorKinds(),
          passkeys: auth().passkeys.length,
          recovery_codes_remaining: auth().recoveryRemaining,
          required: auth().enforced,
          email_verified: auth().emailVerified,
        }),
    ),
    onPost("/api/client/account/mfa/totp/setup", () => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (auth().factors.includes("totp")) return problem("conflict");
      const secret = randomBase32(32, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567");
      return json({
        secret,
        otpauth_uri: `otpauth://totp/Halvo:${ctx.user().username}?secret=${secret}&issuer=Halvo`,
        qr_png: MOCK_QR_PNG,
      });
    }),
    onPost("/api/client/account/mfa/totp/confirm", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const { code } = await request.json();
      const failure = checkCode(code, MOCK_TOTP_CODE);
      if (failure !== undefined) return failure;
      const first = factorKinds().length === 0;
      auth().factors.push("totp");
      if (first) auth().recoveryRemaining = 10;
      ctx.save();
      return json({ recovery_codes: first ? recoveryCodes() : null });
    }),
    onDelete("/api/client/account/mfa/totp", () => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (!auth().factors.includes("totp")) return problem("not_found");
      if (auth().enforced && factorKinds().length === 1) return problem("mfa_last_factor");
      auth().factors = auth().factors.filter((kind) => kind !== "totp");
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/client/account/mfa/email", () => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (auth().factors.includes("email")) return problem("conflict");
      const first = factorKinds().length === 0;
      auth().factors.push("email");
      if (first) auth().recoveryRemaining = 10;
      ctx.save();
      return json({ recovery_codes: first ? recoveryCodes() : null });
    }),
    onDelete("/api/client/account/mfa/email", () => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (!auth().factors.includes("email")) return problem("not_found");
      if (auth().enforced && factorKinds().length === 1) return problem("mfa_last_factor");
      auth().factors = auth().factors.filter((kind) => kind !== "email");
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/client/account/mfa/recovery-codes", () => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (factorKinds().length === 0) return problem("conflict");
      auth().recoveryRemaining = 10;
      ctx.save();
      return json(recoveryCodes());
    }),
    // --- Passkeys --------------------------------------------------------------------------
    onGet(
      "/api/client/account/passkeys",
      () => guard(false) ?? lists() ?? json({ data: auth().passkeys.map(publicPasskey) }),
    ),
    onPost("/api/client/account/passkeys/options", () => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (auth().passkeys.length >= 20) return problem("passkey_limit_reached");
      return registrationOptions();
    }),
    onPost("/api/client/account/passkeys", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const body = await request.json();
      const first = factorKinds().length === 0;
      const passkey = addPasskey(body.credential.id, body.name);
      if (first) auth().recoveryRemaining = 10;
      ctx.save();
      return json({ passkey, recovery_codes: first ? recoveryCodes() : null }, 201);
    }),
    onPatch("/api/client/account/passkeys/{passkey_id}", async ({ params, request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const passkey = auth().passkeys.find((key) => key.id === params.passkey_id);
      if (passkey === undefined) return problem("not_found");
      passkey.name = (await request.json()).name;
      ctx.save();
      return json(publicPasskey(passkey));
    }),
    onDelete("/api/client/account/passkeys/{passkey_id}", ({ params }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const passkey = auth().passkeys.find((key) => key.id === params.passkey_id);
      if (passkey === undefined) return problem("not_found");
      const remaining = auth().passkeys.filter((key) => key !== passkey && !key.suspect);
      if (
        auth().enforced &&
        auth().factors.length === 0 &&
        remaining.length === 0 &&
        !passkey.suspect
      ) {
        return problem("mfa_last_factor");
      }
      auth().passkeys = auth().passkeys.filter((key) => key !== passkey);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    // --- Identities ------------------------------------------------------------------------
    onGet(
      "/api/client/account/identities",
      () => guard(false) ?? lists() ?? json({ data: auth().identities }),
    ),
    onDelete("/api/client/account/identities/{identity_id}", ({ params }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const identity = auth().identities.find((entry) => entry.id === params.identity_id);
      if (identity === undefined) return problem("not_found");
      if (!auth().hasPassword && auth().passkeys.length === 0 && auth().identities.length === 1) {
        return problem("identity_last_login_method");
      }
      auth().identities = auth().identities.filter((entry) => entry !== identity);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    // --- Sessions --------------------------------------------------------------------------
    onGet(
      "/api/client/account/sessions",
      () => guard(false) ?? lists() ?? json({ data: auth().sessions, next_cursor: null }),
    ),
    onDelete("/api/client/account/sessions/{session_id}", ({ params }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const target = auth().sessions.find((entry) => entry.id === params.session_id);
      if (target === undefined) return problem("not_found");
      if (target.current) return problem("conflict");
      auth().sessions = auth().sessions.filter((entry) => entry !== target);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/client/account/sessions/revoke-others", () => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const revoked = auth().sessions.filter((entry) => !entry.current).length;
      auth().sessions = auth().sessions.filter((entry) => entry.current);
      ctx.save();
      return json({ revoked });
    }),
    // --- Account export (TASK-0148 FT-P1): the own data as a JSON attachment, sudo ---------
    onGet("/api/client/account/export", () => {
      const blocked = guard(true) ?? lists() ?? ctx.spendExport?.();
      if (blocked !== undefined) return blocked;
      const exportedAt = new Date().toISOString();
      const body: Schemas["AccountExport"] = {
        format: "halvo.account-export.v1",
        exported_at: exportedAt,
        account: account(),
        mfa: {
          factors: factorKinds(),
          passkeys: auth().passkeys.length,
          recovery_codes_remaining: auth().recoveryRemaining,
          required: auth().enforced,
          email_verified: auth().emailVerified,
        },
        passkeys: auth().passkeys.map(publicPasskey),
        identities: auth().identities,
        sessions: auth().sessions.map((entry) => ({
          ...entry,
          user_agent: entry.ip === null ? null : "Mozilla/5.0 (mock)",
        })),
        api_keys: auth().accountKeys,
        ssh_keys: auth().sshKeys ?? [],
        servers: [],
        activity: [],
        truncated: [],
      };
      return new Response(JSON.stringify(body), {
        status: 200,
        headers: {
          "Content-Type": "application/json",
          "Content-Disposition": `attachment; filename="halvo-account-export-${exportedAt.slice(0, 10)}.json"`,
          "Cache-Control": "no-store",
        },
      });
    }),
    // --- API keys --------------------------------------------------------------------------
    onGet(
      "/api/client/account/api-keys",
      () => guard(false) ?? lists() ?? json({ data: auth().accountKeys, next_cursor: null }),
    ),
    onPost("/api/client/account/api-keys", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (auth().accountKeys.length >= 25) return problem("api_key_limit_reached");
      const { key, created } = makeKey("account", await request.json());
      auth().accountKeys.push(key);
      ctx.save();
      return json(created, 201);
    }),
    onDelete("/api/client/account/api-keys/{key_id}", ({ params }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const before = auth().accountKeys.length;
      auth().accountKeys = auth().accountKeys.filter((key) => key.id !== params.key_id);
      if (auth().accountKeys.length === before) return problem("not_found");
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    // --- SSH keys and the SFTP login mode (TASK-0153) ------------------------------------------
    onGet(
      "/api/client/account/ssh-keys",
      () => guard(false) ?? lists() ?? json({ data: auth().sshKeys ?? [] }),
    ),
    onPost("/api/client/account/ssh-keys", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const body = await request.json();
      const keys = auth().sshKeys ?? [];
      if (keys.length >= 50) return problem("ssh_key_limit_reached");
      const parsed = parseMockSshKey(body.public_key);
      if (!parsed.ok) return problem("ssh_key_invalid", { detail: parsed.detail });
      const fingerprint = await sshFingerprint(parsed.blob);
      if (keys.some((key) => key.fingerprint === fingerprint)) return problem("ssh_key_exists");
      const key: Schemas["SshKey"] = {
        id: ctx.nextId("sshk"),
        name: body.name,
        type: parsed.type,
        fingerprint,
        created_at: new Date().toISOString(),
      };
      auth().sshKeys = [...keys, key];
      ctx.save();
      return json(key, 201);
    }),
    onDelete("/api/client/account/ssh-keys/{ssh_key_id}", ({ params }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const keys = auth().sshKeys ?? [];
      const rest = keys.filter((key) => key.id !== params.ssh_key_id);
      if (rest.length === keys.length) return problem("not_found");
      auth().sshKeys = rest;
      // D72: every other session of the account ends.
      auth().sessions = auth().sessions.filter((entry) => entry.current);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onPatch("/api/client/account/sftp", async ({ request }) => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      const body = await request.json();
      auth().sftpPasswordLogin = body.password_login;
      ctx.save();
      return json({ password_login: body.password_login });
    }),
    onGet("/api/application/api-keys", () => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      if (!ctx.user().root_admin) return problem("forbidden");
      return lists() ?? json({ data: auth().appKeys, next_cursor: null });
    }),
    onPost("/api/application/api-keys", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (!ctx.user().root_admin) return problem("forbidden");
      const body = await request.json();
      const format = body.format ?? "halvo";
      if (
        body.scopes === undefined ||
        body.scopes.length === 0 ||
        (format !== "halvo" && !compatScopesAccepted(format, body.scopes))
      ) {
        return problem("validation_failed", {
          errors: [{ pointer: "/scopes", code: "validation_failed" }],
        });
      }
      const { key, created } = makeKey("application", body);
      auth().appKeys.push(key);
      ctx.save();
      return json(created, 201);
    }),
    onDelete("/api/application/api-keys/{key_id}", ({ params }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      const before = auth().appKeys.length;
      auth().appKeys = auth().appKeys.filter((key) => key.id !== params.key_id);
      if (auth().appKeys.length === before) return problem("not_found");
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    // --- Identity providers ----------------------------------------------------------------
    onGet("/api/application/identity-providers", () => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      if (!ctx.user().root_admin) return problem("forbidden");
      return lists() ?? json({ data: auth().idps, next_cursor: null });
    }),
    onGet("/api/application/identity-providers/{idp_id}", ({ params }) => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      const idp = auth().idps.find((entry) => entry.id === params.idp_id);
      return idp === undefined ? problem("not_found") : json(idp);
    }),
    onPost("/api/application/identity-providers", async ({ request }) => {
      const blocked = guard(true);
      if (blocked !== undefined) return blocked;
      if (!ctx.user().root_admin) return problem("root_session_required");
      const body = await request.json();
      const id = ctx.nextId("idp");
      const { client_secret: secret, ...rest } = body;
      const idp = provider({
        ...rest,
        id,
        client_id: body.client_id ?? "",
        has_client_secret: secret !== undefined,
        issuer: body.issuer ?? null,
        discovery_url: body.discovery_url ?? null,
        scopes: body.scopes ?? [],
        ca_pem: body.ca_pem ?? null,
        identity_count: 0,
        redirect_uri: `${window.location.origin}/api/client/auth/oauth/${id}/callback`,
        created_at: new Date().toISOString(),
        updated_at: new Date().toISOString(),
      });
      auth().idps.push(idp);
      ctx.save();
      return json(idp, 201);
    }),
    onPatch("/api/application/identity-providers/{idp_id}", async ({ params, request }) => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      const idp = auth().idps.find((entry) => entry.id === params.idp_id);
      if (idp === undefined) return problem("not_found");
      const body = await request.json();
      const widens =
        body.create_users === true ||
        body.link_by_email === true ||
        body.allow_private_network === true ||
        body.azp_required === false ||
        body.issuer !== undefined ||
        body.client_id !== undefined ||
        body.ca_pem !== undefined;
      if (widens && !inSudo()) return problem("sudo_required");
      if (
        idp.identity_count > 0 &&
        (body.issuer !== undefined || body.discovery_url !== undefined)
      ) {
        return problem("identity_provider_in_use");
      }
      const { client_secret: secret, ...rest } = body;
      Object.assign(idp, rest, {
        has_client_secret: idp.has_client_secret || secret !== undefined,
        updated_at: new Date().toISOString(),
      });
      ctx.save();
      return json(idp);
    }),
    onDelete("/api/application/identity-providers/{idp_id}", ({ params }) => {
      const blocked = guard(false);
      if (blocked !== undefined) return blocked;
      const idp = auth().idps.find((entry) => entry.id === params.idp_id);
      if (idp === undefined) return problem("not_found");
      auth().idps = auth().idps.filter((entry) => entry !== idp);
      auth().identities = auth().identities.filter((entry) => entry.idp_id !== idp.id);
      ctx.save();
      return new Response(null, { status: 204 });
    }),
  ];
}

/** The login result of a correct password for the mock account (D1). */
export function loginStateFor(authState: AuthMockState): "authenticated" | PendingState {
  const factors = authState.factors.length + authState.passkeys.length;
  if (factors > 0) return "mfa_pending";
  if (authState.enforced) return "mfa_setup_required";
  return "authenticated";
}
