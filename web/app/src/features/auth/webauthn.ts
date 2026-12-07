// The browser side of passkeys (SPEC-0009 D6, D47). The panel sends the
// WebAuthn Level 3 JSON options and expects the JSON form of the credential
// (contract schemas WebAuthn*); this module converts both ways with its own
// base64url code, so it works in browsers without `parseRequestOptionsFromJSON`
// or `toJSON`, and it sends only the contract fields. The ceremony itself is
// `navigator.credentials`, mocked in Vitest and driven by Chromium's virtual
// authenticator in the Playwright mock project.
import type {
  WebAuthnAuthenticationResponse,
  WebAuthnCreationOptionsJSON,
  WebAuthnRegistrationResponse,
  WebAuthnRequestOptionsJSON,
} from "@/lib/api";

/** Why a browser ceremony did not produce a credential. */
export type PasskeyFailure =
  /** The user cancelled, the dialog timed out or no passkey was chosen. */
  | "cancelled"
  /** This authenticator already holds a passkey of this account (registration only). */
  | "exists"
  /** The browser or the page does not allow passkeys here (no HTTPS, wrong domain). */
  | "unavailable"
  | "failed";

export class PasskeyCeremonyError extends Error {
  readonly reason: PasskeyFailure;
  constructor(reason: PasskeyFailure) {
    super(`Passkey ceremony failed: ${reason}`);
    this.name = "PasskeyCeremonyError";
    this.reason = reason;
  }
}

/** Whether this browser offers WebAuthn at all (the buttons are hidden otherwise). */
export function passkeysSupported(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.PublicKeyCredential === "function" &&
    typeof navigator.credentials?.get === "function" &&
    typeof navigator.credentials.create === "function"
  );
}

export function base64UrlToBytes(value: string): Uint8Array<ArrayBuffer> {
  const base64 = value.replaceAll("-", "+").replaceAll("_", "/");
  const padded = base64 + "=".repeat((4 - (base64.length % 4)) % 4);
  const binary = atob(padded);
  const bytes = new Uint8Array(new ArrayBuffer(binary.length));
  for (let index = 0; index < binary.length; index += 1) bytes[index] = binary.charCodeAt(index);
  return bytes;
}

export function bytesToBase64Url(value: ArrayBuffer | ArrayBufferView): string {
  // `isView` checks internal slots, so it also holds for buffers of another realm.
  const bytes = ArrayBuffer.isView(value)
    ? new Uint8Array(value.buffer, value.byteOffset, value.byteLength)
    : new Uint8Array(value);
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

type Descriptor = NonNullable<WebAuthnRequestOptionsJSON["allowCredentials"]>[number];

const BROWSER_TRANSPORTS: readonly AuthenticatorTransport[] = [
  "usb",
  "nfc",
  "ble",
  "hybrid",
  "internal",
];

function descriptor(entry: Descriptor): PublicKeyCredentialDescriptor {
  // "smart-card" is in the contract (WebAuthn Level 3) but not in every DOM typing.
  const transports = entry.transports?.filter((value): value is AuthenticatorTransport =>
    (BROWSER_TRANSPORTS as readonly string[]).includes(value),
  );
  return {
    type: entry.type,
    id: base64UrlToBytes(entry.id),
    ...(transports !== undefined ? { transports } : {}),
  };
}

export function requestOptionsFromJSON(
  options: WebAuthnRequestOptionsJSON,
): PublicKeyCredentialRequestOptions {
  return {
    challenge: base64UrlToBytes(options.challenge),
    ...(options.timeout !== undefined ? { timeout: options.timeout } : {}),
    ...(options.rpId !== undefined ? { rpId: options.rpId } : {}),
    ...(options.allowCredentials !== undefined
      ? { allowCredentials: options.allowCredentials.map(descriptor) }
      : {}),
    ...(options.userVerification !== undefined
      ? { userVerification: options.userVerification }
      : {}),
  };
}

export function creationOptionsFromJSON(
  options: WebAuthnCreationOptionsJSON,
): PublicKeyCredentialCreationOptions {
  return {
    rp: options.rp,
    user: {
      id: base64UrlToBytes(options.user.id),
      name: options.user.name,
      displayName: options.user.displayName,
    },
    challenge: base64UrlToBytes(options.challenge),
    pubKeyCredParams: options.pubKeyCredParams,
    ...(options.timeout !== undefined ? { timeout: options.timeout } : {}),
    ...(options.excludeCredentials !== undefined
      ? { excludeCredentials: options.excludeCredentials.map(descriptor) }
      : {}),
    ...(options.authenticatorSelection !== undefined
      ? { authenticatorSelection: options.authenticatorSelection }
      : {}),
    attestation: options.attestation ?? "none",
  };
}

function attachment(credential: PublicKeyCredential): "platform" | "cross-platform" | null {
  const value = credential.authenticatorAttachment;
  return value === "platform" || value === "cross-platform" ? value : null;
}

/** Only the extension result the contract knows (`credProps.rk`). */
function extensionResults(
  credential: PublicKeyCredential,
): WebAuthnAuthenticationResponse["clientExtensionResults"] {
  const results = credential.getClientExtensionResults();
  const rk = results.credProps?.rk;
  return typeof rk === "boolean" ? { credProps: { rk } } : {};
}

function isPublicKeyCredential(value: Credential | null): value is PublicKeyCredential {
  return value !== null && value.type === "public-key" && "rawId" in value && "response" in value;
}

function ceremonyError(error: unknown): PasskeyCeremonyError {
  if (error instanceof PasskeyCeremonyError) return error;
  const name = error instanceof DOMException || error instanceof Error ? error.name : "";
  switch (name) {
    case "NotAllowedError":
    case "AbortError":
      return new PasskeyCeremonyError("cancelled");
    case "InvalidStateError":
      return new PasskeyCeremonyError("exists");
    case "SecurityError":
    case "NotSupportedError":
      return new PasskeyCeremonyError("unavailable");
    default:
      return new PasskeyCeremonyError("failed");
  }
}

/** `navigator.credentials.get` for a login, second-factor or sudo challenge. */
export async function getPasskeyAssertion(
  options: WebAuthnRequestOptionsJSON,
): Promise<WebAuthnAuthenticationResponse> {
  if (!passkeysSupported()) throw new PasskeyCeremonyError("unavailable");
  let credential: Credential | null;
  try {
    credential = await navigator.credentials.get({ publicKey: requestOptionsFromJSON(options) });
  } catch (error) {
    throw ceremonyError(error);
  }
  if (!isPublicKeyCredential(credential)) throw new PasskeyCeremonyError("cancelled");
  const response = credential.response;
  if (!("signature" in response) || !("authenticatorData" in response)) {
    throw new PasskeyCeremonyError("failed");
  }
  const assertion = response as AuthenticatorAssertionResponse;
  return {
    id: credential.id,
    rawId: bytesToBase64Url(credential.rawId),
    type: "public-key",
    response: {
      clientDataJSON: bytesToBase64Url(assertion.clientDataJSON),
      authenticatorData: bytesToBase64Url(assertion.authenticatorData),
      signature: bytesToBase64Url(assertion.signature),
      userHandle: assertion.userHandle === null ? null : bytesToBase64Url(assertion.userHandle),
    },
    authenticatorAttachment: attachment(credential),
    clientExtensionResults: extensionResults(credential),
  };
}

type Transport = NonNullable<WebAuthnRegistrationResponse["response"]["transports"]>[number];
const TRANSPORTS: readonly Transport[] = ["usb", "nfc", "ble", "smart-card", "hybrid", "internal"];

function isTransport(value: string): value is Transport {
  return (TRANSPORTS as readonly string[]).includes(value);
}

/** `navigator.credentials.create` for a new passkey. */
export async function createPasskey(
  options: WebAuthnCreationOptionsJSON,
): Promise<WebAuthnRegistrationResponse> {
  if (!passkeysSupported()) throw new PasskeyCeremonyError("unavailable");
  let credential: Credential | null;
  try {
    credential = await navigator.credentials.create({
      publicKey: creationOptionsFromJSON(options),
    });
  } catch (error) {
    throw ceremonyError(error);
  }
  if (!isPublicKeyCredential(credential)) throw new PasskeyCeremonyError("cancelled");
  const response = credential.response;
  if (!("attestationObject" in response)) throw new PasskeyCeremonyError("failed");
  const attestation = response as AuthenticatorAttestationResponse;
  const transports =
    typeof attestation.getTransports === "function"
      ? attestation.getTransports().filter(isTransport)
      : undefined;
  const authenticatorData =
    typeof attestation.getAuthenticatorData === "function"
      ? attestation.getAuthenticatorData()
      : undefined;
  const publicKey =
    typeof attestation.getPublicKey === "function" ? attestation.getPublicKey() : null;
  const algorithm =
    typeof attestation.getPublicKeyAlgorithm === "function"
      ? attestation.getPublicKeyAlgorithm()
      : undefined;
  return {
    id: credential.id,
    rawId: bytesToBase64Url(credential.rawId),
    type: "public-key",
    response: {
      clientDataJSON: bytesToBase64Url(attestation.clientDataJSON),
      attestationObject: bytesToBase64Url(attestation.attestationObject),
      ...(authenticatorData !== undefined
        ? { authenticatorData: bytesToBase64Url(authenticatorData) }
        : {}),
      ...(transports !== undefined ? { transports: transports.slice(0, 8) } : {}),
      ...(publicKey !== null ? { publicKey: bytesToBase64Url(publicKey) } : {}),
      ...(algorithm !== undefined ? { publicKeyAlgorithm: algorithm } : {}),
    },
    authenticatorAttachment: attachment(credential),
    clientExtensionResults: extensionResults(credential),
  };
}
