// TASK-0725: the page of a node whose Docker runs rootless says so and what its
// servers cannot use; it says nothing for a node that has not reported it.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { NODE_ROOTLESS_URL } from "@/features/nodes/node-rootless";
import type { Node, NodeCheck } from "@/lib/api";
import { makeResourceNode } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

const NODE = "node_01jd0000000000000000000001";
const POOL = {
  subnet: "192.168.10.0/24",
  gateway: "192.168.10.1",
  ip_range: "192.168.10.128/25",
};

// What the two checks say about a Docker that runs as root, and a rootless one.
const PROXY = {
  en: 'The userland proxy is on, which slows down game traffic. Set "userland-proxy": false in /etc/docker/daemon.json.',
  de: 'Der Userland-Proxy ist an und bremst den Spielverkehr. Setzen Sie "userland-proxy": false in /etc/docker/daemon.json.',
};
const PROXY_ROOTLESS = {
  en: 'The userland proxy is on, which slows down game traffic. Set "userland-proxy": false in the daemon.json of the rootless Docker. Run halvod doctor on the node to see where it is.',
  de: 'Der Userland-Proxy ist an und bremst den Spielverkehr. Setzen Sie "userland-proxy": false in der daemon.json des rootless Docker. Führen Sie halvod doctor auf dem Knoten aus, um zu sehen, wo sie liegt.',
};
const FIREWALL = {
  en: "No active ufw or firewalld blocks the daemon's ports. Game ports published by Docker bypass ufw.",
  de: "Kein aktives ufw oder firewalld blockiert die Ports des Daemons. Von Docker veröffentlichte Spiel-Ports umgehen ufw.",
};
const FIREWALL_ROOTLESS = {
  en: "No active ufw or firewalld blocks the daemon's ports. An active one also filters the game ports of a rootless Docker: allow the ports of your servers in it.",
  de: "Kein aktives ufw oder firewalld blockiert die Ports des Daemons. Ein aktives filtert auch die Spiel-Ports eines rootless Docker: Geben Sie die Ports Ihrer Server darin frei.",
};

function serve(
  mode: NonNullable<Node["docker_mode"]> | null | "absent",
  macvlan: typeof POOL | null = null,
  checks?: NodeCheck[],
) {
  const node = makeResourceNode({
    ...(mode === "absent" ? {} : { docker_mode: mode }),
    ...(checks === undefined ? {} : { checks }),
  });
  const settings = node.settings ?? {
    disk_overallocation_percent: 0,
    memory_overallocation_percent: 0,
    reserved_shared_cores: 1,
    memory_reserve_mib: 1024,
  };
  network.use(
    onGet("/api/application/nodes/{node_id}", () =>
      json({ ...node, settings: { ...settings, macvlan } }),
    ),
    onGet("/api/application/activity", () => json({ data: [], next_cursor: null })),
  );
  serveAdminServers([]);
}

const callout = (container: HTMLElement) =>
  container.querySelector<HTMLElement>('[data-slot="callout"][data-docker-mode="rootless"]');

const fact = (container: HTMLElement) =>
  within(container.querySelector("[data-node-details]") as HTMLElement).queryByText("Docker", {
    selector: "dt",
  })?.nextElementSibling;

describe("the Docker mode of a node (TASK-0725)", () => {
  // Task: TASK-0725 AC-02
  it("names what the servers of a rootless node cannot use", async () => {
    signIn();
    serve("rootless");
    const { container } = renderApp(`/admin/nodes/${NODE}`);
    expect(
      await screen.findByText("Docker runs without root rights on this node (rootless)"),
    ).toBeVisible();
    const notice = callout(container) as HTMLElement;
    expect(notice).toHaveTextContent(
      "Servers on this node cannot use macvlan, the host network, custom networks or a forced outgoing IP.",
    );
    expect(
      within(notice).getByRole("link", { name: /What is different with rootless Docker/ }),
    ).toHaveAttribute("href", NODE_ROOTLESS_URL);
    expect(fact(container)).toHaveTextContent("Runs without root rights (rootless)");
  });

  // Task: TASK-0725 AC-02
  it("says it in German", async () => {
    signIn();
    serve("rootless");
    const { container } = renderApp(`/admin/nodes/${NODE}`, { locale: "de" });
    expect(
      await screen.findByText("Docker läuft auf diesem Knoten ohne Root-Rechte (rootless)"),
    ).toBeVisible();
    expect(callout(container)).toHaveTextContent(
      "Server auf diesem Knoten können weder Macvlan noch das Host-Netzwerk, eigene Docker-Netzwerke oder eine erzwungene ausgehende IP nutzen.",
    );
    expect(fact(container)).toHaveTextContent("Läuft ohne Root-Rechte (rootless)");
  });

  // Task: TASK-0725 AC-02
  it("only states the fact for a Docker that runs as root", async () => {
    signIn();
    serve("root");
    const { container } = renderApp(`/admin/nodes/${NODE}`);
    expect(
      await screen.findByText("Docker userland proxy", { selector: "dt" }),
    ).toBeInTheDocument();
    expect(fact(container)).toHaveTextContent("Runs as root");
    expect(callout(container)).toBeNull();
  });

  // Task: TASK-0725 AC-02
  it.each([null, "absent"] as const)("says nothing when the mode is %s", async (mode) => {
    signIn();
    serve(mode);
    const { container } = renderApp(`/admin/nodes/${NODE}`);
    expect(
      await screen.findByText("Docker userland proxy", { selector: "dt" }),
    ).toBeInTheDocument();
    expect(fact(container)).toBeUndefined();
    expect(callout(container)).toBeNull();
    expect(screen.queryByText(/rootless|root rights/)).toBeNull();
  });

  // Task: TASK-0725 AC-02
  it("explains on the Ports tab why a rootless node has no macvlan pool", async () => {
    signIn();
    serve("rootless");
    renderApp(`/admin/nodes/${NODE}?tab=ports`);
    const section = await screen.findByRole("region", { name: "Macvlan network" });
    expect(section).toHaveTextContent(
      "Macvlan is not available on this node, because its Docker runs without root rights.",
    );
    // The parent interface would keep the daemon from starting.
    expect(section).not.toHaveTextContent("parent interface");
    expect(screen.queryByRole("form", { name: "Macvlan pool" })).toBeNull();
  });

  // Task: TASK-0725 AC-02
  it("keeps the form of a stored pool, so that it can be removed", async () => {
    signIn();
    serve("rootless", POOL);
    renderApp(`/admin/nodes/${NODE}?tab=ports`);
    const form = await screen.findByRole("form", { name: "Macvlan pool" });
    expect(within(form).getByRole("button", { name: "Remove the pool" })).toBeEnabled();
    expect(screen.getByRole("region", { name: "Macvlan network" })).toHaveTextContent(
      "Macvlan is not available on this node",
    );
  });

  // Task: TASK-0731 AC-03
  it.each([
    ["en", "rootless", PROXY_ROOTLESS.en, FIREWALL_ROOTLESS.en],
    ["de", "rootless", PROXY_ROOTLESS.de, FIREWALL_ROOTLESS.de],
    ["en", "root", PROXY.en, FIREWALL.en],
    ["de", "root", PROXY.de, FIREWALL.de],
    ["en", null, PROXY.en, FIREWALL.en],
    ["en", "absent", PROXY.en, FIREWALL.en],
  ] as const)(
    "says in %s what the checks mean for the mode %s",
    async (locale, mode, proxy, firewall) => {
      signIn();
      serve(mode, null, [
        { id: "userland_proxy", status: "warning" },
        { id: "firewall", status: "ok" },
      ]);
      const { user } = renderApp(`/admin/nodes/${NODE}`, { locale });
      expect(await screen.findByText(proxy)).toBeVisible();
      await user.click(
        screen.getByText(locale === "de" ? /Prüfung.* ohne Befund/ : /checks? passed/),
      );
      expect(screen.getByText(firewall)).toBeVisible();
    },
  );

  // Task: TASK-0725 AC-02
  it("links a heading that the operator guide has", () => {
    const [file, heading] = NODE_ROOTLESS_URL.split("/blob/main/")[1]?.split("#") ?? [];
    const guide = readFileSync(join(import.meta.dirname, "../../../../..", file ?? ""), "utf8");
    expect(guide.toLowerCase()).toContain(`\n## ${heading}\n`);
  });
});
