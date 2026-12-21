// TASK-0593 AC-01 (allocations): show_port and is_locked edit per port, and a
// bulk address change shows its diff before it is applied; a blocked preview
// cannot be applied, and the panel's refusals keep the dialog open.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { canonicalIp, previewIpChange } from "@/features/allocations/ports";
import type { Allocation, Schemas } from "@/lib/api";
import { makeAllocation, makeResourceNode } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const NODE_ID = "node_01jd0000000000000000000001";
const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/admin/nodes/${NODE_ID}/allocations`;

const free25566 = makeAllocation({ id: "alloc_01jd0000000000000000000002", port: 25566 });
const free25567 = makeAllocation({ id: "alloc_01jd0000000000000000000003", port: 25567 });
const assigned = makeAllocation({
  server_id: SERVER_ID,
  server_name: "Lobby",
  primary: true,
  is_locked: true,
  show_port: false,
});

function serve(allocations: Allocation[]) {
  network.use(
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
    onGet("/api/application/nodes/{node_id}/allocations", ({ request }) => {
      const ip = new URL(request.url).searchParams.get("ip");
      return json({
        data: ip === null ? allocations : allocations.filter((a) => a.ip === ip),
        next_cursor: null,
      });
    }),
  );
}

describe("bulk address helpers (TASK-0593 AC-01)", () => {
  it("accepts only literal addresses and compresses IPv6", () => {
    expect(canonicalIp(" 203.0.113.9 ")).toBe("203.0.113.9");
    expect(canonicalIp("2001:DB8:0:0::9")).toBe("2001:db8::9");
    expect(canonicalIp("::ffff:192.0.2.1")).toBe("::ffff:192.0.2.1");
    expect(canonicalIp("203.0.113.256")).toBeUndefined();
    expect(canonicalIp("203.0.113.0/24")).toBeUndefined();
    expect(canonicalIp("01.2.3.4")).toBeUndefined();
    expect(canonicalIp("fe80::1%eth0")).toBeUndefined();
    expect(canonicalIp("node.example.com")).toBeUndefined();
    expect(canonicalIp("")).toBeUndefined();
  });

  it("previews moves, ports in use and ports that exist on the target", () => {
    const target = makeAllocation({
      id: "alloc_01jd0000000000000000000009",
      ip: "203.0.113.7",
      port: 25567,
    });
    const preview = previewIpChange([free25567, assigned, free25566], [target], "203.0.113.7");
    expect(preview.rows.map((row) => [row.allocation.port, row.kind])).toEqual([
      [25565, "in_use"],
      [25566, "move"],
      [25567, "conflict"],
    ]);
    expect(preview).toMatchObject({ moves: 1, blocked: 2 });
  });
});

describe("port flags (TASK-0593 AC-01)", () => {
  it("shows the flags and sends only the changed ones with the alias", async () => {
    signIn();
    serve([assigned, free25566]);
    const bodies: Schemas["AllocationUpdateRequest"][] = [];
    network.use(
      onPatch(
        "/api/application/nodes/{node_id}/allocations/{allocation_id}",
        async ({ request }) => {
          const body = await request.json();
          bodies.push(body);
          return json({ ...free25566, ...body });
        },
      ),
    );
    const { user } = renderApp(PAGE);
    const table = await screen.findByRole("table", { name: "Ports of node-1" });
    const lockedRow = within(table).getByRole("rowheader", { name: /:25565/ });
    expect(within(lockedRow).getByText("Locked")).toBeInTheDocument();
    expect(within(lockedRow).getByText("Port hidden")).toBeInTheDocument();

    await user.click(within(table).getByRole("button", { name: "Actions for 203.0.113.5:25566" }));
    await user.click(await screen.findByRole("menuitem", { name: "Edit port" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit 203.0.113.5:25566" });
    const show = within(dialog).getByRole("checkbox", { name: "Show the port in the address" });
    expect(show).toBeChecked();
    expect(show).toHaveAccessibleDescription(/always uses its default port/);
    const lock = within(dialog).getByRole("checkbox", { name: "Locked" });
    expect(lock).not.toBeChecked();
    expect(lock).toHaveAccessibleDescription(
      "Only an admin can remove a locked port from its server.",
    );
    await user.click(lock);
    await user.click(within(dialog).getByRole("button", { name: "Save port" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    // The alias is always sent (the contract requires it); show_port did not change.
    expect(bodies).toEqual([{ alias: free25566.alias, is_locked: true }]);
  });
});

describe("bulk address change (TASK-0593 AC-01)", () => {
  it("shows the diff before applying and announces the result", async () => {
    signIn();
    serve([free25566, free25567]);
    const bodies: Schemas["AllocationBulkIPUpdate"][] = [];
    network.use(
      onPatch("/api/application/nodes/{node_id}/allocations/ip", async ({ request }) => {
        bodies.push(await request.json());
        return json({ updated: 2 });
      }),
    );
    const { user } = renderApp(PAGE);
    await screen.findByRole("table", { name: "Ports of node-1" });
    await user.click(screen.getByRole("button", { name: "Change the address 203.0.113.5" }));
    const dialog = await screen.findByRole("dialog", { name: "Change the address 203.0.113.5" });
    const input = within(dialog).getByLabelText("New address");

    // Client checks: not an address, the same address.
    await user.type(input, "node.example.com");
    await user.click(within(dialog).getByRole("button", { name: "Show preview" }));
    expect(input).toHaveAccessibleDescription(/Enter an IPv4 or IPv6 address/);
    expect(input).toHaveFocus();
    await user.clear(input);
    await user.type(input, "203.0.113.5");
    await user.click(within(dialog).getByRole("button", { name: "Show preview" }));
    expect(input).toHaveAccessibleDescription("Enter an address other than 203.0.113.5.");
    expect(bodies).toHaveLength(0);

    await user.clear(input);
    await user.type(input, "203.0.113.7");
    await user.click(within(dialog).getByRole("button", { name: "Show preview" }));
    expect(
      await within(dialog).findByText("2 ports move from 203.0.113.5 to 203.0.113.7."),
    ).toBeInTheDocument();
    // The input is gone with the preview: the focus moves to its heading, not to the page.
    expect(within(dialog).getByRole("heading", { name: "Preview" })).toHaveFocus();
    const rows = within(dialog).getAllByRole("listitem");
    expect(rows.map((row) => row.textContent)).toEqual([
      "203.0.113.5:25566becomes203.0.113.7:25566",
      "203.0.113.5:25567becomes203.0.113.7:25567",
    ]);
    // Nothing is sent before the confirmation.
    expect(bodies).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Change address" }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(bodies).toEqual([{ old_ip: "203.0.113.5", new_ip: "203.0.113.7" }]);
    expect(
      await screen.findByText("Ports moved from 203.0.113.5 to 203.0.113.7: 2."),
    ).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Ports" })).toHaveFocus();
  });

  it("blocks a preview with ports in use or taken on the target", async () => {
    signIn();
    const taken = makeAllocation({
      id: "alloc_01jd0000000000000000000009",
      ip: "203.0.113.7",
      port: 25567,
    });
    serve([assigned, free25566, free25567, taken]);
    const { user } = renderApp(PAGE);
    await screen.findByRole("table", { name: "Ports of node-1" });
    await user.click(screen.getByRole("button", { name: "Change the address 203.0.113.5" }));
    const dialog = await screen.findByRole("dialog", { name: "Change the address 203.0.113.5" });
    await user.type(within(dialog).getByLabelText("New address"), "203.0.113.7");
    await user.click(within(dialog).getByRole("button", { name: "Show preview" }));
    expect(await within(dialog).findByText("2 ports block the change")).toBeInTheDocument();
    expect(within(dialog).getByText("In use by Lobby")).toBeInTheDocument();
    expect(within(dialog).getByText("Already exists")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Change address" })).toBeDisabled();
    await user.click(within(dialog).getByRole("button", { name: "Back" }));
    await waitFor(() => expect(within(dialog).getByLabelText("New address")).toHaveFocus());
  });

  it("keeps the dialog open when the panel refuses the change", async () => {
    signIn();
    serve([free25566]);
    network.use(
      onPatch("/api/application/nodes/{node_id}/allocations/ip", () =>
        problem("allocation_conflict"),
      ),
    );
    const { user } = renderApp(PAGE);
    await screen.findByRole("table", { name: "Ports of node-1" });
    await user.click(screen.getByRole("button", { name: "Change the address 203.0.113.5" }));
    const dialog = await screen.findByRole("dialog", { name: "Change the address 203.0.113.5" });
    await user.type(within(dialog).getByLabelText("New address"), "198.51.100.4");
    await user.click(within(dialog).getByRole("button", { name: "Show preview" }));
    await user.click(await within(dialog).findByRole("button", { name: "Change address" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      /198\.51\.100\.4 collides with an existing port, a wildcard address or the macvlan pool\. Nothing was changed\./,
    );
  });
});
