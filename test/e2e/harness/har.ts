// HAR checks of the artifact scan (SPEC-0003 AC-47, TASK-0026).
//
// The browser's download form (SPEC-0003 § 7.5, D8) posts the files token in
// its body. A HAR records that body, so the scan must prove two things: the
// form POST reached a HAR at all (the check is not vacuous) and every token
// field in it was redacted. SPEC-0014 D34, D47 (TASK-0138): the file
// manager's download now exchanges its token for a download session
// (`/fs/download-sessions`), and the archive download posts one too
// (`/fs/download-archive`); both are form POSTs with the token in the body.

import { REDACTED } from "./redact.ts";

interface HarEntry {
  request?: {
    method?: string;
    url?: string;
    headers?: Array<{ name?: string; value?: string }>;
    postData?: { text?: string; params?: Array<{ name?: string; value?: string }> };
  };
}

export interface DownloadPost {
  url: string;
  /** The values of the `token` field, from the body text and the parsed params. */
  tokens: string[];
}

/**
 * Every POST to a File API download form endpoint in a HAR document: the
 * single-file form `/fs/download` and, since TASK-0133, the SPA's form POST
 * that opens a download session (`/fs/download-sessions`, answered with a
 * 303 to the session); both carry the files token in the body.
 */
export function downloadPosts(harText: string): DownloadPost[] {
  let entries: HarEntry[];
  try {
    entries = (JSON.parse(harText) as { log?: { entries?: HarEntry[] } }).log?.entries ?? [];
  } catch {
    return [];
  }
  const posts: DownloadPost[] = [];
  for (const entry of entries) {
    const req = entry.request;
    if (req?.method !== "POST" || req.url === undefined) {
      continue;
    }
    let path: string;
    try {
      path = new URL(req.url).pathname;
    } catch {
      continue;
    }
    if (!/^\/api\/servers\/[^/]+\/fs\/download(-sessions|-archive)?$/.test(path)) {
      continue;
    }
    const tokens: string[] = [];
    const text = req.postData?.text;
    if (text !== undefined) {
      tokens.push(...new URLSearchParams(text).getAll("token"));
    }
    for (const p of req.postData?.params ?? []) {
      if (p.name === "token" && p.value !== undefined) {
        tokens.push(decodeURIComponentSafe(p.value));
      }
    }
    posts.push({ url: req.url, tokens });
  }
  return posts;
}

function decodeURIComponentSafe(value: string): string {
  try {
    return decodeURIComponent(value.replace(/\+/g, " "));
  } catch {
    return value;
  }
}

/** True if the post carried a token field and every one of them is the redaction marker. */
export const tokenRedacted = (post: DownloadPost): boolean =>
  post.tokens.length > 0 && post.tokens.every((t) => t === REDACTED);

/**
 * File API requests whose URL or Referer carries a credential (review F3):
 * `token=` (a files token belongs in the body or the Authorization header
 * only) or the redaction marker (a registered secret that reached a URL).
 * Pure, unit-tested.
 */
export function fsCredentialLeaks(harText: string): string[] {
  let entries: HarEntry[];
  try {
    entries = (JSON.parse(harText) as { log?: { entries?: HarEntry[] } }).log?.entries ?? [];
  } catch {
    return [];
  }
  const leaks: string[] = [];
  const carries = (text: string) =>
    /[?&]token=/.test(text) ||
    text.includes(REDACTED) ||
    text.includes(encodeURIComponent(REDACTED));
  for (const entry of entries) {
    const url = entry.request?.url;
    if (url === undefined) continue;
    let path: string;
    try {
      path = new URL(url).pathname;
    } catch {
      continue;
    }
    if (!/^\/api\/servers\/[^/]+\/fs\//.test(path)) continue;
    if (carries(url)) leaks.push(`URL ${path}`);
    for (const h of entry.request?.headers ?? []) {
      if (h.name?.toLowerCase() === "referer" && h.value !== undefined && carries(h.value)) {
        leaks.push(`Referer of ${path}`);
      }
    }
  }
  return leaks;
}
