// A server with a forced outgoing IP does not move to a node whose Docker runs
// without root rights: the panel refuses it, and the form says what to do.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { makeAdminServer, makeNode } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const LOBBY = "srv_01jd0000000000000000000001";
const SURVIVAL = "srv_01jd0000000000000000000002";
const NODE_1 = "node_01jd0000000000000000000001";
const NODE_3 = "node_01jd0000000000000000000003";
const WAYS_OUT =
  "The target node cannot force the outgoing IP of this server, because its Docker runs without root rights. Turn it off in the allocations of the server, or choose another node.";

const nodes = () =>
  json({
    data: [
      makeNode(),
      makeNode({ id: "node_01jd0000000000000000000002", name: "node-2" }),
      makeNode({ id: NODE_3, name: "node-3" }),
    ],
    next_cursor: null,
  });

const refusal = (serverId: string) => () =>
  problem("validation_failed", {
    errors: [{ pointer: "/force_outgoing_ip", code: "validation_failed" }],
    detail: `Server ${serverId} has a forced outgoing IP.`,
  });

describe("a server with a forced outgoing IP and a rootless target node", () => {
  // Task: TASK-0731 AC-02
  it("says what to do", async () => {
    signIn();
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
      onGet("/api/application/nodes", nodes),
      onPost("/api/application/servers/{server_id}/transfer", refusal(LOBBY)),
    );
    const { user } = renderApp(`/servers/${LOBBY}/settings`);
    const section = await screen.findByRole("region", { name: "Transfer" });
    await user.click(await within(section).findByRole("button", { name: "Move to another node" }));
    const dialog = await screen.findByRole("dialog");
    const target = within(dialog).getByRole("combobox", { name: "Target node" });
    await user.selectOptions(target, await within(target).findByRole("option", { name: "node-3" }));
    await user.click(within(dialog).getByRole("button", { name: "Start transfer" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent(WAYS_OUT);
    expect(alert).not.toHaveTextContent("Lobby");
  });

  // Task: TASK-0731 AC-02
  it.each([
    ["en", "Target node", "Start the transfers", WAYS_OUT],
    [
      "de",
      "Zielknoten",
      "Übertragungen starten",
      "Der Zielknoten kann die ausgehende IP dieses Servers nicht erzwingen, weil sein Docker ohne Root-Rechte läuft. Schalten Sie das in der Port-Zuweisung des Servers aus, oder wählen Sie einen anderen Knoten.",
    ],
  ] as const)("names the server of several ones in %s", async (locale, label, start, text) => {
    signIn();
    const listed = [
      { id: LOBBY, name: "Lobby" },
      { id: SURVIVAL, name: "Survival <b>EU</b>" },
    ].map((server) => ({
      ...server,
      node_id: NODE_1,
      owner_id: "usr_01jd0000000000000000000001",
      external_id: null,
      primary_allocation: null,
      runtime_state: "offline" as const,
      suspended: false,
      deletion_state: null,
    }));
    network.use(
      onGet("/api/application/nodes", nodes),
      onGet("/api/application/servers", () => json({ data: listed, next_cursor: null })),
      onPost("/api/application/transfers/batch", refusal(SURVIVAL)),
    );
    const { user } = renderApp("/admin/transfers/new", { locale });
    await user.click(await screen.findByRole("checkbox", { name: /^Lobby/ }));
    await user.click(screen.getByRole("checkbox", { name: /^Survival/ }));
    const target = screen.getByRole("combobox", { name: label });
    await waitFor(() => expect(target).toBeEnabled());
    await user.selectOptions(target, NODE_3);
    await user.click(screen.getByRole("button", { name: start }));
    expect(await screen.findByRole("alert")).toHaveTextContent(`Survival <b>EU</b>: ${text}`);
  });
});
