// SPEC-0005 AC-36, last part (TASK-0046): a restart applies the new primary
// of the network flow (D7, D31). Its own project at the end of the SPEC-0005
// chain (playwright.config.ts), so a failing restart does not skip the
// subuser, page and lifecycle projects. The server is found by name; the
// network flow left it running with `config_pending_restart`.
// TASK-0264: the last project that needs it; the server sweep after this
// project (harness/cleanup.ts, no keepServers) deletes it.

import { waitForRuntime } from "../harness/eggs.ts";
import { NET_IP, NET_PORTS } from "../harness/coreops.ts";
import { expect, login, test } from "../harness/fixtures.ts";
import {
  clientServer,
  expectBanner,
  listenOnConsole,
  listServers,
  powerAction,
  waitForCoreServer,
} from "../harness/network.ts";

const SERVER_NAME = "e2e-core-network";
/** The egg's default port (test/eggs/halvo-test-server.egg.json): the container port. */
const CONTAINER_PORT = 25565;

// AC: SPEC-0005 AC-36
test("AC-36: a restart applies the new primary", async ({ run: state, openSession }) => {
  test.setTimeout(5 * 60_000);
  const owner = await openSession("core-network-restart", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const url = state.panelURL;
  const id = (await listServers(owner.page, url)).find((s) => s.name === SERVER_NAME)?.id;
  if (id === undefined) {
    throw new Error(`no server ${SERVER_NAME}: the network flow did not create it`);
  }
  const before = await clientServer(owner.page, url, id);
  expect(before.runtime_state).toBe("running");
  expect(before.config_pending_restart, "the primary switch waits for this restart").toBe(true);

  expect(await powerAction(owner.page, url, id, "restart")).toMatchObject({ status: 202 });
  const after = await waitForCoreServer(
    owner.page,
    url,
    id,
    "restarted with the new primary",
    (s) => s.runtime_state === "running" && s.config_pending_restart === false,
    120_000,
  );
  expect(after.primary_allocation).toMatchObject({ ip: NET_IP, port: NET_PORTS.start + 1 });
  await listenOnConsole(owner, id, CONTAINER_PORT);
  // D6: the primary maps to the container port, the additional allocation to
  // the same port number inside the container (here both 25565).
  await expectBanner(state, NET_IP, NET_PORTS.start + 1, CONTAINER_PORT);
  await expectBanner(state, NET_IP, NET_PORTS.start, CONTAINER_PORT);
  expect(await powerAction(owner.page, url, id, "stop")).toMatchObject({ status: 202 });
  await waitForRuntime(owner.page, id, "offline", 90_000);
});
