// Passkeys through Chromium's virtual authenticator (SPEC-0009 D6, AC-16,
// TASK-0089).
//
// The SPEC-0009 suite runs the panel with HALVO_PUBLIC_URL=http://localhost:<port>
// (a passkey needs a host name as RP ID; `localhost` is a secure context
// over HTTP). A page on that origin calls navigator.credentials.create/get
// with the options the panel returned (WebAuthn Level 3 JSON, parsed by
// PublicKeyCredential.parse*OptionsFromJSON) and returns
// PublicKeyCredential.toJSON(), the RegistrationResponseJSON or
// AuthenticationResponseJSON the contract takes. The authenticator is a CDP
// virtual authenticator (CTAP2, internal transport, resident keys, user
// verification on, presence simulated), so no UI and no hardware is needed.
// Chromium only: Playwright's Firefox and WebKit have no such authenticator.

import type { BrowserContext, CDPSession, Page } from "@playwright/test";

export interface VirtualAuthenticator {
  id: string;
  cdp: CDPSession;
  /** Resident credentials it holds: their IDs only (never the private keys CDP returns). */
  credentialIds(): Promise<string[]>;
  remove(): Promise<void>;
}

/** Adds a CTAP2 platform authenticator with user verification to `page`. */
export async function addVirtualAuthenticator(
  context: BrowserContext,
  page: Page,
): Promise<VirtualAuthenticator> {
  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable", { enableUI: false });
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
  return {
    id: authenticatorId,
    cdp,
    async credentialIds() {
      const { credentials } = await cdp.send("WebAuthn.getCredentials", { authenticatorId });
      return credentials.filter((c) => c.isResidentCredential).map((c) => c.credentialId);
    },
    async remove() {
      await cdp.send("WebAuthn.removeVirtualAuthenticator", { authenticatorId });
      await cdp.detach();
    },
  };
}

type Json = Record<string, unknown>;

/**
 * navigator.credentials.create with the panel's creation options in `page`
 * (whose origin must be the panel's public URL); returns the JSON response.
 */
export function createCredential(page: Page, publicKey: unknown): Promise<Json> {
  return page.evaluate(async (options) => {
    const PKC = PublicKeyCredential as unknown as {
      parseCreationOptionsFromJSON?: (o: unknown) => PublicKeyCredentialCreationOptions;
    };
    if (PKC.parseCreationOptionsFromJSON === undefined) {
      throw new Error("this browser lacks PublicKeyCredential.parseCreationOptionsFromJSON");
    }
    const cred = (await navigator.credentials.create({
      publicKey: PKC.parseCreationOptionsFromJSON(options),
    })) as PublicKeyCredential | null;
    if (cred === null) throw new Error("navigator.credentials.create returned null");
    return cred.toJSON() as unknown as Record<string, unknown>;
  }, publicKey);
}

/** navigator.credentials.get with the panel's request options in `page`. */
export function getAssertion(page: Page, publicKey: unknown): Promise<Json> {
  return page.evaluate(async (options) => {
    const PKC = PublicKeyCredential as unknown as {
      parseRequestOptionsFromJSON?: (o: unknown) => PublicKeyCredentialRequestOptions;
    };
    if (PKC.parseRequestOptionsFromJSON === undefined) {
      throw new Error("this browser lacks PublicKeyCredential.parseRequestOptionsFromJSON");
    }
    const cred = (await navigator.credentials.get({
      publicKey: PKC.parseRequestOptionsFromJSON(options),
    })) as PublicKeyCredential | null;
    if (cred === null) throw new Error("navigator.credentials.get returned null");
    return cred.toJSON() as unknown as Record<string, unknown>;
  }, publicKey);
}

/** Random base64url bytes for the harness's own self-check (no panel challenge). */
export const randomChallenge = (bytes = 32): string =>
  Buffer.from(crypto.getRandomValues(new Uint8Array(bytes))).toString("base64url");
