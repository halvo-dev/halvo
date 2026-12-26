// SPEC-0004 AC-42 and S-06 (TASK-0036): the measured-mode flow on the
// `ext4-noproject` data filesystem tier (ext4 without the project feature,
// harness/datafs.ts), real panel, root daemon, Docker and PostgreSQL.
//
// Without a kernel project quota the daemon measures usage every
// --disk-check-interval (default 60 s) and stops a server above its limit
// (SPEC-0004 D3, D5, § Behavior 3). The flow: the node page shows the
// measured mode with the doctor hint; writing to 96 % gives "warning"
// (exactly 95 % is warning, D68); writing past the limit succeeds inside the
// container (no kernel limit, residual T-D09) and the next measurement stops
// the server with the reason "disk quota exceeded"; a start is refused with
// `quota_exceeded`; after deleting the files the server starts again.
//
// Pending until TASK-0031, TASK-0032 and TASK-0033 merge (harness/pending.ts).

import { createServer, power, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { filesToken, fsFetch } from "../harness/files.ts";
import { expect, expectNoAxeViolations, login, test } from "../harness/fixtures.ts";
import {
  CONSOLE_RESULT_MS,
  eggIdByName,
  expectDiskState,
  waitForServer,
} from "../harness/resources.ts";
import {
  consoleInput,
  consoleOutput,
  consoleReady,
  openDiagnostics,
  openNodeDetails,
  power as powerButtons,
  resources,
  routes,
  serverState,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const NATIVE_EGG_NAME = "Halvo test server";
const SERVER = "e2e-res-measured";
const DISK_MIB = 256;
/**
 * Default --disk-check-interval (60 s) + scan + stop timeout (30 s) + the
 * report and page refetch pacing (harness/resources.ts), with margin.
 */
const MEASURE_MS = 4 * 60_000;

// AC: SPEC-0004 AC-42
test("AC-42: measured mode warns, stops a server over its limit and refuses its start", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(15 * 60_000);
  expect(state.dataFs, "this spec runs on the ext4-noproject tier").toBe("ext4-noproject");
  const admin = await openSession("resources-measured", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  const ui = resources(page);

  await test.step("node page: measured mode and the doctor hint", async () => {
    await page.goto(routes.node(state.nodeId ?? ""));
    await openNodeDetails(page);
    await expect(ui.quotaMode("measured")).toBeVisible({ timeout: 90_000 });
    await expect(ui.quotaWarning("measured")).toBeVisible();
    await expect(ui.hardQuotas).toHaveCount(0);
    await expect(ui.doctorHint).toBeVisible();
    await expectNoAxeViolations(page, "node page (measured)");
  });

  const eggId = await eggIdByName(page, NATIVE_EGG_NAME);
  const { id } = await createServer(admin, state.panelURL, {
    name: SERVER,
    node_id: state.nodeId ?? "",
    egg_id: eggId,
    // This is a disk test: the 246 MiB write can charge filesystem cache to
    // the cgroup. Keep a finite memory limit with room for that cache and
    // the runtime, so an unrelated OOM cannot end the flow before disk checks.
    limits: { memory_mib: 512, cpu_percent: 100, disk_mib: DISK_MIB },
  });
  await waitForInstallDone(page, id, 120_000);

  const send = async (line: string, result: string) => {
    await consoleReady(page);
    const input = consoleInput(page);
    await input.focus();
    await page.keyboard.type(line);
    await page.keyboard.press("Enter");
    await expect(consoleOutput(page, `echo: ${line}`)).toBeVisible({ timeout: 30_000 });
    await expect(consoleOutput(page, result)).toBeVisible({ timeout: CONSOLE_RESULT_MS });
  };

  await test.step("write to 96 %: warning", async () => {
    await page.goto(routes.server(id));
    await powerButtons(page).start.click();
    await expect(serverState(page, "running")).toBeVisible({ timeout: 60_000 });
    await send(`write warn.bin ${Math.ceil(DISK_MIB * 0.96)}`, "write ok");
    await expectDiskState(page, id, "warning", MEASURE_MS);
  });

  await test.step("write past the limit: the container may write, the measurement stops it", async () => {
    await send("write over.bin 32", "write ok");
    const stopped = await waitForServer(
      page,
      id,
      "stopped by the measurement",
      (s) => s.runtime_state === "offline" && s.last_exit?.reason === "disk_quota_exceeded",
      MEASURE_MS,
    );
    expect(stopped.last_exit?.reason).toBe("disk_quota_exceeded");
    await expect(ui.lastExit("disk_quota_exceeded")).toBeVisible({ timeout: 30_000 });
    await openDiagnostics(page);
    await expect(ui.stoppedDiskExceeded).toBeVisible();
    await expectNoAxeViolations(page, "server page (stopped: disk quota exceeded)");
  });

  await test.step("a start is refused with quota_exceeded", async () => {
    // The panel accepts the start (202, a daemon command); the daemon refuses
    // it before any container, and the command fails with quota_exceeded.
    const res = await power(page, state.panelURL, id, "start");
    if (res.status !== 202) {
      expect(res.code, `start refused (HTTP ${res.status})`).toBe("quota_exceeded");
    } else {
      const failed = await waitForServer(
        page,
        id,
        "start command failed",
        (s) => s.last_command?.action === "start" && s.last_command.status === "failed",
        60_000,
      );
      expect(failed.last_command?.error_type).toBe("urn:halvo:problem:quota_exceeded");
      expect(failed.runtime_state).toBe("offline");
    }
  });

  await test.step("after deleting the files the server starts again", async () => {
    const write = await filesToken(page, state.panelURL, id, "write");
    const res = await fsFetch(write, "/deletions", {
      method: "POST",
      body: JSON.stringify({ paths: ["warn.bin", "over.bin"] }),
      headers: { "Content-Type": "application/json" },
    });
    expect(res.status).toBe(200);
    await expect
      .poll(async () => (await power(page, state.panelURL, id, "start")).status, {
        message: "start accepted once usage is below the limit",
        timeout: MEASURE_MS,
        intervals: [5_000],
      })
      .toBe(202);
    await waitForRuntime(page, id, "running", 60_000);
    expect((await power(page, state.panelURL, id, "stop")).status).toBe(202);
    await waitForRuntime(page, id, "offline", 90_000);
  });
});
