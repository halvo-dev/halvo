// TASK-0596 (F2-AO-04): the node's addresses are suggestions for new ports; the
// text stays free, and an address that already has ports says so.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { parseAddresses } from "@/features/nodes/node-addresses-form";
import type { Node, Schemas } from "@/lib/api";
import { makeAllocation, makeResourceNode } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const ID = "node_01jd0000000000000000000001";
const PORTS = `/admin/nodes/${ID}/allocations`;

function serve(node: Partial<Node>) {
  const bodies: Schemas["AllocationCreateRequest"][] = [];
  const all = [25565, 25566, 25567].map((port, index) =>
    makeAllocation({
      id: `alloc_01jd000000000000000000000${index + 1}`,
      ip: index === 2 ? "203.0.113.6" : "203.0.113.5",
      port,
    }),
  );
  signIn();
  network.use(
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode({ id: ID, ...node }))),
    // Two pages: the count has to follow the cursor.
    onGet("/api/application/nodes/{node_id}/allocations", ({ request }) => {
      const params = new URL(request.url).searchParams;
      const ip = params.get("ip");
      const matching = ip === null ? all : all.filter((entry) => entry.ip === ip);
      return params.get("cursor") === null
        ? json({ data: matching.slice(0, 1), next_cursor: matching.length > 1 ? "2" : null })
        : json({ data: matching.slice(1), next_cursor: null });
    }),
    onPost("/api/application/nodes/{node_id}/allocations", async ({ request }) => {
      bodies.push(await request.json());
      return json({ created: 1, skipped: 0 }, 201);
    }),
  );
  return bodies;
}

const REPORTED: Partial<Node> = {
  interface_addresses: [
    { interface: "eth0", address: "203.0.113.5" },
    { interface: "eth0", address: "2001:db8::5" },
  ],
  advertised_ips: ["198.51.100.7"],
};

async function openDialog() {
  const { user } = renderApp(PORTS);
  await user.click(await screen.findByRole("button", { name: "Create ports" }));
  const dialog = within(await screen.findByRole("dialog"));
  return { user, dialog };
}

describe("the address of new ports", () => {
  it("offers the reported and added addresses and marks the ones with ports", async () => {
    const bodies = serve(REPORTED);
    const { user, dialog } = await openDialog();
    const field = dialog.getByRole("combobox", { name: "Address, CIDR or hostname" });
    await user.click(dialog.getByRole("button", { name: "Show the addresses of the node" }));
    const list = await screen.findByRole("listbox");
    await waitFor(() =>
      expect(
        within(list)
          .getAllByRole("option")
          .map((option) => option.textContent),
      ).toEqual([
        "203.0.113.5eth0already has 2 ports",
        "2001:db8::5eth0",
        "198.51.100.7added by hand",
      ]),
    );
    await user.click(within(list).getByRole("option", { name: /203\.0\.113\.5/ }));
    expect(field).toHaveValue("203.0.113.5");
    expect(field).toHaveAccessibleDescription(/203\.0\.113\.5: already has 2 ports/);
    await user.type(dialog.getByLabelText("Ports"), "25600");
    await user.click(dialog.getByRole("button", { name: "Create ports" }));
    await waitFor(() =>
      expect(bodies).toEqual([{ ip: "203.0.113.5", ports: ["25600"], alias: null }]),
    );
  });

  it("chooses with the keyboard and leaves free text alone", async () => {
    const bodies = serve(REPORTED);
    const { user, dialog } = await openDialog();
    const field = dialog.getByRole("combobox", { name: "Address, CIDR or hostname" });
    await user.click(field);
    await user.keyboard("2001{ArrowDown}{Enter}");
    expect(field).toHaveValue("2001:db8::5");
    // Choosing does not send the form.
    expect(bodies).toEqual([]);
    await user.clear(field);
    await user.type(field, "play.example.com");
    await user.type(dialog.getByLabelText("Ports"), "25600{Enter}");
    await waitFor(() =>
      expect(bodies).toEqual([{ ip: "play.example.com", ports: ["25600"], alias: null }]),
    );
  });

  it("stays a plain field on a node that does not report its addresses", async () => {
    serve({});
    const { dialog } = await openDialog();
    const field = dialog.getByLabelText("Address, CIDR or hostname");
    expect(field).toHaveAccessibleDescription(/does not report its addresses yet; type one/);
    expect(dialog.queryByRole("button", { name: "Show the addresses of the node" })).toBeNull();
  });
});

describe("further addresses of a node", () => {
  it("accepts literal addresses others can reach, each once", () => {
    expect(parseAddresses("198.51.100.7\n2001:DB8:0::7")).toEqual({
      ips: ["198.51.100.7", "2001:db8::7"],
    });
    expect(parseAddresses("nat.example.com").problem?.kind).toBe("invalid");
    expect(parseAddresses("127.0.0.1").problem?.kind).toBe("refused");
    expect(parseAddresses("0.0.0.0").problem?.kind).toBe("refused");
    expect(parseAddresses("198.51.100.7 198.51.100.7").problem?.kind).toBe("duplicate");
    const many = Array.from({ length: 33 }, (_, index) => `198.51.100.${index + 1}`).join(",");
    expect(parseAddresses(many).problem?.kind).toBe("too_many");
  });

  it("saves the list and shows a refused address at the field", async () => {
    serve(REPORTED);
    const bodies: Schemas["NodeSettingsUpdate"][] = [];
    network.use(
      onPatch("/api/application/nodes/{node_id}", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        return bodies.length === 1
          ? problem("validation_failed", {
              errors: [{ pointer: "/advertised_ips/1", code: "validation_failed" }],
            })
          : json(makeResourceNode({ id: ID, advertised_ips: body.advertised_ips ?? [] }));
      }),
    );
    const { user } = renderApp(`/admin/nodes/${ID}?tab=settings`);
    const form = within(await screen.findByRole("region", { name: "Further addresses" }));
    const field = form.getByLabelText("Further addresses");
    expect(field).toHaveValue("198.51.100.7");
    expect(form.getByText(/Reported by the node:/)).toHaveTextContent("203.0.113.5, 2001:db8::5");
    await user.type(field, "{Enter}198.51.100.8");
    await user.click(form.getByRole("button", { name: "Save addresses" }));
    expect(await form.findByText(/^198\.51\.100\.8 cannot be used/)).toBeInTheDocument();
    expect(field).toHaveFocus();
    await user.clear(field);
    await user.click(form.getByRole("button", { name: "Save addresses" }));
    expect(await form.findByText("The addresses were saved.")).toBeInTheDocument();
    expect(bodies[1]?.advertised_ips).toEqual([]);
  });
});
