// SPEC-0005 AC-34 (subusers, permission matrix), AC-35 W (invite and
// permission dialog focus), T-B07 (emails as text), D16 (non-held keys, self).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas, Subuser } from "@/lib/api";
import { makeServer, makeSubuser, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/subusers`;

function serve(subusers: Subuser[], overrides: Parameters<typeof makeServer>[0] = {}) {
  network.use(
    onGet("/api/client/servers/{server_id}", () => json(makeServer(overrides))),
    onGet("/api/client/servers/{server_id}/subusers", () => json({ data: subusers })),
  );
}

describe("/servers/$serverId/subusers (P-UI-10, AC-34)", () => {
  // Task: TASK-0294 AC-01, AC-02
  it("shows a table with area chips instead of raw keys", async () => {
    signIn();
    serve([
      makeSubuser({
        email: "mod@example.com",
        permissions: [
          "server.console.read",
          "server.console.command",
          "server.files.read",
          "server.backups.read",
          "server.backups.create",
        ],
      }),
    ]);
    renderApp(PAGE);
    const table = await screen.findByRole("table", { name: "Subusers of Lobby" });
    const row = within(table).getByRole("row", { name: /mod@example\.com/ });
    expect(within(row).getByRole("rowheader")).toHaveTextContent("MOmod@example.com");
    expect(within(row).getByText("Console")).toBeInTheDocument();
    expect(within(row).getByText("Files (read only)")).toBeInTheDocument();
    expect(within(row).getByText(/^Backups: 2 of \d+$/)).toBeInTheDocument();
    expect(within(row).queryByText(/server\./)).toBeNull();
    expect(
      within(table)
        .getAllByRole("columnheader")
        .map((head) => head.textContent),
    ).toEqual(["Person", "May do", "Added", "Actions"]);
    expect(screen.getByRole("heading", { name: "Subusers" })).toBeInTheDocument();
    expect(screen.getByText("1 of 50")).toBeInTheDocument();
  });

  // Task: TASK-0294 AC-01
  it("starts the invite from a preset; areas are closed with x of y", async () => {
    signIn();
    serve([]);
    const bodies: Schemas["SubuserCreateRequest"][] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/subusers", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeSubuser({ email: "neu@example.com" }), 201);
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Invite a subuser" }));
    const dialog = await screen.findByRole("dialog");
    const consoleArea = dialog.querySelector('details[data-group="console"]') as HTMLDetailsElement;
    expect(consoleArea.open).toBe(false);
    expect(consoleArea.querySelector("summary")).toHaveTextContent("Console0 of 2");
    const preset = within(dialog).getByRole("button", { name: "Console" });
    expect(preset).toHaveAttribute("aria-pressed", "false");
    await user.click(preset);
    expect(preset).toHaveAttribute("aria-pressed", "true");
    expect(consoleArea.querySelector("summary")).toHaveTextContent("Console2 of 2");
    // The raw key is a tooltip and sits in a closed disclosure (AC-02).
    const keys = within(dialog).getByText("server.console.read").closest("details");
    expect(keys).toHaveTextContent("Technical keys (6)");
    expect(keys?.open).toBe(false);
    expect(
      within(dialog).getByRole("checkbox", { name: "Read the server console." }).closest("label"),
    ).toHaveAttribute("title", "server.console.read");
    // Changing a box by hand leaves the preset.
    await user.click(consoleArea.querySelector("summary") as HTMLElement);
    expect(consoleArea.open).toBe(true);
    await user.click(within(dialog).getByRole("checkbox", { name: "Send console commands." }));
    expect(preset).toHaveAttribute("aria-pressed", "false");
    await user.type(within(dialog).getByLabelText("Email address"), "neu@example.com");
    await user.click(within(dialog).getByRole("button", { name: "Invite" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.permissions).toEqual([
      "server.console.read",
      "server.power.restart",
      "server.power.start",
      "server.power.stop",
    ]);
  });

  // Task: TASK-0294 AC-01
  it("a preset never touches keys the session does not hold (D16)", async () => {
    signIn();
    serve([], {
      effective_permissions: [
        "server.details.read",
        "server.subusers.read",
        "server.subusers.create",
        "server.console.read",
      ],
    });
    const bodies: Schemas["SubuserCreateRequest"][] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/subusers", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeSubuser({ email: "neu@example.com" }), 201);
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Invite a subuser" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Moderation" }));
    await user.type(within(dialog).getByLabelText("Email address"), "neu@example.com");
    await user.click(within(dialog).getByRole("button", { name: "Invite" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.permissions).toEqual(["server.console.read"]);
  });

  // AC: SPEC-0005 AC-34
  it("lists subusers with emails as text and shows the empty state", async () => {
    signIn();
    serve([makeSubuser({ email: "<img src=x onerror=alert(1)>@example.com" })]);
    renderApp(PAGE);
    expect(await screen.findByText("<img src=x onerror=alert(1)>@example.com")).toBeInTheDocument();
    // The header shows the server's own picture; the markup added no element.
    expect(document.querySelector("img:not([data-slot=server-thumb])")).toBeNull();
    expect(document.querySelector("[onerror]")).toBeNull();
  });

  // AC: SPEC-0005 AC-34
  it("shows the empty state", async () => {
    signIn();
    serve([]);
    renderApp(PAGE);
    expect(
      await screen.findByText("No one else has access to this server yet."),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-34
  it("invites with the grouped matrix; non-held keys are locked; focus moves into the dialog and back", async () => {
    signIn();
    serve([], {
      effective_permissions: [
        "server.details.read",
        "server.subusers.read",
        "server.subusers.create",
        "server.console.read",
        "server.console.command",
      ],
    });
    const bodies: Schemas["SubuserCreateRequest"][] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/subusers", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeSubuser({ email: "neu@example.com" }), 201);
      }),
    );
    const { user } = renderApp(PAGE);
    const trigger = await screen.findByRole("button", { name: "Invite a subuser" });
    await user.click(trigger);
    const dialog = await screen.findByRole("dialog", { name: "Invite a subuser to Lobby" });
    await waitFor(() => expect(within(dialog).getByLabelText("Email address")).toHaveFocus());
    // Audit J-15: a new account gets the setup mail; without mail an admin must set the password.
    // TASK-0306: the sheet's header stays one line; the email field says this.
    expect(dialog).toHaveAccessibleDescription("The person gets access at once.");
    expect(within(dialog).getByLabelText("Email address")).toHaveAccessibleDescription(
      /gets a mail to choose a password\. If this panel cannot send mail, the person can only sign in after an admin sets a password for them\./,
    );
    const consoleGroup = within(dialog).getByRole("group", { name: "Console" });
    const read = within(consoleGroup).getByLabelText("Read the server console.");
    expect(read).toBeEnabled();
    const power = within(dialog).getByRole("group", { name: "Power" });
    const start = within(power).getAllByRole("checkbox")[0] as HTMLElement;
    expect(start).toBeDisabled();
    expect(start).toHaveAccessibleDescription(/you do not have this permission/);
    const implicit = within(dialog).getByRole("group", { name: "Server" });
    expect(within(implicit).getByRole("checkbox")).toBeChecked();
    expect(within(implicit).getByRole("checkbox")).toBeDisabled();

    await user.type(within(dialog).getByLabelText("Email address"), " neu@example.com ");
    await user.click(read);
    await user.click(within(dialog).getByRole("button", { name: "Invite" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(bodies).toEqual([{ email: "neu@example.com", permissions: ["server.console.read"] }]);
    expect(await screen.findByText("neu@example.com was added as a subuser.")).toBeInTheDocument();
    await waitFor(() => expect(trigger).toHaveFocus());
  });

  // AC: SPEC-0005 AC-34
  it("shows the descriptions of the catalog in German", async () => {
    signIn();
    serve([]);
    const { user } = renderApp(PAGE, { locale: "de" });
    await user.click(await screen.findByRole("button", { name: "Unterbenutzer einladen" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Serverkonsole lesen.")).toBeInTheDocument();
  });

  it.each([
    [422, "validation_failed", "/permissions/0", "This permission cannot be given to subusers."],
    [
      403,
      "forbidden",
      "/permissions/0",
      "You do not have this permission yourself, so you cannot grant or remove it.",
    ],
  ] as const)("maps a %i at /permissions/<i> to its key", async (_status, code, pointer, text) => {
    signIn();
    serve([]);
    network.use(
      onPost("/api/client/servers/{server_id}/subusers", () =>
        problem(code, { errors: [{ pointer, code }] }),
      ),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Invite a subuser" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Email address"), "a@example.com");
    const box = within(dialog).getByLabelText("Read the server console.");
    await user.click(box);
    await user.click(within(dialog).getByRole("button", { name: "Invite" }));
    await waitFor(() => expect(box).toHaveAttribute("aria-invalid", "true"));
    expect(box).toHaveAccessibleDescription(new RegExp(text.replace(/[.,]/g, ".")));
  });

  it.each([
    ["conflict", "a@example.com is already a subuser of this server."],
    ["subuser_limit_reached", "This server already has the maximum of 50 subusers."],
    ["server_suspended", "The server is suspended. Only an admin can unsuspend it."],
  ] as const)("shows %s in the dialog", async (code, text) => {
    signIn();
    serve([]);
    network.use(onPost("/api/client/servers/{server_id}/subusers", () => problem(code)));
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Invite a subuser" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Email address"), "a@example.com");
    await user.click(within(dialog).getByRole("button", { name: "Invite" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(text);
  });

  // AC: SPEC-0005 AC-34
  it("shows a 429 with the wait", async () => {
    signIn();
    serve([]);
    network.use(
      onPost("/api/client/servers/{server_id}/subusers", () =>
        problem("rate_limited", { retryAfterSeconds: 90 }),
      ),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Invite a subuser" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Email address"), "a@example.com");
    await user.click(within(dialog).getByRole("button", { name: "Invite" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "Too many requests. Try again in 90 seconds.",
    );
  });

  // AC: SPEC-0005 AC-34
  it("edits permissions in a dialog and removes with a confirmation", async () => {
    signIn();
    const helper = makeSubuser();
    serve([helper]);
    const patched: string[][] = [];
    let removed = false;
    network.use(
      onPatch("/api/client/servers/{server_id}/subusers/{subuser_id}", async ({ request }) => {
        const body = await request.json();
        patched.push(body.permissions);
        return json({ ...helper, permissions: body.permissions });
      }),
      onDelete("/api/client/servers/{server_id}/subusers/{subuser_id}", () => {
        removed = true;
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(PAGE);
    // TASK-0298: edit and remove sit in the row menu.
    await user.click(await screen.findByRole("button", { name: "Actions for helper@example.com" }));
    await user.click(await screen.findByRole("menuitem", { name: "Edit permissions" }));
    const dialog = await screen.findByRole("dialog", { name: "Permissions of helper@example.com" });
    expect(within(dialog).getByLabelText("Send console commands.")).toBeChecked();
    await user.click(within(dialog).getByLabelText("Send console commands."));
    await user.click(within(dialog).getByRole("button", { name: "Save permissions" }));
    await waitFor(() => expect(patched).toEqual([["server.console.read"]]));

    await user.click(screen.getByRole("button", { name: "Actions for helper@example.com" }));
    await user.click(await screen.findByRole("menuitem", { name: "Remove" }));
    const confirm = await screen.findByRole("alertdialog", {
      name: "Remove helper@example.com from Lobby?",
    });
    await user.click(within(confirm).getByRole("button", { name: "Remove subuser" }));
    await waitFor(() => expect(removed).toBe(true));
  });

  // AC: SPEC-0005 AC-34
  it("shows the own membership read-only with leave (D16)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    const own = makeSubuser({ id: "sub_01jd0000000000000000000009", email: "me@example.com" });
    serve([own], {
      access: "subuser",
      subuser_id: own.id,
      effective_permissions: ["server.details.read", "server.console.read", "server.subusers.read"],
    });
    let left = "";
    network.use(
      onDelete("/api/client/servers/{server_id}/subusers/{subuser_id}", ({ params }) => {
        left = params.subuser_id;
        return new Response(null, { status: 204 });
      }),
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    );
    const { user, router } = renderApp(PAGE);
    const access = await screen.findByRole("region", { name: "Your access" });
    // P-03: the own access is words, not a disabled matrix.
    expect(within(access).queryByRole("checkbox")).toBeNull();
    expect(within(access).getByText("Console (read only)")).toBeInTheDocument();
    expect(within(access).getByText("Subusers (read only)")).toBeInTheDocument();
    expect(within(access).getByText(/ask the owner of the server/)).toBeInTheDocument();
    const row = (await screen.findByText("me@example.com")).closest("tr") as HTMLElement;
    expect(within(row).getByText("You")).toBeInTheDocument();
    expect(within(row).queryByRole("button")).toBeNull();
    await user.click(within(access).getByRole("button", { name: "Leave this server" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Leave server" }),
    );
    await waitFor(() => expect(left).toBe(own.id));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
  });

  // AC: SPEC-0005 AC-34
  it("disables leave with an explanation while the server is suspended (D30)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    serve([], {
      access: "subuser",
      subuser_id: "sub_01jd0000000000000000000009",
      suspended: true,
      effective_permissions: ["server.details.read"],
    });
    renderApp(PAGE);
    const access = await screen.findByRole("region", { name: "Your access" });
    const leave = within(access).getByRole("button", { name: "Leave this server" });
    expect(leave).toBeDisabled();
    expect(leave).toHaveAccessibleDescription(
      /The server is suspended, so you cannot leave it now\./,
    );
  });

  // AC: SPEC-0005 AC-34
  it("tells a subuser without server.subusers.read that the list is hidden", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    serve([], {
      access: "subuser",
      subuser_id: "sub_01jd0000000000000000000009",
      effective_permissions: ["server.details.read"],
    });
    renderApp(PAGE);
    expect(
      await screen.findByText(
        "You do not have permission to see the other subusers of this server.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Leave this server" })).toBeInTheDocument();
  });
});
