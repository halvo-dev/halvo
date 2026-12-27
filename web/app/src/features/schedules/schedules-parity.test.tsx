// TASK-0589: the delete-files task in the editor and in the run history, and
// export and import of a schedule as a file.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Schedule, ScheduleRun } from "@/features/schedules/schedule-model";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem, type RequestBody } from "@/mocks/http";
import { makeRun, makeSchedule, makeTask } from "@/mocks/schedule-db-fixtures";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/schedules`;
const READ = ["server.details.read", "server.schedules.read"];
const ALL = [
  ...READ,
  "server.schedules.create",
  "server.schedules.update",
  "server.schedules.delete",
  "server.power.restart",
  "server.console.command",
  "server.backups.create",
  "server.files.delete",
];
const player = makeUser({
  id: "usr_01jd0000000000000000000002",
  username: "player",
  root_admin: false,
});

type ImportBody = RequestBody<"/api/client/servers/{server_id}/schedules/import", "post">;

function serve({
  schedules = [],
  runs = [],
  permissions = ALL,
}: {
  schedules?: Schedule[];
  runs?: ScheduleRun[];
  permissions?: string[];
} = {}) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(
        makeServer({
          effective_permissions: permissions,
          ...(permissions === ALL ? {} : { access: "subuser" as const }),
        }),
      ),
    ),
    onGet("/api/client/servers/{server_id}/schedules", () => json({ data: schedules })),
    onGet("/api/client/servers/{server_id}/schedules/{schedule_id}/runs", () =>
      json({ data: runs }),
    ),
    onPost("/api/client/cron/preview", async ({ request }) => {
      const body = await request.json();
      if (body.timezone === "Mars/Base") {
        return problem("validation_failed", {
          errors: [{ pointer: "/timezone", code: "validation_failed" }],
        });
      }
      if (body.cron === "0 0 30 2 *") {
        return problem("cron_invalid", { errors: [{ pointer: "/cron", code: "cron_invalid" }] });
      }
      return json({ timezone: body.timezone ?? "UTC", next: ["2026-11-25T03:00:00Z"] });
    }),
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

const cleanup = makeTask({
  id: "tsk_01jd0000000000000000000009",
  sequence: 1,
  action: "delete_files",
  payload: { delete_files: ["logs/old.log", "cache/\u202egnp.exe"] },
});

// Task: TASK-0589 AC-01
describe("the delete-files task", () => {
  it("validates its paths before sending and sends them as a list", async () => {
    signIn();
    serve();
    const bodies: RequestBody<"/api/client/servers/{server_id}/schedules", "post">[] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/schedules", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeSchedule({ name: "Cleanup" }), 201);
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Create schedule" }));
    const dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(dialog).getByLabelText("Name")).toHaveFocus());
    await user.type(within(dialog).getByLabelText("Name"), "Cleanup");
    await user.click(within(dialog).getByRole("button", { name: "Add task" }));
    await user.selectOptions(within(dialog).getByLabelText("Action"), "Delete files");
    const paths = within(dialog).getByLabelText("Files and folders to delete");
    // It does not look as if every node could do it.
    expect(paths).toHaveAccessibleDescription(
      /This server's node must support it\. If it does not, the panel refuses/,
    );
    const save = within(dialog).getByRole("button", { name: "Create schedule" });

    await user.click(save);
    expect(paths).toHaveAccessibleDescription(/Enter at least one path/);
    expect(paths).toHaveFocus();
    expect(paths).toBeInvalid();

    fireEvent.change(paths, { target: { value: "logs/old.log\n../other-server" } });
    await user.click(save);
    expect(paths).toHaveAccessibleDescription(/Path 2: “\.”, “\.\.”/);
    expect(bodies).toHaveLength(0);

    fireEvent.change(paths, { target: { value: "logs/old.log\n\nworld_nether\n" } });
    await user.click(save);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.tasks).toEqual([
      {
        sequence: 1,
        action: "delete_files",
        payload: { delete_files: ["logs/old.log", "world_nether"] },
        offset_seconds: 0,
        continue_on_failure: false,
      },
    ]);
  });

  it("says that the node cannot do it when the panel refuses the action", async () => {
    signIn();
    serve({ schedules: [makeSchedule({ tasks: [cleanup] })] });
    const patches: RequestBody<
      "/api/client/servers/{server_id}/schedules/{schedule_id}",
      "patch"
    >[] = [];
    network.use(
      onPatch("/api/client/servers/{server_id}/schedules/{schedule_id}", async ({ request }) => {
        patches.push(await request.json());
        return problem("validation_failed", {
          errors: [{ pointer: "/tasks/0/action", code: "validation_failed" }],
        });
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(
      await screen.findByRole("button", { name: "More actions for Nightly restart" }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Save schedule" }));
    expect(
      await within(dialog).findByText(
        "This server's node cannot delete files for a schedule yet. Nothing was saved.",
      ),
    ).toBeInTheDocument();
    await waitFor(() => expect(within(dialog).getByLabelText("Action")).toHaveFocus());
    // The stored paths went back unchanged.
    expect(patches[0]?.tasks?.[0]?.payload).toEqual(cleanup.payload);
  });

  it("is not offered without the permission to delete files", async () => {
    signIn(player);
    serve({ permissions: [...READ, "server.schedules.create", "server.console.command"] });
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Create schedule" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Add task" }));
    expect(
      within(dialog).getByRole("option", { name: "Delete files (no permission)" }),
    ).toBeDisabled();
  });

  it("shows for each path what the run proves", async () => {
    signIn();
    const step = { sequence: 1, started_at: null, finished_at: null };
    serve({
      schedules: [makeSchedule({ tasks: [cleanup] })],
      runs: [
        makeRun({ id: "run_a", steps: [{ ...step, state: "succeeded", error_type: null }] }),
        makeRun({
          id: "run_b",
          state: "failed",
          steps: [{ ...step, state: "failed", error_type: "urn:halvo:problem:path_denied" }],
        }),
        makeRun({
          id: "run_c",
          state: "failed",
          steps: [
            { ...step, state: "failed", error_type: "urn:halvo:problem:feature_unavailable" },
          ],
        }),
        // Older than the last save: its paths are not known any more.
        makeRun({
          id: "run_d",
          scheduled_for: "2026-11-22T03:00:00Z",
          steps: [{ ...step, state: "succeeded", error_type: null }],
        }),
        // Started by hand: the page cannot tell which tasks it took.
        makeRun({
          id: "run_e",
          kind: "manual",
          scheduled_for: null,
          steps: [{ ...step, state: "succeeded", error_type: null }],
        }),
      ],
    });
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details of Nightly restart" }));
    const history = await screen.findByRole("list", { name: "Runs of Nightly restart" });
    const items = (run: string) =>
      [...history.querySelectorAll(`[data-run="${run}"] [data-path]`)].map((el) => el.textContent);
    // A bidi control in a path is shown, not obeyed.
    expect(items("run_a")).toEqual([
      "logs/old.logDeleted or no longer there",
      "cache/⟨U+202E⟩gnp.exeDeleted or no longer there",
    ]);
    expect(items("run_b")[0]).toBe("logs/old.logUnknown: it may still be there");
    expect(items("run_c")[0]).toBe("logs/old.logNot touched");
    expect(items("run_d")).toEqual([]);
    expect(items("run_e")).toEqual([]);
    expect(history.querySelector("[data-run=run_e] [data-step-state=succeeded]")).not.toBeNull();
  });
});

const DOCUMENT = {
  format: "halvo.schedule.v1",
  schedule: {
    name: "Nightly restart",
    cron: "0 4 * * *",
    timezone: "Europe/Berlin",
    active: true,
    only_when_online: false,
    tasks: [
      {
        sequence: 1,
        action: "command",
        payload: { command: "say <b>bye</b>" },
        offset_seconds: 0,
        continue_on_failure: false,
      },
    ],
  },
} as const;

function fileOf(value: unknown, name = "schedule.json") {
  const text = typeof value === "string" ? value : JSON.stringify(value);
  return new File([text], name, { type: "application/json" });
}

async function openImport() {
  const { user } = renderApp(PAGE);
  await user.click(await screen.findByRole("button", { name: "Import" }));
  const dialog = await screen.findByRole("dialog", { name: "Import a schedule" });
  const input = within(dialog).getByLabelText("Schedule file");
  await waitFor(() => expect(input).toHaveFocus());
  return {
    user,
    dialog,
    input,
    submit: within(dialog).getByRole("button", { name: "Import schedule" }),
  };
}

function countImports(
  answer: () => Response | Promise<Response> = () => json(makeSchedule(), 201),
) {
  const bodies: ImportBody[] = [];
  network.use(
    onPost("/api/client/servers/{server_id}/schedules/import", async ({ request }) => {
      bodies.push(await request.json());
      return (await answer()) as never;
    }),
  );
  return bodies;
}

// Task: TASK-0589 AC-02
describe("importing a schedule", () => {
  it("shows a preview and saves only after the confirmation", async () => {
    signIn();
    serve();
    const bodies = countImports();
    const { user, dialog, input, submit } = await openImport();
    // Without a file nothing is sent either.
    await user.click(submit);
    expect(input).toHaveAccessibleDescription(/Choose an exported schedule/);

    await user.upload(input, fileOf(DOCUMENT));
    const preview = await within(dialog).findByRole("region", { name: "Preview" });
    expect(preview).toHaveTextContent("Nightly restart");
    expect(preview).toHaveTextContent("Yes, it runs on its own as soon as it is saved");
    // T-B07: the command stays text.
    expect(preview).toHaveTextContent("say <b>bye</b>");
    expect(preview.querySelector("b")).toBeNull();
    await waitFor(() => expect(preview.querySelectorAll("time")).toHaveLength(1));
    expect(within(dialog).getByRole("status")).toHaveTextContent("No problems found");
    expect(bodies).toHaveLength(0);

    await user.click(submit);
    await waitFor(() => expect(bodies).toEqual([DOCUMENT]));
    expect(
      await screen.findByText("The schedule “Nightly restart” was imported."),
    ).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "Import" })).toHaveFocus());
  });

  it("shows every value that would be saved, also what is easy to overlook", async () => {
    signIn();
    serve();
    const { user, dialog, input } = await openImport();
    const ignored = ["*", "cache/\u202egnp.exe", "a\nb", "", " x", "a\u00a0b", "*"];
    await user.upload(
      input,
      fileOf({
        ...DOCUMENT,
        schedule: {
          ...DOCUMENT.schedule,
          name: "Nightly\u00ad ",
          tasks: [
            { sequence: 3, action: "backup", payload: { backup: { ignored } } },
            { sequence: 5, action: "command", payload: { command: "say\u3164 hi " } },
            { sequence: 7, action: "delete_files", payload: { delete_files: ["a, b", "a"] } },
          ],
        },
      }),
    );
    const preview = await within(dialog).findByRole("region", { name: "Preview" });
    expect(preview).toHaveTextContent("Nightly⟨U+00AD⟩⟨U+0020⟩");
    const entries = (name: string) =>
      within(within(preview).getByRole("list", { name }))
        .getAllByRole("listitem")
        .map((item) => item.textContent);
    expect(entries("Ignore list of this task")).toEqual([
      "*",
      "cache/⟨U+202E⟩gnp.exe",
      "a⟨U+000A⟩b",
      "(empty line)",
      "⟨U+0020⟩x",
      "a⟨U+00A0⟩b",
      "*",
    ]);
    // One path with a comma is not two paths.
    expect(entries("Paths of this task")).toEqual(["a, b", "a"]);
    const tasks = [...preview.querySelectorAll("[data-import-task]")];
    expect(tasks[0]).toHaveTextContent("Task 3 Backup: with an ignore list (7)");
    expect(tasks[1]).toHaveTextContent("Task 5 Console command: say⟨U+3164⟩ hi⟨U+0020⟩");
  });

  it("marks every problem of the file and does not send it", async () => {
    signIn();
    serve();
    const bodies = countImports();
    const { user, dialog, input, submit } = await openImport();
    await user.upload(
      input,
      fileOf({
        ...DOCUMENT,
        owner: "usr_1",
        schedule: {
          ...DOCUMENT.schedule,
          name: "",
          cron: "0 0 30 2 *",
          tasks: [
            { sequence: 1, action: "delete_files", payload: { delete_files: ["../x"] } },
            { sequence: 2, action: "launch", payload: {} },
          ],
        },
      }),
    );
    const preview = await within(dialog).findByRole("region", { name: "Preview" });
    expect(preview).toHaveTextContent("The file cannot be imported like this");
    expect(preview).toHaveTextContent("“owner” is not a setting of a schedule.");
    expect(preview).toHaveTextContent("Enter a name with 1 to 191 characters.");
    const tasks = [...preview.querySelectorAll<HTMLElement>("[data-import-task]")];
    expect(tasks[0]).toHaveTextContent("Path 1: “.”, “..”");
    expect(tasks[1]).toHaveTextContent("“action” has a value that is not allowed.");
    // The panel's verdict on the expression counts before saving as well.
    await waitFor(() =>
      expect(within(dialog).getByRole("status")).toHaveTextContent("Problems found: 5"),
    );
    // Once, at its field, and not again where the next runs would be.
    expect(within(dialog).getAllByText(/This expression is not valid/)).toHaveLength(1);
    expect(submit).toHaveAttribute("aria-disabled", "true");
    await user.click(submit);
    const refusal = await within(dialog).findByText("The file has problems. Nothing was saved.");
    await waitFor(() => expect(refusal.closest("[role=alert]")).toHaveFocus());
    expect(bodies).toHaveLength(0);
  });

  it("names what is wrong with the tasks, the cron expression and the time zone", async () => {
    signIn();
    serve();
    const { user, dialog, input } = await openImport();
    const read = async (schedule: Record<string, unknown>) => {
      await user.upload(input, fileOf({ ...DOCUMENT, schedule }));
      return within(dialog).findByRole("region", { name: "Preview" });
    };
    let preview = await read({ ...DOCUMENT.schedule, cron: "  ", timezone: "", tasks: {} });
    expect(preview).toHaveTextContent("“tasks” has the wrong type.");
    expect(preview).not.toHaveTextContent("at most 10 tasks");
    expect(preview).toHaveTextContent("Enter a cron expression.");
    expect(preview).toHaveTextContent("Choose a time zone the panel knows.");
    expect(within(dialog).getByRole("status")).toHaveTextContent("Problems found: 3");

    const tasks = Array.from({ length: 11 }, () => DOCUMENT.schedule.tasks[0]);
    preview = await read({ ...DOCUMENT.schedule, tasks });
    expect(preview).toHaveTextContent("A schedule can have at most 10 tasks.");
  });

  it("does not claim a failure when no answer came, and reads the list again", async () => {
    signIn();
    const schedules: Schedule[] = [];
    serve({ schedules });
    const bodies = countImports(() => {
      schedules.push(makeSchedule());
      return HttpResponse.error();
    });
    const { user, dialog, input, submit } = await openImport();
    await user.upload(input, fileOf(DOCUMENT));
    await within(dialog).findByRole("region", { name: "Preview" });
    await user.click(submit);
    const alert = await within(dialog).findByText(
      /it is unknown whether the schedule was saved\. Close this and look for “Nightly restart”/,
    );
    await waitFor(() => expect(alert.closest("[role=alert]")).toHaveFocus());
    expect(bodies).toHaveLength(1);
    // The schedule that was saved after all is in the list behind the sheet.
    expect(
      await screen.findByRole("button", { name: "Details of Nightly restart", hidden: true }),
    ).toBeInTheDocument();
  });

  it("keeps its file and stays open while the import runs", async () => {
    signIn();
    serve();
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(true);
    let answer: (response: Response) => void = () => {};
    const bodies = countImports(
      () =>
        new Promise<Response>((resolve) => {
          answer = resolve;
        }),
    );
    const { user, dialog, input, submit } = await openImport();
    await user.upload(input, fileOf(DOCUMENT));
    await within(dialog).findByRole("region", { name: "Preview" });
    await user.click(submit);
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(input).toBeDisabled();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await user.keyboard("{Escape}");
    expect(screen.getByRole("dialog", { name: "Import a schedule" })).toBe(dialog);
    expect(confirm).not.toHaveBeenCalled();

    answer(json(makeSchedule(), 201));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // The next import starts fresh.
    await user.click(screen.getByRole("button", { name: "Import" }));
    const next = await screen.findByRole("dialog", { name: "Import a schedule" });
    expect(within(next).getByLabelText("Schedule file")).toBeEnabled();
  });

  it("moves the focus to the heading when the list is full afterwards", async () => {
    signIn();
    const schedules = Array.from({ length: 19 }, (_, index) =>
      makeSchedule({ id: `sch_${index}`, name: `Schedule ${index}` }),
    );
    serve({ schedules });
    countImports(() => {
      schedules.push(makeSchedule());
      return json(makeSchedule(), 201);
    });
    const { user, dialog, input, submit } = await openImport();
    await user.upload(input, fileOf(DOCUMENT));
    await within(dialog).findByRole("region", { name: "Preview" });
    await user.click(submit);
    await waitFor(() => expect(screen.getByRole("button", { name: "Import" })).toBeDisabled());
    await waitFor(() => expect(screen.getByRole("heading", { name: "Schedules" })).toHaveFocus());
  });

  it("refuses a large file without reading it", async () => {
    signIn();
    serve();
    const { user, dialog, input } = await openImport();
    const huge = fileOf("{}");
    Object.defineProperty(huge, "size", { value: 256 * 1024 + 1 });
    const read = vi.spyOn(huge, "text");
    await user.upload(input, huge);
    expect(await within(dialog).findByText(/The file is larger than 256 KiB/)).toBeInTheDocument();
    expect(read).not.toHaveBeenCalled();
    expect(within(dialog).queryByRole("region", { name: "Preview" })).toBeNull();

    await user.upload(input, fileOf("not json"));
    expect(await within(dialog).findByText("The file is not valid JSON.")).toBeInTheDocument();
  });

  it("shows the panel's field errors in the preview", async () => {
    signIn();
    serve();
    const bodies = countImports(() =>
      problem("validation_failed", {
        errors: [
          { pointer: "/schedule/tasks/0/action", code: "validation_failed" },
          { pointer: "/schedule/name", code: "validation_failed" },
        ],
      }),
    );
    const { user, dialog, input, submit } = await openImport();
    await user.upload(
      input,
      fileOf({
        ...DOCUMENT,
        schedule: {
          ...DOCUMENT.schedule,
          tasks: [{ sequence: 1, action: "delete_files", payload: { delete_files: ["logs/a"] } }],
        },
      }),
    );
    await within(dialog).findByRole("region", { name: "Preview" });
    await user.click(submit);
    await waitFor(() => expect(bodies).toHaveLength(1));
    const alert = await within(dialog).findByText(
      "The panel did not accept the file. Nothing was saved.",
    );
    await waitFor(() => expect(alert.closest("[role=alert]")).toHaveFocus());
    expect(dialog.querySelector("[data-import-task]")).toHaveTextContent(
      "This server's node cannot delete files for a schedule yet. Nothing was saved.",
    );
    expect(dialog).toHaveTextContent("“name” has a value that is not allowed.");
  });

  it("does not offer to save tasks the caller may not run", async () => {
    signIn(player);
    serve({ permissions: [...READ, "server.schedules.create"] });
    const bodies = countImports();
    const { user, dialog, input, submit } = await openImport();
    await user.upload(input, fileOf(DOCUMENT));
    expect(await within(dialog).findByText("You cannot save this schedule")).toBeInTheDocument();
    await user.click(submit);
    expect(submit).toHaveAttribute("aria-disabled", "true");
    expect(bodies).toHaveLength(0);
  });
});

// Task: TASK-0589 AC-02
describe("exporting a schedule", () => {
  it("saves a file that the import reads again, for a reader as well", async () => {
    signIn(player);
    serve({ schedules: [makeSchedule()], permissions: READ });
    network.use(
      onGet("/api/client/servers/{server_id}/schedules/{schedule_id}/export", () =>
        json(DOCUMENT as unknown as ImportBody),
      ),
    );
    const blobs: Blob[] = [];
    vi.spyOn(URL, "createObjectURL").mockImplementation((blob) => {
      blobs.push(blob as Blob);
      return "blob:x";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    let name = "";
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      name = this.download;
    });
    const { user, unmount } = renderApp(PAGE);
    await user.click(
      await screen.findByRole("button", { name: "More actions for Nightly restart" }),
    );
    expect(screen.queryByRole("menuitem", { name: "Edit" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Import" })).toBeNull();
    await user.click(await screen.findByRole("menuitem", { name: "Export" }));
    expect(await screen.findByText("“Nightly restart” was exported.")).toBeInTheDocument();
    expect(name).toBe("schedule-nightly-restart.json");
    unmount();

    // The very same bytes go back in.
    signIn();
    serve();
    const bodies = countImports();
    const second = await openImport();
    await second.user.upload(second.input, fileOf(await (blobs[0] as Blob).text()));
    await within(second.dialog).findByRole("region", { name: "Preview" });
    await second.user.click(second.submit);
    await waitFor(() => expect(bodies).toEqual([DOCUMENT]));
  });
});
