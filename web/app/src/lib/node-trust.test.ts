import { afterEach, describe, expect, it, vi } from "vitest";
import {
  guardNodeRequest,
  hasIpv6Literal,
  installNodeOriginWatch,
  isNewNodeOrigin,
  isNodeCertificateError,
  type NodeCertificateError,
  nodeTrustBrowser,
  nodeTrustOrigin,
  nodeTrustSplit,
  nodeTrustStepsOpen,
  noteNewNodeOrigin,
  noteNodeSocketOpened,
  probeNodeTrust,
  rememberNodeTrustSteps,
  resetNodeTrustMemory,
  subscribeNewNodeOrigins,
} from "@/lib/node-trust";

afterEach(() => {
  vi.unstubAllGlobals();
  resetNodeTrustMemory();
});

describe("nodeTrustOrigin", () => {
  it.each([
    ["wss://node-1.example.com:8443/api/servers/srv_1/console", "https://node-1.example.com:8443"],
    ["https://203.0.113.7:8443/api/servers/srv_1/fs", "https://203.0.113.7:8443"],
    ["https://node.example.com/x?token=abc#frag", "https://node.example.com"],
    ["wss://user:secret@node.example.com:8443/console", "https://node.example.com:8443"],
  ])("takes the origin of %s", (url, origin) => {
    expect(nodeTrustOrigin(url)).toBe(origin);
  });

  it.each([
    "ws://127.0.0.1:8443/console",
    "http://127.0.0.1:8443",
    "javascript:alert(1)",
    "nope",
    "",
  ])("has no certificate to trust for %j", (url) => {
    expect(nodeTrustOrigin(url)).toBeUndefined();
  });
});

describe("probeNodeTrust", () => {
  it("is true for any answer, even an error status (the handshake worked)", async () => {
    const fetchMock = vi.fn(() => Promise.resolve(new Response(null, { status: 404 })));
    vi.stubGlobal("fetch", fetchMock);
    await expect(probeNodeTrust("https://node.example.com:8443")).resolves.toBe(true);
    expect(fetchMock).toHaveBeenCalledWith(
      "https://node.example.com:8443/health/live",
      expect.objectContaining({
        mode: "no-cors",
        credentials: "omit",
        referrerPolicy: "no-referrer",
        cache: "no-store",
      }),
    );
  });

  it("is false when the request fails, for example on an untrusted certificate", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    await expect(probeNodeTrust("https://node.example.com:8443")).resolves.toBe(false);
  });

  it("is false when the node does not answer in time", async () => {
    vi.useFakeTimers();
    vi.stubGlobal(
      "fetch",
      (_url: string, init: RequestInit) =>
        new Promise((_resolve, reject) => {
          init.signal?.addEventListener("abort", () =>
            reject(new DOMException("t", "TimeoutError")),
          );
        }),
    );
    const result = probeNodeTrust("https://node.example.com:8443");
    await vi.advanceTimersByTimeAsync(15_000);
    await expect(result).resolves.toBe(false);
    vi.useRealTimers();
  });
});

describe("guardNodeRequest", () => {
  const url = "https://node.example.com:8443/api/servers/srv_1/fs";

  it("turns a network failure of an unreachable node into a certificate error", async () => {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Failed to fetch")));
    const failure = await guardNodeRequest(url, () => Promise.reject(new TypeError("x"))).catch(
      (error: unknown) => error,
    );
    expect(isNodeCertificateError(failure)).toBe(true);
    expect((failure as NodeCertificateError).origin).toBe("https://node.example.com:8443");
  });

  it("keeps the original failure when the node itself answers the probe", async () => {
    vi.stubGlobal("fetch", () => Promise.resolve(new Response(null, { status: 404 })));
    const original = new TypeError("CORS");
    await expect(guardNodeRequest(url, () => Promise.reject(original))).rejects.toBe(original);
  });

  it("does not probe for other errors, aborts or results", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    const abort = new DOMException("canceled", "AbortError");
    await expect(guardNodeRequest(url, () => Promise.reject(abort))).rejects.toBe(abort);
    const other = new Error("boom");
    await expect(guardNodeRequest(url, () => Promise.reject(other))).rejects.toBe(other);
    await expect(guardNodeRequest(url, () => Promise.resolve(7))).resolves.toBe(7);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("console socket reached, request failed (TASK-0255, Safari)", () => {
  const url = "https://node.example.com:8443/api/servers/srv_1/fs";
  const origin = "https://node.example.com:8443";

  async function failingRequest() {
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("Load failed")));
    return guardNodeRequest(url, () => Promise.reject(new TypeError("Load failed"))).catch(
      (error: unknown) => error as NodeCertificateError,
    );
  }

  it("is not a split while no console socket reached the node", async () => {
    const failure = await failingRequest();
    expect(failure.socketReached).toBe(false);
    expect(nodeTrustSplit(origin)).toBe(false);
  });

  it("marks the split when a socket to the same origin opened earlier", async () => {
    noteNodeSocketOpened("wss://node.example.com:8443/api/servers/srv_1/ws");
    const failure = await failingRequest();
    expect(failure.socketReached).toBe(true);
    expect(nodeTrustSplit(origin)).toBe(true);
    expect(nodeTrustSplit("https://other.example.com:8443")).toBe(false);
  });

  it("clears the split once a request to the node succeeds", async () => {
    noteNodeSocketOpened("wss://node.example.com:8443/api/servers/srv_1/ws");
    await failingRequest();
    await guardNodeRequest(url, () => Promise.resolve("ok"));
    expect(nodeTrustSplit(origin)).toBe(false);
  });

  it("ignores cleartext and unparseable socket URLs", async () => {
    noteNodeSocketOpened("ws://node.example.com:8443/api/servers/srv_1/ws");
    noteNodeSocketOpened("nope");
    const failure = await failingRequest();
    expect(failure.socketReached).toBe(false);
  });
});

describe("nodeTrustBrowser", () => {
  const safariMac =
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.1 Safari/605.1.15";
  const chromeMac =
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36";
  const edgeMac = `${chromeMac} Edg/142.0.0.0`;
  const firefoxMac =
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 15.7; rv:145.0) Gecko/20100101 Firefox/145.0";
  const iphone =
    "Mozilla/5.0 (iPhone; CPU iPhone OS 27_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.1 Mobile/15E148 Safari/604.1";
  const chromeIos =
    "Mozilla/5.0 (iPhone; CPU iPhone OS 27_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/142.0 Mobile/15E148 Safari/604.1";
  const chromeWindows =
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36";

  it.each([
    [safariMac, 0, "safari-macos"],
    [safariMac, 5, "apple-mobile"], // iPadOS asks for the desktop site
    [iphone, 5, "apple-mobile"],
    [chromeIos, 5, "apple-mobile"],
    [chromeMac, 0, "other"],
    [edgeMac, 0, "other"],
    [firefoxMac, 0, "other"],
    [chromeWindows, 0, "other"],
    ["", 0, "other"],
  ] as const)("classifies %s (touch points %i) as %s", (userAgent, touch, expected) => {
    expect(nodeTrustBrowser(userAgent, touch)).toBe(expected);
  });
});

describe("the hint's steps disclosure (TASK-0308)", () => {
  // Task: TASK-0308 AC-01
  it("starts closed, and open only in the split case", () => {
    expect(nodeTrustStepsOpen(false)).toBe(false);
    expect(nodeTrustStepsOpen(true)).toBe(true);
  });

  // Task: TASK-0308 AC-01
  it("keeps the user's choice for later hints in this tab", () => {
    rememberNodeTrustSteps(true);
    expect(nodeTrustStepsOpen(false)).toBe(true);
    rememberNodeTrustSteps(false);
    expect(nodeTrustStepsOpen(true)).toBe(false);
    resetNodeTrustMemory();
    expect(nodeTrustStepsOpen(false)).toBe(false);
  });
});

describe("a node that got another address (TASK-0704)", () => {
  const NEW = "https://fsn-1.example.net:8443";
  const refused = (blockedURI: string, effectiveDirective = "connect-src") =>
    document.dispatchEvent(
      Object.assign(new Event("securitypolicyviolation"), { blockedURI, effectiveDirective }),
    );

  // Task: TASK-0704 AC-03
  it("is known once the page's policy refuses a connection to it", () => {
    const listener = vi.fn();
    const unsubscribe = subscribeNewNodeOrigins(listener);
    const stop = installNodeOriginWatch();
    refused(`${NEW}/health/live`, "img-src");
    refused("wss");
    expect(isNewNodeOrigin(NEW)).toBe(false);
    refused(`${NEW}/health/live`);
    refused(`${NEW}/api/servers/srv_1/fs/entries`);
    expect(isNewNodeOrigin(NEW)).toBe(true);
    expect(isNewNodeOrigin("https://node-1.example.com:8443")).toBe(false);
    expect(listener).toHaveBeenCalledTimes(1);
    unsubscribe();
    stop();
    refused("https://fsn-2.example.net:8443/health/live");
    expect(isNewNodeOrigin("https://fsn-2.example.net:8443")).toBe(false);
    noteNewNodeOrigin("https://fsn-3.example.net");
    expect(listener).toHaveBeenCalledTimes(1);
  });

  // Task: TASK-0704 AC-03
  it("is not known for an IPv6 address, which no policy names, so that a reload would not help", () => {
    const literal = "https://[2001:db8::5]:8443";
    const stop = installNodeOriginWatch();
    refused(`${literal}/health/live`);
    noteNewNodeOrigin(literal);
    expect(isNewNodeOrigin(literal)).toBe(false);
    stop();
    expect([hasIpv6Literal(literal), hasIpv6Literal("wss://[::1]/x")]).toEqual([true, true]);
    expect([NEW, "https://192.0.2.1:8443", "[2001:db8::5]"].map(hasIpv6Literal)).toEqual([
      false,
      false,
      false,
    ]);
  });
});
