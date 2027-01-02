// The daemon image end to end (`task e2e:daemon-image`, SPEC-0017 D14): panel
// and node from the Compose recipes, set up by the steps of
// docs/operator/docker-daemon.md, then Paper, then the S-15 probes from inside
// Paper's container.
//
// SPEC-0017 AC-13 also asks for the signature and the SBOM of the published
// image. This test cannot show them, so it does not carry the reference.

import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "@playwright/test";
import {
  Api,
  checkDisposableHost,
  DAEMON_IMAGE,
  enrollNode,
  fromContainer,
  fromHost,
  hostAddress,
  inspect,
  METADATA,
  PANEL_DIR,
  panelContainer,
  prepareNode,
  type Reach,
  rootOutput,
  startMetadata,
  startPanel,
  stopMetadata,
} from "../harness/daemon-image.ts";
import { capture, type Service } from "../harness/proc.ts";
import { registerSecret, REPO_ROOT } from "../harness/run-state.ts";
import { StopWaiting, waitFor } from "../harness/wait.ts";

const PAPER = join(REPO_ROOT, "internal", "panel", "eggs", "defaults", "paper.json");
const GAME_PORT = 25565;
const DAEMON_PORT = 8443;
const SFTP_PORT = 2022;
const SSH_PORT = 22;
const MINUTE = 60_000;

interface Container {
  Image: string;
  Config: { Image: string };
  State: { Status: string };
  HostConfig: { Privileged: boolean; NetworkMode: string };
  NetworkSettings: { Networks: Record<string, { IPAddress: string; Gateway: string }> };
}

interface AdminServer {
  server: { provisioning: string; provisioning_error_type: string | null };
  install: { state: string; exit_code: number | null; log_tail: string[] };
}

/** The wizard of the panel up to the node, with the terminal-only steps skipped. */
async function setUpPanel(api: Api): Promise<void> {
  const step = (name: string, body: object) =>
    api.call("PUT", `/api/setup/steps/${name}`, body);
  const printed = await rootOutput(
    'cd "$1"; docker compose exec -T panel /usr/bin/halvo setup code < /dev/null',
    [PANEL_DIR],
  );
  const code = /Setup code: (\S+)/.exec(printed)?.[1];
  if (code === undefined) throw new Error("halvo setup code printed no code");
  registerSecret("setup-code", code);
  const password = randomBytes(24).toString("base64url");
  registerSecret("admin-password", password);
  const username = "image-admin";

  await api.call("POST", "/api/setup/session", { code });
  await step("language", { action: "complete", language: "en" });
  await step("instance", { action: "complete", name: "Daemon image" });
  await step("admin", {
    action: "complete",
    username,
    email: "image-admin@example.com",
    password,
  });
  const login = await api.call<{ state: string }>("POST", "/api/client/auth/login", {
    identifier: username,
    password,
  });
  expect(login.state).toBe("authenticated");
  for (const name of ["mail", "recovery", "master_key", "backup_target"]) {
    await step(name, { action: "skip" });
  }
  await api.call("POST", "/api/client/auth/sudo", { method: "password", password });
}

// Task: TASK-0771 AC-03
test("a node from the daemon image enrolls, runs Paper and keeps it away from the host (S-15)", async () => {
  test.setTimeout(30 * MINUTE);
  await checkDisposableHost();
  const host = await hostAddress();
  const panel = `https://${host}`;
  const api = await Api.open(panel);
  let node = "";
  let server = "";
  let game = "";

  await test.step("the panel starts from its recipe", async () => {
    await startPanel(panel);
    await waitFor(
      "the panel",
      async () => (await api.call("GET", "/api/setup/state")) !== undefined,
      { timeoutMs: 2 * MINUTE },
    );
    await setUpPanel(api);
  });

  await test.step("the node enrolls and comes online from its recipe", async () => {
    await prepareNode(host);
    const created = await api.call<{
      node: { id: string };
      enrollment: { token: string; command: string };
    }>("POST", "/api/application/nodes", {
      name: "image-node",
      public_url: `https://${host}:${DAEMON_PORT}`,
    });
    node = created.node.id;
    const { token, command } = created.enrollment;
    registerSecret("enrollment-token", token);
    const fingerprint = /--fingerprint (\S+)/.exec(command)?.[1];
    if (fingerprint === undefined) throw new Error("the node command has no fingerprint");
    await enrollNode(panel, token, fingerprint);
    await waitFor(
      "the node to come online",
      async () => {
        const { nodes } = await api.call<{ nodes: Array<{ node_id: string; online: boolean }> }>(
          "GET",
          "/api/application/updates",
        );
        return nodes.some((n) => n.node_id === node && n.online);
      },
      { timeoutMs: 5 * MINUTE, intervalMs: 1_000 },
    );
    const daemon = await inspect<Container>("halvod");
    expect(daemon.Config.Image).toBe(DAEMON_IMAGE);
    expect(daemon.State.Status).toBe("running");
    await api.call("PUT", "/api/setup/steps/node", { action: "complete" });
  });

  await test.step("Paper installs and starts", async () => {
    const preview = await api.call<{ id: string; definition: unknown }>(
      "POST",
      "/api/application/egg-imports",
      { source_kind: "content", content: readFileSync(PAPER, "utf8"), url: null },
    );
    const egg = await api.call<{ id: string }>(
      "POST",
      `/api/application/egg-imports/${preview.id}/confirm`,
      { definition: preview.definition, target_egg_id: null, expected_version: null },
    );
    await api.call("PUT", "/api/setup/steps/eggs", { action: "complete" });
    await api.call("POST", "/api/setup/complete");

    const { data } = await api.call<{ data: Array<{ ip: string }> }>(
      "GET",
      `/api/application/nodes/${node}/allocations?port=${GAME_PORT}&assigned=false`,
    );
    expect(data, "the new node has its game port").toHaveLength(1);
    server = (
      await api.call<{ id: string }>("POST", "/api/application/servers", {
        name: "paper",
        node_id: node,
        egg: "egg_id",
        egg_id: egg.id,
        image_label: "Java 21",
        container_port: GAME_PORT,
        allocations: {
          auto: {
            ip: data[0]?.ip,
            port_start: GAME_PORT,
            port_end: GAME_PORT,
            dedicated_ip: false,
          },
        },
        limits: { memory_mib: 2048, cpu_percent: 400, disk_mib: 4096 },
        variables: [
          { env_name: "MINECRAFT_VERSION", value: "1.21.4" },
          { env_name: "MINECRAFT_EULA", value: "true" },
        ],
      })
    ).id;
    await waitFor(
      "the installation of Paper",
      async () => {
        const s = await api.call<AdminServer>("GET", `/api/application/servers/${server}`);
        if (s.server.provisioning === "failed" || s.install.state === "failed") {
          throw new StopWaiting(
            `Paper was not installed: ${s.server.provisioning_error_type ?? "-"}, exit ${s.install.exit_code ?? "-"}\n${s.install.log_tail.join("\n")}`,
          );
        }
        return s.server.provisioning === "ready" && s.install.state === "succeeded";
      },
      { timeoutMs: 10 * MINUTE, intervalMs: 1_000 },
    );
    await api.call("POST", `/api/client/servers/${server}/power`, { action: "start" });
    await waitFor(
      "Paper to run",
      async () =>
        (await api.call<{ runtime_state: string }>("GET", `/api/client/servers/${server}`))
          .runtime_state === "running",
      { timeoutMs: 8 * MINUTE, intervalMs: 1_000 },
    );
    expect(await fromHost(host, GAME_PORT), "Paper's port on the host").toBe("open");
  });

  await test.step("S-15: Paper's container reaches the internet, but not the host", async () => {
    const names = await capture(
      "docker",
      ["ps", "--filter", `label=halvo.server_id=${server}`, "--format", "{{.Names}}"],
      { log: "daemon-image.log", timeoutMs: 30_000 },
    );
    game = names.trim();
    expect(game, "one container of the server").toMatch(/^\S+$/);
    const container = await inspect<Container>(game);
    expect(container.HostConfig.Privileged).toBe(false);
    const network = container.NetworkSettings.Networks[container.HostConfig.NetworkMode];
    const gateway = network?.Gateway ?? "";
    expect(gateway, "the gateway of the servers' bridge").toMatch(/^\d+(\.\d+){3}$/);

    // A container that is not a server, on Docker's own bridge: what it
    // reaches is there, and only the daemon's firewall keeps the server away.
    const control = "halvo-e2e-control";
    await capture(
      "docker",
      ["run", "--detach", "--name", control, "--entrypoint", "sleep", container.Image, "infinity"],
      { log: "daemon-image.log", timeoutMs: MINUTE },
    );
    let metadata: Service | undefined;
    try {
      if ((await fromContainer(control, METADATA.host, METADATA.port)) === "closed") {
        metadata = await startMetadata();
      }
      const probes: Array<{ what: string; to: string; port: number; control: () => Promise<Reach> }> =
        [];
      const add = (what: string, to: string, port: number, other = true) =>
        probes.push({
          what,
          to,
          port,
          control: () => (other ? fromContainer(control, to, port) : fromHost(to, port)),
        });
      for (const [name, address] of [
        ["host", host],
        ["gateway", gateway],
      ] as const) {
        add(`SSH (${name})`, address, SSH_PORT);
        add(`data path of the daemon (${name})`, address, DAEMON_PORT);
        add(`SFTP of the daemon (${name})`, address, SFTP_PORT);
      }
      add("metadata address", METADATA.host, METADATA.port);
      // Docker keeps its bridges apart even without the table of the daemon, so
      // here the host is the control.
      for (const [service, port] of [
        ["panel", 8443],
        ["postgres", 5432],
      ] as const) {
        const { NetworkSettings } = await inspect<Container>(await panelContainer(service));
        for (const [name, { IPAddress }] of Object.entries(NetworkSettings.Networks)) {
          add(`${service} in its container (${name})`, IPAddress, port, false);
        }
      }

      const results = await Promise.all(
        probes.map(async (p) => ({
          what: p.what,
          control: await p.control(),
          server: await fromContainer(game, p.to, p.port),
        })),
      );
      console.log(results.map((r) => `${r.what}: control ${r.control}, server ${r.server}`).join("\n"));
      expect(results).toEqual(
        probes.map(({ what }) => ({ what, control: "open", server: "closed" })),
      );
      // The same host from which Paper was downloaded a minute ago.
      expect(await fromContainer(game, "fill.papermc.io", 443), "the internet").toBe("open");
    } finally {
      if (metadata !== undefined) await stopMetadata(metadata);
      await capture("docker", ["rm", "--force", control], {
        log: "daemon-image.log",
        timeoutMs: MINUTE,
      });
    }
  });
  await api.close();
});
