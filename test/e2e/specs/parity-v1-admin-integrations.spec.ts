// TASK-0744 (SPEC-0016 AC-11): a shop (WHMCS) and the library of many bots
// (Nodeactyl) work with the shipped panel, the root daemon and real containers.
//
// The requests are those of test/compat/sequences, which the Go replay sends to
// a panel with a stand-in node. What only the real stack shows: after an order
// a container runs, after a suspension or a kill none does, a change reaches the
// next container, and after the end of a service nothing is left of it. The live
// console of an account key shows what the process in the container writes.
//
// The panel itself connects to a node only over TLS and never on loopback
// (safehttp), so the daemon has a certificate here and a relay on a private
// address in front of it, as in parity-v1-admin-node-address.spec.ts.

import { compatScopes } from "../../../web/app/src/features/account/api-key-compat.ts";
import { patchSettings, queryRows } from "../harness/activity.ts";
import { apiOK, sudoPassword } from "../harness/auth.ts";
import { listAllServers } from "../harness/cleanup.ts";
import { confirmPreview, importPreview, waitForRuntime } from "../harness/eggs.ts";
import { expect, type Session, test } from "../harness/fixtures.ts";
import { ok, powerCommand, waitForCommand } from "../harness/network.ts";
import { capture } from "../harness/proc.ts";
import { readState, registerSecret } from "../harness/run-state.ts";
import { type SmtpSink, startSmtpSink } from "../harness/smtpsink.ts";
import { runningContainers, SHELL_IMAGE } from "../harness/v113.ts";
import {
  buildShellImage,
  changeNode,
  inspectServer,
  node,
  nodePath,
  restartDaemon,
} from "../tools/parity-v1/admin-node.ts";
import { addressTools } from "../tools/parity-v1/node-address.ts";
import {
  type After,
  DIALECTS,
  type Dialect,
  playSequence,
  readSequence,
  type Vars,
} from "../tools/parity-v1/sequences.ts";
import {
  adminSession,
  cleanUp,
  nonce,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  url,
} from "../tools/parity-v1/stack.ts";

const MIB = 1024 * 1024;
const FORMATS = Object.keys(DIALECTS) as Dialect[];
/** The tag of the node that is the location of the orders, and the one of the egg, its nest. */
const LOCATION = "fra";
const NEST = "games";

const servers: string[] = [];
const eggs: string[] = [];
let before: Schemas["Node"] | undefined;
let backupTarget: string | undefined;
let sink: SmtpSink | undefined;
let eggName = "";

/** The egg of the recordings (test/compat/record/seed.go), on images of the harness. */
const echoEgg = (name: string) => ({
  meta: { version: "PTDL_v2", update_url: null },
  exported_at: "2026-12-27T00:00:00+00:00",
  name,
  author: "author@example.com",
  description: "Answers every line of its console.",
  features: [],
  docker_images: { Alpine: SHELL_IMAGE },
  file_denylist: [],
  startup: "sh ./serve.sh {{SERVER_PORT}} {{GREETING}}",
  config: { files: "{}", startup: '{"done":"ready"}', logs: "{}", stop: "stop" },
  scripts: {
    installation: {
      container: "halvo/test-installer:m2",
      entrypoint: "ash",
      script: `cat > /mnt/server/serve.sh <<'EOF'
echo "listening on port $1"
echo "ready"
while read -r line; do
  [ "$line" = stop ] && exit 0
  echo "$2: $line"
done
EOF
`,
    },
  },
  variables: [
    { name: "Greeting", env_variable: "GREETING", default_value: "hello", user_editable: true },
    {
      name: "Build number",
      env_variable: "BUILD_NUMBER",
      default_value: "7",
      user_editable: false,
    },
  ].map((v) => ({
    ...v,
    description: "",
    user_viewable: true,
    rules: "required|string|max:20",
    field_type: "text",
  })),
});

async function bindBackups(admin: Session, target: string | null): Promise<void> {
  const res = await admin.page.request.put(`${nodePath()}/backup-target`, {
    headers: { Origin: url() },
    data: { target_id: target },
  });
  expect(res.status(), `bind the backup target ${target}`).toBe(200);
}

test.beforeAll(async ({ openSession }) => {
  test.setTimeout(6 * 60_000);
  const admin = await adminSession(openSession, "integrations-setup");
  before = await node(admin);
  const tools = await addressTools();
  await buildShellImage();
  await restartDaemon(admin, { shellImage: true, tls: tools.tls });
  await sudoPassword(admin, "admin-password");
  await ok(admin.page, url(), "PATCH", `${nodePath()}/identity`, 200, {
    public_url: await tools.relay(Number(new URL(readState().daemonURL).port)),
  });
  await changeNode(admin, { tags: [LOCATION] });

  eggName = `Echo Server ${nonce()}`;
  const preview = await importPreview(admin.page, { paste: JSON.stringify(echoEgg(eggName)) });
  expect(preview.error_count, JSON.stringify(preview.issues)).toBe(0);
  const egg = await confirmPreview(admin.page);
  eggs.push(egg.id);
  await ok(admin.page, url(), "PUT", `/api/application/eggs/${egg.id}`, 200, {
    expected_version: egg.version,
    definition: { ...egg.definition, tags: [NEST] },
  });

  const target = await ok<Schemas["BackupTarget"]>(
    admin.page,
    url(),
    "POST",
    "/api/application/backup-targets",
    201,
    { name: `E2E integrations ${nonce()}`, kind: "node_local" },
  );
  backupTarget = target.id;
  await bindBackups(admin, target.id);

  // A shop creates accounts without a password, and Halvo sends their owners a
  // link to set one.
  sink = await startSmtpSink("smtp-sink-integrations.log");
  await patchSettings(admin.page, url(), {
    "mail.host": "127.0.0.1",
    "mail.port": sink.port,
    "mail.encryption": "none",
    "mail.from_address": "panel@example.test",
    "mail.allow_private_network": true,
  });
});

test.afterAll(async ({ openSession }) => {
  test.setTimeout(6 * 60_000);
  const admin = await adminSession(openSession, "integrations-clean");
  await sudoPassword(admin, "admin-password");
  if (sink !== undefined) {
    await patchSettings(admin.page, url(), {
      "mail.host": null,
      "mail.port": null,
      "mail.encryption": null,
      "mail.from_address": null,
      "mail.allow_private_network": null,
    });
    await sink.close();
  }
  await cleanUp(admin, { servers, eggs });
  await removeCustomers(admin);
  if (before !== undefined) {
    if (backupTarget !== undefined) await bindBackups(admin, null);
    await changeNode(admin, { tags: before.tags ?? [] });
    await restartDaemon(admin);
    await ok(admin.page, url(), "PATCH", `${nodePath()}/identity`, 200, {
      public_url: before.public_url,
    });
  }
});

/** A key in the format of another panel, from a session in sudo mode. */
async function compatKey(
  session: Session,
  path: string,
  body: Schemas["ApiKeyCreate"],
): Promise<string> {
  const { key } = await apiOK<Schemas["ApiKeyCreated"]>(
    session.page,
    url(),
    "POST",
    path,
    201,
    body,
  );
  registerSecret("api-key", key);
  return key;
}

const accountKey = (session: Session, format: Dialect) =>
  compatKey(session, "/api/client/account/api-keys", { description: `E2E ${format}`, format });

/** GET on the compatible API, for the numbers that it gives the objects of the data set. */
async function find(key: string, path: string, name: string, value: string): Promise<number> {
  const res = await fetch(new URL(path, url()), {
    headers: { Authorization: `Bearer ${key}`, Accept: "application/json" },
    signal: AbortSignal.timeout(30_000),
  });
  expect(res.status, path).toBe(200);
  const list = (await res.json()) as { data: Array<{ attributes: Record<string, unknown> }> };
  const found = list.data.find((e) => e.attributes[name] === value);
  expect(found, `${value} in ${path}`).toBeDefined();
  return found?.attributes.id as number;
}

/** What the recorder has under the same names (test/compat/record). */
async function dataSet(admin: Session, format: Dialect): Promise<Vars> {
  const all = { users: "write", servers: "write", nodes: "write", eggs: "write" } as const;
  await sudoPassword(admin, "admin-password");
  const app = await compatKey(admin, "/api/application/api-keys", {
    description: `E2E ${format}`,
    format,
    scopes: compatScopes(format, all),
  });
  const nodes = await ok<{ data: unknown[] }>(
    admin.page,
    url(),
    "GET",
    "/api/application/nodes?limit=100",
    200,
  );
  const vars: Vars = {
    key_app: app,
    key_client_admin: await accountKey(admin, format),
    image: SHELL_IMAGE,
    node_count: nodes.data.length,
    admin_email: readState().admin.email,
    owner_email: readState().owner.email,
  };
  if (format === "pterodactyl") {
    const nest = await find(app, "/api/application/nests", "name", NEST);
    vars.nest_games = nest;
    vars.egg_echo = await find(app, `/api/application/nests/${nest}/eggs`, "name", eggName);
    vars.loc_fra = await find(app, "/api/application/locations", "short", LOCATION);
  } else {
    vars.egg_echo = await find(app, "/api/application/eggs", "name", eggName);
  }
  return vars;
}

/** The accounts that the sequences make, which one that fails leaves behind. */
async function removeCustomers(admin: Session): Promise<void> {
  for (const email of ["customer@example.net", "member2@example.net"]) {
    const { data } = await ok<{ data: Array<{ id: string; email: string }> }>(
      admin.page,
      url(),
      "GET",
      `/api/application/users?query=${encodeURIComponent(email)}&limit=100`,
      200,
    );
    for (const user of data.filter((u) => u.email === email)) {
      await ok(admin.page, url(), "DELETE", `/api/application/users/${user.id}`, 204);
    }
  }
}

/** All containers of a server, also those that do not run. */
async function containers(id: string): Promise<string[]> {
  const out = await capture(
    "docker",
    ["ps", "--all", "--quiet", "--no-trunc", "--filter", `label=halvo.server_id=${id}`],
    { log: "integrations-docker.log", timeoutMs: 30_000 },
  );
  return out.split("\n").filter((l) => l !== "");
}

/** The server that a sequence ordered, as the panel and Docker see it. */
class Ordered {
  id = "";

  constructor(
    readonly admin: Session,
    readonly name: string,
  ) {}

  /** The order starts the server once it is installed. */
  async created(): Promise<void> {
    const named = (await listAllServers(this.admin.page.request)).filter(
      (s) => s.name === this.name,
    );
    expect(named, `servers with the name ${this.name}`).toHaveLength(1);
    this.id = named[0]?.id as string;
    servers.push(this.id);
    await this.runs();
  }

  async runs(): Promise<void> {
    await waitForRuntime(this.admin.page, this.id, "running", 180_000);
    await expect.poll(() => this.says(), { timeout: 30_000 }).toContain("ready");
    expect(await runningContainers(this.id), "the container runs").toHaveLength(1);
  }

  async stopped(): Promise<void> {
    await waitForRuntime(this.admin.page, this.id, "offline", 90_000);
    expect(await runningContainers(this.id), "no container runs").toEqual([]);
  }

  async gone(): Promise<void> {
    await expect
      .poll(
        async () =>
          (await this.admin.page.request.get(`/api/application/servers/${this.id}`)).status(),
        { message: `${this.name} is gone`, timeout: 180_000, intervals: [500, 1000, 2000] },
      )
      .toBe(404);
    expect(await containers(this.id), "no container is left").toEqual([]);
    servers.splice(servers.indexOf(this.id), 1);
  }

  /** What the process in the container has written since its start. */
  async says(): Promise<string[]> {
    const [running] = await runningContainers(this.id);
    if (running === undefined) return [];
    const out = await capture("docker", ["logs", "--", running], {
      log: "integrations-docker.log",
      timeoutMs: 30_000,
    });
    return out.split("\n").map((l) => l.trimEnd());
  }
}

/**
 * Waits for the jobs that follow a backup. Found with this spec: until the scan
 * and the measurement of the repository are over, the panel answers the download
 * of the finished backup with 409 "Backup repository busy." (SPEC-0006 D28 and
 * D113), where Pterodactyl and Pelican answer 200 at once. The sequence expects
 * 200 and is not changed; this wait is the whole difference, and the report of
 * the test says how long it took.
 */
async function repositoryIdle(server: string): Promise<void> {
  const from = Date.now();
  const repositories = `SELECT id FROM backups.repositories WHERE server_id = '${server.replace(/[^a-z0-9_]/g, "")}'`;
  await expect
    .poll(
      async () =>
        (
          await queryRows(
            readState(),
            `SELECT 'lease ' || kind FROM backups.repository_leases
              WHERE repository_id IN (${repositories}) AND ended_at IS NULL
             UNION ALL
             SELECT 'job ' || (args->>'operation') FROM river_job
              WHERE kind = 'backups.infrastructure' AND args->>'repository_id' IN (${repositories})
                AND state IN ('available', 'running', 'retryable', 'scheduled', 'pending')`,
          )
        ).filter((row) => row.trim() !== ""),
      { message: "the jobs after the backup", timeout: 120_000, intervals: [250] },
    )
    .toEqual([]);
  test.info().annotations.push({
    type: "backup download refused after the backup (ms, at most)",
    description: String(Date.now() - from),
  });
}

/** What the steps of each sequence leave on the node. */
const evidence: Record<
  "whmcs" | "nodeactyl",
  (admin: Session, format: Dialect, vars: Vars) => After
> = {
  whmcs: (admin, format) => {
    const server = new Ordered(admin, "Service 2001");
    return {
      "the order": async () => {
        await server.created();
        expect((await inspectServer(server.id)).HostConfig.Memory).toBe(256 * MIB);
      },
      suspension: () => server.stopped(),
      // The module has no call that starts a server; its customer does that.
      "another package: the start": async () => {
        await waitForCommand(
          admin.page,
          url(),
          server.id,
          await powerCommand(admin.page, url(), server.id, "start"),
          120_000,
        );
        await server.runs();
        // Pelican ignores limits in the form that the module sends.
        const memory = format === "pelican" ? 256 : 512;
        expect((await inspectServer(server.id)).HostConfig.Memory).toBe(memory * MIB);
        await waitForCommand(
          admin.page,
          url(),
          server.id,
          await powerCommand(admin.page, url(), server.id, "stop"),
          90_000,
        );
        await server.stopped();
        await startServer(admin, server.id);
      },
      "the end of the service": () => server.gone(),
    };
  },
  nodeactyl: (admin, _, vars) => {
    const server = new Ordered(admin, "Library server");
    return {
      createRawServer: () => server.created(),
      startServer: () => server.runs(),
      sendServerCommand: () =>
        expect.poll(() => server.says(), { timeout: 30_000 }).toContain("hello: say hello"),
      createServerBackup: async () => {
        await expect
          .poll(
            async () => {
              const { data } = await ok<{ data: Array<{ state: string }> }>(
                admin.page,
                url(),
                "GET",
                `/api/client/servers/${server.id}/backups`,
                200,
              );
              return data.map((b) => b.state);
            },
            { message: `the backup ${String(vars.backup)}`, timeout: 120_000 },
          )
          .toEqual(["succeeded"]);
        await repositoryIdle(server.id);
      },
      killServer: () => server.stopped(),
      deleteServer: () => server.gone(),
    };
  },
};

for (const format of FORMATS) {
  for (const integration of ["whmcs", "nodeactyl"] as const) {
    // Task: TASK-0744 AC-01
    test(`${integration} on a ${format} key: from the order to a node without a container`, async ({
      openSession,
    }) => {
      test.setTimeout(10 * 60_000);
      const admin = await adminSession(openSession, `integrations-${integration}-${format}`);
      const vars = await dataSet(admin, format);
      await playSequence(
        readSequence(integration),
        format,
        vars,
        evidence[integration](admin, format, vars),
        (name, run) => test.step(name, run),
      );
    });
  }
}

interface Frame {
  event: string;
  args?: string[];
}

/** The client of a bot: sends the ticket, asks for the log and keeps what it hears. */
async function openConsole(socket: string, ticket: string) {
  const ws = new WebSocket(socket);
  const heard: Frame[] = [];
  ws.addEventListener("message", (e) => heard.push(JSON.parse(String(e.data)) as Frame));
  const send = (event: string, arg?: string) =>
    ws.send(JSON.stringify({ event, args: arg === undefined ? [] : [arg] }));
  await new Promise<void>((resolve, reject) => {
    ws.addEventListener("open", () => resolve(), { once: true });
    ws.addEventListener("error", () => reject(new Error("the console refused the connection")), {
      once: true,
    });
  });
  send("auth", ticket);
  const events = () => heard.map((f) => [f.event, ...(f.args ?? [])].join(": "));
  const lines = () =>
    heard.filter((f) => f.event === "console output").map((f) => (f.args?.[0] ?? "").trimEnd());
  return { events, lines, send, close: () => ws.close() };
}

// Task: TASK-0744 AC-02
test("the live console of an account key shows what the container writes", async ({
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const admin = await adminSession(openSession, "integrations-console-admin");
  const id = await readyServer(admin, "integrations-console", { egg_id: eggs[0] });
  servers.push(id);
  const owner = await ownerSession(openSession, "integrations-console");
  await sudoPassword(owner, "owner-password");
  await startServer(owner, id);

  for (const format of FORMATS) {
    await test.step(format, async () => {
      const key = await accountKey(owner, format);
      const get = async (path: string) => {
        const res = await fetch(new URL(path, url()), {
          headers: { Authorization: `Bearer ${key}`, Accept: "application/json" },
          signal: AbortSignal.timeout(30_000),
        });
        expect(res.status, path).toBe(200);
        return (await res.json()) as unknown;
      };
      const mine = (await get("/api/client")) as {
        data: Array<{ attributes: { identifier: string; name: string } }>;
      };
      const server = mine.data.find((s) => s.attributes.name.startsWith("integrations-console"));
      const { data } = (await get(
        `/api/client/servers/${server?.attributes.identifier}/websocket`,
      )) as { data: { socket: string; token: string } };
      registerSecret("compat-ticket", data.token);

      const console = await openConsole(data.socket, data.token);
      try {
        await expect.poll(console.events, { timeout: 30_000 }).toContain("auth success");
        console.send("send logs");
        await expect
          .poll(console.lines, { message: "what the server wrote before", timeout: 30_000 })
          .toContain("ready");
        const said = nonce();
        console.send("send command", said);
        await expect
          .poll(console.lines, { message: "the answer of the process", timeout: 30_000 })
          .toContain(`hello: ${said}`);
      } finally {
        console.close();
      }
    });
  }
});
