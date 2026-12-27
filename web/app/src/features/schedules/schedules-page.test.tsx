// SPEC-0007 AC-15 and AC-26 (W part), TASK-0065 AC-1 to AC-3, T-B07: the
// schedules page, the cron editor with the API preview, task permission
// gating (D5, D60, D63), the run history and the paused-by-authority state.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  SCHEDULE_IDLE_POLL_MS,
  SCHEDULE_POLL_MS,
  type Schedule,
  scheduleListInterval,
} from "@/features/schedules/schedule-model";
import type { Server } from "@/lib/api";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem, type RequestBody } from "@/mocks/http";
import {
  makeRun,
  makeSchedule,
  makeTask,
  runStates,
  scheduleStates,
} from "@/mocks/schedule-db-fixtures";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/schedules`;
const ALL = [
  "server.details.read",
  "server.schedules.read",
  "server.schedules.create",
  "server.schedules.update",
  "server.schedules.delete",
  "server.power.start",
  "server.power.stop",
  "server.power.restart",
  "server.console.command",
  "server.backups.create",
];
const NEXT = [
  "2026-11-25T03:00:00Z",
  "2026-11-26T03:00:00Z",
  "2026-11-27T03:00:00Z",
  "2026-11-28T03:00:00Z",
  "2026-11-29T03:00:00Z",
];

const player = makeUser({
  id: "usr_01jd0000000000000000000002",
  username: "player",
  root_admin: false,
});

type PreviewBody = RequestBody<"/api/client/cron/preview", "post">;

/** The schedule rows of the table (TASK-0311), without the head and the hidden expansions. */
async function scheduleRows(name = "Schedules of Lobby"): Promise<HTMLElement[]> {
  const table = await screen.findByRole("table", { name });
  return [...table.querySelectorAll<HTMLElement>("tr[data-schedule]")];
}

/** Opens a row's expansion and returns it. */
async function expandRow(
  user: { click: (element: Element) => Promise<void> },
  name: string,
): Promise<HTMLElement> {
  const toggle = await screen.findByRole("button", { name: `Details of ${name}` });
  await user.click(toggle);
  const id = toggle.getAttribute("aria-controls") ?? "";
  const details = document.getElementById(id);
  if (details === null) throw new Error(`no expansion for ${name}`);
  return details;
}

function serve({
  schedules = scheduleStates(),
  server = {},
  previews,
}: {
  schedules?: Schedule[];
  server?: Partial<Server>;
  previews?: PreviewBody[];
} = {}) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ effective_permissions: ALL, ...server })),
    ),
    onGet("/api/client/servers/{server_id}/schedules", () => json({ data: schedules })),
    onGet("/api/client/servers/{server_id}/schedules/{schedule_id}/runs", () =>
      json({ data: runStates() }),
    ),
    onPost("/api/client/cron/preview", async ({ request }) => {
      const body = await request.json();
      previews?.push(body);
      if (body.cron === "0 0 30 2 *") {
        return problem("cron_invalid", { errors: [{ pointer: "/cron", code: "cron_invalid" }] });
      }
      return json({ timezone: body.timezone ?? "UTC", next: NEXT });
    }),
  );
}

describe("/servers/$serverId/schedules (AC-15)", () => {
  // AC: SPEC-0007 AC-15
  it("lists every state with cron, zone, runs and tasks; names and commands as text", async () => {
    signIn();
    serve();
    const { user } = renderApp(PAGE);
    const rows = await scheduleRows();
    expect(rows).toHaveLength(4);
    const nightly = rows[0] as HTMLElement;
    expect(within(nightly).getByText("Active")).toBeInTheDocument();
    expect(within(nightly).getByText("Only when online")).toBeInTheDocument();
    expect(within(nightly).getByText("0 4 * * *")).toBeInTheDocument();
    // next_run_at 03:00 UTC is 04:00 in Berlin; the zone is named.
    expect(nightly.querySelector("time[datetime='2026-11-25T03:00:00Z']")).toHaveTextContent(
      /04:00/,
    );
    // Task: TASK-0311 AC-01
    // One line per schedule; the tasks sit in the row's expansion.
    expect(nightly).not.toHaveTextContent("Restart");
    const nightlyDetails = await expandRow(user, "Nightly restart");
    expect(nightlyDetails).toBeVisible();
    // The zone the cron runs in and the full times are in the expansion.
    expect(nightlyDetails).toHaveTextContent("Time zoneEurope/Berlin");
    expect(nightlyDetails).toHaveTextContent("Restart");
    expect(nightlyDetails).toHaveTextContent("(after 300 seconds)");
    expect(nightlyDetails).toHaveTextContent(", continues on failure");
    expect(screen.getByRole("button", { name: "Details of Nightly restart" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    const lost = rows[1] as HTMLElement;
    expect(within(lost).getByText("Paused: permission lost")).toBeInTheDocument();
    expect(lost).toHaveTextContent("None while paused");
    expect(lost.querySelector("[data-row-flag]")).toHaveTextContent("The details hold a notice.");
    const lostDetails = await expandRow(
      user,
      rows[1]?.querySelector("[data-schedule-name]")?.textContent ?? "",
    );
    expect(
      within(lostDetails).getByText("Paused because a permission was lost"),
    ).toBeInTheDocument();
    // T-B07: names and commands are text, never markup.
    const markup = rows[2] as HTMLElement;
    expect(within(markup).getByText("<b>Weekly</b> broadcast")).toBeInTheDocument();
    expect(markup.querySelector("b, script")).toBeNull();
    const markupDetails = await expandRow(user, "<b>Weekly</b> broadcast");
    expect(markupDetails.querySelector("b, script")).toBeNull();
    expect(markupDetails).toHaveTextContent("say <script>alert(1)</script> Wochenende!");
    expect(
      within(rows[3] as HTMLElement).getByRole("button", { name: "Running…: Every 5 minutes" }),
    ).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("4 of 20 schedules")).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("shows the empty, error and no-permission states", async () => {
    signIn();
    serve({ schedules: [] });
    const first = renderApp(PAGE);
    expect(await screen.findByText("No schedules yet")).toBeInTheDocument();
    first.unmount();

    serve();
    network.use(onGet("/api/client/servers/{server_id}/schedules", () => problem("internal")));
    const second = renderApp(PAGE);
    expect(await screen.findByText("The schedules could not be loaded")).toBeInTheDocument();
    expect(screen.getByText("An unexpected error occurred on the panel.")).toBeInTheDocument();
    second.unmount();

    signIn(player);
    serve({ server: { access: "subuser", effective_permissions: ["server.details.read"] } });
    renderApp(PAGE);
    expect(
      await screen.findByText("You do not have permission to see the schedules of this server."),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("previews unsaved expressions through the API and shows the five runs (AC-26)", async () => {
    signIn();
    const previews: PreviewBody[] = [];
    serve({ schedules: [], previews });
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Create schedule" }));
    const dialog = await screen.findByRole("dialog", { name: "Create a schedule" });
    await user.selectOptions(within(dialog).getByLabelText("Time zone"), "Europe/Berlin");
    await user.selectOptions(within(dialog).getByLabelText("Preset"), "Every Monday at 04:00");
    expect(within(dialog).getByLabelText("Cron expression")).toHaveValue("0 4 * * 1");
    await waitFor(() =>
      expect(previews).toContainEqual({ cron: "0 4 * * 1", timezone: "Europe/Berlin" }),
    );
    const section = within(dialog).getByRole("region", { name: "Next 5 runs" });
    await waitFor(() => expect(section.querySelectorAll("time")).toHaveLength(5));
    // An expression that never matches gets its own message.
    const cron = within(dialog).getByLabelText("Cron expression");
    await user.clear(cron);
    await user.type(cron, "0 0 30 2 *");
    expect(
      await within(dialog).findByText(
        "This expression is not valid or never matches. Check the five fields.",
      ),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Preset")).toHaveValue("custom");
  });

  // AC: SPEC-0007 AC-15
  it("creates a schedule with ordered tasks and maps a 422 pointer to its task", async () => {
    signIn();
    serve({ schedules: [] });
    const bodies: RequestBody<"/api/client/servers/{server_id}/schedules", "post">[] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/schedules", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        if (bodies.length === 1) {
          return problem("validation_failed", {
            errors: [{ pointer: "/tasks/1/payload/command", code: "validation_failed" }],
          });
        }
        return json(makeSchedule({ name: body.name }), 201);
      }),
    );
    const { user } = renderApp(PAGE);
    const trigger = await screen.findByRole("button", { name: "Create schedule" });
    await user.click(trigger);
    const dialog = await screen.findByRole("dialog", { name: "Create a schedule" });
    await user.type(within(dialog).getByLabelText("Name"), "Neustart");
    await user.click(within(dialog).getByRole("button", { name: "Add task" }));
    await user.type(within(dialog).getByLabelText("Console command"), "say bye");
    await user.click(within(dialog).getByRole("button", { name: "Add task" }));
    const second = within(dialog).getByRole("group", { name: "Task 2" });
    await user.selectOptions(within(second).getByLabelText("Action"), "power");
    await user.selectOptions(within(second).getByLabelText("Power action"), "restart");
    await user.clear(within(second).getByLabelText("Wait before this task (seconds)"));
    await user.type(within(second).getByLabelText("Wait before this task (seconds)"), "30");
    // Move the power task up: the order is the sequence.
    await user.click(within(second).getByRole("button", { name: "Move task 2 up" }));
    await waitFor(() =>
      expect(within(dialog).getByRole("button", { name: "Move task 1 down" })).toHaveFocus(),
    );
    await user.click(within(dialog).getByRole("button", { name: "Create schedule" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.tasks).toEqual([
      {
        sequence: 1,
        action: "power",
        payload: { power: "restart" },
        offset_seconds: 30,
        continue_on_failure: false,
      },
      {
        sequence: 2,
        action: "command",
        payload: { command: "say bye" },
        offset_seconds: 0,
        continue_on_failure: false,
      },
    ]);
    // /tasks/1 is the command task (index 1 after the move).
    const commandError = await within(dialog).findByText("The panel did not accept this command.");
    expect(within(dialog).getByLabelText("Console command")).toHaveAccessibleDescription(
      expect.stringContaining(commandError.textContent ?? ""),
    );
    await user.click(within(dialog).getByRole("button", { name: "Create schedule" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await screen.findByText("The schedule “Neustart” was created.")).toBeInTheDocument();
    expect(trigger).toHaveFocus();
  });

  // AC: SPEC-0007 AC-15
  it("validates commands, offsets and the name before sending", async () => {
    signIn();
    serve({ schedules: [] });
    let posted = false;
    network.use(
      onPost("/api/client/servers/{server_id}/schedules", () => {
        posted = true;
        return json(makeSchedule(), 201);
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Create schedule" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Add task" }));
    // Pasted, not typed: 1,025 single keystrokes ran into the timeout under a full parallel run.
    await user.click(within(dialog).getByLabelText("Console command"));
    await user.paste("x".repeat(1025));
    await user.clear(within(dialog).getByLabelText("Wait before this task (seconds)"));
    await user.type(within(dialog).getByLabelText("Wait before this task (seconds)"), "901");
    await user.click(within(dialog).getByRole("button", { name: "Create schedule" }));
    expect(within(dialog).getByText("Enter a name with 1 to 191 characters.")).toBeInTheDocument();
    expect(
      within(dialog).getByText("The command may be at most 1,024 bytes long."),
    ).toBeInTheDocument();
    expect(
      within(dialog).getByText("Enter a whole number of seconds from 0 to 900."),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Name")).toHaveFocus();
    expect(posted).toBe(false);
  });

  // AC: SPEC-0007 AC-15
  it("gates task actions and whole schedules by the action permissions (D5, D60, D63)", async () => {
    signIn(player);
    serve({
      server: {
        access: "subuser",
        effective_permissions: [
          "server.details.read",
          "server.schedules.read",
          "server.schedules.create",
          "server.schedules.update",
          "server.console.command",
        ],
      },
    });
    const { user } = renderApp(PAGE);
    const nightly = (await scheduleRows())[0] as HTMLElement;
    // The nightly schedule restarts and backs up: the subuser may not run, pause or save it.
    const run = within(nightly).getByRole("button", { name: "Run now: Nightly restart" });
    // Its name comes from the label alone: a native title would show a second one.
    expect(run).not.toHaveAttribute("title");
    expect(run).toBeDisabled();
    expect(run).toHaveAccessibleDescription(/You lack the permission of at least one task/);
    expect(await expandRow(user, "Nightly restart")).toHaveTextContent(
      "You lack the permission of at least one task",
    );
    // TASK-0303: pause, edit and delete sit in the row menu.
    const more = within(nightly).getByRole("button", { name: "More actions for Nightly restart" });
    await user.click(more);
    expect(await screen.findByRole("menuitem", { name: "Pause" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(screen.queryByRole("menuitem", { name: "Delete" })).toBeNull();
    await user.click(screen.getByRole("menuitem", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit Nightly restart" });
    expect(within(dialog).getByText("You cannot save this schedule")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Save schedule" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    const power = within(dialog).getByRole("group", { name: "Task 2" });
    expect(power).toHaveTextContent("You do not have the permission for this task.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(more).toHaveFocus();

    // A new task can only get an action the subuser holds.
    await user.click(screen.getByRole("button", { name: "Create schedule" }));
    const create = await screen.findByRole("dialog", { name: "Create a schedule" });
    await user.click(within(create).getByRole("button", { name: "Add task" }));
    const action = within(create).getByLabelText("Action");
    expect(action).toHaveValue("command");
    expect(
      within(action).getByRole("option", { name: "Power action (no permission)" }),
    ).toBeDisabled();
    expect(within(action).getByRole("option", { name: "Backup (no permission)" })).toBeDisabled();
  });

  // AC: SPEC-0007 AC-15
  it("runs a schedule now, shows schedule_running and opens the history", async () => {
    signIn();
    serve({ schedules: [makeSchedule()] });
    let calls = 0;
    network.use(
      onPost("/api/client/servers/{server_id}/schedules/{schedule_id}/execute", () => {
        calls += 1;
        return calls === 1
          ? json(makeRun({ kind: "manual", state: "running" }), 202)
          : problem("schedule_running");
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Run now: Nightly restart" }));
    expect(await screen.findByText("A run of “Nightly restart” was started.")).toBeInTheDocument();
    const history = await screen.findByRole("list", { name: "Runs of Nightly restart" });
    const runs = [...history.children] as HTMLElement[];
    expect(runs).toHaveLength(6);
    const manual = runs[0] as HTMLElement;
    expect(manual).toHaveTextContent("Manual run");
    expect(manual).toHaveTextContent("Outcome unknown (not repeated)");
    expect(manual).toHaveTextContent(
      "The node could not confirm that the console command was written. It is not sent again.",
    );
    expect(runs[1]).toHaveTextContent("Skipped: the server was not running");
    expect(runs[2]).toHaveTextContent("The user the schedule runs as lost a permission it needs");
    expect(runs[3]).toHaveTextContent("Skipped: missed while the panel was offline");
    // D66: the run-level label covers a deleted schedule as well as a deleted server.
    expect(runs[4]).toHaveTextContent("Ended: the schedule or its server was deleted");
    expect(runs[4]).not.toHaveTextContent("Skipped: the server was deleted");
    await user.click(screen.getByRole("button", { name: "Run now: Nightly restart" }));
    expect(
      await screen.findByText("The schedule is already running. Wait until the run has finished."),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("pauses, resumes and deletes with confirmation", async () => {
    signIn();
    serve({
      schedules: [
        makeSchedule(),
        makeSchedule({
          id: "sch_01jd0000000000000000000009",
          name: "Paused one",
          active: false,
          next_run_at: null,
        }),
      ],
    });
    const patches: unknown[] = [];
    let deleted = "";
    network.use(
      onPatch("/api/client/servers/{server_id}/schedules/{schedule_id}", async ({ request }) => {
        patches.push(await request.json());
        return json(makeSchedule());
      }),
      onDelete("/api/client/servers/{server_id}/schedules/{schedule_id}", ({ params }) => {
        deleted = params.schedule_id;
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(PAGE);
    const menuItem = async (schedule: string, item: string) => {
      await user.click(await screen.findByRole("button", { name: `More actions for ${schedule}` }));
      await user.click(await screen.findByRole("menuitem", { name: item }));
    };
    await menuItem("Nightly restart", "Pause");
    await menuItem("Paused one", "Resume");
    await waitFor(() => expect(patches).toEqual([{ active: false }, { active: true }]));
    await menuItem("Nightly restart", "Delete");
    const confirm = await screen.findByRole("alertdialog", { name: "Delete Nightly restart?" });
    await user.click(within(confirm).getByRole("button", { name: "Delete schedule" }));
    await waitFor(() => expect(deleted).toBe("sch_01jd0000000000000000000001"));
  });

  // AC: SPEC-0007 AC-15
  it("shows the authority text for the caller's own lost schedule", async () => {
    signIn();
    serve({
      schedules: [
        makeSchedule({
          active: false,
          paused_reason: "schedule_authority_lost",
          tasks: [makeTask()],
        }),
      ],
    });
    const { user } = renderApp(PAGE);
    await expandRow(user, "Nightly restart");
    expect(
      await screen.findByText(/You no longer hold a permission one of its tasks needs/),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0007 AC-15
  it("renders German long texts", async () => {
    signIn();
    serve();
    const { user } = renderApp(PAGE, { locale: "de" });
    expect(await scheduleRows("Zeitpläne von Lobby")).toHaveLength(4);
    const lostName =
      "Stündliche Sicherung der Hauptwelt mit sehr langem Namen für die Netzwerk-Community";
    await user.click(screen.getByRole("button", { name: `Details zu ${lostName}` }));
    expect(screen.getByText("Pausiert, weil eine Berechtigung verloren ging")).toBeInTheDocument();
    expect(
      screen.getByText(
        "Stündliche Sicherung der Hauptwelt mit sehr langem Namen für die Netzwerk-Community",
      ),
    ).toBeInTheDocument();
  });
});

describe("refresh without user interaction (review F1)", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  // AC: SPEC-0007 AC-15
  it("polls fast only while a run is active or due, else at the bounded idle interval", () => {
    const now = Date.parse("2026-11-24T10:00:00Z");
    const idle = makeSchedule({ last_run_state: "succeeded", next_run_at: "2026-11-25T03:00:00Z" });
    expect(scheduleListInterval([idle], now)).toBe(SCHEDULE_IDLE_POLL_MS);
    expect(scheduleListInterval([], now)).toBe(SCHEDULE_IDLE_POLL_MS);
    const due = makeSchedule({ next_run_at: "2026-11-24T10:00:20Z" });
    expect(scheduleListInterval([idle, due], now)).toBe(SCHEDULE_POLL_MS);
    const overdue = makeSchedule({ next_run_at: "2026-11-24T09:59:00Z" });
    expect(scheduleListInterval([overdue], now)).toBe(SCHEDULE_POLL_MS);
    const paused = makeSchedule({ active: false, next_run_at: "2026-11-24T10:00:20Z" });
    expect(scheduleListInterval([paused], now)).toBe(SCHEDULE_IDLE_POLL_MS);
    expect(scheduleListInterval([makeSchedule({ last_run_state: "running" })], now)).toBe(
      SCHEDULE_POLL_MS,
    );
  });

  // AC: SPEC-0007 AC-15
  it("an idle page picks up a due run and then the authority-loss pause on its own", async () => {
    vi.useFakeTimers({
      shouldAdvanceTime: true,
      toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"],
    });
    vi.setSystemTime(new Date("2026-11-24T10:00:00Z"));
    signIn();
    // Idle: active, the next run is in two minutes (beyond one idle interval).
    let current: Schedule = makeSchedule({
      last_run_state: "succeeded",
      next_run_at: "2026-11-24T10:02:00Z",
    });
    let reads = 0;
    serve({ schedules: [] });
    network.use(
      onGet("/api/client/servers/{server_id}/schedules", () => {
        reads += 1;
        return json({ data: [current] });
      }),
    );
    renderApp(PAGE);
    const run = await screen.findByRole("button", { name: "Run now: Nightly restart" });
    expect(run).toBeEnabled();
    const first = reads;

    // The slot passes: the panel starts a due run.
    current = makeSchedule({
      last_run_state: "running",
      last_run_at: "2026-11-24T10:02:00Z",
      next_run_at: "2026-11-25T03:00:00Z",
    });
    await vi.advanceTimersByTimeAsync(SCHEDULE_IDLE_POLL_MS + 1_000);
    expect(reads).toBeGreaterThan(first);
    expect(
      await screen.findByRole("button", { name: "Running…: Nightly restart" }),
    ).toHaveAttribute("aria-disabled", "true");

    // The authority lost a permission: the step failed and the schedule was paused.
    current = makeSchedule({
      active: false,
      next_run_at: null,
      last_run_state: "failed",
      paused_reason: "schedule_authority_lost",
      authority_user_id: "usr_01jd0000000000000000000005",
    });
    await vi.advanceTimersByTimeAsync(SCHEDULE_POLL_MS + 500);
    expect(await screen.findByText("Paused: permission lost")).toBeInTheDocument();
    // The details explain the pause.
    screen.getByRole("button", { name: "Details of Nightly restart" }).click();
    expect(await screen.findByText("Paused because a permission was lost")).toBeInTheDocument();
  });
});
