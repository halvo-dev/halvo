import { describe, expect, it } from "vitest";
import {
  base64UrlToBytes,
  bytesToBase64Url,
  createPasskey,
  creationOptionsFromJSON,
  getPasskeyAssertion,
  PasskeyCeremonyError,
  passkeysSupported,
  requestOptionsFromJSON,
} from "@/features/auth/webauthn";
import { FAKE_CREDENTIAL_ID, stubCredentials } from "@/test/auth";

const CHALLENGE = "Y2hhbGxlbmdlLWJ5dGVzLTAxMjM0NTY3ODk";

describe("WebAuthn conversion (SPEC-0009 D6, AC-15)", () => {
  // AC: SPEC-0009 AC-15
  it("round-trips base64url without padding", () => {
    const bytes = new Uint8Array([0, 251, 255, 62, 63, 1]);
    const encoded = bytesToBase64Url(bytes);
    expect(encoded).not.toMatch(/[+/=]/);
    expect([...base64UrlToBytes(encoded)]).toEqual([...bytes]);
  });

  // AC: SPEC-0009 AC-15
  it("decodes the request options for navigator.credentials.get", () => {
    const options = requestOptionsFromJSON({
      challenge: CHALLENGE,
      rpId: "localhost",
      userVerification: "required",
      allowCredentials: [
        { id: FAKE_CREDENTIAL_ID, type: "public-key", transports: ["internal", "smart-card"] },
      ],
    });
    expect(new TextDecoder().decode(options.challenge as ArrayBuffer | Uint8Array)).toBe(
      "challenge-bytes-0123456789",
    );
    expect(options.rpId).toBe("localhost");
    expect(options.allowCredentials?.[0]?.transports).toEqual(["internal"]);
  });

  // AC: SPEC-0009 AC-15
  it("decodes the creation options with attestation none", () => {
    const options = creationOptionsFromJSON({
      rp: { id: "localhost", name: "Halvo" },
      user: { id: "dXNy", name: "admin", displayName: "admin" },
      challenge: CHALLENGE,
      pubKeyCredParams: [{ type: "public-key", alg: -7 }],
    });
    expect(options.attestation).toBe("none");
    expect(new TextDecoder().decode(options.user.id as Uint8Array)).toBe("usr");
  });

  // AC: SPEC-0009 AC-15
  it("is unsupported without PublicKeyCredential (jsdom)", async () => {
    expect(passkeysSupported()).toBe(false);
    await expect(getPasskeyAssertion({ challenge: CHALLENGE })).rejects.toMatchObject({
      reason: "unavailable",
    });
  });

  // AC: SPEC-0009 AC-15
  it("sends only the contract fields of an assertion", async () => {
    const { get } = stubCredentials();
    const assertion = await getPasskeyAssertion({ challenge: CHALLENGE, rpId: "localhost" });
    expect(get).toHaveBeenCalledOnce();
    expect(assertion).toEqual({
      id: FAKE_CREDENTIAL_ID,
      rawId: bytesToBase64Url(new TextEncoder().encode("fake-credential")),
      type: "public-key",
      response: {
        clientDataJSON: bytesToBase64Url(new TextEncoder().encode("client-data")),
        authenticatorData: bytesToBase64Url(new TextEncoder().encode("auth-data")),
        signature: bytesToBase64Url(new TextEncoder().encode("signature")),
        userHandle: bytesToBase64Url(new TextEncoder().encode("user")),
      },
      authenticatorAttachment: "platform",
      // Unknown extension results are dropped (additionalProperties: false).
      clientExtensionResults: { credProps: { rk: true } },
    });
  });

  // AC: SPEC-0009 AC-15
  it("maps a registration and drops unknown transports", async () => {
    stubCredentials();
    const registration = await createPasskey({
      rp: { id: "localhost", name: "Halvo" },
      user: { id: "dXNy", name: "admin", displayName: "admin" },
      challenge: CHALLENGE,
      pubKeyCredParams: [{ type: "public-key", alg: -7 }],
    });
    expect(registration.response.transports).toEqual(["internal", "hybrid"]);
    expect(registration.response.publicKeyAlgorithm).toBe(-7);
    expect(registration.response.attestationObject).toBe(
      bytesToBase64Url(new TextEncoder().encode("attestation")),
    );
  });

  it.each([
    ["NotAllowedError", "cancelled"],
    ["AbortError", "cancelled"],
    ["InvalidStateError", "exists"],
    ["SecurityError", "unavailable"],
    ["UnknownError", "failed"],
  ] as const)("reports %s as %s", async (name, reason) => {
    stubCredentials({ fail: new DOMException("no", name) });
    const failure = await createPasskey({
      rp: { id: "localhost", name: "Halvo" },
      user: { id: "dXNy", name: "admin", displayName: "admin" },
      challenge: CHALLENGE,
      pubKeyCredParams: [{ type: "public-key", alg: -7 }],
    }).catch((error: unknown) => error);
    expect(failure).toBeInstanceOf(PasskeyCeremonyError);
    expect(failure).toMatchObject({ reason });
  });
});
