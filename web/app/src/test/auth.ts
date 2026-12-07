// SPEC-0009 test helpers: the auth state probe and a stand-in for
// `navigator.credentials` (jsdom has no WebAuthn), so the passkey flows run
// against typed MSW handlers like every other request.
import { vi } from "vitest";
import type { AuthState, MfaStatus } from "@/lib/api";
import { onGet } from "@/mocks/http";
import { server } from "@/test/msw";

export function makeAuthState(overrides: Partial<AuthState> = {}): AuthState {
  return {
    state: "authenticated",
    factors: [],
    pending_expires_at: null,
    sudo_until: null,
    ...overrides,
  };
}

export function makeMfaStatus(overrides: Partial<MfaStatus> = {}): MfaStatus {
  return {
    factors: [],
    passkeys: 0,
    recovery_codes_remaining: 0,
    required: false,
    email_verified: true,
    ...overrides,
  };
}

/**
 * Serves `GET /api/client/auth/state` with the panel's `Date` header, which
 * the sudo check compares `sudo_until` with. `serverNow` lets a test put the
 * panel's clock ahead of the browser's.
 */
export function serveAuthState(
  state: AuthState | { state: "none" },
  { serverNow = () => Date.now() }: { serverNow?: () => number } = {},
) {
  server.use(
    onGet(
      "/api/client/auth/state",
      () =>
        new Response(JSON.stringify(state), {
          status: state.state === "none" ? 401 : 200,
          headers: {
            "Content-Type": "application/json",
            Date: new Date(serverNow()).toUTCString(),
          },
        }),
    ),
  );
}

/** An authenticated session in sudo mode for the next 10 minutes. */
export function serveSudo() {
  serveAuthState(makeAuthState({ sudo_until: new Date(Date.now() + 600_000).toISOString() }));
}

const bytes = (text: string) => new TextEncoder().encode(text).buffer;

/** Only its existence matters: `passkeysSupported()` checks `typeof PublicKeyCredential`. */
class FakePublicKeyCredential {}

export const FAKE_CREDENTIAL_ID = "ZmFrZS1jcmVkZW50aWFs";

/** A PublicKeyCredential-like object as `navigator.credentials` returns it. */
function fakeCredential(response: object) {
  return {
    type: "public-key",
    id: FAKE_CREDENTIAL_ID,
    rawId: bytes("fake-credential"),
    authenticatorAttachment: "platform",
    response,
    getClientExtensionResults: () => ({ credProps: { rk: true }, other: "dropped" }),
  };
}

/**
 * Installs `window.PublicKeyCredential` and `navigator.credentials` with
 * `get`/`create` spies that resolve like an authenticator (or reject with
 * `fail`, e.g. a NotAllowedError for a cancelled dialog).
 */
export function stubCredentials({ fail }: { fail?: DOMException } = {}) {
  const get = vi.fn(async () => {
    if (fail !== undefined) throw fail;
    return fakeCredential({
      clientDataJSON: bytes("client-data"),
      authenticatorData: bytes("auth-data"),
      signature: bytes("signature"),
      userHandle: bytes("user"),
    });
  });
  const create = vi.fn(async () => {
    if (fail !== undefined) throw fail;
    return fakeCredential({
      clientDataJSON: bytes("client-data"),
      attestationObject: bytes("attestation"),
      getTransports: () => ["internal", "hybrid", "carrier-pigeon"],
      getAuthenticatorData: () => bytes("auth-data"),
      getPublicKey: () => bytes("public-key"),
      getPublicKeyAlgorithm: () => -7,
    });
  });
  vi.stubGlobal("PublicKeyCredential", FakePublicKeyCredential);
  Object.defineProperty(navigator, "credentials", {
    configurable: true,
    value: { get, create },
  });
  return { get, create };
}

/** Removes the WebAuthn stand-in again (the default jsdom: no passkeys). */
export function removeCredentials() {
  Object.defineProperty(navigator, "credentials", { configurable: true, value: undefined });
}
