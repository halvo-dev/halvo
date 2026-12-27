/** The pages of the sign-in steps; neither a post-login target nor a redirect source. */
export const SIGN_IN_STEP_PATHS: ReadonlySet<string> = new Set([
  "/login",
  "/login/mfa",
  "/login/setup",
  "/recover",
]);

/**
 * Returns `next` as a same-origin relative path, or undefined if it is anything
 * else (absolute URL, protocol-relative, backslash tricks, a sign-in step page).
 * Only the result of this function may be used as a post-login target.
 */
export function safeNext(next: unknown): string | undefined {
  if (typeof next !== "string" || next === "") return undefined;
  // Only plain absolute paths: "/x", never "//host", "/\host" or "http:".
  if (!next.startsWith("/") || next.startsWith("//") || next.startsWith("/\\")) return undefined;
  // Control characters and backslashes can be normalized into a host by URL parsers.
  for (const char of next) {
    const code = char.codePointAt(0) ?? 0;
    if (code <= 0x1f || code === 0x7f || char === "\\") return undefined;
  }
  let url: URL;
  try {
    url = new URL(next, window.location.origin);
  } catch {
    return undefined;
  }
  if (url.origin !== window.location.origin) return undefined;
  // "/.//host" resolves to the path "//host": returned as it is, it would name a host.
  if (url.pathname.startsWith("//")) return undefined;
  // Never back into a sign-in step (SPEC-0009: second step, setup, recovery link).
  if (SIGN_IN_STEP_PATHS.has(url.pathname) || url.pathname.startsWith("/login/")) return undefined;
  return `${url.pathname}${url.search}${url.hash}`;
}
