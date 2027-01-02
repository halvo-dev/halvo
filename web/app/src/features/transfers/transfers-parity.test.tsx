// TASK-0589: the choice of the backups that move along, and the live log.
import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { useEffect, useState } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  type BackupSelection,
  backupRequest,
  selectableBackups,
} from "@/features/transfers/backup-choice";
import { logLine, transferLogTexts } from "@/features/transfers/transfer-log";
import { TransferLog } from "@/features/transfers/transfer-log-view";
import type { AdminBackup, Schemas } from "@/lib/api";
import { i18n } from "@/lib/i18n";
import { backupId, makeAdminBackup, NODE_ID } from "@/mocks/backup-fixtures";
import { makeAdminServer, makeNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem, type RequestBody } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { FakeTerminal } from "@/test/fake-terminal";
import { server as network } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

type Transfer = Schemas["Transfer"];
type StartBody = RequestBody<"/api/application/servers/{server_id}/transfer", "post">;

const NODE_3 = "node_01jd0000000000000000000003";
const PATH = "/servers/srv_01jd0000000000000000000001/settings";
const GIB = 1024 ** 3;

function makeTransfer(overrides: Partial<Transfer> = {}): Transfer {
  return {
    id: "trf_01jd0000000000000000000001",
    server_id: "srv_01jd0000000000000000000001",
    source_node_id: NODE_ID,
    target_node_id: NODE_3,
    state: "streaming",
    phase: "streaming",
    attempt: 1,
    error_code: null,
    bytes_total: 4 * GIB,
    bytes_done: GIB,
    skipped_special_files: 0,
    skipped_symlinks: 0,
    take_node_local_repository: true,
    start_on_completion: false,
    batch_id: null,
    requested_by: null,
    created_at: "2026-11-25T08:00:00Z",
    started_at: "2026-11-25T08:00:05Z",
    finished_at: null,
    ...overrides,
  };
}

const local = (n: number, name: string, overrides: Partial<AdminBackup> = {}) =>
  makeAdminBackup({ id: backupId(n), name, target_kind: "node_local", ...overrides });

describe("the request for a selection of backups", () => {
  const three = [local(1, "A"), local(2, "B"), local(3, "C", { locked: true })];
  const selection = (...left: number[]): BackupSelection => ({
    take: true,
    left: new Set(left.map(backupId)),
  });

  // AC: SPEC-0011 AC-12
  it("sends IDs only for a real selection, and never leaves a locked backup behind", () => {
    expect(backupRequest({ take: false, left: new Set() }, three)).toEqual({
      take_node_local_repository: false,
    });
    expect(backupRequest(selection(), three)).toEqual({ take_node_local_repository: true });
    expect(backupRequest(selection(1), three)).toEqual({
      take_node_local_repository: true,
      take_backup_ids: [backupId(2), backupId(3)],
    });
    // The third is locked: even when it was left out before, it stays in.
    expect(backupRequest(selection(3), three)).toEqual({ take_node_local_repository: true });
    expect(backupRequest(selection(1, 2), three.slice(0, 2))).toEqual({
      take_node_local_repository: false,
    });
  });

  it("offers only finished backups saved on the server's node", () => {
    const backups = [
      local(1, "A"),
      local(2, "Failed", { state: "failed" }),
      local(3, "Going", { deletion_state: "pending" }),
      local(4, "Elsewhere", { node_id: NODE_3 }),
      makeAdminBackup({ id: backupId(5), name: "Gateway" }),
    ];
    expect(selectableBackups(backups, NODE_ID).map((backup) => backup.name)).toEqual(["A"]);
  });
});

describe("the backups in the transfer dialog", () => {
  function serve(answer: (cursor: string | null) => Response, signedIn: () => void = signIn) {
    signedIn();
    const admin = makeAdminServer();
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      onGet("/api/application/servers/{server_id}/transfer", () => problem("not_found")),
      clientServerFor(admin),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/eggs/{egg_id}", () => problem("not_found")),
      onGet("/api/application/nodes", () =>
        json({ data: [makeNode(), makeNode({ id: NODE_3, name: "node-3" })], next_cursor: null }),
      ),
      onGet(
        "/api/application/backups",
        ({ request }) => answer(new URL(request.url).searchParams.get("cursor")) as never,
      ),
    );
  }

  async function openDialog() {
    const { user } = renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    await user.click(await within(section).findByRole("button", { name: "Move to another node" }));
    const dialog = await screen.findByRole("dialog");
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    await waitFor(() => expect(target).toHaveFocus());
    await user.selectOptions(target, await within(target).findByRole("option", { name: "node-3" }));
    await user.click(
      within(dialog).getByRole("checkbox", { name: "Move the node-local backups along" }),
    );
    return { user, dialog };
  }

  // AC: SPEC-0011 AC-12
  it("lists all pages, marks what always moves along and says what is deleted", async () => {
    serve((cursor) =>
      cursor === null
        ? json({ data: [local(1, "<b>Monday</b>"), local(2, "Tuesday")], next_cursor: "next" })
        : json({
            data: [
              local(3, "Keep", { locked: true }),
              makeAdminBackup({ id: backupId(4), name: "Gateway copy" }),
            ],
            next_cursor: null,
          }),
    );
    const bodies: StartBody[] = [];
    network.use(
      onPost("/api/application/servers/{server_id}/transfer", async ({ request }) => {
        bodies.push(await request.json());
        // What a panel without the selection answers.
        return problem("validation_failed", {
          errors: [{ pointer: "/take_backup_ids", code: "validation_failed" }],
        });
      }),
    );
    const { user, dialog } = await openDialog();
    const group = await within(dialog).findByRole("group", { name: "Backups that move along" });
    const boxes = within(group).getAllByRole("checkbox");
    expect(boxes).toHaveLength(4);
    for (const box of boxes) expect(box).toBeChecked();
    expect(within(group).getByRole("checkbox", { name: /Keep.*Locked/ })).toBeDisabled();
    expect(within(group).getByRole("checkbox", { name: /Gateway copy/ })).toBeDisabled();
    expect(group).toHaveAccessibleDescription(/does not make the transfer smaller/);
    expect(dialog.querySelector("[data-warning]")).toBeNull();

    await user.click(within(group).getByRole("checkbox", { name: /<b>Monday<\/b>/ }));
    expect(dialog.querySelector("[data-warning=backups-left-out]")).toHaveTextContent(
      "1 backup will be deleted",
    );
    await user.click(within(dialog).getByRole("button", { name: "Start transfer" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({
      take_node_local_repository: true,
      take_backup_ids: [backupId(2), backupId(3)],
    });
    // The refusal does not look like a start.
    expect(
      await within(group).findByText(/This panel cannot move a selection of the backups yet/),
    ).toBeInTheDocument();
    await waitFor(() => expect(group).toHaveFocus());
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("falls back to all or none when the backups cannot be loaded", async () => {
    serve(() => problem("internal"));
    const { dialog } = await openDialog();
    expect(
      await within(dialog).findByText(/you can only move all node-local backups or none/),
    ).toBeInTheDocument();
    expect(within(dialog).queryByRole("group", { name: "Backups that move along" })).toBeNull();
  });

  it("stops a selection when the backups changed meanwhile, and shows the new ones", async () => {
    let backups = [local(1, "Monday"), local(2, "Tuesday")];
    let reachable = true;
    serve(() =>
      reachable ? json({ data: backups, next_cursor: null }) : (HttpResponse.error() as Response),
    );
    const bodies: StartBody[] = [];
    network.use(
      onPost("/api/application/servers/{server_id}/transfer", async ({ request }) => {
        bodies.push(await request.json());
        return problem("server_busy");
      }),
    );
    const { user, dialog } = await openDialog();
    const group = await within(dialog).findByRole("group", { name: "Backups that move along" });
    await user.click(within(group).getByRole("checkbox", { name: /Monday/ }));
    const start = within(dialog).getByRole("button", { name: "Start transfer" });

    // Somebody creates and locks a backup while the dialog is open.
    backups = [...backups, local(3, "Release", { locked: true })];
    await user.click(start);
    expect(
      await within(group).findByText(/The backups of this server have changed/),
    ).toBeInTheDocument();
    await waitFor(() => expect(group).toHaveFocus());
    expect(await within(group).findByRole("checkbox", { name: /Release.*Locked/ })).toBeChecked();
    expect(bodies).toHaveLength(0);

    // Nor is a selection sent that could not be checked.
    reachable = false;
    await user.click(start);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("Nothing was started");
    expect(bodies).toHaveLength(0);

    reachable = true;
    await user.click(start);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.take_backup_ids).toEqual([backupId(2), backupId(3)]);
  });

  it("says why there is no choice: too many backups, or no permission to see them", async () => {
    let page = 0;
    serve(() => {
      page += 1;
      const data = Array.from({ length: 100 }, (_, index) => local(page * 100 + index, "Hourly"));
      return json({ data, next_cursor: `page-${page}` });
    });
    const { dialog } = await openDialog();
    expect(
      await within(dialog).findByText(/This server has more than 1,000 backups/),
    ).toBeInTheDocument();
    expect(within(dialog).queryByRole("group", { name: "Backups that move along" })).toBeNull();
    cleanup();

    const everywhere = { all: true, node_ids: [] };
    serve(
      () => problem("forbidden"),
      () =>
        signIn(
          makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false }),
          (["admin.servers.read", "admin.nodes.read", "admin.servers.transfer"] as const).map(
            (permission) => ({ permission, scope: everywhere }),
          ),
        ),
    );
    const second = await openDialog();
    expect(
      await within(second.dialog).findByText(/needs the permission to see backups/),
    ).toBeInTheDocument();
  });
});

// Task: TASK-0589 AC-04
describe("a status request that fails", () => {
  it("keeps the transfer and the lines of its log, says so and goes on", async () => {
    signIn();
    const admin = makeAdminServer();
    let failing = false;
    let done = GIB;
    network.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      onGet("/api/application/servers/{server_id}/transfer", () =>
        failing ? (HttpResponse.error() as never) : json(makeTransfer({ bytes_done: done })),
      ),
      clientServerFor(admin),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/eggs/{egg_id}", () => problem("not_found")),
    );
    FakeTerminal.instances.length = 0;
    renderApp(PATH);
    const section = await screen.findByRole("region", { name: "Transfer" });
    await within(section).findByRole("region", { name: "Transfer log" });
    await waitFor(() => expect(FakeTerminal.instances.at(-1)?.text).toContain("(25 %)"));
    const terminals = FakeTerminal.instances.length;

    failing = true;
    // The next poll.
    const slow = { timeout: 5_000 };
    expect(
      await within(section).findByText(/This is the last known state/, {}, slow),
    ).toBeInTheDocument();
    expect(within(section).getByRole("region", { name: "Transfer log" })).toBeInTheDocument();
    expect(within(section).getByRole("button", { name: "Cancel transfer" })).toBeInTheDocument();

    failing = false;
    done = 2 * GIB;
    await waitFor(() => expect(section).not.toHaveTextContent("last known state"), slow);
    // The same terminal, so the earlier line is still there.
    expect(FakeTerminal.instances).toHaveLength(terminals);
    await waitFor(() => expect(FakeTerminal.instances.at(-1)?.text).toContain("(50 %)"));
    expect(FakeTerminal.instances.at(-1)?.text).toContain("(25 %)");
  }, 15_000);
});

describe("the lines of the transfer log", () => {
  it("writes a line for each change and none without news", () => {
    const first = makeTransfer({ state: "pending", phase: null, attempt: 0, bytes_total: 0 });
    expect(transferLogTexts(i18n, undefined, first)).toEqual(["Waiting"]);
    expect(transferLogTexts(i18n, first, { ...first })).toEqual([]);
    const copying = makeTransfer();
    expect(transferLogTexts(i18n, first, copying)).toEqual([
      "Copying data",
      "The source node is sending the data.",
      "1 GiB of 4 GiB copied (25 %)",
    ]);
    // Less than a percent more is no news.
    expect(transferLogTexts(i18n, copying, makeTransfer({ bytes_done: GIB + 1 }))).toEqual([]);
    expect(
      transferLogTexts(
        i18n,
        copying,
        makeTransfer({ attempt: 2, bytes_done: 0, error_code: "node_offline" }),
      ),
    ).toEqual([
      "Attempt 2 started.",
      "0 B of 4 GiB copied (0 %)",
      expect.stringMatching(/^Failure: /),
    ]);
  });

  it("shows control characters instead of sending them to the terminal", () => {
    const line = logLine("a\u001b[2Jb\r\nc\u202ed", new Date(2026, 0, 1, 4, 5, 6), "de");
    expect(line).toBe("04:05:06  a⟨U+001B⟩[2Jb⟨U+000D⟩⟨U+000A⟩c⟨U+202E⟩d");
  });
});

// Task: TASK-0589 AC-04
/** The log of one transfer whose status the test changes, as the poll does on the page. */
function ChangingTransfer({ shown }: { shown: { set?: (transfer: Transfer) => void } }) {
  const [transfer, setTransfer] = useState(() => makeTransfer());
  useEffect(() => {
    shown.set = setTransfer;
  }, [shown]);
  return <TransferLog transfer={transfer} />;
}

describe("following the transfer log", () => {
  /** The stand-in with a viewport: 3 rows are visible, a new line moves the end. */
  const scrolling = {
    listener: () => {},
    resized: () => {},
    active: { viewportY: 0, baseY: 0, length: 0 },
    scrollUp() {
      this.active.viewportY = 0;
      act(() => this.listener());
    },
  };

  beforeEach(() => {
    FakeTerminal.instances.length = 0;
    scrolling.active.viewportY = 0;
    scrolling.active.baseY = 0;
    scrolling.resized = () => {};
    const disposable = () => ({ dispose() {} });
    const extra = {
      cols: 80,
      rows: 3,
      buffer: { active: scrolling.active },
      onScroll(listener: () => void) {
        scrolling.listener = listener;
        return disposable();
      },
      onResize(listener: () => void) {
        const { resized } = scrolling;
        // The console's listener and the log's own both hear it.
        scrolling.resized = () => {
          resized();
          listener();
        };
        return disposable();
      },
      onSelectionChange: disposable,
      registerLinkProvider: disposable,
    };
    Object.defineProperty(FakeTerminal.prototype, "element", {
      get: () => document.querySelector("section.halvo-terminal > div"),
      configurable: true,
    });
    for (const [key, value] of Object.entries(extra)) {
      Object.defineProperty(FakeTerminal.prototype, key, { value, configurable: true });
    }
    vi.spyOn(FakeTerminal.prototype, "writeln").mockImplementation(function (
      this: FakeTerminal,
      text: string,
    ) {
      this.written.push(`${text}\r\n`);
      scrolling.active.baseY = Math.max(0, this.written.length - 3);
    });
    vi.spyOn(FakeTerminal.prototype, "write").mockImplementation(((
      _text: string,
      done?: () => void,
    ) => done?.()) as never);
    vi.spyOn(FakeTerminal.prototype, "scrollToBottom").mockImplementation(() => {
      scrolling.active.viewportY = scrolling.active.baseY;
      scrolling.listener();
    });
    return () => {
      vi.restoreAllMocks();
      for (const key of [...Object.keys(extra), "element"])
        Reflect.deleteProperty(FakeTerminal.prototype, key);
    };
  });

  it("streams lines, stops at the reader's place and returns to the end by button", () => {
    const shown: { set?: (transfer: Transfer) => void } = {};
    renderWithProviders(<ChangingTransfer shown={shown} />);
    const terminal = () => FakeTerminal.instances.at(-1) as FakeTerminal;
    expect(terminal().text).toContain("1 GiB of 4 GiB copied (25 %)");
    const update = (transfer: Transfer) => act(() => shown.set?.(transfer));

    update(makeTransfer({ bytes_done: 2 * GIB }));
    expect(terminal().text).toContain("2 GiB of 4 GiB copied (50 %)");
    // It follows: the end is in view, there is no button.
    expect(scrolling.active.viewportY).toBe(scrolling.active.baseY);
    expect(scrolling.active.baseY).toBeGreaterThan(0);
    expect(screen.queryByRole("button")).toBeNull();

    fireEvent.wheel(screen.getByRole("region", { name: "Transfer log" }));
    scrolling.scrollUp();
    expect(screen.getByRole("button", { name: "To the end" })).toBeInTheDocument();
    update(makeTransfer({ bytes_done: 3 * GIB }));
    expect(terminal().text).toContain("3 GiB of 4 GiB copied (75 %)");
    expect(scrolling.active.viewportY).toBe(0);

    act(() => screen.getByRole("button", { name: "1 new line" }).click());
    expect(scrolling.active.viewportY).toBe(scrolling.active.baseY);
    expect(screen.queryByRole("button")).toBeNull();
    update(makeTransfer({ bytes_done: 4 * GIB, state: "verified" }));
    expect(scrolling.active.viewportY).toBe(scrolling.active.baseY);
  });

  it("goes on following after a new window size moved the view, but not against the reader", async () => {
    const shown: { set?: (transfer: Transfer) => void } = {};
    renderWithProviders(<ChangingTransfer shown={shown} />);
    act(() => shown.set?.(makeTransfer({ bytes_done: 2 * GIB })));
    act(() => shown.set?.(makeTransfer({ bytes_done: 3 * GIB })));
    expect(scrolling.active.baseY).toBeGreaterThan(0);

    act(() => scrolling.resized());
    // xterm corrects its position after the event and lands above the end.
    scrolling.scrollUp();
    await waitFor(() => expect(scrolling.active.viewportY).toBe(scrolling.active.baseY));
    expect(screen.queryByRole("button")).toBeNull();

    // A reader who has scrolled up keeps the place through a new size.
    fireEvent.wheel(screen.getByRole("region", { name: "Transfer log" }));
    scrolling.scrollUp();
    expect(screen.getByRole("button", { name: "To the end" })).toBeInTheDocument();
    act(() => scrolling.resized());
    act(() => shown.set?.(makeTransfer({ bytes_done: 4 * GIB })));
    expect(screen.getByRole("button", { name: "1 new line" })).toBeInTheDocument();
    expect(scrolling.active.viewportY).toBe(0);
  });
});
