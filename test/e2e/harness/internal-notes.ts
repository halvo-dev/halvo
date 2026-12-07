// Internal notes for the harness's own unit tests (TASK-0324).
//
// Specs, task files, the CI runner provisioning and the release evidence are
// maintainer notes: the public repository does not carry them. A private
// path resolves at the repository root first, then under $HALVO_INTERNAL_DIR
// (default internal-notes, relative to the repository root). Without either
// the tests that check those files are skipped with the same line the Go
// tools print ("internal notes not present: <check> skipped").

import { existsSync, readFileSync } from "node:fs";
import { isAbsolute, join, resolve } from "node:path";
import { REPO_ROOT } from "./run-state.ts";

/** The internal-notes directory for a repository root. */
export function internalDir(root: string = REPO_ROOT): string {
  const dir = process.env["HALVO_INTERNAL_DIR"] || "internal-notes";
  return isAbsolute(dir) ? dir : resolve(root, dir);
}

/** The absolute path of a private path, or undefined in public mode. */
export function internalPath(rel: string, root: string = REPO_ROOT): string | undefined {
  for (const base of [root, internalDir(root)]) {
    const p = join(base, rel);
    if (existsSync(p)) return p;
  }
  return undefined;
}

/** A private file for a test: its text, or "" and a skip reason in public mode. */
export interface InternalFile {
  text: string;
  /** node:test's `skip` option: false when present, else the skip line. */
  skip: string | false;
}

export function internalFile(rel: string, root: string = REPO_ROOT): InternalFile {
  const p = internalPath(rel, root);
  if (p === undefined) return { text: "", skip: notPresent(rel) };
  return { text: readFileSync(p, "utf8"), skip: false };
}

/** The skip reason for check in public mode. */
export function notPresent(check: string): string {
  return `internal notes not present: ${check} skipped`;
}
