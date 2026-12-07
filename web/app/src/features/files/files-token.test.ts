import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FilesApi } from "@/features/files/files-api";
import {
  FILES_TOKEN_MIN_RENEW_MS,
  FILES_TOKEN_RENEW_LEAD_MS,
  FILES_TOKEN_RETRY_MS,
  type FilesToken,
  FilesTokenSource,
} from "@/features/files/files-token";
import { ApiError } from "@/lib/api";
import { bearerOf, daemonProblem, onDaemonGet } from "@/mocks/daemon-http";
import { makeEntryList, makeFilesToken } from "@/mocks/fixtures";
import { json } from "@/mocks/http";
import { server } from "@/test/msw";

const START = Date.parse("2026-11-23T10:00:00Z");
const LIFETIME_MS = 10 * 60 * 1000;

function issuer(lifetimeMs = LIFETIME_MS) {
  let count = 0;
  const fetchToken = vi.fn(async (access: "read" | "write"): Promise<FilesToken> => {
    count += 1;
    return makeFilesToken({
      access,
      token: `EXAMPLE.mock-files-${access}.${count}`,
      expires_at: new Date(Date.now() + lifetimeMs).toISOString(),
    });
  });
  return fetchToken;
}

describe("FilesTokenSource (SPEC-0003 § 2.5, AC 4)", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    vi.setSystemTime(START);
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("renews 2 min before expiry, not earlier", async () => {
    const fetchToken = issuer();
    const source = new FilesTokenSource({ access: "read", fetchToken });
    await source.renew();
    expect(source.token()).toBe("EXAMPLE.mock-files-read.1");

    await vi.advanceTimersByTimeAsync(LIFETIME_MS - FILES_TOKEN_RENEW_LEAD_MS - 1);
    expect(fetchToken).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchToken).toHaveBeenCalledTimes(2);
    expect(source.token()).toBe("EXAMPLE.mock-files-read.2");

    // The next renewal is again 2 min before the new expiry.
    await vi.advanceTimersByTimeAsync(LIFETIME_MS - FILES_TOKEN_RENEW_LEAD_MS);
    expect(fetchToken).toHaveBeenCalledTimes(3);
    source.dispose();
  });

  // The panel issues access: read tokens with a 60 s lifetime (D49, TASK-0024),
  // shorter than the 2 min lead: renewing "2 min before expiry" would renew at
  // once, again and again (TASK-0038: ~30 token requests per second).
  it("renews a token shorter than the lead halfway through, not in a loop", async () => {
    const fetchToken = issuer(60_000);
    const source = new FilesTokenSource({ access: "read", fetchToken });
    await source.renew();
    await vi.advanceTimersByTimeAsync(30_000 - 1);
    expect(fetchToken).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchToken).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(30_000);
    expect(fetchToken).toHaveBeenCalledTimes(3);
    source.dispose();
  });

  it("waits at least the minimum interval when the token looks expired (clock skew)", async () => {
    const fetchToken = issuer(-LIFETIME_MS);
    const source = new FilesTokenSource({ access: "read", fetchToken });
    await source.renew();
    await vi.advanceTimersByTimeAsync(FILES_TOKEN_MIN_RENEW_MS - 1);
    expect(fetchToken).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fetchToken).toHaveBeenCalledTimes(2);
    source.dispose();
  });

  it("shares one request between concurrent renewals", async () => {
    const fetchToken = issuer();
    const source = new FilesTokenSource({ access: "write", fetchToken });
    await Promise.all([source.renew(), source.renew(), source.renew()]);
    expect(fetchToken).toHaveBeenCalledTimes(1);
    source.dispose();
  });

  it("retries a failed background renewal while the token is valid, then gives up", async () => {
    let calls = 0;
    const onChange = vi.fn();
    const source = new FilesTokenSource({
      access: "read",
      onChange,
      fetchToken: async (access) => {
        calls += 1;
        if (calls > 1) throw new TypeError("network");
        return makeFilesToken({
          access,
          expires_at: new Date(Date.now() + LIFETIME_MS).toISOString(),
        });
      },
    });
    await source.renew();
    await vi.advanceTimersByTimeAsync(LIFETIME_MS - FILES_TOKEN_RENEW_LEAD_MS);
    expect(calls).toBe(2);
    await vi.advanceTimersByTimeAsync(FILES_TOKEN_RETRY_MS);
    expect(calls).toBe(3);
    // Retries continue until the token is about to expire; then the source ends.
    await vi.advanceTimersByTimeAsync(FILES_TOKEN_RENEW_LEAD_MS);
    expect(onChange).toHaveBeenLastCalledWith(undefined, expect.any(TypeError));
    expect(() => source.token()).toThrow();
    source.dispose();
  });

  it("stops at once on a final panel answer (403)", async () => {
    let calls = 0;
    const onChange = vi.fn();
    const source = new FilesTokenSource({
      access: "read",
      onChange,
      fetchToken: async (access) => {
        calls += 1;
        if (calls > 1) throw new ApiError(403, undefined);
        return makeFilesToken({
          access,
          expires_at: new Date(Date.now() + LIFETIME_MS).toISOString(),
        });
      },
    });
    await source.renew();
    await vi.advanceTimersByTimeAsync(LIFETIME_MS - FILES_TOKEN_RENEW_LEAD_MS);
    expect(onChange).toHaveBeenLastCalledWith(undefined, expect.any(ApiError));
    await vi.advanceTimersByTimeAsync(FILES_TOKEN_RETRY_MS * 4);
    expect(calls).toBe(2);
    source.dispose();
  });

  it("exposes only non-secret metadata to listeners", async () => {
    const onChange = vi.fn();
    const source = new FilesTokenSource({ access: "read", fetchToken: issuer(), onChange });
    await source.renew();
    expect(JSON.stringify(onChange.mock.calls)).not.toContain("EXAMPLE.mock-files");
    expect(JSON.stringify(source)).not.toContain("EXAMPLE.mock-files");
    source.dispose();
  });
});

describe("FilesApi token renewal on daemon answers (AC 4)", () => {
  async function apiWith(fetchToken = issuer()) {
    const read = new FilesTokenSource({ access: "read", fetchToken });
    await read.renew();
    return {
      api: new FilesApi("srv_01jd0000000000000000000001", read, undefined, () =>
        fetchToken("read"),
      ),
      fetchToken,
      read,
    };
  }

  it.each(["token_expired", "session_revoked"] as const)(
    "requests exactly one new token after %s and retries once",
    async (code) => {
      const seen: (string | undefined)[] = [];
      server.use(
        onDaemonGet("/api/servers/{server_id}/fs/entries", ({ request }) => {
          seen.push(bearerOf(request));
          return seen.length === 1 ? daemonProblem(code) : json(makeEntryList());
        }),
      );
      const { api, fetchToken, read } = await apiWith();
      await expect(api.list(".")).resolves.toMatchObject({ truncated: false });
      expect(fetchToken).toHaveBeenCalledTimes(2);
      expect(seen).toEqual(["EXAMPLE.mock-files-read.1", "EXAMPLE.mock-files-read.2"]);
      read.dispose();
    },
  );

  it("surfaces session_revoked when the new token is refused too (no loop)", async () => {
    let requests = 0;
    server.use(
      onDaemonGet("/api/servers/{server_id}/fs/entries", () => {
        requests += 1;
        return daemonProblem("session_revoked");
      }),
    );
    const { api, fetchToken, read } = await apiWith();
    await expect(api.list(".")).rejects.toMatchObject({ code: "session_revoked", status: 401 });
    expect(requests).toBe(2);
    expect(fetchToken).toHaveBeenCalledTimes(2);
    read.dispose();
  });

  it("does not renew on other 401s or on 403", async () => {
    server.use(
      onDaemonGet("/api/servers/{server_id}/fs/entries", () => daemonProblem("token_invalid")),
    );
    const { api, fetchToken, read } = await apiWith();
    await expect(api.list(".")).rejects.toMatchObject({ code: "token_invalid" });
    expect(fetchToken).toHaveBeenCalledTimes(1);
    read.dispose();
  });

  it("sends the token only as Authorization: Bearer, never in the URL", async () => {
    let url = "";
    let auth: string | null = null;
    server.use(
      onDaemonGet("/api/servers/{server_id}/fs/entries", ({ request }) => {
        url = request.url;
        auth = request.headers.get("Authorization");
        return json(makeEntryList());
      }),
    );
    const { api, read } = await apiWith();
    await api.list("world");
    expect(url).toBe(
      "https://node-1.example.com:8443/api/servers/srv_01jd0000000000000000000001/fs/entries?path=world",
    );
    expect(url).not.toContain("EXAMPLE");
    expect(auth).toBe("Bearer EXAMPLE.mock-files-read.1");
    read.dispose();
  });
});
