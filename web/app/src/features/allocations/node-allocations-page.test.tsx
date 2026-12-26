// SPEC-0005 AC-32 (node ports) with the P-09 layout: a table grouped by
// address, bulk selection with a sticky bar, "Ports anlegen" in a dialog and
// the owner range card with its bar.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { groupByAddress, parsePorts, rangeUsage } from "@/features/allocations/ports";
import type { Allocation, Schemas } from "@/lib/api";
import { makeAllocation, makeResourceNode } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const NODE_ID = "node_01jd0000000000000000000001";
const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/admin/nodes/${NODE_ID}/allocations`;

const seed: Allocation[] = [
  makeAllocation({
    server_id: SERVER_ID,
    server_name: "Lobby",
    held_by_server_id: SERVER_ID,
    primary: true,
    notes: "Java Edition",
  }),
  makeAllocation({ id: "alloc_01jd0000000000000000000002", port: 25566, alias: "<b>x</b>" }),
  makeAllocation({ id: "alloc_01jd0000000000000000000003", port: 25567 }),
  makeAllocation({
    id: "alloc_01jd0000000000000000000004",
    ip: "2001:db8::5",
    port: 25565,
    alias: null,
  }),
];

function serveNode(
  allocations: Allocation[] = seed,
  node: Parameters<typeof makeResourceNode>[0] = {},
) {
  network.use(
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode(node))),
    onGet("/api/application/nodes/{node_id}/allocations", ({ request }) => {
      const assigned = new URL(request.url).searchParams.get("assigned");
      return json({
        data: assigned === "false" ? allocations.filter((a) => a.server_id === null) : allocations,
        next_cursor: null,
      });
    }),
  );
}

describe("ports helpers (D3, D8)", () => {
  // AC: SPEC-0005 AC-32
  it("parses port lists and ranges", () => {
    expect(parsePorts("25565, 25570-25580 30000")).toEqual({
      entries: ["25565", "25570-25580", "30000"],
      invalid: [],
    });
    expect(parsePorts("80 25565-27000").invalid).toEqual(["80", "25565-27000"]);
  });

  // AC: SPEC-0005 AC-32
  it("groups by address and counts the range per port number", () => {
    const groups = groupByAddress(seed);
    expect(groups.map((g) => [g.ip, g.allocations.length, g.assigned])).toEqual([
      ["203.0.113.5", 3, 1],
      ["2001:db8::5", 1, 0],
    ]);
    // 25565 is assigned on one address and free on another: it counts as taken.
    expect(rangeUsage({ port_start: 25565, port_end: 25574 }, seed)).toEqual({
      span: 10,
      assigned: 1,
      free: 2,
    });
  });
});

describe("/admin/nodes/$nodeId/allocations (§ Behavior 1, AC-32, P-09)", () => {
  // AC: SPEC-0005 AC-32
  it("shows one table grouped by address with assignment, bound state and notes", async () => {
    signIn();
    serveNode();
    const { user } = renderApp(PAGE);
    // TASK-0640 Q2: the ports are a tab of the node's page, under the node's own heading.
    expect(await screen.findByRole("heading", { level: 1, name: "node-1" })).toBeVisible();
    expect(screen.getByRole("tab", { name: "Ports" })).toHaveAttribute("aria-selected", "true");
    const table = await screen.findByRole("table", { name: "Ports of node-1" });
    const groups = within(table).getAllByRole("rowgroup").slice(1);
    expect(groups).toHaveLength(2);
    expect(
      within(groups[0] as HTMLElement).getByRole("rowheader", { name: /ports, 1 assigned/ }),
    ).toHaveTextContent(/^203\.0\.113\.53 ports, 1 assigned/);
    expect(within(table).getByText("<b>x</b>")).toBeInTheDocument();
    expect(within(table).getByText("Java Edition")).toBeInTheDocument();
    expect(within(table).getByRole("link", { name: "Lobby" })).toBeInTheDocument();
    expect(within(table).getByText("Primary of")).toBeInTheDocument();
    expect(within(table).getByText("Bound")).toBeInTheDocument();
    // An assigned port can be neither selected nor deleted.
    expect(within(table).queryByRole("checkbox", { name: "Select 203.0.113.5:25565" })).toBeNull();
    // Task: TASK-0314 AC-03 (row actions live in the row menu)
    await user.click(within(table).getByRole("button", { name: "Actions for 203.0.113.5:25565" }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getByRole("menuitem", { name: "Edit port" })).toBeInTheDocument();
    expect(within(menu).queryByRole("menuitem", { name: "Delete" })).toBeNull();
    await user.keyboard("{Escape}");
  });

  // AC: SPEC-0005 AC-32
  it("bulk-selects free ports with a sticky bar and maps the in-use error", async () => {
    signIn();
    serveNode();
    const bodies: Schemas["AllocationBulkDeleteRequest"][] = [];
    network.use(
      onPost("/api/application/nodes/{node_id}/allocations/delete", async ({ request }) => {
        bodies.push(await request.json());
        return problem("allocation_in_use");
      }),
    );
    const { user } = renderApp(PAGE);
    const table = await screen.findByRole("table", { name: "Ports of node-1" });
    expect(screen.queryByRole("button", { name: /Delete \d+ selected/ })).toBeNull();
    await user.click(within(table).getByRole("checkbox", { name: "Select 203.0.113.5:25566" }));
    expect(screen.getByText("1 port selected")).toBeInTheDocument();
    await user.click(within(table).getByRole("checkbox", { name: "Select all free ports shown" }));
    expect(screen.getByText("3 ports selected")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete 3 selected" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete 3 ports?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(/Nothing was deleted\./);
    expect(bodies[0]?.ids).toHaveLength(3);
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Clear selection" }));
    expect(screen.queryByText(/selected/)).toBeNull();
    expect(screen.getByRole("heading", { level: 2, name: "Ports" })).toHaveFocus();
  });

  // TASK-0640 Q2: the row that opened the dialog is gone, the focus stays in the list.
  it("moves the focus to the next port after a deletion and back to the menu after a cancel", async () => {
    signIn();
    let ports = seed;
    const deletes: string[] = [];
    network.use(
      onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: ports, next_cursor: null }),
      ),
      onDelete("/api/application/nodes/{node_id}/allocations/{allocation_id}", ({ params }) => {
        deletes.push(String(params.allocation_id));
        ports = ports.filter((port) => port.id !== params.allocation_id);
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(PAGE);
    const open = async (address: string) => {
      const menu = await screen.findByRole("button", { name: `Actions for ${address}` });
      await user.click(menu);
      await user.click(await screen.findByRole("menuitem", { name: "Delete" }));
      return { menu, dialog: await screen.findByRole("alertdialog") };
    };
    const first = await open("203.0.113.5:25566");
    await user.click(within(first.dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(first.menu).toHaveFocus());
    expect(deletes).toEqual([]);

    const second = await open("203.0.113.5:25566");
    await user.click(within(second.dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(second.menu).not.toBeInTheDocument());
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Actions for 203.0.113.5:25567" })).toHaveFocus(),
    );
    expect(deletes).toEqual(["alloc_01jd0000000000000000000002"]);
  });

  // AC: SPEC-0005 AC-32
  it("shows the in-use answer when a stale page deletes a port assigned meanwhile", async () => {
    signIn();
    serveNode();
    let deletes = 0;
    network.use(
      onDelete("/api/application/nodes/{node_id}/allocations/{allocation_id}", () => {
        deletes += 1;
        return problem("allocation_in_use");
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Actions for 203.0.113.5:25566" }));
    await user.click(await screen.findByRole("menuitem", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete 203.0.113.5:25566?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The port is assigned to a server or still bound by a running container.",
    );
    expect(deletes).toBe(1);
  });

  // AC: SPEC-0005 AC-32
  it("filters and offers a reset when nothing matches", async () => {
    signIn();
    serveNode();
    const { user } = renderApp(PAGE);
    await screen.findByRole("table", { name: "Ports of node-1" });
    // Task: TASK-0314 AC-03 (a select filter applies at once)
    await user.selectOptions(screen.getByLabelText("Show"), "free");
    await waitFor(() =>
      expect(
        within(screen.getByRole("table", { name: "Ports of node-1" })).queryByText("Lobby"),
      ).toBeNull(),
    );
    network.use(
      onGet("/api/application/nodes/{node_id}/allocations", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    await user.type(screen.getByLabelText("Port"), "30000");
    await user.click(screen.getByRole("button", { name: "Search" }));
    expect(await screen.findByText("No port matches the filter")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reset filters" })).toBeEnabled();
  });

  // AC: SPEC-0005 AC-32
  it("shows the empty state without ports", async () => {
    signIn();
    serveNode([]);
    renderApp(PAGE);
    expect(await screen.findByText("No ports yet")).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-32
  it("shows a load error with a retry", async () => {
    signIn();
    serveNode(seed, { auto_allocation: { enabled: true, port_start: 25565, port_end: 25664 } });
    network.use(onGet("/api/application/nodes/{node_id}/allocations", () => problem("internal")));
    renderApp(PAGE);
    expect(await screen.findByText("The ports could not be loaded")).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Try again" }).length).toBeGreaterThan(0);
    // TASK-0640 Q2: the range is known, how much of it is taken is not; unknown is never zero.
    const range = await screen.findByRole("region", { name: "Automatic range for owners" });
    expect(range).toHaveTextContent("25565–25664");
    expect(range).toHaveTextContent("taken is unknown");
    expect(range).not.toHaveTextContent("0 of 100");
    expect(range).not.toHaveTextContent("Not created yet");
  });

  // AC: SPEC-0005 AC-32
  it("creates in a dialog with pointer mapping, the wildcard conflict and the result", async () => {
    signIn();
    serveNode();
    const answers = [
      () =>
        problem("validation_failed", {
          errors: [{ pointer: "/ports/1", code: "validation_failed" }],
        }),
      () => problem("allocation_conflict"),
      () => json({ created: 10, skipped: 1 }, 201),
    ];
    const bodies: Schemas["AllocationCreateRequest"][] = [];
    network.use(
      onPost("/api/application/nodes/{node_id}/allocations", async ({ request }) => {
        bodies.push(await request.json());
        const answer = answers[Math.min(bodies.length, answers.length) - 1];
        return answer === undefined ? problem("internal") : answer();
      }),
    );
    const { user } = renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Create ports" }));
    const dialog = await screen.findByRole("dialog", { name: "Create ports on node-1" });
    const form = within(dialog).getByRole("form", { name: "Create ports" });
    await user.type(within(form).getByLabelText("Address, CIDR or hostname"), "203.0.113.0/28");
    await user.type(within(form).getByLabelText("Ports"), "25565, 8443");
    await user.click(within(dialog).getByRole("button", { name: "Create ports" }));
    const ports = within(form).getByLabelText("Ports");
    await waitFor(() => expect(ports).toHaveAttribute("aria-invalid", "true"));
    expect(ports).toHaveAccessibleDescription(/daemon and SFTP ports are not allowed/);
    expect(ports).toHaveFocus();
    expect(bodies[0]).toEqual({ ip: "203.0.113.0/28", ports: ["25565", "8443"], alias: null });

    // Enter in a field submits natively.
    await user.type(ports, "{Enter}");
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(/wildcard address/);
    // TASK-0640 Q2: the button is not disabled while it runs, so a failure leaves the focus on it.
    const submit = within(dialog).getByRole("button", { name: "Create ports" });
    submit.focus();
    answers.splice(2, 0, () => problem("internal"));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(bodies).toHaveLength(3));
    expect(await within(dialog).findByRole("alert")).not.toHaveTextContent(/wildcard address/);
    expect(submit).toHaveFocus();
    await user.click(submit);
    expect(
      await screen.findByText("Ports created: 10. Skipped because they already existed: 1."),
    ).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  // AC: SPEC-0005 AC-32
  it("shows the owner range as a bar and saves it with bound checks", async () => {
    signIn();
    serveNode(seed, { auto_allocation: { enabled: true, port_start: 25565, port_end: 25664 } });
    const bodies: Schemas["NodeSettingsUpdate"][] = [];
    network.use(
      onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
        bodies.push(await request.json());
        return json(makeResourceNode());
      }),
    );
    const { user } = renderApp(PAGE);
    const range = await screen.findByRole("region", { name: "Automatic range for owners" });
    expect(
      await within(range).findByText(/1 of 100 port numbers in the range are taken\./),
    ).toBeInTheDocument();
    expect(within(range).getByText("Owners can add ports")).toBeInTheDocument();
    const last = within(range).getByLabelText("Last port");
    await user.clear(last);
    await user.type(last, "40000");
    await user.click(within(range).getByRole("button", { name: "Save range" }));
    expect(last).toHaveAttribute("aria-invalid", "true");
    expect(bodies).toHaveLength(0);
    await user.clear(last);
    await user.type(last, "25600");
    await user.click(within(range).getByRole("button", { name: "Save range" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.auto_allocation).toEqual({
      enabled: true,
      port_start: 25565,
      port_end: 25600,
    });
  });
});
