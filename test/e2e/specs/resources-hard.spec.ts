// SPEC-0004 AC-41 and S-06 (TASK-0036): the hard-quota flow on the
// `xfs-prjquota` (and `ext4-project`) data filesystem tier, real panel,
// root daemon, Docker and PostgreSQL, no mocks.
//
// The tier mounts a loop-backed XFS with prjquota at --servers-dir
// (harness/datafs.ts); with Docker userns-remap on, the node must report
// `project_quota` ("Hard disk quotas active"), without it
// `project_quota_without_userns` (SPEC-0004 D3). The flow:
//
// 1. the node page shows the mode;
// 2. a `runtime: jvm` test egg (test server image, java_major 21) created
//    with 1024 MiB shows heap 256 MiB; after the start the effective command
//    line holds -Xms256M, -Xmx256M and -XX:ActiveProcessorCount=, equals the
//    argv the test server prints, and shows both hidden values (one of them
//    a single byte) as [redacted] (AC-21, S-13);
// 3. `fill` beyond the quota fails inside the container with EDQUOT (ext4)
//    or ENOSPC (XFS), the next resource report (≤ 30 s) shows disk
//    "exceeded" (D78: sampled usage ≥ quota − the filesystem's slack);
//    deleting below 95 % gives "ok"; a File API upload beyond the quota
//    answers 507 `quota_exceeded` and publishes nothing (S-06); a File API
//    upload refused that way latches nothing, a container write that hits
//    the quota does (D78);
// 4. `alloc` beyond the memory limit → last exit "Out of memory".
//
// Steps that still wait for a fix are marked through harness/pending.ts.

import { randomBytes, randomInt } from "node:crypto";
import type { Page } from "@playwright/test";
import { expectedQuotaMode } from "../harness/datafs.ts";
import {
  confirmPreview,
  createServer,
  importPreview,
  power,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { entryNames, filesToken, fsFetch, problem, q } from "../harness/files.ts";
import { expect, expectNoAxeViolations, login, test } from "../harness/fixtures.ts";
import {
  CONSOLE_RESULT_MS,
  clientServer,
  collectConsoleLines,
  expectDiskState,
  HIDDEN_LONG_VAR,
  HIDDEN_ONE_VAR,
  heapFlags,
  jvmTestEgg,
  ONE_BYTE_CHOICES,
  parseArgvLine,
  REPORT_WAIT_MS,
  waitForServer,
} from "../harness/resources.ts";
import { registerAnchoredSecret, registerSecret } from "../harness/run-state.ts";
import {
  consoleInput,
  consoleOutput,
  consoleReady,
  openDiagnostics,
  openNodeDetails,
  power as powerButtons,
  resources,
  routes,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const JVM_EGG_NAME = "Halvo JVM test server (hard quota)";
const SERVER = "e2e-res-hard";
/** 256 MiB is the smallest disk limit (ServerLimits.disk_mib). */
const DISK_MIB = 256;
const LIMITS = { memory_mib: 1024, cpu_percent: 100, disk_mib: DISK_MIB };
/** The planner's heap for 1024 MiB container RAM (SPEC-0004 § Behavior 9, AC-41). */
const HEAP_MIB = 256;

const shared: { serverId?: string } = {};

function serverId(): string {
  if (shared.serverId === undefined) {
    throw new Error("the JVM server is missing: the AC-41 flow did not get that far");
  }
  return shared.serverId;
}

async function sendCommand(page: import("@playwright/test").Page, line: string): Promise<void> {
  await consoleReady(page);
  const input = consoleInput(page);
  await input.focus();
  await page.keyboard.type(line);
  await page.keyboard.press("Enter");
  await expect(consoleOutput(page, `echo: ${line}`)).toBeVisible({ timeout: 30_000 });
}

// AC: SPEC-0004 AC-41
test("AC-41: the node page shows the hard quota mode of the XFS prjquota data filesystem", async ({
  run: state,
  openSession,
}) => {
  const expected = expectedQuotaMode(state.dataFs, state.usernsRemap);
  expect(expected, `quota mode of tier ${state.dataFs}`).toBeDefined();
  const admin = await openSession("resources-hard-node", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  await page.goto(routes.node(state.nodeId ?? ""));
  await openNodeDetails(page);
  const ui = resources(page);
  await expect(ui.quotaMode(expected ?? "")).toBeVisible({ timeout: 90_000 });
  if (expected === "project_quota") {
    await expect(ui.hardQuotas).toBeVisible();
    await expect(ui.doctorHint).toHaveCount(0);
  } else {
    await expect(ui.hardQuotas).toHaveCount(0);
    await expect(ui.doctorHint).toBeVisible();
  }
  await expectNoAxeViolations(page, "node page (quota mode)");
});

// AC: SPEC-0004 AC-41
test("AC-41, S-13: a runtime: jvm egg gets the planner's heap; the effective command line is the test server's argv, hidden values redacted", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const hiddenLong = randomBytes(18).toString("base64url");
  const hiddenOne = ONE_BYTE_CHOICES[randomInt(ONE_BYTE_CHOICES.length)] as string;
  registerSecret("resources-hidden-variable", hiddenLong);
  registerAnchoredSecret("resources-hidden-variable-one-byte", hiddenOne, HIDDEN_ONE_VAR);

  const admin = await openSession("resources-hard", { access: "privileged" });
  const { page } = admin;
  const consoleLines = collectConsoleLines(page);
  await login(admin, state.admin, "admin-password");

  let eggId = "";
  await test.step("import the JVM test egg", async () => {
    const preview = await importPreview(page, {
      paste: JSON.stringify(jvmTestEgg(JVM_EGG_NAME), null, 2),
    });
    expect(preview.format).toBe("halvo.egg/v1");
    expect(preview.error_count, "the JVM test egg imports without errors").toBe(0);
    eggId = (await confirmPreview(page)).id;
  });

  await test.step("create with 1024 MiB: heap 256 MiB", async () => {
    const created = await admin.untraced(() =>
      createServer(admin, state.panelURL, {
        name: SERVER,
        node_id: state.nodeId ?? "",
        egg_id: eggId,
        limits: LIMITS,
        variables: [
          { env_name: HIDDEN_LONG_VAR, value: hiddenLong },
          { env_name: HIDDEN_ONE_VAR, value: hiddenOne },
        ],
      }),
    );
    shared.serverId = created.id;
    await waitForInstallDone(page, created.id, 120_000);
    expect((await clientServer(page, created.id)).heap_mib).toBe(HEAP_MIB);
    await page.goto(routes.server(created.id));
    await openDiagnostics(page);
    await expect(resources(page).heap(`${HEAP_MIB} MiB`)).toBeVisible();
  });

  await test.step("start: the effective command line holds the planner's flags and equals argv", async () => {
    const id = serverId();
    await powerButtons(page).start.click();
    await expect(consoleOutput(page, "Halvo test server ready")).toBeVisible({ timeout: 60_000 });
    const server = await waitForServer(
      page,
      id,
      "effective startup reported",
      (s) => s.effective_startup !== null && s.effective_startup !== undefined,
      60_000,
    );
    const argv = server.effective_startup?.argv ?? [];
    for (const flag of heapFlags(HEAP_MIB)) {
      expect(argv, "effective command line").toContain(flag);
    }
    expect(argv.some((a) => a.startsWith("-XX:ActiveProcessorCount="))).toBe(true);
    // S-13, AC-21: both hidden values are redacted, the one-byte value too.
    expect(argv).toContain(`${HIDDEN_LONG_VAR}=[redacted]`);
    expect(argv).toContain(`${HIDDEN_ONE_VAR}=[redacted]`);
    expect(JSON.stringify(server)).not.toContain(hiddenLong);

    // The page shows the command line with both values redacted. Checked
    // before `argv`: the test server's own output in the console carries the
    // real values (hidden is not secret against the container, SPEC-0002 D19).
    await page.reload();
    await consoleReady(page);
    await openDiagnostics(page);
    await expect(resources(page).effectiveCommandLine).toBeVisible();
    await expect(page.getByText(`${HIDDEN_LONG_VAR}=[redacted]`).first()).toBeVisible();
    await expect(page.getByText(hiddenLong)).toHaveCount(0);

    await sendCommand(page, "argv");
    // The whole line from the console socket; the terminal wraps it over rows.
    let printed: string[] | null = null;
    await expect
      .poll(
        () => {
          const line = consoleLines().find((l) => l.startsWith("argv: ["));
          printed = line === undefined ? null : parseArgvLine(line);
          return printed !== null;
        },
        { message: "the test server prints its argv", timeout: 30_000 },
      )
      .toBe(true);
    // The container sees the real values; the panel shows them redacted.
    const unredacted = argv.map((a) =>
      a === `${HIDDEN_LONG_VAR}=[redacted]`
        ? `${HIDDEN_LONG_VAR}=${hiddenLong}`
        : a === `${HIDDEN_ONE_VAR}=[redacted]`
          ? `${HIDDEN_ONE_VAR}=${hiddenOne}`
          : a,
    );
    expect(printed).toEqual(unredacted);

    await consoleReady(page);
    await expectNoAxeViolations(page, "server page (JVM, running)");
  });
});

// AC: SPEC-0004 AC-41
test("AC-41, S-06: writes beyond the quota fail inside the container and through the File API", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const id = serverId();
  const admin = await openSession("resources-hard-disk", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  await page.goto(routes.server(id));
  const ui = resources(page);

  await test.step("fill beyond the quota: EDQUOT in the container, disk exceeded within one report", async () => {
    // The test server's `fill <MiB>` (TASK-0032) appends 1 MiB to fill.bin
    // with an fsync after each, so the kernel limit, not a pending delayed
    // allocation, stops it. ext4 answers the overrun with EDQUOT, XFS with
    // ENOSPC (its project quota is reported like a full filesystem).
    await sendCommand(page, `fill ${DISK_MIB + 64}`);
    await expect(page.getByText(/fill failed: (EDQUOT|ENOSPC) after \d+ MiB/).first()).toBeVisible({
      timeout: CONSOLE_RESULT_MS,
    });
    await expectDiskState(page, id, "exceeded");
    await consoleReady(page);
    await expectNoAxeViolations(page, "server page (disk exceeded)");
  });

  const write = await filesToken(page, state.panelURL, id, "write");
  await test.step("delete below 95 %: the next report shows ok", async () => {
    const res = await fsFetch(write, "/deletions", {
      method: "POST",
      body: JSON.stringify({ paths: ["fill.bin"] }),
      headers: { "Content-Type": "application/json" },
    });
    expect(res.status).toBe(200);
    await expectDiskState(page, id, "ok");
  });

  await test.step("File API upload beyond the quota: 507 quota_exceeded, nothing published", async () => {
    // A fresh token: the first one may have expired while the step above
    // waited for the next resource report.
    const upload = await filesToken(page, state.panelURL, id, "write");
    const body = new Uint8Array((DISK_MIB + 16) * 1024 * 1024);
    const res = await fsFetch(upload, `/content?path=${q("upload.bin")}&mode=create`, {
      method: "PUT",
      body,
      headers: { "Content-Type": "application/octet-stream" },
    });
    expect(await problem(res)).toEqual({ status: 507, code: "quota_exceeded" });
    // Nothing is published (SPEC-0003 D12 temp files, SPEC-0004 AC-13).
    const read = await filesToken(page, state.panelURL, id, "read");
    expect(await entryNames(read, ".")).not.toContain("upload.bin");
  });
});

// AC: SPEC-0004 AC-41
test("AC-41, D78: the File API refusal latches nothing; a container write that hits the quota latches exceeded", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const id = serverId();
  const admin = await openSession("resources-hard-latch", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  await page.goto(routes.server(id));
  const ui = resources(page);

  await test.step("File API: 507 before any write, the next report stays ok", async () => {
    const before = (await clientServer(page, id)).resources?.sampled_at ?? null;
    const upload = await filesToken(page, state.panelURL, id, "write");
    const res = await fsFetch(upload, `/content?path=${q("latch.bin")}&mode=create`, {
      method: "PUT",
      body: new Uint8Array((DISK_MIB + 16) * 1024 * 1024),
      headers: { "Content-Type": "application/octet-stream" },
    });
    // S-06: the fs reservation refuses the upload; the kernel sees no write.
    expect(await problem(res)).toEqual({ status: 507, code: "quota_exceeded" });
    const next = await waitForServer(
      page,
      id,
      "the next resource report",
      (s) => (s.resources?.sampled_at ?? null) !== before && s.resources !== null,
      REPORT_WAIT_MS,
    );
    expect(next.resources?.disk_state, "no latch from a refused File API upload").toBe("ok");
    await expectDiskState(page, id, "ok");
  });

  await test.step("container: fill hits the quota, the next report latches exceeded", async () => {
    await sendCommand(page, `fill ${DISK_MIB + 64}`);
    await expect(page.getByText(/fill failed: (EDQUOT|ENOSPC) after \d+ MiB/).first()).toBeVisible({
      timeout: CONSOLE_RESULT_MS,
    });
    await expectDiskState(page, id, "exceeded");
    const write = await filesToken(page, state.panelURL, id, "write");
    const del = await fsFetch(write, "/deletions", {
      method: "POST",
      body: JSON.stringify({ paths: ["fill.bin"] }),
      headers: { "Content-Type": "application/json" },
    });
    expect(del.status).toBe(200);
    await expectDiskState(page, id, "ok");
  });
});

/** PATCH …/details with the crash policy (SPEC-0014 D1); 200 and the stored policy. */
async function setCrashPolicy(page: Page, panelURL: string, id: string, enabled: boolean) {
  const res = await page.request.patch(`/api/application/servers/${id}/details`, {
    headers: { Origin: panelURL },
    data: { crash_policy: { enabled, clean_exit_is_crash: true } },
  });
  expect(res.status(), `crash policy enabled=${enabled}`).toBe(200);
}

// AC: SPEC-0004 AC-41
test("AC-41: alloc beyond the memory limit ends with last exit Out of memory", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const id = serverId();
  const admin = await openSession("resources-hard-oom", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  await page.goto(routes.server(id));
  if ((await clientServer(page, id)).runtime_state !== "running") {
    expect((await power(page, state.panelURL, id, "start")).status).toBe(202);
    await waitForRuntime(page, id, "running", 60_000);
  }

  await test.step("SPEC-0014 D38 default: an OOM kill is a crash and restarts the server", async () => {
    const before = (await clientServer(page, id)).last_crash?.at ?? null;
    await sendCommand(page, `alloc ${LIMITS.memory_mib + 256}`);
    const s = await waitForServer(
      page,
      id,
      "OOM crash, restarted and running",
      (x) =>
        x.last_crash !== null &&
        x.last_crash !== undefined &&
        x.last_crash.at !== before &&
        x.runtime_state === "running",
      120_000,
    );
    expect(s.last_crash).toMatchObject({ oom: true, decision: "restarted" });
    expect(s.crash_locked).toBe(false);
    expect(s.last_exit?.reason, "the last exit stays visible on the running server").toBe(
      "out_of_memory",
    );
    await expect(resources(page).lastExit("out_of_memory")).toBeVisible({ timeout: 30_000 });
  });

  try {
    await test.step("with the policy off before the start, the OOM kill leaves it offline", async () => {
      // The policy reaches the node with the spec generation it bumps; the
      // server starts on it and the node confirms that generation
      // (config_pending_restart false) before the OOM.
      expect((await power(page, state.panelURL, id, "stop")).status).toBe(202);
      await waitForRuntime(page, id, "offline", 90_000);
      await setCrashPolicy(page, state.panelURL, id, false);
      const generation = (await clientServer(page, id)).generation;
      expect((await power(page, state.panelURL, id, "start")).status).toBe(202);
      await waitForServer(
        page,
        id,
        `running on generation ${generation}`,
        (x) =>
          x.runtime_state === "running" &&
          x.generation === generation &&
          x.config_pending_restart === false,
        120_000,
      );
      const before = (await clientServer(page, id)).last_crash?.at ?? null;
      await sendCommand(page, `alloc ${LIMITS.memory_mib + 256}`);
      const s = await waitForServer(
        page,
        id,
        "OOM crash, policy_disabled, offline",
        (x) => x.last_crash?.at !== before && x.runtime_state === "offline",
        60_000,
      );
      expect(s.last_crash).toMatchObject({ oom: true, decision: "policy_disabled" });
      expect(s.last_exit?.reason).toBe("out_of_memory");
      await expect(resources(page).lastExit("out_of_memory")).toBeVisible({ timeout: 30_000 });
      await openDiagnostics(page);
      await expect(resources(page).outOfMemory).toBeVisible();
      await expectNoAxeViolations(page, "server page (out of memory)");
    });
  } finally {
    await setCrashPolicy(page, state.panelURL, id, true);
  }
});
