import type { ProblemCode } from "@halvo/api-client";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { describe, expect, it, vi } from "vitest";
import { sortEntries } from "@/features/files/file-browser";
import {
  daemonPreflight,
  daemonProblem,
  onDaemonGet,
  onDaemonPost,
  onDaemonPut,
} from "@/mocks/daemon-http";
import { makeEntry, makeEntryList, makeOperation, NODE_ORIGIN } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { BASE_URL, FILES_URL, SERVER_ID, serveFiles } from "@/test/files";
import { server } from "@/test/msw";

async function openFiles(path = ".", setup: Parameters<typeof serveFiles>[0] = {}) {
  signIn();
  const served = serveFiles(setup);
  const rendered = renderApp(`${FILES_URL}?path=${encodeURIComponent(path)}`);
  return { ...rendered, ...served };
}

async function waitForTable() {
  return screen.findByRole("table");
}

/** TASK-0438: "New" is a menu (Folder / File). */
async function newFolder(user: ReturnType<typeof renderApp>["user"]) {
  await user.click(screen.getByRole("button", { name: "New" }));
  await user.click(await screen.findByRole("menuitem", { name: "Folder" }));
}

async function openActions(user: ReturnType<typeof renderApp>["user"], name: string) {
  await user.click(await screen.findByRole("button", { name: `Actions for ${name}` }));
}

describe("file browser listing (AC-41, § 7.2)", () => {
  // AC: SPEC-0003 AC-41
  it("lists directories first, with breadcrumbs, links and usage", async () => {
    await openFiles();
    const table = await waitForTable();
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows.map((row) => within(row).getAllByRole("cell")[1]?.textContent)).toEqual([
      expect.stringContaining("world"),
      expect.stringContaining("backup.zip"),
      expect.stringContaining("server.properties"),
    ]);
    expect(within(table).getByRole("link", { name: "world" })).toHaveAttribute(
      "href",
      `${FILES_URL}?path=world`,
    );
    expect(within(table).getByRole("link", { name: "server.properties" })).toHaveAttribute(
      "href",
      `${FILES_URL}/edit?path=server.properties`,
    );
    expect(screen.getByRole("meter", { name: "Disk usage" })).toHaveAttribute(
      "aria-valuetext",
      "512 MiB / 10 GiB",
    );
    expect(screen.getByRole("navigation", { name: "Folder path" })).toHaveTextContent(
      "Server files",
    );
  });

  // AC: SPEC-0003 AC-41
  it("builds breadcrumbs from the path segments", async () => {
    await openFiles("world/region", {
      listings: { "world/region": makeEntryList({ entries: [makeEntry({ name: "r.0.0.mca" })] }) },
    });
    const crumbs = await screen.findByRole("navigation", { name: "Folder path" });
    expect(within(crumbs).getByRole("link", { name: "Server files" })).toHaveAttribute(
      "href",
      `${FILES_URL}?path=.`,
    );
    expect(within(crumbs).getByRole("link", { name: "world" })).toHaveAttribute(
      "href",
      `${FILES_URL}?path=world`,
    );
    expect(within(crumbs).getByText("region")).toHaveAttribute("aria-current", "page");
  });

  // AC: SPEC-0003 AC-41
  it("shows the empty state and the truncated notice", async () => {
    await openFiles(".", { listings: { ".": makeEntryList({ entries: [], truncated: true }) } });
    expect(await screen.findByText("This folder is empty.")).toBeInTheDocument();
    expect(screen.getByText("Only the first 5,000 entries are shown")).toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-41
  it("marks entries the path policy rejects and offers no actions for them", async () => {
    await openFiles(".", {
      listings: {
        ".": makeEntryList({
          entries: [
            makeEntry({ name: "a\\b", addressable: false }),
            makeEntry({ name: "link", type: "symlink" }),
          ],
        }),
      },
    });
    await waitForTable();
    expect(screen.getByText(/This name is not supported/)).toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: "Select a\\b" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Actions for a\\b" })).not.toBeInTheDocument();
    expect(screen.getAllByText("Link (not followed)").length).toBeGreaterThan(0);
  });

  // AC: SPEC-0003 AC-41
  it("sorts with Intl.Collator inside the directory group", () => {
    const entries = [
      makeEntry({ name: "b10" }),
      makeEntry({ name: "B2" }),
      makeEntry({ name: "z", type: "directory" }),
      makeEntry({ name: "a1" }),
    ];
    const sorted = sortEntries(entries, { key: "name", direction: "ascending" }, "en");
    expect(sorted.map((entry) => entry.name)).toEqual(["z", "a1", "B2", "b10"]);
    const descending = sortEntries(entries, { key: "name", direction: "descending" }, "en");
    expect(descending.map((entry) => entry.name)).toEqual(["z", "b10", "B2", "a1"]);
  });

  // AC: SPEC-0003 AC-41
  it("keeps the files token out of the query cache, storage and URLs (S-13)", async () => {
    const { queryClient, issued, urls } = await openFiles();
    await waitForTable();
    expect(issued.length).toBe(2);
    const cache = serializedQueryCache(queryClient);
    for (const token of issued) {
      expect(cache).not.toContain(token);
      expect(JSON.stringify({ ...window.sessionStorage })).not.toContain(token);
      expect(JSON.stringify({ ...window.localStorage })).not.toContain(token);
      expect(window.location.href).not.toContain(token);
      for (const url of urls) expect(url).not.toContain(token);
    }
  });
});

describe("states per code (§ 7.10)", () => {
  it.each([
    ["not_found", "This server does not exist or you cannot access it."],
    ["forbidden", "You do not have permission to see the files of this server."],
    [
      "node_offline",
      "The node of this server is offline. Files are available again when it is back.",
    ],
    ["server_not_ready", "The server is not set up on its node yet."],
    ["rate_limited", "Too many requests. Wait a moment and try again."],
  ] as const)("files token %s", async (code, text) => {
    await openFiles(".", { tokenProblem: code });
    expect(await screen.findByRole("alert")).toHaveTextContent(text);
  });

  it.each(["?path=.", "/edit?path=server.properties"])(
    "a server that is not there has no tabs on any page: files%s",
    async (address) => {
      signIn();
      serveFiles({ tokenProblem: "not_found" });
      server.use(onGet("/api/client/servers/{server_id}", () => problem("not_found")));
      renderApp(`${FILES_URL}${address}`);
      expect(
        await screen.findByRole("heading", { level: 1, name: "Server not found" }),
      ).toBeInTheDocument();
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "This server does not exist or you cannot access it.",
      );
      expect(screen.queryByRole("navigation", { name: "Server sections" })).not.toBeInTheDocument();
    },
  );

  it.each([
    ["not_found", "This folder does not exist (any more)."],
    ["file_type_unsupported", "This is not a folder."],
    ["authorization_unavailable", "The node cannot confirm your access right now."],
    ["rate_limited", "Too many requests."],
    ["disk_usage_unknown", "The disk usage of the server is being checked."],
    ["forbidden", "You do not have permission to do this with files."],
    ["token_expired", "The file session expired."],
    ["session_revoked", "Your file session was ended, for example by a password change."],
  ] as const)("listing %s", async (code, text) => {
    await openFiles("x", { listings: { x: code as ProblemCode } });
    expect(await screen.findByRole("alert")).toHaveTextContent(text);
  });

  it("hides write actions without a write token (403) — hiding only (S-01)", async () => {
    const { user } = await openFiles(".", { writePerms: null });
    await waitForTable();
    expect(screen.queryByRole("button", { name: "New folder" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Upload files" })).not.toBeInTheDocument();
    await openActions(user, "server.properties");
    expect(await screen.findByRole("menuitem", { name: "Download" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Delete" })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Rename" })).not.toBeInTheDocument();
  });

  it("without files.read_content files are not links and cannot be downloaded", async () => {
    const { user } = await openFiles(".", { readPerms: [], writePerms: ["files.delete"] });
    const table = await waitForTable();
    expect(within(table).queryByRole("link", { name: "server.properties" })).toBeNull();
    await openActions(user, "server.properties");
    expect(await screen.findByRole("menuitem", { name: "Delete" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Download" })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Compress" })).not.toBeInTheDocument();
  });

  it("shows a 403 from the daemon as an error, not as success", async () => {
    const { user } = await openFiles();
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/directories", () => daemonProblem("forbidden")),
    );
    await waitForTable();
    await newFolder(user);
    await user.type(await screen.findByLabelText("Folder name"), "maps");
    await user.click(screen.getByRole("button", { name: "Create folder" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "You do not have permission to do this with files.",
    );
  });
});

describe("write actions (AC-41)", () => {
  // AC: SPEC-0003 AC-41
  it("creates a folder and validates names on the client first", async () => {
    const { user } = await openFiles();
    const bodies: unknown[] = [];
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/directories", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeEntry({ name: "maps", type: "directory" }), 201);
      }),
    );
    await waitForTable();
    await newFolder(user);
    const field = await screen.findByLabelText("Folder name");
    await user.type(field, "../x");
    await user.click(screen.getByRole("button", { name: "Create folder" }));
    expect(field).toHaveAttribute("aria-invalid", "true");
    expect(bodies).toEqual([]);
    await user.clear(field);
    await user.type(field, "maps");
    await user.click(screen.getByRole("button", { name: "Create folder" }));
    expect(await screen.findByText("Created the folder maps.")).toBeInTheDocument();
    expect(bodies).toEqual([{ path: "maps" }]);
  });

  // Task: TASK-0640 (r4 finding 11)
  it("keeps the rename dialog with the name and shows the refusal at the field", async () => {
    const { user } = await openFiles();
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/moves", async ({ request }) => {
        const { items } = await request.json();
        return json({
          results: items.map((item) => ({
            ...item,
            error: item.to === "backup.zip" ? "file_exists" : null,
          })),
        });
      }),
    );
    await waitForTable();
    await openActions(user, "server.properties");
    await user.click(await screen.findByRole("menuitem", { name: "Rename" }));
    const name = await screen.findByLabelText("New name");
    await user.clear(name);
    await user.type(name, "backup.zip{Enter}");
    await waitFor(() => expect(name).toHaveAttribute("aria-invalid", "true"));
    expect(name).toHaveValue("backup.zip");
    expect(name).toHaveFocus();
    expect(name).toHaveAccessibleDescription(/A file or folder with this name already exists\./);
    await user.clear(name);
    await user.type(name, "backup-2.zip{Enter}");
    expect(await screen.findByText("Renamed.")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  // AC: SPEC-0003 AC-41
  it("renames and moves with per-item results", async () => {
    const { user } = await openFiles();
    const bodies: unknown[] = [];
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/moves", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return json({
          results: body.items.map((item) => ({
            ...item,
            error: item.from === "backup.zip" ? "file_exists" : null,
          })),
        });
      }),
    );
    await waitForTable();
    await openActions(user, "server.properties");
    await user.click(await screen.findByRole("menuitem", { name: "Rename" }));
    const name = await screen.findByLabelText("New name");
    await user.clear(name);
    await user.type(name, "server.old");
    await user.click(screen.getByRole("button", { name: "Rename" }));
    expect(await screen.findByText("Renamed.")).toBeInTheDocument();

    await user.click(screen.getByRole("checkbox", { name: "Select backup.zip" }));
    await user.click(screen.getByRole("checkbox", { name: "Select server.properties" }));
    await user.click(screen.getByRole("button", { name: "Move" }));
    const target = await screen.findByLabelText("Target folder");
    await user.clear(target);
    await user.type(target, "world");
    await user.click(screen.getByRole("button", { name: "Move" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("1 entry was not moved");
    expect(alert).toHaveTextContent("backup.zip: A file or folder with this name already exists.");
    expect(bodies).toEqual([
      { items: [{ from: "server.properties", to: "server.old" }] },
      {
        items: [
          { from: "backup.zip", to: "world/backup.zip" },
          { from: "server.properties", to: "world/server.properties" },
        ],
      },
    ]);
  });

  // AC: SPEC-0003 AC-41
  it("refuses to move a folder into itself before sending", async () => {
    const { user } = await openFiles();
    await waitForTable();
    await openActions(user, "world");
    await user.click(await screen.findByRole("menuitem", { name: "Move" }));
    const target = await screen.findByLabelText("Target folder");
    await user.clear(target);
    await user.type(target, "world/region");
    await user.click(screen.getByRole("button", { name: "Move" }));
    expect(screen.getByText("A folder cannot be moved into itself.")).toBeInTheDocument();
  });

  // Task: TASK-0589
  it("counts one deleted entry in the singular and more in the plural", async () => {
    const { user } = await openFiles();
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", async ({ request }) => {
        const { paths } = await request.json();
        return json({
          results: paths.map((path) => ({ path, error: null, partial: false, deleted_entries: 1 })),
        });
      }),
    );
    await waitForTable();
    await openActions(user, "world");
    await user.click(await screen.findByRole("menuitem", { name: "Delete" }));
    const one = await screen.findByRole("alertdialog");
    await user.click(within(one).getByRole("button", { name: "Delete entry" }));
    expect(await screen.findByText("Deleted 1 entry.")).toBeInTheDocument();

    await user.click(screen.getByRole("checkbox", { name: "Select world" }));
    await user.click(screen.getByRole("checkbox", { name: "Select server.properties" }));
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const two = await screen.findByRole("alertdialog");
    await user.click(within(two).getByRole("button", { name: /^Delete/ }));
    expect(await screen.findByText("Deleted 2 entries.")).toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-41
  it("reports a partial directory delete with the deleted count (N1)", async () => {
    const { user } = await openFiles();
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", () =>
        json({
          results: [
            { path: "world", error: "file_limit_exceeded", partial: true, deleted_entries: 10000 },
          ],
        }),
      ),
    );
    await waitForTable();
    await openActions(user, "world");
    await user.click(await screen.findByRole("menuitem", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Delete world?");
    await user.click(within(dialog).getByRole("button", { name: "Delete entry" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Not everything was deleted");
    expect(alert).toHaveTextContent(
      "world: 10,000 entries were deleted, but the folder could not be removed completely in time.",
    );
  });

  // AC: SPEC-0003 AC-41
  it("changes the mode with a three-digit octal value only", async () => {
    const { user } = await openFiles();
    const bodies: unknown[] = [];
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/modes", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeEntry({ mode: "0755" }));
      }),
    );
    await waitForTable();
    await openActions(user, "server.properties");
    await user.click(await screen.findByRole("menuitem", { name: "Change permissions" }));
    const field = await screen.findByLabelText("Permissions (octal)");
    expect(field).toHaveValue("644");
    await user.clear(field);
    await user.type(field, "4755");
    await user.click(screen.getByRole("button", { name: "Change permissions" }));
    expect(field).toHaveAttribute("aria-invalid", "true");
    await user.clear(field);
    await user.type(field, "755");
    await user.click(screen.getByRole("button", { name: "Change permissions" }));
    expect(
      await screen.findByText("The permissions of server.properties are now 0755."),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ path: "server.properties", mode: "755" }]);
  });

  // AC: SPEC-0003 AC-41
  it("downloads through a form POST with a fresh token per download, removed after submit (D8, D49)", async () => {
    const submitted: { action: string; method: string; fields: [string, string][] }[] = [];
    const submit = vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (
      this: HTMLFormElement,
    ) {
      submitted.push({
        action: this.action,
        method: this.method,
        fields: [...new FormData(this).entries()].map(([key, value]) => [key, String(value)]),
      });
    });
    const { user, issued } = await openFiles();
    await waitForTable();
    // The page's own (renewing) read token is issued first.
    const pageToken = issued.find((token) => token.includes("-read."));
    for (const name of ["server.properties", "backup.zip"]) {
      await openActions(user, name);
      await user.click(await screen.findByRole("menuitem", { name: "Download" }));
    }
    await waitFor(() => expect(submitted).toHaveLength(2));
    const tokens = submitted.map((form) => form.fields.find(([key]) => key === "token")?.[1]);
    expect(tokens[0]).not.toBe(tokens[1]);
    expect(tokens).not.toContain(pageToken);
    expect(tokens.every((token) => token?.startsWith("EXAMPLE.mock-files-read."))).toBe(true);
    expect(submitted[0]).toEqual({
      action: `${BASE_URL}/download`,
      method: "post",
      fields: [
        ["token", tokens[0]],
        ["path", "server.properties"],
      ],
    });
    expect(submitted[1]?.fields[1]).toEqual(["path", "backup.zip"]);
    expect(document.querySelector("form[action$='/download']")).toBeNull();
    for (const token of issued) expect(document.body.innerHTML).not.toContain(token);
    submit.mockRestore();
  });
});

describe("batches of at most 100 (daemon maxItems, review finding 5)", () => {
  const many = makeEntryList({
    entries: Array.from({ length: 101 }, (_, index) =>
      makeEntry({ name: `f${String(index).padStart(3, "0")}.txt` }),
    ),
  });

  it("deletes and moves 101 selected entries in two requests with one aggregated result", async () => {
    const { user } = await openFiles(".", { listings: { ".": many } });
    const deletes: string[][] = [];
    const moves: number[] = [];
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", async ({ request }) => {
        const { paths } = await request.json();
        deletes.push(paths);
        return json({
          results: paths.map((path) => ({
            path,
            error: path === "f100.txt" ? "not_found" : null,
            partial: false,
            deleted_entries: 1,
          })),
        });
      }),
      onDaemonPost("/api/servers/{server_id}/fs/moves", async ({ request }) => {
        const { items } = await request.json();
        moves.push(items.length);
        return json({ results: items.map((item) => ({ ...item, error: null })) });
      }),
    );
    await waitForTable();
    await user.click(screen.getByRole("checkbox", { name: "Select all entries" }));
    expect(screen.getByText("101 selected")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Move" }));
    const target = await screen.findByLabelText("Target folder");
    await user.clear(target);
    await user.type(target, "old");
    await user.click(screen.getByRole("button", { name: "Move" }));
    expect(await screen.findByText("Moved 101 entries.")).toBeInTheDocument();
    expect(moves).toEqual([100, 1]);

    await user.click(screen.getByRole("checkbox", { name: "Select all entries" }));
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Delete entries",
      }),
    );
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Not everything was deleted");
    expect(alert).toHaveTextContent("f100.txt: The file or folder does not exist (any more).");
    expect(deletes.map((paths) => paths.length)).toEqual([100, 1]);
    expect(deletes.flat()).toHaveLength(101);
  });

  it("keeps the first batch's results when a later batch fails", async () => {
    const { user } = await openFiles(".", { listings: { ".": many } });
    let calls = 0;
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", async ({ request }) => {
        calls += 1;
        const { paths } = await request.json();
        if (calls === 2) return daemonProblem("rate_limited", { retryAfterSeconds: 1 });
        return json({
          results: paths.map((path) => ({ path, error: null, partial: false, deleted_entries: 1 })),
        });
      }),
    );
    await waitForTable();
    await user.click(screen.getByRole("checkbox", { name: "Select all entries" }));
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Delete entries",
      }),
    );
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("f100.txt: Too many requests.");
    expect(within(alert).getAllByRole("listitem")).toHaveLength(1);
  });

  it("does not offer compress for more than 100 entries and says why", async () => {
    const { user } = await openFiles(".", { listings: { ".": many } });
    await waitForTable();
    await user.click(screen.getByRole("checkbox", { name: "Select all entries" }));
    expect(screen.getByRole("button", { name: "Compress" })).toBeDisabled();
    expect(
      screen.getByText("At most 100 entries can be compressed into one archive."),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Select f000.txt" }));
    expect(screen.getByRole("button", { name: "Compress" })).toBeEnabled();
  });
});

describe("operations (AC-41, § 7.7)", () => {
  // AC: SPEC-0003 AC-41
  it("polls an extraction through cleaning to failed", async () => {
    const { user } = await openFiles();
    const states = [
      makeOperation({ state: "cleaning", error_type: "archive_invalid" }),
      makeOperation({
        state: "failed",
        error_type: "archive_invalid",
        finished_at: "2026-11-23T10:01:00Z",
      }),
    ];
    let polls = 0;
    server.use(
      onDaemonGet("/api/servers/{server_id}/fs/operations", () => json({ operations: [] })),
      onDaemonPost("/api/servers/{server_id}/fs/extractions", async ({ request }) => {
        expect(await request.json()).toEqual({ path: "backup.zip", destination: "backup" });
        return json(makeOperation(), 202);
      }),
      onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", ({ params }) => {
        expect(params.operation_id).toBe("fop_01jd0000000000000000000001");
        const state = states[Math.min(polls, states.length - 1)];
        polls += 1;
        return json(state ?? makeOperation());
      }),
    );
    await waitForTable();
    await openActions(user, "backup.zip");
    await user.click(await screen.findByRole("menuitem", { name: "Extract" }));
    expect(await screen.findByLabelText("New folder name")).toHaveValue("backup");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    const panel = await screen.findByRole("region", { name: "File operations" });
    expect(within(panel).getByText("Extract: Waiting to start")).toBeInTheDocument();
    expect(
      await within(panel).findByText("Extract: Cleaning up", {}, { timeout: 6_000 }),
    ).toBeInTheDocument();
    expect(
      await within(panel).findByText("Extract: Failed", {}, { timeout: 6_000 }),
    ).toBeInTheDocument();
    expect(
      within(panel).getByText(
        "The archive is damaged, protected with a password, or of a type that this node does not support.",
      ),
    ).toBeInTheDocument();
    const before = polls;
    await act(() => new Promise((resolve) => setTimeout(resolve, 2_500)));
    expect(polls).toBe(before);
  }, 20_000);

  // AC: SPEC-0003 AC-41
  it("compresses with the chosen format and cancels", async () => {
    const { user } = await openFiles();
    const bodies: unknown[] = [];
    let canceled = false;
    const cleaning = makeOperation({
      kind: "compress",
      state: "cleaning",
      error_type: "operation_canceled",
    });
    server.use(
      onDaemonGet("/api/servers/{server_id}/fs/operations", () => json({ operations: [] })),
      onDaemonPost("/api/servers/{server_id}/fs/archives", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeOperation({ kind: "compress", state: "running" }), 202);
      }),
      onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", () =>
        json(canceled ? cleaning : makeOperation({ kind: "compress", state: "running" })),
      ),
      onDaemonPost("/api/servers/{server_id}/fs/operations/{operation_id}/cancel", () => {
        canceled = true;
        return json(cleaning);
      }),
    );
    await waitForTable();
    await user.click(screen.getByRole("checkbox", { name: "Select world" }));
    await user.click(screen.getByRole("button", { name: "Compress" }));
    await user.selectOptions(await screen.findByLabelText("Format"), "zip");
    await user.click(screen.getByRole("button", { name: "Compress" }));
    expect(bodies).toEqual([{ paths: ["world"], destination: "world.zip", format: "zip" }]);
    await user.click(await screen.findByRole("button", { name: "Cancel the Compress operation" }));
    const panel = screen.getByRole("region", { name: "File operations" });
    expect(await within(panel).findByText("Compress: Cleaning up")).toBeInTheDocument();
    expect(within(panel).getByText("The operation was canceled.")).toBeInTheDocument();
  });
});

describe("uploads (AC-41, § 7.4)", () => {
  function fileInput(container: HTMLElement, folder = false): HTMLInputElement {
    const selector = folder
      ? "input[type=file][webkitdirectory]"
      : "input[type=file]:not([webkitdirectory])";
    const input = container.querySelector<HTMLInputElement>(selector);
    if (input === null) throw new Error("no file input");
    return input;
  }

  // AC: SPEC-0003 AC-41
  it("uploads with PUT mode=create, then Replace or Skip on file_exists", async () => {
    const { container } = await openFiles();
    const puts: { path: string | null; mode: string | null; body: string; type: string | null }[] =
      [];
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", async ({ request }) => {
        const url = new URL(request.url);
        const put = {
          path: url.searchParams.get("path"),
          mode: url.searchParams.get("mode"),
          body: await request.text(),
          type: request.headers.get("Content-Type"),
        };
        puts.push(put);
        if (put.mode === "create" && put.path !== "new.txt") return daemonProblem("file_exists");
        return json(makeEntry({ name: put.path ?? "" }), put.mode === "create" ? 201 : 200);
      }),
    );
    await waitForTable();
    fireEvent.change(fileInput(container), {
      target: {
        files: [
          new File(["hello"], "new.txt", { type: "text/plain" }),
          new File(["a=1"], "server.properties"),
        ],
      },
    });
    // TASK-0458: the tray loads with the first upload, so the conflict dialog
    // may open first; while it is open the tray sits behind the modal.
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("server.properties already exists");
    fireEvent.click(within(dialog).getByRole("button", { name: "Replace" }));
    const uploads = await screen.findByRole("region", { name: "Uploads" });
    await waitFor(() => expect(within(uploads).getAllByText("Uploaded")).toHaveLength(2));
    // Two uploads run in parallel, so only the replace is ordered after its create.
    expect(puts).toHaveLength(3);
    expect(puts.slice(-1)).toEqual([
      { path: "server.properties", mode: "replace", body: "a=1", type: "application/octet-stream" },
    ]);
    expect(puts).toEqual(
      expect.arrayContaining([
        { path: "new.txt", mode: "create", body: "hello", type: "application/octet-stream" },
        {
          path: "server.properties",
          mode: "create",
          body: "a=1",
          type: "application/octet-stream",
        },
        {
          path: "server.properties",
          mode: "replace",
          body: "a=1",
          type: "application/octet-stream",
        },
      ]),
    );

    fireEvent.change(fileInput(container), {
      target: { files: [new File(["x"], "backup.zip")] },
    });
    fireEvent.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Skip" }),
    );
    expect(await within(uploads).findByText("Skipped")).toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-41
  it("runs at most two uploads at once and can cancel one", async () => {
    const { container } = await openFiles();
    let running = 0;
    let peak = 0;
    const release: (() => void)[] = [];
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", async () => {
        running += 1;
        peak = Math.max(peak, running);
        await new Promise<void>((resolve) => release.push(resolve));
        running -= 1;
        return json(makeEntry(), 201);
      }),
    );
    await waitForTable();
    fireEvent.change(fileInput(container), {
      target: { files: ["a", "b", "c", "d"].map((name) => new File([name], `${name}.txt`)) },
    });
    const uploads = await screen.findByRole("region", { name: "Uploads" });
    await waitFor(() => expect(release).toHaveLength(2));
    fireEvent.click(within(uploads).getByRole("button", { name: "Cancel the upload of d.txt" }));
    expect(await within(uploads).findByText("Canceled")).toBeInTheDocument();
    while (release.length > 0 || running > 0) {
      const next = release.shift();
      next?.();
      await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    }
    await waitFor(() => expect(within(uploads).getAllByText("Uploaded")).toHaveLength(3));
    expect(peak).toBe(2);
  });

  // AC: SPEC-0003 AC-41
  it("creates folders first for a folder upload", async () => {
    const { container } = await openFiles();
    const order: string[] = [];
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/directories", async ({ request }) => {
        const { path } = await request.json();
        order.push(`mkdir ${path}`);
        return path === "pack"
          ? daemonProblem("file_exists")
          : json(makeEntry({ name: path }), 201);
      }),
      onDaemonPut("/api/servers/{server_id}/fs/content", ({ request }) => {
        order.push(`put ${new URL(request.url).searchParams.get("path")}`);
        return json(makeEntry(), 201);
      }),
    );
    await waitForTable();
    const nested = new File(["n"], "deep.txt");
    Object.defineProperty(nested, "webkitRelativePath", { value: "pack/sub/deep.txt" });
    const top = new File(["t"], "top.txt");
    Object.defineProperty(top, "webkitRelativePath", { value: "pack/top.txt" });
    fireEvent.change(fileInput(container, true), { target: { files: [nested, top] } });
    const uploads = await screen.findByRole("region", { name: "Uploads" });
    await waitFor(() => expect(within(uploads).getAllByText("Uploaded")).toHaveLength(2));
    expect(order.slice(0, 2)).toEqual(["mkdir pack", "mkdir pack/sub"]);
    expect(order.slice(2).sort()).toEqual(["put pack/sub/deep.txt", "put pack/top.txt"]);
  });

  // AC: SPEC-0003 AC-41
  it("shows a quota error per file", async () => {
    const { container } = await openFiles();
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", () => daemonProblem("quota_exceeded")),
    );
    await waitForTable();
    fireEvent.change(fileInput(container), { target: { files: [new File(["x"], "big.bin")] } });
    // TASK-0444: the tray row names the reason; "Failed:" is for screen readers.
    const uploads = await screen.findByRole("region", { name: "Uploads" });
    expect(
      await within(uploads).findByText("The server has no disk space left."),
    ).toHaveTextContent("Failed: The server has no disk space left.");
  });
});

describe("uploads over XMLHttpRequest", () => {
  it("passes the generated request through unchanged and reports progress", async () => {
    const { xhrFetch } = await import("@/features/files/xhr-fetch");
    const progress = vi.fn();
    server.use(
      daemonPreflight(),
      onDaemonPut("/api/servers/{server_id}/fs/content", async ({ request }) =>
        HttpResponse.json(makeEntry({ name: await request.text() }), {
          status: 201,
          headers: { ETag: '"v1"' },
        }),
      ),
    );
    const response = await xhrFetch(progress)(
      new Request(`${BASE_URL}/content?path=a&mode=create`, {
        method: "PUT",
        body: "abc",
        headers: { Authorization: "Bearer EXAMPLE.x", "Content-Type": "application/octet-stream" },
      }),
    );
    expect(response.status).toBe(201);
    expect(response.headers.get("ETag")).toBe('"v1"');
    expect(await response.json()).toMatchObject({ name: "abc" });
    void SERVER_ID;
  });
});

describe("a node whose certificate the browser does not trust (audit J-03)", () => {
  function openFailingFiles(probe: "fails" | "answers") {
    signIn();
    serveFiles();
    server.use(
      http.get(`${BASE_URL}/entries`, () => HttpResponse.error()),
      http.get(`${NODE_ORIGIN}/health/live`, () =>
        probe === "fails" ? HttpResponse.error() : new HttpResponse(null, { status: 404 }),
      ),
    );
    return renderApp(`${FILES_URL}?path=.`);
  }

  it("shows the trust steps with a link to the node and a retry button", async () => {
    openFailingFiles("fails");
    expect(
      await screen.findByText("Your browser does not trust this node yet"),
    ).toBeInTheDocument();
    const link = screen.getByRole("link", { name: "Open node-1.example.com:8443 in a new tab" });
    expect(link).toHaveAttribute("href", NODE_ORIGIN);
    expect(link).toHaveAttribute("target", "_blank");
    expect(screen.getByRole("button", { name: "Try again" })).toBeEnabled();
    expect(screen.queryByText(/Check your connection/)).not.toBeInTheDocument();
  });

  it("keeps the plain message when the node answers the probe", async () => {
    openFailingFiles("answers");
    expect(
      await screen.findByText(
        "The node could not be reached. Check your connection and try again.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText("Your browser does not trust this node yet")).not.toBeInTheDocument();
  });
});

describe("toolbar, filter and times (TASK-0438)", () => {
  // Task: TASK-0438 AC-03
  it("offers one primary Upload menu, a New menu and a named refresh button", async () => {
    const { user } = await openFiles();
    await waitForTable();
    const actions = screen.getByRole("group", { name: "Folder actions" });
    expect(
      within(actions)
        .getAllByRole("button")
        .map((button) => button.textContent),
    ).toEqual(["", "New", "Upload"]);
    expect(within(actions).getByRole("button", { name: "Refresh the folder" })).toBeVisible();
    await user.click(within(actions).getByRole("button", { name: "Upload" }));
    const menu = await screen.findByRole("menu");
    expect(
      within(menu)
        .getAllByRole("menuitem")
        .map((item) => item.textContent),
    ).toEqual(["Files", "Folder"]);
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(within(actions).getByRole("button", { name: "Upload" })).toHaveFocus(),
    );
    // The breadcrumb shows at the top folder too.
    const crumbs = screen.getByRole("navigation", { name: "Folder path" });
    expect(within(crumbs).getByText("Server files")).toHaveAttribute("aria-current", "page");
  });

  // Task: TASK-0438 AC-03
  it("filters the folder in place from the URL and resets the filter", async () => {
    signIn();
    serveFiles();
    const { user } = renderApp(`${FILES_URL}?path=.&filter=PROP`);
    const table = await waitForTable();
    expect(within(table).getAllByRole("row").slice(1)).toHaveLength(1);
    expect(within(table).getByRole("link", { name: "server.properties" })).toBeVisible();
    // The server header has status lines of its own.
    const files = table.closest("section") as HTMLElement;
    expect(within(files).getByRole("status")).toHaveTextContent("Showing 1 of 3 entries");
    expect(screen.getByLabelText("Filter in this folder")).toHaveValue("PROP");
    // "Select all" acts on the shown rows only.
    await user.click(screen.getByRole("checkbox", { name: "Select all entries shown" }));
    expect(screen.getByText("1 selected")).toBeInTheDocument();

    const field = screen.getByLabelText("Filter in this folder");
    await user.clear(field);
    await user.type(field, "nothing-here{Enter}");
    expect(
      await screen.findByRole("heading", {
        name: "No entry in this folder matches “nothing-here”",
      }),
    ).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "Reset filters" })[0] as HTMLElement);
    const all = await waitForTable();
    await waitFor(() => expect(within(all).getAllByRole("row").slice(1)).toHaveLength(3));
  });

  // Task: TASK-0438 AC-02, AC-03
  it("shows list times without seconds and keeps a link's note out of the size column", async () => {
    const { user } = await openFiles(".", {
      listings: {
        ".": makeEntryList({
          entries: [
            makeEntry({ name: "link", type: "symlink", modified_at: "2020-03-04T10:05:42Z" }),
          ],
        }),
      },
    });
    const table = await waitForTable();
    const row = within(table).getAllByRole("row")[1] as HTMLElement;
    const cells = within(row).getAllByRole("cell");
    expect(cells[1]).toHaveTextContent("Link (not followed)");
    expect(cells[2]).not.toHaveTextContent("Link");
    const times = within(row).getAllByText("Mar 4, 2020", { selector: "time" });
    expect(times[0]).toHaveAttribute("datetime", "2020-03-04T10:05:42Z");
    expect(times[0]?.getAttribute("title")).toMatch(/:05:42/u);
    // The checkbox sits in a larger label (its 24 px target is measured in
    // the browser spec): a click on the label, not the box, toggles it.
    const box = within(row).getByRole("checkbox", { name: "Select link" });
    const label = box.closest("label") as HTMLLabelElement;
    expect(box).not.toBeChecked();
    await user.click(label);
    expect(box).toBeChecked();
  });
});
