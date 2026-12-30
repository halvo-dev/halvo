// Online suite helpers (SPEC-0002 AC-41, D22, TASK-0020 criterion 2).
//
// The community eggs come from the importer's compatibility corpus
// (TASK-0017, read only). The job summary lists every upstream URL and image
// a run touched with its result, the time from import to `running`, and on
// a failure names the download or pull that failed. Upstream URLs are the
// ones in an egg's install script (shell variables resolved from the
// server's variable values; a URL that still depends on the script's own
// state is listed as not probed) and the ones in the install log tail; each
// resolved URL is probed from the runner once (GET, redirects followed,
// 20 s), which is what names a failed download.

import { appendFileSync, existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { capture } from "./proc.ts";
import { redactText } from "./redact.ts";
import { ARTIFACTS_DIR, REPO_ROOT, readSecrets } from "./run-state.ts";

export const CORPUS_DIR = join(
  REPO_ROOT,
  "internal",
  "panel",
  "eggs",
  "importer",
  "testdata",
  "corpus",
);
export const SUMMARY_MD = join(ARTIFACTS_DIR, "online-summary.md");

/**
 * Finds the corpus file of an egg: the file named by `overrideEnv`, else
 * `preferred` (checked against `name`), else the first JSON file whose
 * `name` matches (sorted by path).
 */
export function findCorpusEgg(name: RegExp, overrideEnv: string, preferred?: string): string {
  const override = process.env[overrideEnv];
  if (override !== undefined && override !== "") {
    const path = join(CORPUS_DIR, override);
    if (!existsSync(path)) {
      throw new Error(`${overrideEnv}=${override}: no such corpus file`);
    }
    return path;
  }
  if (preferred !== undefined) {
    const path = join(CORPUS_DIR, preferred);
    const doc = existsSync(path)
      ? (JSON.parse(readFileSync(path, "utf8")) as { name?: unknown })
      : undefined;
    if (typeof doc?.name !== "string" || !name.test(doc.name.trim())) {
      throw new Error(`corpus file ${preferred} is missing or not an egg named ${name}`);
    }
    return path;
  }
  if (!existsSync(CORPUS_DIR)) {
    throw new Error(
      `the importer corpus is missing (${relative(REPO_ROOT, CORPUS_DIR)}, TASK-0017)`,
    );
  }
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const path = join(dir, entry.name);
      if (entry.isDirectory()) {
        walk(path);
      } else if (entry.name.endsWith(".json")) {
        files.push(path);
      }
    }
  };
  walk(CORPUS_DIR);
  for (const path of files.sort()) {
    try {
      const doc = JSON.parse(readFileSync(path, "utf8")) as { name?: unknown };
      if (typeof doc.name === "string" && name.test(doc.name.trim())) {
        return path;
      }
    } catch {
      // Not a JSON egg (attack-style files live elsewhere); skip.
    }
  }
  throw new Error(`no corpus egg named ${name} in ${relative(REPO_ROOT, CORPUS_DIR)}`);
}

export interface SourcesRow {
  repository: string;
  commit: string;
  path: string;
}

const cells = (line: string) =>
  line
    .trim()
    .replace(/^\|/, "")
    .replace(/\|$/, "")
    .split("|")
    .map((c) => c.trim().replace(/^`(.*)`$/, "$1"));

/**
 * The row of `name` in a SOURCES.md table (`| File | Repository | Commit |
 * Path | … |`, TASK-0017), with the columns found by their header; null if
 * the file has no row.
 */
export function sourcesRow(markdown: string, name: string): SourcesRow | null {
  let columns: string[] | undefined;
  for (const line of markdown.split("\n")) {
    if (!line.trim().startsWith("|")) {
      columns = undefined;
      continue;
    }
    const row = cells(line);
    if (columns === undefined) {
      columns = row.map((c) => c.toLowerCase());
      continue;
    }
    const at = (column: string) => row[(columns as string[]).indexOf(column)];
    if (at("file") === name) {
      const [repository, commit, path] = [at("repository"), at("commit"), at("path")];
      if (repository === undefined || commit === undefined || path === undefined) {
        return null;
      }
      return { repository, commit, path };
    }
  }
  return null;
}

/**
 * The raw upstream URL of a corpus file at its pinned commit, from the
 * corpus's SOURCES.md row (repository, commit, path), or null if the row
 * does not name a GitHub repository, a full commit and a path.
 */
export function upstreamRawURL(corpusFile: string): string | null {
  const name = relative(CORPUS_DIR, corpusFile);
  for (const sources of [join(CORPUS_DIR, "SOURCES.md"), join(CORPUS_DIR, "..", "SOURCES.md")]) {
    if (!existsSync(sources)) {
      continue;
    }
    const row = sourcesRow(readFileSync(sources, "utf8"), name);
    if (row === null) {
      continue;
    }
    const repo = /^https:\/\/github\.com\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+?)(\.git)?\/?$/.exec(
      row.repository,
    );
    if (repo !== null && /^[0-9a-f]{40}$/.test(row.commit) && /^[A-Za-z0-9_./-]+$/.test(row.path)) {
      return `https://raw.githubusercontent.com/${repo[1]}/${repo[2]}/${row.commit}/${row.path}`;
    }
  }
  return null;
}

const URL_PATTERN = /https?:\/\/[^\s"'<>`)]+/g;

/** Resolves `${NAME}` and `$NAME` from `values`; null if a variable stays unresolved. */
export function resolveShellVars(url: string, values: Record<string, string>): string | null {
  let unresolved = false;
  const out = url.replace(
    /\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)/g,
    (_, a, b) => {
      const value = values[(a ?? b) as string];
      if (value === undefined) {
        unresolved = true;
        return "";
      }
      return value;
    },
  );
  return unresolved || out.includes("$") ? null : out;
}

export interface UrlResult {
  url: string;
  origin: "install script" | "install log";
  result: string;
  ok: boolean | null;
}

/** HTTP 410 Gone is how an upstream API reports a sunset (PaperMC v2, D58). */
export const SUNSET = "upstream sunset";

export function probeResult(status: number): string {
  return status === 410 ? `HTTP 410 (gone: ${SUNSET})` : `HTTP ${status}`;
}

/**
 * Literal assignments at the start of a script line (`PROJECT=velocity`), so
 * URLs built from a script's own constants can be resolved and probed.
 */
export function scriptAssignments(script: string): Record<string, string> {
  const values: Record<string, string> = {};
  for (const line of script.split("\n")) {
    const m = /^([A-Za-z_][A-Za-z0-9_]*)=([A-Za-z0-9._-]+)\s*$/.exec(line.trim());
    if (m !== null) {
      values[m[1] as string] = m[2] as string;
    }
  }
  return values;
}

async function probe(url: string): Promise<{ result: string; ok: boolean }> {
  try {
    const res = await fetch(url, { redirect: "follow", signal: AbortSignal.timeout(20_000) });
    await res.body?.cancel();
    return { result: probeResult(res.status), ok: res.ok };
  } catch (err) {
    return { result: `error: ${err instanceof Error ? err.message : String(err)}`, ok: false };
  }
}

/** Upstream URLs of one install with the probe result of each. */
export async function upstreamURLs(
  script: string,
  logTail: readonly string[],
  values: Record<string, string>,
): Promise<UrlResult[]> {
  const seen = new Map<string, UrlResult>();
  const add = async (raw: string, origin: UrlResult["origin"]) => {
    const url = raw.replace(/[.,;:]+$/, "");
    const resolved = resolveShellVars(url, values);
    const key = resolved ?? url;
    if (seen.has(key)) {
      return;
    }
    if (resolved === null) {
      seen.set(key, {
        url,
        origin,
        result: "not probed (depends on the script's state)",
        ok: null,
      });
      return;
    }
    seen.set(key, { url: resolved, origin, ...(await probe(resolved)) });
  };
  for (const m of script.matchAll(URL_PATTERN)) {
    await add(m[0], "install script");
  }
  for (const line of logTail) {
    for (const m of line.matchAll(URL_PATTERN)) {
      await add(m[0], "install log");
    }
  }
  return [...seen.values()];
}

export interface ImageResult {
  ref: string;
  role: "server" | "installer";
  result: string;
  ok: boolean;
}

/** Whether Docker holds an image of the reference's repository (the daemon pulls by digest, D33). */
export async function imageResults(
  images: Array<{ ref: string; role: ImageResult["role"] }>,
): Promise<ImageResult[]> {
  const listing = await capture(
    "docker",
    ["image", "ls", "--digests", "--format", "{{.Repository}} {{.Tag}} {{.Digest}}"],
    { log: "docker-images.log", timeoutMs: 60_000 },
  ).catch(() => "");
  const rows = listing.split("\n").map((l) => l.trim().split(" "));
  return images.map(({ ref, role }) => {
    const repo = ref.replace(/@sha256:[0-9a-f]{64}$/, "").replace(/:[^:/]+$/, "");
    const bare = repo.replace(/^docker\.io\/(library\/)?/, "");
    const row = rows.find(([r]) => r === repo || r === bare);
    return row === undefined
      ? {
          ref,
          role,
          result: "not present after the run (pull failed or never attempted)",
          ok: false,
        }
      : { ref, role, result: `present (${row[2] ?? "no digest"})`, ok: true };
  });
}

export interface EggRunReport {
  egg: string;
  /** The egg's file, usually one of the corpus. */
  corpusFile: string;
  importedBy: string;
  outcome: string;
  importToRunningSeconds: number | null;
  images: ImageResult[];
  urls: UrlResult[];
}

/** Names the failing upstream pieces of a report, for a test failure message. */
export function failingUpstream(report: EggRunReport): string {
  const parts = [
    ...report.images.filter((i) => !i.ok).map((i) => `image ${i.ref} (${i.result})`),
    ...report.urls.filter((u) => u.ok === false).map((u) => `download ${u.url} (${u.result})`),
  ];
  return parts.length === 0 ? "no failing download or pull identified" : parts.join("; ");
}

const cell = (s: string) => s.replace(/\|/g, "\\|").replace(/\n/g, " ");

/** Appends one egg's section to artifacts/online-summary.md (redacted; CI adds it to the job summary). */
export function writeReport(report: EggRunReport, header: string): void {
  if (!existsSync(SUMMARY_MD)) {
    writeFileSync(SUMMARY_MD, `${header}\n\n`, { mode: 0o600 });
  }
  const lines = [
    `### ${report.egg}: ${report.outcome}`,
    "",
    `Egg file \`${relative(REPO_ROOT, report.corpusFile)}\`, imported by ${report.importedBy}; ` +
      `import → running: ${report.importToRunningSeconds === null ? "not reached" : `${report.importToRunningSeconds.toFixed(1)} s`}.`,
    "",
    "| Kind | Upstream | Result |",
    "|---|---|---|",
    ...report.images.map((i) => `| ${i.role} image | \`${cell(i.ref)}\` | ${cell(i.result)} |`),
    ...report.urls.map((u) => `| URL (${u.origin}) | \`${cell(u.url)}\` | ${cell(u.result)} |`),
    "",
  ];
  appendFileSync(SUMMARY_MD, redactText(`${lines.join("\n")}\n`, readSecrets()));
}
