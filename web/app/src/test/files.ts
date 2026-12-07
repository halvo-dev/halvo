import type { ProblemCode } from "@halvo/api-client";
import type { FilePermission } from "@/features/files/files-token";
import { bearerOf, daemonPreflight, daemonProblem, onDaemonGet } from "@/mocks/daemon-http";
import {
  type EntryList,
  makeEntryList,
  makeFilesToken,
  makeServer,
  NODE_ORIGIN,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { server } from "@/test/msw";

export const SERVER_ID = "srv_01jd0000000000000000000001";
export const FILES_URL = `/servers/${SERVER_ID}/files`;
export const BASE_URL = `${NODE_ORIGIN}/api/servers/${SERVER_ID}/fs`;

export interface FilesSetup {
  /** Perms of the read token; default `files.read_content`. */
  readPerms?: FilePermission[];
  /** Perms of the write token; `null` answers the write token request with 403. */
  writePerms?: FilePermission[] | null;
  /** A failure of the read token request instead of a token. */
  tokenProblem?: ProblemCode;
  /** The listing per path; a code answers that path with a problem. */
  listings?: Record<string, EntryList | ProblemCode>;
}

/**
 * Serves the server, both files tokens and the listing. Tokens are numbered per
 * access (`EXAMPLE.mock-files-read.1`, …) so tests can see renewals. Returns
 * the issued tokens and every File API request URL.
 */
export function serveFiles(setup: FilesSetup = {}) {
  const issued: string[] = [];
  const urls: string[] = [];
  const counters = { read: 0, write: 0 };
  server.use(
    daemonPreflight(),
    onDaemonGet("/api/servers/{server_id}/fs/operations", () => json({ operations: [] })),
    onGet("/api/client/servers/{server_id}", () => json(makeServer())),
    onPost("/api/client/servers/{server_id}/files-token", async ({ request }) => {
      const { access } = await request.json();
      if (access === "read" && setup.tokenProblem !== undefined) return problem(setup.tokenProblem);
      if (access === "write" && setup.tokenProblem !== undefined)
        return problem(setup.tokenProblem);
      if (access === "write" && setup.writePerms === null) return problem("forbidden");
      counters[access] += 1;
      const token = `EXAMPLE.mock-files-${access}.${counters[access]}`;
      issued.push(token);
      return json(
        makeFilesToken({
          access,
          token,
          expires_at: new Date(Date.now() + 600_000).toISOString(),
          ...(access === "read" && setup.readPerms !== undefined ? { perms: setup.readPerms } : {}),
          ...(access === "write" && setup.writePerms !== undefined && setup.writePerms !== null
            ? { perms: setup.writePerms }
            : {}),
        }),
      );
    }),
    onDaemonGet("/api/servers/{server_id}/fs/entries", ({ request }) => {
      urls.push(request.url);
      if (!(bearerOf(request) ?? "").startsWith("EXAMPLE.mock-files-read.")) {
        return daemonProblem("token_invalid");
      }
      const path = new URL(request.url).searchParams.get("path") ?? ".";
      const listing = setup.listings?.[path] ?? (path === "." ? makeEntryList() : undefined);
      if (listing === undefined) return daemonProblem("not_found");
      if (typeof listing === "string") return daemonProblem(listing as ProblemCode);
      return json({ ...listing, path });
    }),
  );
  return { issued, urls };
}
