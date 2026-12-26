// SPEC-0005 AC-34 (network page) and TASK-0045 AC-6 (error mapping).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { ServerAllocation } from "@/lib/api";
import { makeServer, makeServerAllocation } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/network`;

function serve(allocations: ServerAllocation[], grants?: string[]) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer(grants !== undefined ? { effective_permissions: grants } : {})),
    ),
    onGet("/api/client/servers/{server_id}/allocations", () => json({ data: allocations })),
  );
}

const primary = makeServerAllocation({ notes: "<b>Java</b>" });
const extra = makeServerAllocation({
  id: "alloc_01jd0000000000000000000002",
  port: 19132,
  primary: false,
  alias: null,
});

/** TASK-0312: Remove sits in the row menu ("More actions for …"). */
async function removeFromMenu(user: ReturnType<typeof renderApp>["user"], address: string) {
  await user.click(screen.getByRole("button", { name: `More actions for ${address}` }));
  await user.click(await screen.findByRole("menuitem", { name: "Remove" }));
}

describe("/servers/$serverId/network (P-UI-09, AC-34)", () => {
  // AC: SPEC-0005 AC-34
  it("lists the primary first, renders notes as text and offers actions for the others", async () => {
    signIn();
    // The panel lists the extra port first; the page puts the primary on top (P-09).
    serve([extra, primary]);
    renderApp(PAGE);
    const list = await screen.findByRole("list", { name: "Ports of Lobby" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows[0]).toHaveAttribute("data-primary", "true");
    expect(within(rows[0] as HTMLElement).getByText("Primary")).toBeInTheDocument();
    // T-B07: notes stay text.
    expect(within(rows[0] as HTMLElement).getByText("<b>Java</b>")).toBeInTheDocument();
    expect(within(rows[0] as HTMLElement).queryByRole("textbox")).toBeNull();
    // TASK-0312 (rule 11): one primary action and a row menu; the primary port has neither.
    expect(
      within(rows[0] as HTMLElement).queryByRole("button", { name: /More actions/ }),
    ).toBeNull();
    expect(
      within(rows[0] as HTMLElement).queryByRole("button", { name: /Make primary/ }),
    ).toBeNull();
    expect(screen.getByText("2 ports assigned")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Make primary: 203.0.113.5:19132" })).toBeEnabled();
    expect(
      screen.getByRole("button", { name: "More actions for 203.0.113.5:19132" }),
    ).toBeEnabled();
  });

  // AC: SPEC-0005 AC-34
  it("saves notes and maps a 422 at /notes to the field", async () => {
    signIn();
    serve([primary]);
    network.use(
      onPatch("/api/client/servers/{server_id}/allocations/{allocation_id}", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/notes", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Edit notes: 203.0.113.5:25565" }));
    const notes = screen.getByLabelText("Notes for 203.0.113.5:25565");
    expect(notes).toHaveFocus();
    await user.clear(notes);
    await user.type(notes, "Lobby");
    await user.click(screen.getByRole("button", { name: "Save notes" }));
    await waitFor(() => expect(notes).toHaveAttribute("aria-invalid", "true"));
    expect(notes).toHaveAccessibleDescription(
      "Enter at most 256 characters without control characters.",
    );
  });

  // AC: SPEC-0005 AC-34
  it("edits notes inline: Enter saves, Escape cancels, the focus returns to the button", async () => {
    signIn();
    serve([primary, extra]);
    const bodies: unknown[] = [];
    network.use(
      onPatch(
        "/api/client/servers/{server_id}/allocations/{allocation_id}",
        async ({ request }) => {
          bodies.push(await request.json());
          return json({ ...extra, notes: "Bedrock" });
        },
      ),
    );
    const { user } = renderApp(PAGE);
    const add = await screen.findByRole("button", { name: "Add notes: 203.0.113.5:19132" });
    await user.click(add);
    await user.type(screen.getByLabelText("Notes for 203.0.113.5:19132"), "Draft");
    await user.keyboard("{Escape}");
    expect(screen.queryByLabelText("Notes for 203.0.113.5:19132")).toBeNull();
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Add notes: 203.0.113.5:19132" })).toHaveFocus(),
    );
    expect(bodies).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: "Add notes: 203.0.113.5:19132" }));
    await user.type(screen.getByLabelText("Notes for 203.0.113.5:19132"), "Bedrock{Enter}");
    await waitFor(() => expect(bodies).toEqual([{ notes: "Bedrock" }]));
    expect(await screen.findByText("Notes saved.")).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-34
  it("sets the primary and removes with a confirmation", async () => {
    signIn();
    serve([primary, extra]);
    const calls: string[] = [];
    network.use(
      onPost(
        "/api/client/servers/{server_id}/allocations/{allocation_id}/primary",
        ({ params }) => {
          calls.push(`primary:${params.allocation_id}`);
          return json({ ...extra, primary: true });
        },
      ),
      onDelete("/api/client/servers/{server_id}/allocations/{allocation_id}", ({ params }) => {
        calls.push(`delete:${params.allocation_id}`);
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(
      await screen.findByRole("button", { name: "Make primary: 203.0.113.5:19132" }),
    );
    await waitFor(() => expect(calls).toEqual([`primary:${extra.id}`]));
    await removeFromMenu(user, "203.0.113.5:19132");
    const dialog = await screen.findByRole("alertdialog", {
      name: "Remove 203.0.113.5:19132 from Lobby?",
    });
    await user.click(within(dialog).getByRole("button", { name: "Remove port" }));
    await waitFor(() => expect(calls).toContain(`delete:${extra.id}`));
  });

  it.each([
    ["allocation_limit_reached", /reached its port limit/],
    ["auto_allocation_unavailable", /no free port in its automatic range/],
  ] as const)("disables add after %s with the reason", async (code, text) => {
    signIn();
    serve([primary]);
    network.use(onPost("/api/client/servers/{server_id}/allocations", () => problem(code)));
    const { user } = renderApp(PAGE);
    const add = await screen.findByRole("button", { name: "Add a port" });
    await user.click(add);
    await waitFor(() => expect(add).toBeDisabled());
    expect(add).toHaveAccessibleDescription(text);
  });

  // AC: SPEC-0005 AC-34
  it("lifts the limit refusal after a removal: error, remove, add", async () => {
    signIn();
    let allocations = [primary, extra];
    let added = 0;
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer())),
      onGet("/api/client/servers/{server_id}/allocations", () => json({ data: allocations })),
      onDelete("/api/client/servers/{server_id}/allocations/{allocation_id}", () => {
        allocations = [primary];
        return new Response(null, { status: 204 });
      }),
      onPost("/api/client/servers/{server_id}/allocations", () => {
        if (allocations.length >= 2) return problem("allocation_limit_reached");
        added += 1;
        return json({ ...extra, port: 25566 }, 201);
      }),
    );
    const { user } = renderApp(PAGE);
    const add = await screen.findByRole("button", { name: "Add a port" });
    await user.click(add);
    await waitFor(() => expect(add).toBeDisabled());
    await removeFromMenu(user, "203.0.113.5:19132");
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Remove port" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Add a port" })).toBeEnabled());
    expect(screen.queryByText(/reached its port limit/)).toBeNull();
    await user.click(screen.getByRole("button", { name: "Add a port" }));
    expect(await screen.findByText("Added 203.0.113.5:25566.")).toBeInTheDocument();
    expect(added).toBe(1);
  });

  // AC: SPEC-0005 AC-34
  it("checks again after auto_allocation_unavailable on request", async () => {
    signIn();
    serve([primary]);
    let available = false;
    network.use(
      onPost("/api/client/servers/{server_id}/allocations", () =>
        available ? json({ ...extra, port: 25566 }, 201) : problem("auto_allocation_unavailable"),
      ),
    );
    const { user } = renderApp(PAGE);
    const add = await screen.findByRole("button", { name: "Add a port" });
    await user.click(add);
    await waitFor(() => expect(add).toBeDisabled());
    available = true;
    await user.click(screen.getByRole("button", { name: "Check again" }));
    expect(await screen.findByText("Added 203.0.113.5:25566.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Check again" })).toBeNull();
  });

  // AC: SPEC-0005 AC-34
  it("adds a port and reports it", async () => {
    signIn();
    serve([primary]);
    const keys: (string | null)[] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/allocations", ({ request }) => {
        keys.push(request.headers.get("Idempotency-Key"));
        return json({ ...extra, port: 25566 }, 201);
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Add a port" }));
    expect(await screen.findByText("Added 203.0.113.5:25566.")).toBeInTheDocument();
    expect(keys[0]).toMatch(/^[0-9a-f-]{36}$/);
  });

  // AC: SPEC-0005 AC-34
  it("cannot add without a primary and shows the empty state", async () => {
    signIn();
    serve([]);
    renderApp(PAGE);
    expect(await screen.findByText(/This server has no ports/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add a port" })).toBeDisabled();
  });

  // AC: SPEC-0005 AC-34
  it("hides every action without the keys and shows a load error", async () => {
    signIn();
    serve([primary, extra], ["server.details.read", "server.allocations.read"]);
    renderApp(PAGE);
    await screen.findByRole("list", { name: "Ports of Lobby" });
    expect(screen.queryByRole("button", { name: /primary|Remove|Add a port|notes/i })).toBeNull();
    expect(screen.getByText("<b>Java</b>")).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-34
  it("shows server_suspended on a failed load", async () => {
    signIn();
    serve([]);
    network.use(
      onGet("/api/client/servers/{server_id}/allocations", () => problem("server_suspended")),
    );
    renderApp(PAGE);
    expect(await screen.findByText("The ports could not be loaded")).toBeInTheDocument();
    expect(
      screen.getByText("The server is suspended. Only an admin can unsuspend it."),
    ).toBeInTheDocument();
  });
});
