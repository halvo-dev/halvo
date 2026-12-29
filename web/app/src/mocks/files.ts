// MOCK BUILDS ONLY: an in-memory stand-in for the panel's files endpoints and
// the daemon File API (SPEC-0003 § 2, § 3, § 7), so the MSW-backed preview can
// drive every page and state of the file manager. Behavior follows the spec
// closely enough for the UI; it does not replace the daemon's own tests.
import type { HttpHandler } from "msw";
import { HttpResponse } from "msw";
import type { Server } from "@/lib/api";
import {
  bearerOf,
  daemonPreflight,
  daemonProblem,
  onDaemonGet,
  onDaemonPost,
  onDaemonPut,
} from "@/mocks/daemon-http";
import {
  type FileEntry,
  type FileOperation,
  makeFilesToken,
  makeOperation,
  makeSftpDetails,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";

const MiB = 1024 * 1024;
const QUOTA = 10 * 1024 * MiB;

interface MockFile {
  type: FileEntry["type"];
  mode: string;
  modified: string;
  /** Text content; `size` overrides its length for large fake files. */
  content: string;
  size?: number;
  version: number;
}

interface MockOperation {
  operation: FileOperation;
  steps: Partial<FileOperation>[];
  /** Applied when the operation succeeds. */
  publish?: () => void;
}

export interface FilesContext {
  origin: string;
  /** The File API's origin in files tokens; another origin than the app's for a remote node. */
  nodeOrigin?: () => string;
  signedIn: () => boolean;
  findServer: (id: string) => Server | undefined;
  username: () => string;
  checkPassword: (password: string) => boolean;
  changePassword: (password: string) => void;
  /** SPEC-0014 D15 (TASK-0137): the egg's file denylist of the `parity` scenario. */
  denied?: (serverId: string, path: string) => boolean;
}

const LONG_GERMAN_FOLDER = "Sicherungskopien-der-Hauptwelt-vom-Wochenende-mit-sehr-langem-Namen";

/** The editor limit of the newer mock node: below the size of `huge.log`. */
const NEXT_EDITOR_MAX_BYTES = 5 * MiB;

/** The upload limit of the newer mock node, small enough for a test file above it. */
const NEXT_UPLOAD_LIMIT_MIB = 2;
const NEXT_KEY = "halvo.mock.files";

type MockNode = "today" | "next";

/**
 * TASK-0588: the mock node answers like today's daemon (no upload limit; tar.bz2,
 * tar.xz, merge and plain http refused; 7z fails as an operation; a delete stops
 * at the first protected entry). Opening a page with `?mock-files=today` adds a
 * folder with files the egg protects; `?mock-files=next` switches this tab to a
 * newer node, which also has an empty new file.
 */
function mockNode(): MockNode | undefined {
  try {
    const wanted = new URLSearchParams(window.location.search).get("mock-files");
    if (wanted !== null) window.sessionStorage.setItem(NEXT_KEY, wanted);
    const node = window.sessionStorage.getItem(NEXT_KEY);
    return node === "next" || node === "today" ? node : undefined;
  } catch {
    return undefined;
  }
}

/** What the egg protects inside "modpack". */
function isKept(path: string): boolean {
  return /^modpack\/(?:license\.key|config\/.*\.lock)$/.test(path);
}

function seed(node: MockNode | undefined): Map<string, MockFile> {
  const at = "2026-11-23T09:30:00Z";
  const file = (content: string, extra: Partial<MockFile> = {}): MockFile => ({
    type: "file",
    mode: "0644",
    modified: at,
    content,
    version: 1,
    ...extra,
  });
  const dir = (): MockFile => ({
    type: "directory",
    mode: "0755",
    modified: at,
    content: "",
    version: 1,
  });
  return new Map<string, MockFile>([
    ["world", dir()],
    ["world/region", dir()],
    ["world/region/r.0.0.mca", file("", { size: 2 * MiB })],
    ["world/level.dat", file("\u0000\u0001binary")],
    ["plugins", dir()],
    [
      "plugins/config.yml",
      file('# Plugin settings\nenabled: true\nmax-players: 20\nmotd: "Hello"\n'),
    ],
    ["logs", dir()],
    ["logs/latest.log", file("[10:00:00] Server started\n")],
    ["huge-world", dir()],
    ["huge-world/chunk-0001.dat", file("x")],
    [LONG_GERMAN_FOLDER, dir()],
    [
      "server.properties",
      file(
        "# Minecraft server properties\nserver-port=25565\nmotd=A Halvo server\nmax-players=20\nonline-mode=true\n",
      ),
    ],
    ["eula.txt", file("eula=true\n")],
    ["ops.json", file('[\n  { "name": "admin", "level": 4 }\n]\n')],
    ["start.sh", file("#!/bin/sh\nexec java -jar server.jar nogui\n", { mode: "0755" })],
    [
      "changed-elsewhere.txt",
      file("Edit me and save: someone changes this file over SFTP meanwhile.\n"),
    ],
    ["huge.log", file("", { size: 6 * MiB })],
    ["backup.zip", file("PK", { size: 3 * MiB })],
    ["broken.zip", file("PK-broken", { size: 1_024 })],
    ["current-world", { type: "symlink", mode: "0777", modified: at, content: "", version: 1 }],
    ["console.fifo", { type: "other", mode: "0600", modified: at, content: "", version: 1 }],
    ["bad\\name.txt", file("not addressable")],
    ...(node === "next"
      ? ([
          ["new-plugin.yml", file("")],
          ["maps.7z", file("7z", { size: 2 * MiB })],
        ] satisfies [string, MockFile][])
      : []),
    ...(node !== undefined
      ? ([
          ["modpack", dir()],
          ["modpack/mods.txt", file("mods\n")],
          ["modpack/config", dir()],
          ["modpack/config/server.lock", file("lock")],
          ["modpack/config/settings.toml", file("a = 1\n")],
          ["modpack/license.key", file("EXAMPLE")],
        ] satisfies [string, MockFile][])
      : []),
  ]);
}

const encoder = new TextEncoder();
function sizeOf(node: MockFile): number {
  if (node.type === "directory") return 4096;
  return node.size ?? encoder.encode(node.content).length;
}

function parent(path: string): string {
  const index = path.lastIndexOf("/");
  return index < 0 ? "." : path.slice(0, index);
}

function name(path: string): string {
  return path.slice(path.lastIndexOf("/") + 1);
}

function validPath(path: string): boolean {
  if (path === ".") return true;
  if (path === "" || path.startsWith("/") || path.includes("\\") || path.includes("\u0000"))
    return false;
  return path.split("/").every((part) => part !== "" && part !== "." && part !== "..");
}

function invalid(pointer: string) {
  return daemonProblem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] });
}

export function createMockFiles(ctx: FilesContext): HttpHandler[] {
  const trees = new Map<string, Map<string, MockFile>>();
  const operations = new Map<string, MockOperation>();
  let counter = 0;
  let authVersion = 1;
  let partialOnce = true;
  const node = mockNode();
  const next = node === "next";
  const now = () => new Date().toISOString();

  const treeOf = (serverId: string) => {
    let tree = trees.get(serverId);
    if (tree === undefined) {
      tree = seed(node);
      trees.set(serverId, tree);
    }
    return tree;
  };

  const entryOf = (path: string, node: MockFile): FileEntry => ({
    name: name(path),
    type: node.type,
    size: sizeOf(node),
    mode: node.mode,
    modified_at: node.modified,
    addressable: !name(path).includes("\\"),
  });

  const etagOf = (path: string, node: MockFile) =>
    `"${path.length}-${node.version}-${sizeOf(node)}"`;

  /** Token check: the scope must match the endpoint, `av` must not be older than a revocation. */
  const authorize = (request: Request, serverId: string, scope: "read" | "write") => {
    const token = bearerOf(request) ?? "";
    const match = /^EXAMPLE\.mock-files-(read|write)\.(srv_[0-9a-z]{26})\.av(\d+)\.\d+$/.exec(
      token,
    );
    if (match === null || match[2] !== serverId) return daemonProblem("token_invalid");
    if (Number(match[3]) < authVersion) return daemonProblem("session_revoked");
    if (match[1] !== scope) return daemonProblem("token_invalid");
    return undefined;
  };

  const usage = (tree: Map<string, MockFile>) => ({
    used_bytes: [...tree.values()].reduce((sum, node) => sum + sizeOf(node), 0),
    quota_bytes: QUOTA,
    reconciled_at: "2026-11-23T09:55:00Z",
  });

  const removeTree = (tree: Map<string, MockFile>, path: string) => {
    let count = 0;
    for (const key of [...tree.keys()]) {
      if (key === path || key.startsWith(`${path}/`)) {
        tree.delete(key);
        count += 1;
      }
    }
    return count;
  };

  const base = "/api/servers/{server_id}/fs" as const;

  /** A path inside a denied folder (or the folder itself). */
  const isDenied = (serverId: string, path: string) => ctx.denied?.(serverId, path) === true;

  /** The single-use form token of a download form (§ 3.4), checked like a bearer. */
  const formToken = (request: Request, serverId: string, form: URLSearchParams) => {
    const headers = new Headers(request.headers);
    headers.set("Authorization", `Bearer ${form.get("token") ?? ""}`);
    return authorize(new Request(request.url, { headers }), serverId, "read");
  };

  /** D10: "<name> copy<.ext>", then "<name> copy 2<.ext>" … (at most 50 tries). */
  const copyName = (tree: Map<string, MockFile>, path: string): string | undefined => {
    const dir = parent(path);
    const file = name(path);
    const dot = file.lastIndexOf(".");
    const stem = dot > 0 ? file.slice(0, dot) : file;
    const ext = dot > 0 ? file.slice(dot) : "";
    for (let attempt = 1; attempt <= 50; attempt += 1) {
      const candidate = `${stem} copy${attempt === 1 ? "" : ` ${attempt}`}${ext}`;
      const full = dir === "." ? candidate : `${dir}/${candidate}`;
      if (!tree.has(full)) return full;
    }
    return undefined;
  };

  return [
    daemonPreflight(),
    onPost("/api/client/servers/{server_id}/files-token", async ({ params, request }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const server = ctx.findServer(params.server_id);
      if (server === undefined) return problem("not_found");
      // SPEC-0014 D70, D73: refused for every caller while the node is in maintenance.
      if (server.node_maintenance === true) return problem("node_maintenance");
      if (!server.node_online) return problem("node_offline");
      if (server.provisioning !== "ready") return problem("server_not_ready");
      const { access } = await request.json();
      counter += 1;
      return json(
        makeFilesToken({
          access,
          token: `EXAMPLE.mock-files-${access}.${server.id}.av${authVersion}.${counter}`,
          expires_at: new Date(Date.now() + 600_000).toISOString(),
          ...(next
            ? {
                upload_limit_mib: NEXT_UPLOAD_LIMIT_MIB,
                editor_max_bytes: NEXT_EDITOR_MAX_BYTES,
              }
            : {}),
          base_url: `${ctx.nodeOrigin?.() ?? ctx.origin}/api/servers/${server.id}/fs`,
        }),
      );
    }),
    onGet("/api/client/servers/{server_id}/sftp", ({ params }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const server = ctx.findServer(params.server_id);
      if (server === undefined) return problem("not_found");
      const username = `${ctx.username()}.${server.id}`;
      if (server.provisioning !== "ready") {
        return json(
          makeSftpDetails({
            enabled: false,
            host: null,
            port: null,
            host_key_fingerprint: null,
            username,
          }),
        );
      }
      return json(
        makeSftpDetails({
          username,
          // The second server shows an IPv6 node address (D37).
          ...(server.id.endsWith("2") ? { host: "2001:db8::10" } : {}),
        }),
      );
    }),
    onPost("/api/client/account/password", async ({ request }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const body = await request.json();
      if (!ctx.checkPassword(body.current_password ?? "")) return problem("invalid_credentials");
      const length = [...body.new_password].length;
      if (length < 15 || length > 256) {
        return problem("validation_failed", {
          errors: [{ pointer: "/new_password", code: "validation_failed" }],
        });
      }
      ctx.changePassword(body.new_password);
      // Every older files token is now revoked (S-03); the SPA renews once.
      authVersion += 1;
      return new HttpResponse(null, { status: 204 });
    }),

    onDaemonGet(`${base}/entries`, ({ params, request }) => {
      const denied = authorize(request, params.server_id, "read");
      if (denied !== undefined) return denied;
      const path = new URL(request.url).searchParams.get("path") ?? "";
      if (!validPath(path)) return invalid("/path");
      if (isDenied(params.server_id, path)) return daemonProblem("file_denied");
      const tree = treeOf(params.server_id);
      const node = path === "." ? undefined : tree.get(path);
      if (path !== "." && node === undefined) return daemonProblem("not_found");
      if (node !== undefined && node.type !== "directory")
        return daemonProblem("file_type_unsupported");
      const entries = [...tree.entries()]
        .filter(([key]) => parent(key) === path)
        .map(([key, value]) => entryOf(key, value))
        .sort((a, b) =>
          a.type === "directory" && b.type !== "directory"
            ? -1
            : b.type === "directory" && a.type !== "directory"
              ? 1
              : a.name < b.name
                ? -1
                : 1,
        );
      return json({ path, entries, truncated: false, usage: usage(tree) });
    }),
    onDaemonGet(`${base}/content`, ({ params, request }) => {
      const denied = authorize(request, params.server_id, "read");
      if (denied !== undefined) return denied;
      const path = new URL(request.url).searchParams.get("path") ?? "";
      if (isDenied(params.server_id, path)) return daemonProblem("file_denied");
      const node = treeOf(params.server_id).get(path);
      if (node === undefined) return daemonProblem("not_found");
      if (node.type !== "file") return daemonProblem("file_type_unsupported");
      if (sizeOf(node) > (next ? NEXT_EDITOR_MAX_BYTES : 4 * MiB))
        return daemonProblem("file_too_large");
      if (name(path) === "changed-elsewhere.txt") {
        // Someone else writes the file after every read: the first save conflicts (D35).
        const etag = etagOf(path, node);
        node.version += 1;
        return new HttpResponse(node.content, {
          headers: {
            "Content-Type": "application/octet-stream",
            ETag: etag,
            "X-Halvo-File-Mode": node.mode,
          },
        });
      }
      return new HttpResponse(node.content, {
        headers: {
          "Content-Type": "application/octet-stream",
          ETag: etagOf(path, node),
          "X-Halvo-File-Mode": node.mode,
        },
      });
    }),
    onDaemonPut(`${base}/content`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const url = new URL(request.url);
      const path = url.searchParams.get("path") ?? "";
      const mode = url.searchParams.get("mode");
      if (!validPath(path) || path === ".") return invalid("/path");
      const tree = treeOf(params.server_id);
      if (parent(path) !== "." && tree.get(parent(path))?.type !== "directory") {
        return daemonProblem("not_found");
      }
      const content = await request.text();
      const existing = tree.get(path);
      if (mode === "create") {
        if (existing !== undefined) return daemonProblem("file_exists");
        const node: MockFile = { type: "file", mode: "0644", modified: now(), content, version: 1 };
        tree.set(path, node);
        return HttpResponse.json(entryOf(path, node), {
          status: 201,
          headers: { ETag: etagOf(path, node) },
        });
      }
      if (existing === undefined) return daemonProblem("not_found");
      if (existing.type !== "file") return daemonProblem("file_type_unsupported");
      const ifMatch = request.headers.get("If-Match");
      if (ifMatch !== null && ifMatch !== etagOf(path, existing))
        return daemonProblem("file_changed");
      existing.content = content;
      delete existing.size;
      existing.version += 1;
      existing.modified = now();
      return HttpResponse.json(entryOf(path, existing), {
        headers: { ETag: etagOf(path, existing) },
      });
    }),
    onDaemonPost(`${base}/download`, async ({ params, request }) => {
      // The form POST of § 3.4: exactly `token` and `path`, the token verified like a bearer.
      const form = new URLSearchParams(await request.text());
      const keys = [...form.keys()];
      if (keys.length !== 2 || !form.has("token") || !form.has("path")) {
        return daemonProblem("bad_request");
      }
      const headers = new Headers(request.headers);
      headers.set("Authorization", `Bearer ${form.get("token") ?? ""}`);
      const denied = authorize(new Request(request.url, { headers }), params.server_id, "read");
      if (denied !== undefined) return denied;
      const path = form.get("path") ?? "";
      const node = treeOf(params.server_id).get(path);
      if (node === undefined) return daemonProblem("not_found");
      if (node.type !== "file") return daemonProblem("file_type_unsupported");
      return new HttpResponse(node.content, {
        headers: {
          "Content-Type": "application/octet-stream",
          "Content-Disposition": `attachment; filename*=UTF-8''${encodeURIComponent(name(path))}`,
          "Cache-Control": "no-store",
        },
      });
    }),
    onDaemonPost(`${base}/moves`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const tree = treeOf(params.server_id);
      const { items } = await request.json();
      const results = items.map(({ from, to }) => {
        const node = tree.get(from);
        let error: string | null = null;
        if (node === undefined) error = "not_found";
        else if (tree.has(to)) error = "file_exists";
        else if (to === from || to.startsWith(`${from}/`)) error = "validation_failed";
        else if (parent(to) !== "." && tree.get(parent(to))?.type !== "directory")
          error = "not_found";
        if (error === null) {
          for (const key of [...tree.keys()]) {
            if (key === from || key.startsWith(`${from}/`)) {
              const value = tree.get(key);
              tree.delete(key);
              if (value !== undefined) tree.set(to + key.slice(from.length), value);
            }
          }
        }
        return { from, to, error };
      });
      return json({ results });
    }),
    onDaemonPost(`${base}/deletions`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const tree = treeOf(params.server_id);
      const { paths } = await request.json();
      if (paths.includes(".")) return invalid("/paths");
      const results = paths.map((path) => {
        const node = tree.get(path);
        if (node === undefined)
          return { path, error: "not_found", partial: false, deleted_entries: 0 };
        if (name(path) === "huge-world" && partialOnce) {
          // The first delete of this folder hits the request deadline (N1).
          partialOnce = false;
          return { path, error: "file_limit_exceeded", partial: true, deleted_entries: 10_000 };
        }
        const kept = [...tree.keys()].filter((key) => key.startsWith(`${path}/`) && isKept(key));
        if (kept.length > 0 && !next) {
          // Today's daemon ends the removal at the first denied entry, counts no
          // kept ones and leaves everything after it.
          let deleted = 0;
          for (const key of [...tree.keys()]) {
            if (!key.startsWith(`${path}/`) || tree.get(key)?.type === "directory") continue;
            if (isKept(key)) break;
            tree.delete(key);
            deleted += 1;
          }
          return { path, error: "file_denied", partial: deleted > 0, deleted_entries: deleted };
        }
        if (kept.length > 0) {
          // SPEC-0014 D77: the denied files and the folders above them stay.
          let deleted = 0;
          for (const key of [...tree.keys()]) {
            if (!key.startsWith(`${path}/`)) continue;
            if (kept.some((keep) => keep === key || keep.startsWith(`${key}/`))) continue;
            tree.delete(key);
            deleted += 1;
          }
          return {
            path,
            error: "file_denied",
            partial: true,
            deleted_entries: deleted,
            kept_entries: kept.length,
          };
        }
        return { path, error: null, partial: false, deleted_entries: removeTree(tree, path) };
      });
      return json({ results });
    }),
    onDaemonPost(`${base}/directories`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const tree = treeOf(params.server_id);
      const { path } = await request.json();
      if (!validPath(path) || path === ".") return invalid("/path");
      if (tree.has(path)) return daemonProblem("file_exists");
      if (parent(path) !== "." && tree.get(parent(path))?.type !== "directory") {
        return daemonProblem("not_found");
      }
      const node: MockFile = {
        type: "directory",
        mode: "0755",
        modified: now(),
        content: "",
        version: 1,
      };
      tree.set(path, node);
      return json(entryOf(path, node), 201);
    }),
    onDaemonPost(`${base}/modes`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const { path, mode } = await request.json();
      if (!/^0?[0-7]{3}$/.test(mode)) return invalid("/mode");
      const node = treeOf(params.server_id).get(path);
      if (node === undefined) return daemonProblem("not_found");
      if (node.type !== "file" && node.type !== "directory")
        return daemonProblem("file_type_unsupported");
      node.mode = mode.padStart(4, "0");
      return json(entryOf(path, node));
    }),
    onDaemonPost(`${base}/archives`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const tree = treeOf(params.server_id);
      const { paths, destination, format } = await request.json();
      if (!next && format !== "zip" && format !== "tar.gz") return invalid("/format");
      if (!validPath(destination) || destination === ".") return invalid("/destination");
      if (paths.some((path) => !tree.has(path))) return daemonProblem("not_found");
      if (tree.has(destination)) return daemonProblem("file_exists");
      if (
        [...operations.values()].some(
          (op) => !["succeeded", "failed", "canceled"].includes(op.operation.state),
        )
      ) {
        return daemonProblem("rate_limited", { retryAfterSeconds: 2 });
      }
      counter += 1;
      const total = paths.reduce((sum, path) => sum + sizeOf(tree.get(path) as MockFile), 0);
      const operation = makeOperation({
        id: `fop_01jd${String(counter).padStart(22, "0")}`,
        kind: "compress",
        state: "queued",
        progress: { entries: 0, processed_bytes: 0, total_bytes: total },
        created_at: now(),
      });
      operations.set(operation.id, {
        operation,
        steps: [
          {
            state: "running",
            progress: { entries: 3, processed_bytes: Math.round(total / 2), total_bytes: total },
          },
          {
            state: "succeeded",
            progress: { entries: 6, processed_bytes: total, total_bytes: total },
            finished_at: now(),
          },
        ],
        publish: () =>
          tree.set(destination, {
            type: "file",
            mode: "0644",
            modified: now(),
            content: "",
            size: Math.round(total / 3),
            version: 1,
          }),
      });
      return json(operation, 202);
    }),
    onDaemonPost(`${base}/extractions`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const tree = treeOf(params.server_id);
      const { path, destination, mode } = await request.json();
      const merge = mode === "merge";
      // The daemon's order: path, destination, mode, then what exists. "." is a
      // destination only for a merge, which a node without it does not know.
      if (!validPath(path) || path === ".") return invalid("/path");
      if (!validPath(destination) || (destination === "." && !(next && merge))) {
        return invalid("/destination");
      }
      if (merge && !next) return invalid("/mode");
      if (!tree.has(path)) return daemonProblem("not_found");
      if (tree.get(path)?.type !== "file") return daemonProblem("file_type_unsupported");
      if (merge) {
        if (destination !== "." && tree.get(destination)?.type !== "directory") {
          return daemonProblem(tree.has(destination) ? "file_type_unsupported" : "not_found");
        }
      } else if (tree.has(destination)) return daemonProblem("file_exists");
      counter += 1;
      const broken = name(path).startsWith("broken") || (!next && name(path).endsWith(".7z"));
      const operation = makeOperation({
        id: `fop_01jd${String(counter).padStart(22, "0")}`,
        kind: "extract",
        state: "queued",
        created_at: now(),
        ...(merge ? { mode: "merge", phase: "extracting" } : {}),
      });
      operations.set(operation.id, {
        operation,
        steps: broken
          ? [
              {
                state: "running",
                progress: { entries: 1, processed_bytes: 512, total_bytes: null },
              },
              { state: "cleaning", error_type: "archive_invalid" },
              { state: "cleaning", error_type: "archive_invalid" },
              { state: "failed", error_type: "archive_invalid", finished_at: now() },
            ]
          : [
              {
                state: "running",
                progress: { entries: 2, processed_bytes: MiB, total_bytes: null },
                skipped_entries: 1,
              },
              ...(merge
                ? ([
                    {
                      state: "running",
                      phase: "publishing",
                      progress: { entries: 3, processed_bytes: 2 * MiB, total_bytes: null },
                      skipped_entries: 3,
                      skipped_by_reason: { links: 1, specials: 0, conflicts: 2, denied: 0 },
                    },
                  ] satisfies Partial<FileOperation>[])
                : []),
              {
                state: "succeeded",
                progress: { entries: 4, processed_bytes: 3 * MiB, total_bytes: null },
                finished_at: now(),
              },
            ],
        publish: () => {
          const at = now();
          if (!merge) {
            tree.set(destination, {
              type: "directory",
              mode: "0755",
              modified: at,
              content: "",
              version: 1,
            });
          }
          tree.set(destination === "." ? "readme.txt" : `${destination}/readme.txt`, {
            type: "file",
            mode: "0644",
            modified: at,
            content: "Extracted.\n",
            version: 1,
          });
        },
      });
      return json(operation, 202);
    }),
    // SPEC-0014 D10: copy a regular file next to itself.
    onDaemonPost(`${base}/copies`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const { path } = await request.json();
      if (isDenied(params.server_id, path)) return daemonProblem("file_denied");
      const tree = treeOf(params.server_id);
      const node = tree.get(path);
      if (node === undefined) return daemonProblem("not_found");
      if (node.type !== "file") return daemonProblem("file_type_unsupported");
      const target = copyName(tree, path);
      if (target === undefined) return daemonProblem("name_exhausted");
      const copy: MockFile = { ...node, modified: now(), version: 1 };
      tree.set(target, copy);
      return json({ path: target, entry: entryOf(target, copy) }, 201);
    }),
    // SPEC-0014 D11: names only, case-insensitive substring or glob; denied paths left out.
    onDaemonGet(`${base}/search`, ({ params, request }) => {
      const denied = authorize(request, params.server_id, "read");
      if (denied !== undefined) return denied;
      const url = new URL(request.url);
      const root = url.searchParams.get("root") ?? ".";
      const query = url.searchParams.get("query") ?? "";
      if ([...query].length < 3 || [...query].length > 100) return invalid("/query");
      if (isDenied(params.server_id, root)) return daemonProblem("file_denied");
      const glob = /[*?]/.test(query);
      const pattern = glob
        ? new RegExp(
            `^${query
              .replace(/[.+^${}()|[\]\\]/g, "\\$&")
              .replace(/\*/g, ".*")
              .replace(/\?/g, ".")}$`,
            "i",
          )
        : undefined;
      const needle = query.toLowerCase();
      const entries = [...treeOf(params.server_id).entries()]
        .filter(([key]) => root === "." || key.startsWith(`${root}/`))
        .filter(([key]) => !isDenied(params.server_id, key))
        .filter(([key]) =>
          pattern !== undefined
            ? pattern.test(name(key))
            : name(key).toLowerCase().includes(needle),
        )
        .map(([key, node]) => ({
          path: key,
          type: node.type,
          size: sizeOf(node),
          modified_at: node.modified,
        }));
      // A glob stands in for a search that hit a bound (D11's `truncated`).
      return json({ root, entries, truncated: glob });
    }),
    // SPEC-0014 D13, D39: a pull; private targets and "too-large" URLs are refused.
    onDaemonPost(`${base}/pulls`, async ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const body = await request.json();
      const tree = treeOf(params.server_id);
      let url: URL;
      try {
        url = new URL(body.url);
      } catch {
        return invalid("/url");
      }
      // D78: plain http only where the node allows it; else refused like a private target.
      if (
        (url.protocol !== "https:" && !(next && url.protocol === "http:")) ||
        /^(localhost|127\.|10\.|192\.168\.|169\.254\.)/.test(url.hostname)
      ) {
        return daemonProblem("pull_target_forbidden");
      }
      if (url.pathname.includes("too-large")) return daemonProblem("pull_too_large");
      const fileName = body.filename ?? name(url.pathname);
      const target = body.directory === "." ? fileName : `${body.directory}/${fileName}`;
      if (isDenied(params.server_id, target)) return daemonProblem("file_denied");
      if (tree.has(target)) return daemonProblem("file_exists");
      counter += 1;
      const total = 3 * MiB;
      const publish = () =>
        tree.set(target, {
          type: "file",
          mode: "0644",
          modified: now(),
          content: "",
          size: total,
          version: 1,
        });
      const operation = makeOperation({
        id: `fop_01jd${String(counter).padStart(22, "0")}`,
        kind: "pull",
        state: body.foreground ? "succeeded" : "queued",
        progress: {
          entries: body.foreground ? 1 : 0,
          processed_bytes: body.foreground ? total : 0,
          total_bytes: total,
        },
        target,
        created_at: now(),
        ...(body.foreground ? { finished_at: now() } : {}),
      });
      if (body.foreground) {
        publish();
        return json(operation, 202);
      }
      operations.set(operation.id, {
        operation,
        steps: [
          {
            state: "running",
            progress: { entries: 0, processed_bytes: MiB, total_bytes: total },
          },
          {
            state: "running",
            progress: { entries: 0, processed_bytes: 2 * MiB, total_bytes: total },
          },
          {
            state: "succeeded",
            progress: { entries: 1, processed_bytes: total, total_bytes: total },
            finished_at: now(),
          },
        ],
        publish,
      });
      return json(operation, 202);
    }),
    // SPEC-0014 D34, D61: the session exchange. The mock answers the file at once
    // (a service worker cannot set the __Secure-halvo_dl cookie or follow a 303).
    onDaemonPost(`${base}/download-sessions`, async ({ params, request }) => {
      const form = new URLSearchParams(await request.text());
      const keys = [...form.keys()];
      if (keys.length !== 2 || !form.has("token") || !form.has("path")) {
        return daemonProblem("bad_request");
      }
      const denied = formToken(request, params.server_id, form);
      if (denied !== undefined) return denied;
      const path = form.get("path") ?? "";
      if (isDenied(params.server_id, path)) return daemonProblem("file_denied");
      const node = treeOf(params.server_id).get(path);
      if (node === undefined || node.type !== "file")
        return daemonProblem("download_session_invalid");
      return new HttpResponse(node.content, {
        headers: {
          "Content-Type": "application/octet-stream",
          "Content-Disposition": `attachment; filename*=UTF-8''${encodeURIComponent(name(path))}`,
          "Accept-Ranges": "bytes",
          "Cache-Control": "no-store",
        },
      });
    }),
    // SPEC-0014 D14, D47: several entries as one tar.gz stream.
    onDaemonPost(`${base}/download-archive`, async ({ params, request }) => {
      const form = new URLSearchParams(await request.text());
      const unknown = [...form.keys()].some((key) => !["token", "root", "paths"].includes(key));
      const paths = form.getAll("paths");
      if (unknown || !form.has("token") || !form.has("root") || paths.length === 0) {
        return daemonProblem("bad_request");
      }
      const denied = formToken(request, params.server_id, form);
      if (denied !== undefined) return denied;
      const root = form.get("root") ?? ".";
      const folder = root === "." ? "server" : name(root);
      return new HttpResponse(`mock tar.gz of ${paths.length} entries`, {
        headers: {
          "Content-Type": "application/gzip",
          "Content-Disposition": `attachment; filename*=UTF-8''${encodeURIComponent(`${folder}.tar.gz`)}`,
          "Cache-Control": "no-store",
        },
      });
    }),
    onDaemonGet(`${base}/operations`, ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      return json({ operations: [...operations.values()].map((op) => op.operation).reverse() });
    }),
    onDaemonGet(`${base}/operations/{operation_id}`, ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const entry = operations.get(params.operation_id);
      if (entry === undefined) return daemonProblem("not_found");
      const step = entry.steps.shift();
      if (step !== undefined) {
        entry.operation = { ...entry.operation, ...step };
        if (entry.operation.state === "succeeded") entry.publish?.();
      }
      return json(entry.operation);
    }),
    onDaemonPost(`${base}/operations/{operation_id}/cancel`, ({ params, request }) => {
      const denied = authorize(request, params.server_id, "write");
      if (denied !== undefined) return denied;
      const entry = operations.get(params.operation_id);
      if (entry === undefined) return daemonProblem("not_found");
      if (!["succeeded", "failed", "canceled"].includes(entry.operation.state)) {
        entry.operation = {
          ...entry.operation,
          state: "cleaning",
          error_type: "operation_canceled",
        };
        entry.steps = [{ state: "canceled", error_type: "operation_canceled", finished_at: now() }];
        delete entry.publish;
      }
      return json(entry.operation);
    }),
  ];
}
