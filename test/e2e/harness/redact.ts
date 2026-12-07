// Redaction and scanning of E2E artifacts (TASK-0011 criterion 7, S-13,
// SPEC-0002 D41 and AC-43).
//
// Every secret of a run is registered with a label (see run-state.ts). Before
// an artifact leaves a test, its bytes are rewritten so that no registered
// value remains; ZIP archives (Playwright traces) are rewritten entry by
// entry. The scanner then reads every artifact again and reports the labels,
// never the values, of anything that is still there.
//
// Short values (a one-byte hidden egg variable, D41) cannot be matched
// everywhere: the byte occurs in ordinary text. They are registered with an
// anchor, the variable's environment name, and match only as a delimited
// token (`"~"`, `>~<`, `=~` at a line end) within ANCHOR_WINDOW bytes after
// an occurrence of the anchor: where an API body, a form, a DOM snapshot or
// a log line puts a variable's value next to its name. A short value that
// appears far from its name is not found; that is the documented limit.

import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { isZip, readZip, writeZip } from "./zip.ts";

export const REDACTED = "[redacted]";

/** Secrets shorter than this are refused: redacting them would hit ordinary text. */
export const MIN_SECRET_LENGTH = 12;

export interface Secret {
  label: string;
  value: string;
  /** Set for short values: they match only near this text (see the file comment). */
  anchor?: string;
}

/** Bytes after an anchor in which a short value is looked for. */
export const ANCHOR_WINDOW = 2048;

/** Bytes that may precede and follow a short value for it to count as a token. */
const LEFT_DELIMITERS = new Set([...`"'>=`].map((c) => c.charCodeAt(0)));
// A backslash ends a value inside a JSON string (`\"`, `\n`).
const RIGHT_DELIMITERS = new Set([...`"'<\r\n\\`].map((c) => c.charCodeAt(0)));

const isAnchored = (s: Secret): boolean => s.anchor !== undefined;

/** Byte ranges `[start, end)` of an anchored secret's value in `buf`. */
export function anchoredRanges(buf: Buffer, secret: Secret): Array<[number, number]> {
  if (secret.anchor === undefined || secret.anchor === "" || secret.value === "") {
    return [];
  }
  const anchor = Buffer.from(secret.anchor, "utf8");
  const value = Buffer.from(secret.value, "utf8");
  const ranges: Array<[number, number]> = [];
  let lastEnd = 0;
  for (let a = buf.indexOf(anchor); a !== -1; a = buf.indexOf(anchor, a + anchor.length)) {
    const windowEnd = Math.min(buf.length, a + anchor.length + ANCHOR_WINDOW);
    let i = buf.indexOf(value, Math.max(a + anchor.length, lastEnd));
    while (i !== -1 && i + value.length <= windowEnd) {
      const before = buf[i - 1];
      const after = buf[i + value.length];
      if (
        before !== undefined &&
        LEFT_DELIMITERS.has(before) &&
        (after === undefined || RIGHT_DELIMITERS.has(after))
      ) {
        ranges.push([i, i + value.length]);
        lastEnd = i + value.length;
      }
      i = buf.indexOf(value, i + value.length);
    }
  }
  return ranges;
}

function redactAnchored(buf: Buffer, secret: Secret): { buf: Buffer; count: number } {
  const ranges = anchoredRanges(buf, secret);
  if (ranges.length === 0) {
    return { buf, count: 0 };
  }
  const marker = Buffer.from(REDACTED, "utf8");
  const parts: Buffer[] = [];
  let start = 0;
  for (const [from, to] of ranges) {
    parts.push(buf.subarray(start, from), marker);
    start = to;
  }
  parts.push(buf.subarray(start));
  return { buf: Buffer.concat(parts), count: ranges.length };
}

/**
 * The forms in which a secret can appear in an artifact: raw, URL-encoded,
 * JSON-escaped and base64 (HAR and trace bodies of binary responses).
 */
export function secretForms(value: string): string[] {
  const forms = new Set<string>([
    value,
    encodeURIComponent(value),
    JSON.stringify(value).slice(1, -1),
    Buffer.from(value, "utf8").toString("base64"),
    Buffer.from(value, "utf8").toString("base64url"),
  ]);
  // Longest first, so a secret that contains another one is replaced whole.
  return [...forms]
    .filter((f) => f.length >= MIN_SECRET_LENGTH)
    .sort((a, b) => b.length - a.length);
}

function allForms(secrets: readonly Secret[]): Buffer[] {
  const forms = new Set<string>();
  for (const s of secrets.filter((x) => !isAnchored(x))) {
    for (const f of secretForms(s.value)) {
      forms.add(f);
    }
  }
  return [...forms].sort((a, b) => b.length - a.length).map((f) => Buffer.from(f, "utf8"));
}

function replaceAll(
  buf: Buffer,
  needle: Buffer,
  replacement: Buffer,
): { buf: Buffer; count: number } {
  let index = buf.indexOf(needle);
  if (index === -1) {
    return { buf, count: 0 };
  }
  const parts: Buffer[] = [];
  let start = 0;
  let count = 0;
  while (index !== -1) {
    parts.push(buf.subarray(start, index), replacement);
    start = index + needle.length;
    count++;
    index = buf.indexOf(needle, start);
  }
  parts.push(buf.subarray(start));
  return { buf: Buffer.concat(parts), count };
}

export function redactBuffer(
  buf: Buffer,
  secrets: readonly Secret[],
): { buf: Buffer; count: number } {
  const marker = Buffer.from(REDACTED, "utf8");
  let out = buf;
  let total = 0;
  for (const form of allForms(secrets)) {
    const r = replaceAll(out, form, marker);
    out = r.buf;
    total += r.count;
  }
  for (const s of secrets.filter(isAnchored)) {
    const r = redactAnchored(out, s);
    out = r.buf;
    total += r.count;
  }
  return { buf: out, count: total };
}

export function redactText(text: string, secrets: readonly Secret[]): string {
  return redactBuffer(Buffer.from(text, "utf8"), secrets).buf.toString("utf8");
}

/** Redacts one file in place, ZIP archives entry by entry. Returns the number of replacements. */
export function redactFile(path: string, secrets: readonly Secret[]): number {
  const original = readFileSync(path);
  let count = 0;
  let output: Buffer;
  if (isZip(original)) {
    const entries = readZip(original).map((entry) => {
      const r = redactBuffer(entry.data, secrets);
      count += r.count;
      return { name: entry.name, data: r.buf };
    });
    output = count > 0 ? writeZip(entries) : original;
  } else {
    const r = redactBuffer(original, secrets);
    count = r.count;
    output = r.buf;
  }
  if (count > 0) {
    writeFileSync(path, output);
  }
  return count;
}

export function listFiles(root: string): string[] {
  let entries: string[];
  try {
    entries = readdirSync(root);
  } catch {
    return [];
  }
  const files: string[] = [];
  for (const name of entries) {
    const path = join(root, name);
    const st = statSync(path);
    if (st.isDirectory()) {
      files.push(...listFiles(path));
    } else if (st.isFile()) {
      files.push(path);
    }
  }
  return files;
}

export function redactTree(root: string, secrets: readonly Secret[]): number {
  let total = 0;
  for (const file of listFiles(root)) {
    total += redactFile(file, secrets);
  }
  return total;
}

export interface Finding {
  /** Path relative to the scanned root, plus `!entry` for a ZIP entry. */
  where: string;
  /** Label of the secret, never its value. */
  label: string;
}

function scanBuffer(
  buf: Buffer,
  secrets: readonly Secret[],
  where: string,
  findings: Finding[],
): void {
  for (const s of secrets) {
    const found = isAnchored(s)
      ? anchoredRanges(buf, s).length > 0
      : secretForms(s.value).some((f) => buf.includes(Buffer.from(f, "utf8")));
    if (found) {
      findings.push({ where, label: s.label });
    }
  }
}

export function scanTree(root: string, secrets: readonly Secret[]): Finding[] {
  return scanFiles(listFiles(root), secrets, root);
}

/** Scans the given files (and their ZIP entries); `where` is relative to `root`. */
export function scanFiles(
  files: readonly string[],
  secrets: readonly Secret[],
  root: string,
): Finding[] {
  const findings: Finding[] = [];
  for (const file of files) {
    const rel = relative(root, file);
    const buf = readFileSync(file);
    // The raw bytes first: a ZIP entry stored uncompressed is visible there too.
    scanBuffer(buf, secrets, rel, findings);
    if (isZip(buf)) {
      for (const entry of readZip(buf)) {
        scanBuffer(entry.data, secrets, `${rel}!${entry.name}`, findings);
      }
    }
  }
  return findings;
}

/** Counts redaction markers, to prove that secrets reached the artifacts and were removed. */
export function countMarkers(root: string): number {
  const marker = Buffer.from(REDACTED, "utf8");
  let total = 0;
  const count = (buf: Buffer) => {
    let i = buf.indexOf(marker);
    while (i !== -1) {
      total++;
      i = buf.indexOf(marker, i + marker.length);
    }
  };
  for (const file of listFiles(root)) {
    const buf = readFileSync(file);
    if (isZip(buf)) {
      for (const entry of readZip(buf)) {
        count(entry.data);
      }
    } else {
      count(buf);
    }
  }
  return total;
}
