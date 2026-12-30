// The browser talks to a node directly (console socket, File API). With the
// default self-signed data-path certificate (SPEC-0012 D52) the browser shows
// no interstitial for those requests: they just fail. The page cannot read why,
// so it probes the node's origin once; a failed probe means "not reachable over
// TLS from this browser", which is most often an untrusted certificate (audit J-03).

/** A probe that takes longer than this counts as failed. */
export const NODE_PROBE_TIMEOUT_MS = 8_000;

/**
 * The HTTPS origin of a node URL (`wss:` or `https:`), or undefined for anything
 * else: a cleartext development node has no certificate to trust, and an
 * unparseable value must never become a link.
 */
export function nodeTrustOrigin(url: string): string | undefined {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return undefined;
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "wss:") return undefined;
  return `https://${parsed.host}`;
}

/**
 * Whether the host of `url` is an IPv6 address. A Content Security Policy has no
 * way to name one, so no page of the panel connects to such a node.
 */
export function hasIpv6Literal(url: string): boolean {
  try {
    return new URL(url).hostname.startsWith("[");
  } catch {
    return false;
  }
}

/**
 * Whether the browser completes a TLS handshake with the node's origin. Any HTTP
 * answer counts (even 404): only a network or certificate failure rejects a
 * `no-cors` fetch. Nothing is sent but a plain GET without cookies, tokens or
 * referrer, and the opaque response is never read.
 */
export async function probeNodeTrust(origin: string): Promise<boolean> {
  try {
    await fetch(`${origin}/health/live`, {
      mode: "no-cors",
      credentials: "omit",
      referrerPolicy: "no-referrer",
      cache: "no-store",
      signal: AbortSignal.timeout(NODE_PROBE_TIMEOUT_MS),
    });
    return true;
  } catch {
    return false;
  }
}

/** A request to a node failed and the node is not reachable over TLS from this browser. */
export class NodeCertificateError extends Error {
  readonly origin: string;
  /** The console socket reached this node in this tab, but the request failed (Safari, TASK-0255). */
  readonly socketReached: boolean;

  constructor(origin: string, socketReached = false) {
    super("The node is not reachable over TLS; its certificate may not be trusted");
    this.name = "NodeCertificateError";
    this.origin = origin;
    this.socketReached = socketReached;
  }
}

// TASK-0255: Safari applies a certificate exception the user accepted to the
// console socket (which rides the credentialed connection) but not to
// credentials-omitted requests such as the File API and the probe, which get
// their own connection since WebKit 325133@main. The tab remembers which node
// origins a console socket reached, so the hint can name that split. Only
// origins are kept, never URLs with tokens.
const socketOrigins = new Set<string>();
const splitOrigins = new Set<string>();

/** Called when a console socket to `url` opens. */
export function noteNodeSocketOpened(url: string): void {
  const origin = nodeTrustOrigin(url);
  if (origin !== undefined) socketOrigins.add(origin);
}

/**
 * Whether, in this tab, a console socket reached the node at `origin` and a
 * later request to it failed the probe (the Safari pattern).
 */
export function nodeTrustSplit(origin: string): boolean {
  return splitOrigins.has(origin);
}

// TASK-0704: the page may only connect to the node addresses its Content Security
// Policy names, and that list is as old as the page. A node that got another
// address since then fails like one with an untrusted certificate, but only a
// reload helps. The browser reports every connection the policy refuses.
const newOrigins = new Set<string>();
const newOriginListeners = new Set<() => void>();

/**
 * Remembers that this page cannot connect to `origin` before it is loaded again.
 * An IPv6 address is refused after a reload too, so it is not one of them.
 */
export function noteNewNodeOrigin(origin: string): void {
  if (newOrigins.has(origin) || hasIpv6Literal(origin)) return;
  newOrigins.add(origin);
  for (const listener of newOriginListeners) listener();
}

/** Whether the node at `origin` got this address after the page was loaded. */
export function isNewNodeOrigin(origin: string): boolean {
  return newOrigins.has(origin);
}

/** For `useSyncExternalStore`: the report can arrive after the failed request. */
export function subscribeNewNodeOrigins(listener: () => void): () => void {
  newOriginListeners.add(listener);
  return () => newOriginListeners.delete(listener);
}

/** Listens for connections the page's policy refuses; returns the way to stop. */
export function installNodeOriginWatch(target: Document = document): () => void {
  const onViolation = (event: SecurityPolicyViolationEvent) => {
    if (event.effectiveDirective !== "connect-src") return;
    const origin = nodeTrustOrigin(event.blockedURI);
    if (origin !== undefined) noteNewNodeOrigin(origin);
  };
  target.addEventListener("securitypolicyviolation", onViolation);
  return () => target.removeEventListener("securitypolicyviolation", onViolation);
}

// TASK-0308: the hint's steps sit behind a disclosure. It opens by itself
// only in the split case (the user already accepted the certificate and files
// still fail); once the user opens or closes it, this tab keeps that choice for
// every later hint, also after a remount (route change, retry).
let stepsChoice: boolean | undefined;

/** Whether the hint's steps start open: the user's choice in this tab, else the split case. */
export function nodeTrustStepsOpen(split: boolean): boolean {
  return stepsChoice ?? split;
}

/** Called when the user opens or closes the hint's steps. */
export function rememberNodeTrustSteps(open: boolean): void {
  stepsChoice = open;
}

/** Test helper: forgets what this tab learned about the nodes. */
export function resetNodeTrustMemory(): void {
  socketOrigins.clear();
  splitOrigins.clear();
  newOrigins.clear();
  stepsChoice = undefined;
}

/**
 * The browser family whose certificate trust needs its own instructions.
 * `safari-macos`: Safari on a Mac. `apple-mobile`: any browser on iPhone or
 * iPad (all use WebKit; iPadOS reports a Mac user agent but has touch points).
 * Narrow on purpose: anything else gets the general steps.
 */
export type NodeTrustBrowser = "safari-macos" | "apple-mobile" | "other";

export function nodeTrustBrowser(
  userAgent: string = globalThis.navigator?.userAgent ?? "",
  maxTouchPoints: number = globalThis.navigator?.maxTouchPoints ?? 0,
): NodeTrustBrowser {
  const mac = /\bMacintosh\b/.test(userAgent);
  if (/\b(iPhone|iPad|iPod)\b/.test(userAgent) || (mac && maxTouchPoints > 1)) {
    return "apple-mobile";
  }
  const safari = /\bVersion\/[\d.]+.*\bSafari\//.test(userAgent);
  const other = /\b(Chrome|Chromium|CriOS|FxiOS|EdgiOS|Edg|OPR|Firefox)\//.test(userAgent);
  return mac && safari && !other ? "safari-macos" : "other";
}

export function isNodeCertificateError(error: unknown): error is NodeCertificateError {
  return error instanceof NodeCertificateError;
}

const probes = new Map<string, Promise<boolean>>();

/** Concurrent failures against one node share one probe. */
function sharedProbe(origin: string): Promise<boolean> {
  const running = probes.get(origin);
  if (running !== undefined) return running;
  const probe = probeNodeTrust(origin).finally(() => probes.delete(origin));
  probes.set(origin, probe);
  return probe;
}

/**
 * Runs a request to the node at `url`. A network failure (`TypeError` from
 * `fetch`) is probed: if the node's origin is not reachable over TLS, the
 * failure becomes a `NodeCertificateError`; otherwise the original error stays.
 */
export async function guardNodeRequest<T>(url: string, run: () => Promise<T>): Promise<T> {
  const origin = nodeTrustOrigin(url);
  try {
    const result = await run();
    if (origin !== undefined) splitOrigins.delete(origin);
    return result;
  } catch (error) {
    if (!(error instanceof TypeError)) throw error;
    if (origin === undefined || (await sharedProbe(origin))) throw error;
    const socketReached = socketOrigins.has(origin);
    if (socketReached) splitOrigins.add(origin);
    throw new NodeCertificateError(origin, socketReached);
  }
}
