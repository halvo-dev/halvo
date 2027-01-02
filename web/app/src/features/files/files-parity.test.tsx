// TASK-0588 AC-03, AC-04: the upload limit, what a partial removal kept, and
// the newer archive and pull options with a node that has them or refuses them.
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { FileOperation } from "@/features/files/daemon";
import { DaemonError } from "@/features/files/daemon";
import { isPlainHttp, PullDialog } from "@/features/files/file-remainder";
import { capabilitiesOf, type FilesApi, MAX_REMAINING_REQUESTS } from "@/features/files/files-api";
import {
  archiveStem,
  isArchiveName,
  newerArchiveSuffix,
  visibleName,
} from "@/features/files/paths";
import { splitByUploadLimit } from "@/features/files/upload-limit";
import { resetUploads } from "@/features/files/upload-store";
import { daemonProblem, onDaemonGet, onDaemonPost, onDaemonPut } from "@/mocks/daemon-http";
import {
  makeEntry,
  makeEntryList,
  makeFilesToken,
  makeOperation,
  makeServer,
} from "@/mocks/fixtures";
import { json, onGet, onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FILES_URL, serveFiles } from "@/test/files";
import { server } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

const MiB = 1024 * 1024;

/** A file that claims `size` bytes without holding them. */
function fakeFile(name: string, size: number): File {
  const file = new File(["x"], name);
  Object.defineProperty(file, "size", { value: size });
  return file;
}

async function openFiles(
  setup: Parameters<typeof serveFiles>[0] & { current?: boolean; limitMib?: number } = {},
) {
  signIn();
  const served = serveFiles(setup);
  server.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ node_outdated: setup.current !== true })),
    ),
  );
  const limit = setup.limitMib;
  if (limit !== undefined) {
    server.use(
      onPost("/api/client/servers/{server_id}/files-token", async ({ request }) => {
        const { access } = await request.json();
        return json(
          makeFilesToken({
            access,
            token: `EXAMPLE.mock-files-${access}.1`,
            expires_at: new Date(Date.now() + 600_000).toISOString(),
            upload_limit_mib: limit,
          }),
        );
      }),
    );
  }
  const rendered = renderApp(FILES_URL);
  await screen.findByRole("table");
  return { ...rendered, ...served };
}

async function action(user: ReturnType<typeof renderApp>["user"], entry: string, name: string) {
  await user.click(await screen.findByRole("button", { name: `Actions for ${entry}` }));
  await user.click(await screen.findByRole("menuitem", { name }));
}

describe("upload preflight (TASK-0588 AC-03)", () => {
  // Task: TASK-0588 AC-03
  it("splits at the limit; a file of exactly the limit is accepted", () => {
    const sources = [fakeFile("a", 10), fakeFile("b", 11)].map((file) => ({
      file,
      relativePath: file.name,
    }));
    const { accepted, refused } = splitByUploadLimit(sources, 10);
    expect(accepted.map((source) => source.relativePath)).toEqual(["a"]);
    expect(refused.map((source) => source.relativePath)).toEqual(["b"]);
    expect(splitByUploadLimit(sources, undefined).refused).toEqual([]);
  });

  // Task: TASK-0588 AC-03
  it("names every refused file with its size and the limit, and uploads the others", async () => {
    const { container, user } = await openFiles({ limitMib: 100 });
    const sent: string[] = [];
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", ({ request }) => {
        sent.push(new URL(request.url).searchParams.get("path") ?? "");
        return json(makeEntry(), 201);
      }),
    );
    expect(screen.getByText("At most 100 MiB per file.")).toBeVisible();
    const input = container.querySelector<HTMLInputElement>(
      "input[type=file]:not([webkitdirectory])",
    );
    if (input === null) throw new Error("no file input");
    await user.upload(input, [
      fakeFile("world.zip", 150 * MiB),
      fakeFile("ok.txt", 3),
      fakeFile("x\u202Ecod.exe", 100 * MiB + 1),
    ]);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Some items were not uploaded");
    expect(alert).toHaveTextContent("Larger than the limit of 100 MiB per file:");
    expect(alert).toHaveTextContent("world.zip (150 MiB)");
    // Rounds to the limit itself, so the bytes are shown; the bidi control is visible.
    expect(alert).toHaveTextContent("x⟨U+202E⟩cod.exe (104,857,601 B)");
    await waitFor(() => expect(sent).toEqual(["ok.txt"]));
    resetUploads();
  });

  // Task: TASK-0588 AC-03
  it.each([undefined, 0])("sends a file of any size when the limit is %s", async (limitMib) => {
    const { container, user } = await openFiles(limitMib === undefined ? {} : { limitMib });
    const sent: string[] = [];
    server.use(
      onDaemonPut("/api/servers/{server_id}/fs/content", ({ request }) => {
        sent.push(new URL(request.url).searchParams.get("path") ?? "");
        return json(makeEntry(), 201);
      }),
    );
    expect(screen.queryByText(/per file\./)).toBeNull();
    const input = container.querySelector<HTMLInputElement>(
      "input[type=file]:not([webkitdirectory])",
    );
    if (input === null) throw new Error("no file input");
    await user.upload(input, [fakeFile("world.zip", 5 * 1024 * MiB)]);
    await waitFor(() => expect(sent).toEqual(["world.zip"]));
    expect(screen.queryByText("Some items were not uploaded")).toBeNull();
    resetUploads();
  });
});

describe("partial delete (TASK-0588 AC-03)", () => {
  const file = (name: string) => makeEntry({ name });
  const folder = (name: string) => makeEntry({ name, type: "directory" });

  // Task: TASK-0588 AC-03
  it("shows the paths the node kept", async () => {
    const { user } = await openFiles({
      listings: {
        ".": makeEntryList(),
        world: makeEntryList({ entries: [folder("data"), folder("locked"), file("license.key")] }),
        "world/data": makeEntryList({ entries: [file("a\u202Eb.lock")] }),
        "world/locked": "file_denied",
      },
    });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", () =>
        json({
          results: [
            {
              path: "world",
              error: "file_denied",
              partial: true,
              deleted_entries: 7,
              kept_entries: 3,
            },
          ],
        }),
      ),
    );
    await action(user, "world", "Delete");
    await user.click(await screen.findByRole("button", { name: "Delete entry" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Not everything was deleted");
    expect(alert).toHaveTextContent("world: 7 entries were deleted, 3 were kept");
    const kept = await within(alert).findByRole("region", { name: "Kept files" });
    expect(
      within(kept)
        .getAllByRole("listitem")
        .map((item) => item.textContent),
    ).toEqual(["world/license.key", "world/data/a⟨U+202E⟩b.lock", "world/locked"]);
    expect(kept).toHaveAttribute("tabindex", "0");
    expect(alert).not.toHaveTextContent("There may be more.");
  });

  // Task: TASK-0588 AC-03
  it("does not call ordinary files protected when the node stopped at a protected one", async () => {
    // A node that does not report kept_entries ends the removal at the first
    // protected entry and leaves everything after it, protected or not.
    const { user } = await openFiles({
      listings: {
        ".": makeEntryList(),
        world: makeEntryList({ entries: [file("license.key"), file("zz-ordinary.txt")] }),
      },
    });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", () =>
        json({
          results: [{ path: "world", error: "file_denied", partial: true, deleted_entries: 1 }],
        }),
      ),
    );
    await action(user, "world", "Delete");
    await user.click(await screen.findByRole("button", { name: "Delete entry" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(
      "world: 1 entry was deleted. Then the deletion stopped at an entry that the egg of this server protects; the rest is still there.",
    );
    const left = await within(alert).findByRole("region", { name: "Still there" });
    expect(left).toHaveTextContent("world/license.key");
    expect(left).toHaveTextContent("world/zz-ordinary.txt");
    expect(alert).not.toHaveTextContent(/kept/i);
  });

  // Task: TASK-0588 AC-03
  it("shows the result before the names, with one bound for the whole deletion", async () => {
    const names = Array.from({ length: 20 }, (_, index) => `f${index}`);
    const { user, urls } = await openFiles({
      listings: { ".": makeEntryList({ entries: names.map(folder) }) },
    });
    let release = () => {};
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    const looked: string[] = [];
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", () =>
        json({
          results: names.map((path) => ({
            path,
            error: "file_denied" as const,
            partial: true,
            deleted_entries: 1,
            kept_entries: 1,
          })),
        }),
      ),
      onDaemonGet("/api/servers/{server_id}/fs/entries", async ({ request }) => {
        const path = new URL(request.url).searchParams.get("path") ?? ".";
        if (path === ".") return json({ ...makeEntryList({ entries: names.map(folder) }), path });
        looked.push(path);
        await held;
        return json({ ...makeEntryList({ entries: [file("kept.lock")] }), path });
      }),
    );
    await user.click(await screen.findByRole("checkbox", { name: "Select all entries" }));
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(await screen.findByRole("button", { name: "Delete entries" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("f19: 1 entry was deleted, 1 was kept");
    expect(within(alert).queryByText("f0/kept.lock")).toBeNull();
    release();
    expect(await within(alert).findByText("f0/kept.lock")).toBeVisible();
    await waitFor(() => expect(within(alert).getAllByText("There may be more.")).toHaveLength(10));
    expect(looked).toHaveLength(MAX_REMAINING_REQUESTS);
    expect(urls.length).toBeGreaterThan(0);
  });

  // Task: TASK-0588 AC-03
  it("stops looking after a few folders and says there may be more", async () => {
    const { user, urls } = await openFiles({
      listings: {
        ".": makeEntryList(),
        world: makeEntryList({
          entries: Array.from({ length: 40 }, (_, index) => folder(`d${index}`)),
        }),
        ...Object.fromEntries(
          Array.from({ length: 40 }, (_, index) => [
            `world/d${index}`,
            makeEntryList({ entries: [file("kept")] }),
          ]),
        ),
      },
    });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/deletions", () =>
        json({
          results: [
            {
              path: "world",
              error: "file_denied",
              partial: true,
              deleted_entries: 0,
              kept_entries: 40,
            },
          ],
        }),
      ),
    );
    await action(user, "world", "Delete");
    await user.click(await screen.findByRole("button", { name: "Delete entry" }));
    expect(await screen.findByText("There may be more.")).toBeVisible();
    expect(urls.filter((url) => new URL(url).searchParams.get("path") !== ".")).toHaveLength(
      MAX_REMAINING_REQUESTS,
    );
  });
});

describe("archive options (TASK-0588 AC-04)", () => {
  // Task: TASK-0588 AC-04
  it("knows the newer archive names", () => {
    expect(isArchiveName("a.7z")).toBe(false);
    expect(newerArchiveSuffix("a.7z")).toBe(".7z");
    expect(newerArchiveSuffix("a.tar.zst")).toBe(".tar.zst");
    expect(newerArchiveSuffix("latest.log.gz")).toBe(".gz");
    expect(newerArchiveSuffix("a.tar.gz")).toBeUndefined();
    expect(newerArchiveSuffix(".gz")).toBeUndefined();
    expect(archiveStem("a.tar.xz")).toBe("a");
    expect(archiveStem("latest.log.gz")).toBe("latest.log");
    expect(visibleName("a\u202Eb\u0007c\u200Fd.txt")).toBe("a⟨U+202E⟩b⟨U+0007⟩c⟨U+200F⟩d.txt");
    expect(visibleName("Größe 東京.txt")).toBe("Größe 東京.txt");
  });

  // Task: TASK-0588 AC-04
  it("offers only what every node does on an outdated node", async () => {
    const { user } = await openFiles();
    await action(user, "world", "Compress");
    const format = await screen.findByLabelText("Format");
    expect([...format.querySelectorAll("option")].map((option) => option.value)).toEqual([
      "tar.gz",
      "zip",
    ]);
    await user.keyboard("{Escape}");
    await action(user, "backup.zip", "Extract");
    await screen.findByLabelText("New folder name");
    expect(screen.queryByRole("radio")).toBeNull();
  });

  // Task: TASK-0588 AC-04
  // AC: SPEC-0003 AC-56
  it("sends a newer format, and says so when this node refuses it", async () => {
    const { user } = await openFiles({ current: true });
    const bodies: unknown[] = [];
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/archives", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return body.format === "tar.xz"
          ? daemonProblem("validation_failed", {
              errors: [{ pointer: "/format", code: "validation_failed" }],
            })
          : json(makeOperation({ kind: "compress" }), 202);
      }),
      onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", () =>
        json(makeOperation({ kind: "compress" })),
      ),
    );
    await action(user, "world", "Compress");
    const format = await screen.findByLabelText("Format");
    await user.selectOptions(format, "tar.xz");
    await user.click(screen.getByRole("button", { name: "Compress" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "This node cannot create tar.xz archives yet. Choose tar.gz or zip.",
    );
    expect(format).toHaveFocus();
    expect(format).toBeInvalid();
    expect(format).toHaveDisplayValue("tar.xz (not available on this node)");
    // The same choice again is not sent a second time.
    await user.click(screen.getByRole("button", { name: "Compress" }));
    expect(bodies).toHaveLength(1);
    await user.selectOptions(format, "tar.bz2");
    expect(screen.queryByRole("alert")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Compress" }));
    await screen.findByText("Compressing started. The archive appears when it is done.");
    expect(bodies[1]).toEqual({
      paths: ["world"],
      destination: "world.tar.bz2",
      format: "tar.bz2",
    });
  });

  // Task: TASK-0588 AC-04
  // AC: SPEC-0003 AC-56
  it("merges into an existing folder after checking its path", async () => {
    const { user } = await openFiles({ current: true });
    const bodies: unknown[] = [];
    const done = makeOperation({
      state: "failed",
      error_type: "quota_exceeded",
      mode: "merge",
      partial: true,
      skipped_entries: 3,
      skipped_by_reason: { links: 1, specials: 0, conflicts: 2, denied: 0 },
    });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/extractions", async ({ request }) => {
        bodies.push(await request.json());
        return json(done, 202);
      }),
      onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", () => json(done)),
    );
    await action(user, "backup.zip", "Extract");
    await user.click(await screen.findByRole("radio", { name: "An existing folder" }));
    const target = screen.getByLabelText("Target folder");
    expect(target).toHaveValue(".");
    expect(target).toHaveAccessibleDescription(/Files with the same name are replaced/);
    await user.clear(target);
    await user.type(target, "../other");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    expect(target).toHaveFocus();
    expect(target).toHaveAccessibleDescription("“.” and “..” cannot be used as names.");
    expect(bodies).toEqual([]);
    await user.clear(target);
    await user.type(target, "world");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    const panel = await screen.findByRole("region", { name: "File operations" });
    expect(bodies).toEqual([{ path: "backup.zip", destination: "world", mode: "merge" }]);
    expect(panel).toHaveTextContent("backup.zip");
    expect(panel).toHaveTextContent("links skipped: 1");
    expect(panel).toHaveTextContent("skipped because a folder or link is in the way: 2");
    expect(panel).not.toHaveTextContent("special files skipped");
    expect(panel).toHaveTextContent("Some files were already written and stay in the folder.");
  });

  // Task: TASK-0771 AC-04
  // AC: SPEC-0003 AC-56
  it("counts what the egg protects beside what is in the way", async () => {
    const { user } = await openFiles({ current: true });
    const done = makeOperation({
      state: "succeeded",
      mode: "merge",
      partial: true,
      skipped_entries: 7,
      skipped_by_reason: { links: 0, specials: 0, conflicts: 3, denied: 4 },
    });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/extractions", () => json(done, 202)),
      onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", () => json(done)),
    );
    await action(user, "backup.zip", "Extract");
    await user.click(await screen.findByRole("radio", { name: "An existing folder" }));
    await user.click(screen.getByRole("button", { name: "Extract" }));
    const panel = await screen.findByRole("region", { name: "File operations" });
    expect(panel).toHaveTextContent("skipped because a folder or link is in the way: 3");
    expect(panel).toHaveTextContent("skipped because the egg protects them: 4");
    expect(panel).not.toHaveTextContent("links skipped");
  });

  // Task: TASK-0771 AC-04
  // AC: SPEC-0003 AC-56
  it.each(["latest.log.gz", "latest.log.bz2", "latest.log.xz", "latest.log.zst"])(
    "unpacks the single file %s into a folder or beside the others",
    async (name) => {
      const { user } = await openFiles({
        current: true,
        listings: { ".": makeEntryList({ entries: [makeEntry({ name })] }) },
      });
      const bodies: unknown[] = [];
      const done = makeOperation({ state: "succeeded" });
      server.use(
        onDaemonPost("/api/servers/{server_id}/fs/extractions", async ({ request }) => {
          bodies.push(await request.json());
          return json(done, 202);
        }),
        onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", () => json(done)),
      );
      await action(user, name, "Extract");
      expect(await screen.findByLabelText("New folder name")).toHaveValue("latest.log");
      await user.click(screen.getByRole("button", { name: "Extract" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await action(user, name, "Extract");
      await user.click(await screen.findByRole("radio", { name: "An existing folder" }));
      await user.click(screen.getByRole("button", { name: "Extract" }));
      await waitFor(() => expect(bodies).toHaveLength(2));
      expect(bodies).toEqual([
        expect.objectContaining({ path: name, destination: "latest.log" }),
        { path: name, destination: ".", mode: "merge" },
      ]);
    },
  );

  // Task: TASK-0588 AC-04
  it("says when this node cannot merge", async () => {
    const { user } = await openFiles({ current: true });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/extractions", () =>
        daemonProblem("validation_failed", {
          errors: [{ pointer: "/mode", code: "validation_failed" }],
        }),
      ),
    );
    await action(user, "backup.zip", "Extract");
    await user.click(await screen.findByRole("radio", { name: "An existing folder" }));
    await user.click(screen.getByRole("button", { name: "Extract" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "This node cannot extract into an existing folder yet. Choose a new folder.",
    );
    expect(
      screen.getByRole("radio", { name: "An existing folder (not available on this node)" }),
    ).toHaveFocus();
  });

  // Task: TASK-0588 AC-04
  it("says so too when the node already refuses the top folder as a destination", async () => {
    const { user } = await openFiles({ current: true });
    const refuse = (pointer: string) =>
      onDaemonPost("/api/servers/{server_id}/fs/extractions", () =>
        daemonProblem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] }),
      );
    // A node without merge checks the destination first, and "." is none for it.
    server.use(refuse("/destination"));
    await action(user, "backup.zip", "Extract");
    await user.click(await screen.findByRole("radio", { name: "An existing folder" }));
    const target = screen.getByLabelText("Target folder");
    // For any other folder a refused destination stays what it is.
    await user.clear(target);
    await user.type(target, "world");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The name or path is not valid.");
    await user.clear(target);
    await user.type(target, ".");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        "This node cannot extract into an existing folder yet. Choose a new folder.",
      ),
    );
  });

  // Task: TASK-0588 AC-04
  it("names the archive and every possible reason when a newer format fails", async () => {
    const { user } = await openFiles({
      current: true,
      listings: { ".": makeEntryList({ entries: [makeEntry({ name: "maps.7z" })] }) },
    });
    const failed = makeOperation({ state: "failed", error_type: "archive_invalid" });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/extractions", () => json(failed, 202)),
      onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", () => json(failed)),
    );
    await action(user, "maps.7z", "Extract");
    expect(await screen.findByText(/Not every node can extract \.7z files yet/)).toBeVisible();
    expect(screen.getByLabelText("New folder name")).toHaveValue("maps");
    await user.click(screen.getByRole("button", { name: "Extract" }));
    const panel = await screen.findByRole("region", { name: "File operations" });
    expect(panel).toHaveTextContent("maps.7z");
    expect(
      within(panel).getByText(
        "The archive is damaged, protected with a password, or of a type that this node does not support.",
      ),
    ).toBeVisible();
    expect(panel).not.toHaveTextContent("may not support");
  });

  // Task: TASK-0577
  it("says nothing about a password when packing fails", async () => {
    const { user } = await openFiles({
      current: true,
      listings: { ".": makeEntryList({ entries: [makeEntry({ name: "world.txt" })] }) },
    });
    const failed = makeOperation({
      kind: "compress",
      state: "failed",
      error_type: "archive_invalid",
    });
    server.use(
      onDaemonPost("/api/servers/{server_id}/fs/archives", () => json(failed, 202)),
      onDaemonGet("/api/servers/{server_id}/fs/operations/{operation_id}", () => json(failed)),
    );
    await user.click(await screen.findByRole("checkbox", { name: "Select world.txt" }));
    await user.click(screen.getByRole("button", { name: "Compress" }));
    await screen.findByLabelText("Format");
    await user.click(screen.getByRole("button", { name: "Compress" }));
    const panel = await screen.findByRole("region", { name: "File operations" });
    expect(within(panel).getByText("Compress: Failed")).toBeVisible();
    expect(within(panel).getByText("The archive is damaged or not supported.")).toBeVisible();
  });
});

describe("pull over plain http (TASK-0588 AC-04)", () => {
  // Task: TASK-0588 AC-04
  it("recognizes plain http the way the browser reads the address", () => {
    for (const url of ["http://example.com/a", " HTTP://example.com", "http:example.com/a"]) {
      expect(isPlainHttp(url), url).toBe(true);
    }
    for (const url of ["https://example.com/http://", "http://", "example.com", ""]) {
      expect(isPlainHttp(url), url).toBe(false);
    }
  });

  // Task: TASK-0588 AC-04
  it("warns, sends it to the node and explains a refusal", async () => {
    const pull = vi.fn(
      (): Promise<FileOperation> =>
        Promise.reject(
          new DaemonError(422, {
            type: "urn:halvo:problem:pull_target_forbidden",
            title: "refused",
            status: 422,
            code: "pull_target_forbidden",
          }),
        ),
    );
    const api = {
      serverId: "srv_01jd0000000000000000000001",
      capabilities: capabilitiesOf(["files.read_content"], ["files.create", "files.archive"]),
      pull,
    } as unknown as FilesApi;
    renderWithProviders(<PullDialog api={api} path="." onClose={vi.fn()} onStarted={vi.fn()} />);
    const url = screen.getByLabelText("File address (URL)");
    expect(url).not.toHaveAccessibleDescription(/not encrypted/);
    await userEvent.type(url, "http://example.com/a.jar");
    expect(url).toHaveAccessibleDescription(/This address is not encrypted/);
    await userEvent.click(screen.getByRole("button", { name: "Download to the server" }));
    expect(pull).toHaveBeenCalledWith(expect.objectContaining({ url: "http://example.com/a.jar" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The node refuses this address. It has to allow plain http",
    );
    await userEvent.clear(url);
    await userEvent.type(url, "https://10.0.0.1/a.jar");
    expect(url).not.toHaveAccessibleDescription(/not encrypted/);
    await userEvent.click(screen.getByRole("button", { name: "Download to the server" }));
    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        "Files cannot be downloaded from this address. Use a public address.",
      ),
    );
  });
});
