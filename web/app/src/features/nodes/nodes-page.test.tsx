import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Node } from "@/lib/api";
import { makeEnrollment, makeNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { makeUpdateOverview } from "@/mocks/update-fixtures";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { server } from "@/test/msw";

const FRESH_TOKEN = "halvo_enroll_EXAMPLE-FRESH-TOKEN_1111";

/** The rail reads the node activity; none by default. */
function noActivity() {
  server.use(onGet("/api/application/activity", () => json({ data: [], next_cursor: null })));
}

describe("/admin/nodes (AC-46)", () => {
  beforeEach(noActivity);
  afterEach(() => {
    vi.restoreAllMocks();
  });

  // AC: SPEC-0001 AC-46
  it("creates a node, shows the command once with copy and expiry, and waits until connected", async () => {
    signIn();
    const nodes: Node[] = [];
    let polls = 0;
    const created = makeNode({
      id: "node_01jd0000000000000000000009",
      name: "node-9",
      public_url: "https://node-9.example.com:8443",
      status: "pending_enrollment",
      enrolled_at: null,
      last_seen_at: null,
    });
    const enrollment = makeEnrollment();
    server.use(
      onGet("/api/application/updates", () =>
        json(
          makeUpdateOverview({
            channel: "beta",
            current: { version: "1.0.0-rc.1", contract_version: "v1.9" },
          }),
        ),
      ),
      onGet("/api/application/nodes", () => json({ data: nodes, next_cursor: null })),
      onPost("/api/application/nodes", async ({ request }) => {
        expect(await request.json()).toEqual({
          name: "node-9",
          public_url: "https://node-9.example.com:8443",
        });
        nodes.push(created);
        return json({ node: created, enrollment }, 201);
      }),
      onGet("/api/application/nodes/{node_id}", () => {
        polls += 1;
        return json(
          polls < 2
            ? created
            : { ...created, status: "online" as const, enrolled_at: "2026-11-23T10:01:00Z" },
        );
      }),
    );
    const consoleSpies = (["log", "info", "warn", "error", "debug"] as const).map((level) =>
      vi.spyOn(console, level),
    );
    const { user, queryClient } = renderApp("/admin/nodes");
    // user-event installs its own clipboard stub in setup(); spy on that one.
    const writeText = vi.spyOn(navigator.clipboard, "writeText");

    // TASK-0280 AC-02: the form lives in a dialog behind the primary button.
    expect(await screen.findByRole("heading", { name: "No nodes yet" })).toBeInTheDocument();
    expect(screen.queryByLabelText("Name")).not.toBeInTheDocument();
    const add = screen.getAllByRole("button", { name: "Add a node" })[1] as HTMLElement;
    await user.click(add);
    const dialog = await screen.findByRole("dialog", { name: "Add a node" });
    await waitFor(() => expect(within(dialog).getByLabelText("Name")).toHaveFocus());
    await user.type(within(dialog).getByLabelText("Name"), "node-9");
    await user.type(screen.getByLabelText("Public URL"), "https://node-9.example.com:8443");
    await user.click(screen.getByRole("button", { name: "Create node" }));

    const panel = await screen.findByRole("dialog", { name: "Enroll node-9" });
    await waitFor(() =>
      expect(within(panel).getByRole("heading", { name: "Enroll node-9" })).toHaveFocus(),
    );
    expect(within(panel).getByText(enrollment.command)).toBeInTheDocument();
    await within(panel).findByTestId("install-command");
    expect(panel).toHaveTextContent("They are shown only once");
    expect(panel).toHaveTextContent(/expire at .*2026/);
    expect(panel).toHaveTextContent("Waiting for the node to connect…");

    // SPEC-0012 D52 (review M2): the install line for a new server names the
    // host of the node's public URL, so node.sh's self-signed certificate
    // covers the host browsers use; the halvod enroll line stays.
    // TASK-0186 AC-02: the line carries no token; the token is shown on its
    // own for node.sh's prompt.
    const install =
      "curl -fsSL https://get.halvo.dev/releases/1.0.0-rc.1/node.sh | sudo bash -s -- --channel beta --version 1.0.0-rc.1 --panel https://panel.example.com --public-host node-9.example.com";
    const newServer = within(panel).getByRole("region", { name: "New server" });
    expect(within(newServer).getByTestId("install-command")).toHaveTextContent(install);
    expect(within(newServer).getByTestId("install-command").textContent).not.toContain(
      enrollment.token,
    );
    expect(newServer).toHaveTextContent(
      "The node's data-path certificate names node-9.example.com",
    );
    expect(newServer).toHaveTextContent("the script asks for the enrollment token below");
    const tokenBlock = within(panel).getByRole("region", { name: "Enrollment token" });
    expect(within(tokenBlock).getByTestId("enrollment-token")).toHaveTextContent(enrollment.token);
    // A panel with a trusted certificate pins nothing.
    expect(within(panel).queryByTestId("panel-fingerprint")).not.toBeInTheDocument();
    const installed = within(panel).getByRole("region", { name: "If halvod is already installed" });
    expect(within(installed).getByTestId("enrollment-command")).toHaveTextContent(
      enrollment.command,
    );

    await user.click(within(panel).getByRole("button", { name: "Copy the install command" }));
    expect(writeText).toHaveBeenCalledWith(install);
    expect(newServer).toHaveTextContent("Copied");
    await user.click(within(panel).getByRole("button", { name: "Copy the token" }));
    expect(writeText).toHaveBeenLastCalledWith(enrollment.token);
    await user.click(within(panel).getByRole("button", { name: "Copy the enroll command" }));
    expect(writeText).toHaveBeenLastCalledWith(enrollment.command);
    expect(installed).toHaveTextContent("Copied");

    await within(panel).findByText("Connected", {}, { timeout: 5000 });
    expect(polls).toBeGreaterThanOrEqual(2);

    // The token never reaches the query cache or a log line (negative case 4).
    expect(serializedQueryCache(queryClient)).not.toContain(enrollment.token);
    for (const spy of consoleSpies) {
      expect(JSON.stringify(spy.mock.calls)).not.toContain(enrollment.token);
    }

    await user.click(within(panel).getByRole("button", { name: "Done" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Enroll node-9" })).not.toBeInTheDocument(),
    );
    expect(document.body.textContent).not.toContain(enrollment.token);
    // The empty state's button is gone now that node-9 exists: the header's takes the focus.
    await waitFor(() => expect(screen.getByRole("button", { name: "Add a node" })).toHaveFocus());
  });

  // AC: SPEC-0001 AC-46
  it("lists nodes with their status and issues a fresh enrollment command for an existing node", async () => {
    signIn();
    const existing = makeNode({ name: "node-1", status: "offline" });
    let polls = 0;
    server.use(
      onGet("/api/application/nodes", () =>
        json({
          data: [
            existing,
            makeNode({
              id: "node_01jd0000000000000000000002",
              name: "node-2",
              status: "pending_enrollment",
              enrolled_at: null,
              last_seen_at: null,
            }),
          ],
          next_cursor: null,
        }),
      ),
      onPost("/api/application/nodes/{node_id}/enrollment-token", ({ params }) => {
        expect(params.node_id).toBe(existing.id);
        return json(
          makeEnrollment({
            token: FRESH_TOKEN,
            command: `halvod enroll --panel https://panel.example.com --token ${FRESH_TOKEN}`,
          }),
          201,
        );
      }),
      onGet("/api/application/nodes/{node_id}", () => {
        polls += 1;
        // Still online with the OLD enrollment first: that is not "connected".
        return json(
          polls < 2
            ? { ...existing, status: "online" as const }
            : { ...existing, status: "online" as const, enrolled_at: "2026-11-23T10:05:00Z" },
        );
      }),
    );
    const { user } = renderApp("/admin/nodes");

    const card = await screen.findByRole("article", { name: "node-1" });
    expect(within(card).getByText("Offline")).toBeInTheDocument();
    const pending = screen.getByRole("article", { name: "node-2" });
    expect(within(pending).getByText("Waiting for enrollment")).toBeInTheDocument();
    expect(within(pending).getByText("The daemon has not connected yet.")).toBeInTheDocument();

    const trigger = within(card).getByRole("button", { name: "New enrollment token for node-1" });
    await user.click(trigger);
    const panel = await screen.findByRole("dialog", { name: "Enroll node-1" });
    expect(panel).toHaveTextContent(FRESH_TOKEN);
    expect(panel).toHaveTextContent("Waiting for the node to connect…");
    await within(panel).findByText("Connected", {}, { timeout: 5000 });
    expect(polls).toBeGreaterThanOrEqual(2);

    await user.click(within(panel).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(document.body.textContent).not.toContain(FRESH_TOKEN));
    // The focus returns to the card's button that opened the dialog.
    await waitFor(() => expect(trigger).toHaveFocus());
  });

  // TASK-0186 AC-01 (audit J-02): a self-signed panel shows its fingerprint
  // on the node page and both commands pin it.
  it("shows the panel's self-signed fingerprint and pins it in both commands", async () => {
    signIn();
    const fp = Array.from({ length: 32 }, () => "A1").join(":");
    const existing = makeNode({
      name: "node-1",
      public_url: "https://203.0.113.20:8443",
      status: "offline",
    });
    const command = `halvod enroll --panel https://203.0.113.10 --fingerprint ${fp} --token ${FRESH_TOKEN}`;
    server.use(
      onGet("/api/application/nodes", () => json({ data: [existing], next_cursor: null })),
      onPost("/api/application/nodes/{node_id}/enrollment-token", () =>
        json(makeEnrollment({ token: FRESH_TOKEN, command, panel_fingerprint: fp }), 201),
      ),
      onGet("/api/application/nodes/{node_id}", () => json(existing)),
    );
    const { user } = renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-1" });
    await user.click(within(card).getByRole("button", { name: "New enrollment token for node-1" }));
    const panel = await screen.findByRole("dialog", { name: "Enroll node-1" });
    const pin = within(panel).getByRole("region", { name: "Panel certificate" });
    expect(within(pin).getByTestId("panel-fingerprint")).toHaveTextContent(fp);
    expect(pin).toHaveTextContent("so the node trusts only this certificate");
    expect(await within(panel).findByTestId("install-command")).toHaveTextContent(
      `--panel https://203.0.113.10 --fingerprint ${fp} --public-host 203.0.113.20`,
    );
    expect(within(panel).getByTestId("enrollment-command")).toHaveTextContent(command);
  });

  it("keeps enrollment available without permission to read update settings", async () => {
    // The panel always sends the implied read permission along (authz/admingrants.go).
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.nodes.manage", scope: { all: true, node_ids: [] } },
      { permission: "admin.nodes.read", scope: { all: true, node_ids: [] } },
    ]);
    const existing = makeNode({ name: "node-1", status: "offline" });
    const enrollment = makeEnrollment();
    const readUpdates = vi.fn(() => json(makeUpdateOverview()));
    server.use(
      onGet("/api/application/updates", readUpdates),
      onGet("/api/application/nodes", () => json({ data: [existing], next_cursor: null })),
      onPost("/api/application/nodes/{node_id}/enrollment-token", () => json(enrollment, 201)),
      onGet("/api/application/nodes/{node_id}", () => json(existing)),
    );
    const { user } = renderApp("/admin/nodes");
    const card = await screen.findByRole("article", { name: "node-1" });
    await user.click(within(card).getByRole("button", { name: "New enrollment token for node-1" }));
    const panel = await screen.findByRole("dialog", { name: "Enroll node-1" });
    expect(within(panel).getByTestId("enrollment-command")).toHaveTextContent(enrollment.command);
    expect(within(panel).queryByTestId("install-command")).not.toBeInTheDocument();
    expect(readUpdates).not.toHaveBeenCalled();
  });

  // AC: SPEC-0001 AC-46
  it("maps a duplicate name (409 conflict) to the name field", async () => {
    signIn();
    server.use(
      onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
      onPost("/api/application/nodes", () => problem("conflict")),
    );
    const { user } = renderApp("/admin/nodes");
    await user.click(await screen.findByRole("button", { name: "Add a node" }));
    await user.type(await screen.findByLabelText("Name"), "node-1");
    await user.type(screen.getByLabelText("Public URL"), "https://node-1.example.com");
    await user.click(screen.getByRole("button", { name: "Create node" }));

    await waitFor(() =>
      expect(screen.getByLabelText("Name")).toHaveAccessibleDescription(
        "A node with this name already exists.",
      ),
    );
    expect(screen.getByLabelText("Name")).toHaveFocus();
  });

  // TASK-0640 Q2: a disabled button would drop the focus to the page while the request runs.
  it("keeps the focus on the button after a failed submit and sends one request at a time", async () => {
    signIn();
    let calls = 0;
    let answer = () => {};
    const held = new Promise<void>((resolve) => {
      answer = resolve;
    });
    server.use(
      onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
      onPost("/api/application/nodes", async () => {
        calls += 1;
        await held;
        return problem("internal");
      }),
    );
    const { user } = renderApp("/admin/nodes");
    await user.click(await screen.findByRole("button", { name: "Add a node" }));
    await user.type(await screen.findByLabelText("Name"), "node-1");
    await user.type(screen.getByLabelText("Public URL"), "https://node-1.example.com");
    await user.click(screen.getByRole("button", { name: "Create node" }));

    const pending = await screen.findByRole("button", { name: "Creating…" });
    expect(pending).toHaveAttribute("aria-disabled", "true");
    expect(pending).toHaveFocus();
    await user.click(pending);
    await user.keyboard("{Enter}");
    answer();
    const button = await screen.findByRole("button", { name: "Create node" });
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(button).toHaveFocus();
    expect(calls).toBe(1);
  });

  // AC: SPEC-0001 AC-46
  it("handles a 403 from the panel even when the page is reachable (S-01)", async () => {
    signIn();
    server.use(onGet("/api/application/nodes", () => problem("forbidden")));
    renderApp("/admin/nodes");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "You do not have permission to manage nodes.",
    );
    // Nothing that needs the refused permission is offered.
    expect(screen.queryByRole("button", { name: "Add a node" })).not.toBeInTheDocument();
  });
});
