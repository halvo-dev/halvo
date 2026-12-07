// File API paths (SPEC-0003 § 3 common rules): relative, `/`-separated, the
// root is `.`, never cleaned or normalized. The UI builds paths only from listed
// entry names, breadcrumb segments and single names the user typed; the daemon
// validates every path again.

export const ROOT_PATH = ".";
const MAX_PATH_BYTES = 4096;
const MAX_COMPONENTS = 64;
const MAX_COMPONENT_BYTES = 255;
const encoder = new TextEncoder();

/** The components of a path (`.` has none). */
export function pathSegments(path: string): string[] {
  return path === ROOT_PATH || path === "" ? [] : path.split("/");
}

/** `dir` + one entry name. */
export function childPath(dir: string, name: string): string {
  return dir === ROOT_PATH || dir === "" ? name : `${dir}/${name}`;
}

/** The parent directory of a path (`.` for top-level names). */
export function parentPath(path: string): string {
  const segments = pathSegments(path);
  return segments.length <= 1 ? ROOT_PATH : segments.slice(0, -1).join("/");
}

/** The last component of a path. */
export function baseName(path: string): string {
  const segments = pathSegments(path);
  return segments[segments.length - 1] ?? ROOT_PATH;
}

/** Breadcrumbs: every ancestor, from the root to `path`. */
export function breadcrumbs(path: string): { name: string; path: string }[] {
  const segments = pathSegments(path);
  return segments.map((name, index) => ({ name, path: segments.slice(0, index + 1).join("/") }));
}

export type NameProblem = "empty" | "dot" | "slash" | "control" | "too_long" | "reserved";

/** Checks one name the user typed (new folder, rename, archive name) against the fs rules. */
export function nameProblem(name: string): NameProblem | undefined {
  if (name === "") return "empty";
  if (name === "." || name === "..") return "dot";
  if (name.includes("/") || name.includes("\\")) return "slash";
  // biome-ignore lint/suspicious/noControlCharactersInRegex: NUL and control characters are exactly what is rejected.
  if (/[\u0000-\u001f\u007f]/.test(name)) return "control";
  if (encoder.encode(name).length > MAX_COMPONENT_BYTES) return "too_long";
  if (name === ".halvo-tmp") return "reserved";
  return undefined;
}

/** Checks a destination folder the user typed (`.` or `a/b`), component by component. */
export function folderPathProblem(path: string): NameProblem | undefined {
  if (path === ROOT_PATH) return undefined;
  if (path === "") return "empty";
  const segments = path.split("/");
  if (segments.length > MAX_COMPONENTS || encoder.encode(path).length > MAX_PATH_BYTES) {
    return "too_long";
  }
  if (segments[0] === ".halvo-tmp") return "reserved";
  for (const segment of segments) {
    const problem = nameProblem(segment);
    if (problem !== undefined) return problem;
  }
  return undefined;
}

/** Whether `path` is `ancestor` or lies inside it. */
export function isWithin(path: string, ancestor: string): boolean {
  if (ancestor === ROOT_PATH) return true;
  return path === ancestor || path.startsWith(`${ancestor}/`);
}

const ARCHIVE_SUFFIXES = [".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar", ".zip"] as const;

/** Whether the name looks like an archive the daemon can extract (D9; detected by magic bytes there). */
export function isArchiveName(name: string): boolean {
  const lower = name.toLowerCase();
  return ARCHIVE_SUFFIXES.some((suffix) => lower.endsWith(suffix) && lower.length > suffix.length);
}

/** The name without its archive suffix, as the default extraction folder. */
export function archiveStem(name: string): string {
  const lower = name.toLowerCase();
  const suffix = ARCHIVE_SUFFIXES.find((candidate) => lower.endsWith(candidate));
  return suffix !== undefined && name.length > suffix.length
    ? name.slice(0, name.length - suffix.length)
    : name;
}

/**
 * The search parameters of the files routes: `?path=` (anything else falls
 * back to the root) and the optional `?filter=` of the folder list (TASK-0438,
 * at most 255 characters; an empty one is dropped).
 */
export function validatePathSearch(search: Record<string, unknown>): {
  path: string;
  filter?: string;
} {
  const path = typeof search.path === "string" && search.path !== "" ? search.path : ROOT_PATH;
  // The router parses a bare number ("?filter=2024") as a number.
  const raw = typeof search.filter === "number" ? String(search.filter) : search.filter;
  const filter = typeof raw === "string" ? raw.trim().slice(0, 255) : "";
  return filter === "" ? { path } : { path, filter };
}
