// TASK-0704: every token names the address of the node it is for. When the node
// does not answer any more, a new token tells whether it has moved; no token goes
// to another address than its own, also when the old one still answers.
import { afterEach, describe, expect, it, vi } from "vitest";
import { fileErrorMessage } from "@/features/files/file-messages";
import { FilesApi } from "@/features/files/files-api";
import { type FilesToken, FilesTokenSource } from "@/features/files/files-token";
import { ApiError } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { installNodeOriginWatch, isNewNodeOrigin, resetNodeTrustMemory } from "@/lib/node-trust";
import { makeFilesToken } from "@/mocks/fixtures";

// Uploads with a progress go through XMLHttpRequest, everything else through fetch.
vi.mock("@/features/files/xhr-fetch", () => ({
  xhrFetch: () => (request: Request) => fetch(request),
}));

const SERVER = "srv_01jd0000000000000000000001";
const OLD = "https://node-1.example.com:8443";
const NEW = "https://fsn-1.example.net:8443";

/** Files of a node that no browser reaches; `next` answers every later token request. */
async function filesOf(next: () => Promise<string>) {
  vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
  const tokenAt = (origin: string): FilesToken =>
    makeFilesToken({
      access: "read",
      base_url: `${origin}/api/servers/${SERVER}/fs`,
      expires_at: new Date(Date.now() + 600_000).toISOString(),
    });
  const fetchToken = vi.fn(async () => tokenAt(await next()));
  fetchToken.mockResolvedValueOnce(tokenAt(OLD));
  const read = new FilesTokenSource({ access: "read", fetchToken });
  await read.renew();
  return { files: new FilesApi(SERVER, read, undefined, fetchToken), read, fetchToken };
}

afterEach(() => {
  vi.unstubAllGlobals();
  resetNodeTrustMemory();
});

describe("files of a node that moved", () => {
  // Task: TASK-0704 AC-03
  it("names the new address and asks for a reload", async () => {
    await activateLocale("en");
    const { files, read, fetchToken } = await filesOf(async () => NEW);
    const error: unknown = await files.list(".").catch((reason: unknown) => reason);
    expect(error).toMatchObject({ name: "NodeCertificateError", origin: NEW });
    expect(isNewNodeOrigin(NEW)).toBe(true);
    expect(fetchToken).toHaveBeenCalledTimes(2);
    expect(fileErrorMessage(i18n, error)).toBe(
      "The node has a new address, fsn-1.example.net:8443. Reload the page.",
    );
    read.dispose();
  });

  // Task: TASK-0704 AC-03
  it.each([
    ["the same address", async () => OLD],
    [
      "no token",
      async () => {
        throw new ApiError(409, undefined);
      },
    ],
  ])("keeps the hint about the certificate for %s", async (_, next) => {
    const { files, read } = await filesOf(next);
    await expect(files.list(".")).rejects.toMatchObject({
      name: "NodeCertificateError",
      origin: OLD,
    });
    expect(isNewNodeOrigin(OLD)).toBe(false);
    read.dispose();
  });
});

describe("a token of a node that moved while the old address still answers", () => {
  /** The files with token 1 for OLD; every later token is for NEW, and `answer` serves both. */
  async function opened(answer: (request: Request) => Response | Error) {
    const sent: string[] = [];
    vi.stubGlobal("fetch", async (input: Request | string, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const token = request.headers.get("authorization")?.replace("Bearer ", "");
      if (token !== undefined) sent.push(`${new URL(request.url).origin} ${token}`);
      const response = answer(request);
      if (response instanceof Error) throw response;
      return response;
    });
    let issued = 0;
    const fetchToken = async (access: FilesToken["access"]): Promise<FilesToken> => {
      issued += 1;
      const first = issued <= 2;
      return {
        ...makeFilesToken({
          access,
          base_url: `${first ? OLD : NEW}/api/servers/${SERVER}/fs`,
          expires_at: new Date(Date.now() + 600_000).toISOString(),
        }),
        token: `${access}-${first ? "old" : "new"}`,
      };
    };
    const read = new FilesTokenSource({ access: "read", fetchToken });
    const write = new FilesTokenSource({ access: "write", fetchToken });
    await read.renew();
    await write.renew();
    return {
      sent,
      files: new FilesApi(SERVER, read, write, () => fetchToken("read")),
      renew: () => Promise.all([read.renew(), write.renew()]),
      dispose: () => {
        read.dispose();
        write.dispose();
      },
    };
  }
  const answer = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": status === 200 ? "application/json" : "application/problem+json" },
    });
  const listing = () => answer({ path: ".", entries: [], truncated: false });

  // Task: TASK-0704 AC-03
  it("goes to the new address, at once and for every later request", async () => {
    const { files, sent, dispose } = await opened((request) =>
      request.url.startsWith(OLD)
        ? answer({ code: "token_expired", status: 401, title: "x", type: "about:blank" }, 401)
        : listing(),
    );
    await files.list(".");
    await files.list(".");
    expect(sent).toEqual([`${OLD} read-old`, `${NEW} read-new`, `${NEW} read-new`]);
    dispose();
  });

  // Task: TASK-0704 AC-03
  it.each([
    ["a change", (files: FilesApi) => files.createDirectory("plugins")],
    [
      "a saved file",
      (files: FilesApi) => files.writeContent({ path: "a.txt", mode: "replace", body: "a" }),
    ],
    [
      "an upload",
      (files: FilesApi) =>
        files.writeContent({ path: "a.txt", mode: "create", body: "a", onProgress: () => {} }),
    ],
  ])("goes to the new address after a renewal in the background: %s", async (_, run) => {
    const { files, sent, renew, dispose } = await opened(() => answer({}));
    await run(files);
    await renew();
    await run(files);
    expect(sent).toEqual([`${OLD} write-old`, `${NEW} write-new`]);
    dispose();
  });

  // Task: TASK-0704 AC-03
  it("goes nowhere when the page's policy refuses the new address, and the hint asks for a reload", async () => {
    await activateLocale("en");
    const stop = installNodeOriginWatch();
    const { files, sent, renew, dispose } = await opened((request) => {
      if (request.url.startsWith(OLD)) return listing();
      sent.length = 0; // The browser refuses it before anything is sent.
      document.dispatchEvent(
        Object.assign(new Event("securitypolicyviolation"), {
          blockedURI: request.url,
          effectiveDirective: "connect-src",
        }),
      );
      return new TypeError("Failed to fetch");
    });
    await renew();
    const error: unknown = await files.list(".").catch((reason: unknown) => reason);
    expect(sent).toEqual([]);
    expect(fileErrorMessage(i18n, error)).toBe(
      "The node has a new address, fsn-1.example.net:8443. Reload the page.",
    );
    dispose();
    stop();
  });
});
