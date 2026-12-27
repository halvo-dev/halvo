// TASK-0443: the Wegweiser palette in the real shell (route tree, MSW).
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { dropStart, peekStart } from "@/features/console/power-intent";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const lobby = makeServer({ id: "srv_lobby", name: "Lobby", runtime_state: "running" });
const survival = makeServer({ id: "srv_survival", name: "Survival", runtime_state: "offline" });

function serve() {
  const calls = { list: 0, power: [] as { id: string; action: string }[] };
  server.use(
    onGet("/api/client/servers", () => {
      calls.list += 1;
      return json({ data: [lobby, survival], next_cursor: null });
    }),
    onGet("/api/client/servers/{server_id}", ({ params }) =>
      json(params.server_id === lobby.id ? lobby : survival),
    ),
    onPost("/api/client/servers/{server_id}/power", async ({ request, params }) => {
      const body = await request.json();
      calls.power.push({ id: String(params.server_id), action: body.action });
      return json({ command_id: "cmd_1" }, 202);
    }),
  );
  return calls;
}

afterEach(() => window.localStorage.clear());

/**
 * An option's name, compared without whitespace: jsdom's name computation
 * drops the spaces of " › " and ", " that Chromium keeps (the mock e2e checks
 * the real names, TASK-0443-wegweiser-palette.mock.spec.ts).
 */
function named(expected: string) {
  const squeeze = (text: string) => text.replace(/\s+/g, "");
  return (name: string) => squeeze(name) === squeeze(expected);
}

describe("Wegweiser palette", () => {
  // Task: TASK-0443 AC-01
  // Task: TASK-0443 AC-02
  // Task: TASK-0443 AC-03
  it("opens on Ctrl+K, finds Lobby › Console by word prefixes and opens it with Enter", async () => {
    signIn(makeUser({ root_admin: false }));
    const calls = serve();
    const { user, router } = renderApp("/servers");
    await screen.findByRole("button", { name: "Jump to …" });
    await user.keyboard("{Control>}k{/Control}");
    const dialog = await screen.findByRole("dialog", { name: "Jump to" });
    const input = within(dialog).getByRole("combobox", { name: "Server, page or action" });
    await waitFor(() => expect(input).toHaveFocus());
    await waitFor(() => expect(calls.list).toBeGreaterThan(0));
    const before = calls.list;

    await user.type(input, "Lobby con");
    const listbox = within(dialog).getByRole("listbox", { name: "Results" });
    const first = await within(listbox).findByRole("option", {
      name: named("Lobby › Console, Running"),
    });
    // The highlighted option is the active descendant (one accent row).
    await waitFor(() => expect(input).toHaveAttribute("aria-activedescendant", first.id));
    expect(first).toHaveAttribute("data-highlighted");
    expect(
      within(listbox).getByRole("option", { name: named("Restart Lobby") }),
    ).toBeInTheDocument();
    expect(
      within(dialog)
        .getAllByRole("status")
        .some((status) => /^\d+ results$/.test(status.textContent ?? "")),
    ).toBe(true);
    // No request per keystroke (AC-03).
    expect(calls.list).toBe(before);

    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(input).not.toHaveAttribute("aria-activedescendant", first.id));
    await user.keyboard("{ArrowUp}{Enter}");
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers/srv_lobby"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Jump to" })).toBeNull());
    expect(window.localStorage.getItem("halvo.palette.recent.usr_01jd0000000000000000000001")).toBe(
      JSON.stringify(["section:srv_lobby:console"]),
    );

    // Opened again: the recent target first, then the open server's actions.
    await user.keyboard("{Meta>}k{/Meta}");
    const again = await screen.findByRole("dialog", { name: "Jump to" });
    const groups = within(again).getAllByRole("group");
    expect(groups[0]).toHaveAccessibleName("Recent");
    expect(within(groups[0] as HTMLElement).getByRole("option")).toHaveAccessibleName(
      /^Lobby\s*›\s*Console,\s*Running$/,
    );
    expect(groups[1]).toHaveAccessibleName("Actions");
  });

  // Task: TASK-0443 AC-02
  it("closes on Escape and returns the focus to the trigger", async () => {
    signIn();
    serve();
    const { user } = renderApp("/servers");
    const trigger = await screen.findByRole("button", { name: "Jump to …" });
    expect(trigger).toHaveAttribute("aria-keyshortcuts", "Control+K Meta+K");
    await user.click(trigger);
    const dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "minecraft");
    expect(await within(dialog).findByText("No results for “minecraft”")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Jump to" })).toBeNull());
    await waitFor(() => expect(trigger).toHaveFocus());
  });

  // Task: TASK-0443 AC-01
  it("starts a server at once and opens its page", async () => {
    signIn();
    const calls = serve();
    const { user, router } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Jump to …" }));
    const dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "surv sta");
    // "sta" also starts "Startup"; the action is picked by pointer here.
    await user.click(await within(dialog).findByRole("option", { name: named("Start Survival") }));
    await waitFor(() => expect(calls.power).toEqual([{ id: "srv_survival", action: "start" }]));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers/srv_survival"));
  });

  // Task: TASK-0442 AC-01
  it("notes its start for the first light, and drops the note when the start is refused", async () => {
    signIn();
    serve();
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Jump to …" }));
    let dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "surv sta");
    await user.click(await within(dialog).findByRole("option", { name: named("Start Survival") }));
    await waitFor(() => expect(peekStart("srv_survival")).toBeDefined());
    dropStart("srv_survival");

    server.use(onPost("/api/client/servers/{server_id}/power", () => problem("server_not_ready")));
    await user.keyboard("{Control>}k{/Control}");
    dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "lob re");
    await within(dialog).findByRole("option", { name: named("Restart Lobby") });
    await user.keyboard("{Enter}");
    expect(await within(dialog).findByRole("alert")).toBeInTheDocument();
    expect(peekStart("srv_lobby")).toBeUndefined();
  });

  // Task: TASK-0660 AC-02
  it("says beside Stop what the server page says for the same state", async () => {
    const CRASH_NOTE = "Stop cancels an automatic restart that is still waiting.";
    const RUNNING_NOTE = /^Players on the server are disconnected\./;
    const crashed = makeServer({
      ...survival,
      last_crash: { at: "2026-11-27T08:15:00Z", exit_code: 1, oom: false, decision: "restarted" },
      last_exit: { reason: "exited", exit_code: 1, occurred_at: "2026-11-27T08:15:00Z" },
    });
    signIn();
    serve();
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby, crashed], next_cursor: null })),
      onGet("/api/client/servers/{server_id}", () => json(crashed)),
    );
    const { user } = renderApp("/servers/srv_survival");
    // The server page's own words, beside its Stop button.
    expect(await screen.findByText(CRASH_NOTE)).toBeInTheDocument();

    async function askToStop(query: string, name: string) {
      await user.keyboard("{Control>}k{/Control}");
      const dialog = await screen.findByRole("dialog", { name: "Jump to" });
      await user.type(within(dialog).getByRole("combobox"), query);
      await user.click(
        await within(dialog).findByRole("option", { name: named(`${name}, with confirmation`) }),
      );
      return await screen.findByRole("alertdialog", { name: `${name}?` });
    }

    const waiting = await askToStop("surv sto", "Stop Survival");
    expect(waiting).toHaveAccessibleDescription(CRASH_NOTE);
    await user.click(within(waiting).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

    const running = await askToStop("lob sto", "Stop Lobby");
    expect(running).toHaveAccessibleDescription(RUNNING_NOTE);
  });

  // Task: TASK-0443 AC-01
  it("asks before it stops a server, and shows a refusal in the palette", async () => {
    signIn();
    const calls = serve();
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Jump to …" }));
    let dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "lob sto");
    await within(dialog).findByRole("option", { name: named("Stop Lobby, with confirmation") });
    await user.keyboard("{Enter}");
    const confirm = await screen.findByRole("alertdialog", { name: "Stop Lobby?" });
    expect(calls.power).toEqual([]);
    await user.click(within(confirm).getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(calls.power).toEqual([{ id: "srv_lobby", action: "stop" }]));

    // A refused restart stays in the palette as an alert line.
    server.use(onPost("/api/client/servers/{server_id}/power", () => problem("server_not_ready")));
    await user.keyboard("{Control>}k{/Control}");
    dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "lob re");
    await within(dialog).findByRole("option", { name: named("Restart Lobby") });
    await user.keyboard("{Enter}");
    expect(await within(dialog).findByRole("alert")).toBeInTheDocument();
  });

  // One request per server at a time, wherever it was sent from (power-request.ts).
  describe("a command that is still unanswered", () => {
    /** Holds every power request back until `answer` is called. */
    function holdPower() {
      const sent: string[] = [];
      let answer = () => {};
      const answered = new Promise<void>((resolve) => {
        answer = resolve;
      });
      server.use(
        onPost("/api/client/servers/{server_id}/power", async ({ request }) => {
          sent.push((await request.json()).action);
          await answered;
          return json({ command_id: "cmd_1" }, 202);
        }),
      );
      return { sent, answer };
    }

    it("from the header blocks the palette until it is answered", async () => {
      signIn();
      serve();
      const { sent, answer } = holdPower();
      const { user } = renderApp("/servers/srv_lobby");
      await user.click(await screen.findByRole("button", { name: "Restart" }));
      await waitFor(() => expect(sent).toEqual(["restart"]));

      await user.keyboard("{Control>}k{/Control}");
      const dialog = await screen.findByRole("dialog", { name: "Jump to" });
      await user.type(within(dialog).getByRole("combobox"), "lob sto");
      const stop = await within(dialog).findByRole("option", {
        name: named("Stop Lobby, Sending …"),
      });
      expect(stop).toHaveAttribute("aria-disabled", "true");
      await user.click(stop);
      expect(screen.queryByRole("alertdialog")).toBeNull();
      expect(sent).toEqual(["restart"]);

      // Answered: the same row works again.
      answer();
      await user.click(
        await within(dialog).findByRole("option", { name: named("Stop Lobby, with confirmation") }),
      );
      const confirm = await screen.findByRole("alertdialog", { name: "Stop Lobby?" });
      await user.click(within(confirm).getByRole("button", { name: "Stop" }));
      await waitFor(() => expect(sent).toEqual(["restart", "stop"]));
    });

    it("from the palette blocks the header", async () => {
      signIn();
      serve();
      const { sent, answer } = holdPower();
      const { user } = renderApp("/servers/srv_lobby");
      await screen.findByRole("button", { name: "Restart" });
      await user.keyboard("{Control>}k{/Control}");
      const dialog = await screen.findByRole("dialog", { name: "Jump to" });
      await user.type(within(dialog).getByRole("combobox"), "lob re");
      await user.click(await within(dialog).findByRole("option", { name: named("Restart Lobby") }));
      await waitFor(() => expect(sent).toEqual(["restart"]));
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Jump to" })).toBeNull());

      const restart = screen.getByRole("button", { name: "Restart" });
      await user.click(restart);
      expect(sent).toEqual(["restart"]);

      answer();
      await waitFor(() => expect(restart).not.toHaveAttribute("aria-disabled", "true"));
      await user.click(restart);
      await waitFor(() => expect(sent).toEqual(["restart", "restart"]));
    });
  });

  // Task: TASK-0443 AC-01
  it("speaks German with Sie", async () => {
    signIn();
    serve();
    const { user } = renderApp("/servers", { locale: "de" });
    await user.click(await screen.findByRole("button", { name: "Springen zu …" }));
    const dialog = await screen.findByRole("dialog", { name: "Springen zu" });
    await user.type(within(dialog).getByRole("combobox"), "xyz");
    expect(await within(dialog).findByText(/Versuchen Sie einen Wortanfang/)).toBeInTheDocument();
  });

  // Task: TASK-0443 AC-02
  it("returns the focus to the trigger after a dismissal, also after an earlier navigation (review B1)", async () => {
    signIn();
    serve();
    const { user, router } = renderApp("/servers");
    const trigger = await screen.findByRole("button", { name: "Jump to …" });
    await user.click(trigger);
    let dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "lobby con");
    await within(dialog).findByRole("option", { name: named("Lobby › Console, Running") });
    await user.keyboard("{Enter}");
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers/srv_lobby"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Jump to" })).toBeNull());

    // Opened again and dismissed: the focus goes back to the trigger.
    await user.click(screen.getByRole("button", { name: "Jump to …" }));
    dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Jump to" })).toBeNull());
    await waitFor(() => expect(screen.getByRole("button", { name: "Jump to …" })).toHaveFocus());
  });

  // Task: TASK-0443 AC-01
  it("leaves Ctrl/⌘ K to surfaces with their own meaning (review B2)", async () => {
    signIn();
    serve();
    const { user } = renderApp("/servers");
    await screen.findByRole("button", { name: "Jump to …" });
    const local = document.createElement("input");
    local.setAttribute("aria-label", "Console command");
    local.dataset.shortcuts = "local";
    document.body.append(local);
    try {
      local.focus();
      for (const press of ["{Control>}k{/Control}", "{Meta>}k{/Meta}"]) {
        await user.keyboard(press);
        // Give an opening every chance to render before asserting it did not.
        await new Promise((resolve) => setTimeout(resolve, 150));
        expect(screen.queryByRole("dialog", { name: "Jump to" })).toBeNull();
        expect(local).toHaveFocus();
      }

      // An ordinary single-line field may open it (the common convention).
      const plain = document.createElement("input");
      plain.setAttribute("aria-label", "Name");
      document.body.append(plain);
      plain.focus();
      await user.keyboard("{Control>}k{/Control}");
      expect(await screen.findByRole("dialog", { name: "Jump to" })).toBeInTheDocument();
      // Inside the palette the second press closes it again.
      await user.keyboard("{Control>}k{/Control}");
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Jump to" })).toBeNull());
      plain.remove();
    } finally {
      local.remove();
    }
  });

  // Task: TASK-0443 AC-03
  it("says when the servers are loading or failed, never a false “No results” (review S2)", async () => {
    signIn();
    let release: (() => void) | undefined;
    let fail = false;
    server.use(
      onGet("/api/client/servers", async () => {
        if (!fail && release !== undefined) return json({ data: [lobby], next_cursor: null });
        await new Promise<void>((resolve) => {
          release = resolve;
        });
        return fail ? problem("internal") : json({ data: [lobby], next_cursor: null });
      }),
    );
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Jump to …" }));
    const dialog = await screen.findByRole("dialog", { name: "Jump to" });
    await user.type(within(dialog).getByRole("combobox"), "lobby");
    expect(
      (await within(dialog).findAllByText("Loading servers …")).some((node) =>
        node.hasAttribute("data-palette-empty"),
      ),
    ).toBe(true);
    expect(within(dialog).queryByText(/No results/)).toBeNull();

    // The list fails: the palette says so and offers to try again.
    fail = true;
    release?.();
    const alert = await within(dialog).findByRole("alert", {}, { timeout: 8000 });
    expect(alert).toHaveTextContent("Servers could not be loaded.");
    expect(within(dialog).queryByText(/No results/)).toBeNull();
    fail = false;
    await user.click(within(alert).getByRole("button", { name: "Try again" }));
    await within(dialog).findByRole("option", { name: named("Lobby, Running") }, { timeout: 8000 });
  });

  // Task: TASK-0443 AC-02
  it("keys rows without lint suppressions (review S3)", () => {
    const dir = join(__dirname);
    for (const file of readdirSync(dir).filter((name) => !name.endsWith(".test.tsx"))) {
      expect(readFileSync(join(dir, file), "utf8"), file).not.toContain("biome-ignore");
    }
  });
});
