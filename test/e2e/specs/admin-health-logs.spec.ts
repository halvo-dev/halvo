// SPEC-0010 AC-07, health and logs part (TASK-0096): the `/health` endpoint
// for a monitoring probe with the token from `halvo health token rotate`,
// and the panel log download from the run's HALVO_LOG_DIR (D10–D12, D34,
// D35, D50, D52; T-A05, S-13).
//
// - Health (TASK-0093): while no token exists `/health` answers 404 for
//   everyone (fail closed), `/health/live` 200 without one. The harness runs
//   `halvo health token rotate` against the run's database; with that token
//   the probe answers exactly what the stored report says (200 `{status:
//   ok}` or 503 with the failed check IDs and nothing else), a missing or
//   wrong token is 404 (no oracle, session cookies ignored), a repeated
//   header 422; `halvo health` exits by the same status. Rotating through
//   the API needs the human root in sudo and ends the old token at once.
// - Logs (TASK-0093): serve created HALVO_LOG_DIR 0700 with today's file
//   0600; the list, a filtered page and the download through the logs page
//   read that file; after a secret setting was stored, neither the download
//   nor the files contain any registered secret (the health tokens and the
//   setting value included). A user without the keys reads neither.
//
// The health tokens and the secret setting value are registered when they
// appear (negative case 1); the files are copied into artifacts/logs for the
// artifact scan.

import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import {
  expectedProbe,
  HEALTH_TOKEN_FORM,
  type HealthReport,
  type HealthTokenCreated,
  halvoHealthExit,
  normalizedProbe,
  type PanelLogDayList,
  type PanelLogPage,
  probeHealth,
  rotateHealthTokenByCli,
  todayUTC,
} from "../harness/admin.ts";
import { apiOK, loginAs, sudoPassword } from "../harness/auth.ts";
import { expect, type Session, test } from "../harness/fixtures.ts";
import { refused } from "../harness/network.ts";
import { scanFiles } from "../harness/redact.ts";
import { readSecrets, registerSecret, runDir } from "../harness/run-state.ts";

test.describe.configure({ mode: "serial" });

const HEALTH = "/api/application/health";
const LOGS = "/api/application/logs";
const SETTINGS = "/api/application/settings";
/** A token of the right form that the panel never issued. */
const WRONG_TOKEN = "A".repeat(43);

/** The probe's answer reduced to status and body. */
async function probe(token: string | string[] | undefined) {
  const r = await probeHealth(token);
  return { status: r.status, body: r.body };
}

/** The stored report must agree with the probe; the probe body carries check IDs only (D11). */
async function expectProbeMatchesReport(root: Session, url: string, token: string) {
  const r = await probeHealth(token);
  const report = await apiOK<HealthReport>(root.page, url, "GET", HEALTH, 200);
  const want = expectedProbe(report);
  expect(r.status, `probe status for ${JSON.stringify(want.body)}`).toBe(want.status);
  expect(normalizedProbe(r.body)).toEqual(want.body);
  expect(Object.keys(r.body ?? {}).filter((k) => k !== "status" && k !== "failed")).toEqual([]);
  return report;
}

// AC: SPEC-0010 AC-07
test("AC-07: /health for a monitoring probe with the token from halvo health token rotate (D11, D35, D52; T-A05)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;

  await test.step("fail closed while no token exists; /health/live needs none", async () => {
    for (const token of [undefined, WRONG_TOKEN]) {
      const r = await probe(token);
      expect(r.status, `no token stored, header ${token === undefined ? "absent" : "set"}`).toBe(
        404,
      );
      expect(r.body?.code).toBe("not_found");
    }
    expect((await probeHealth(undefined, "/health/live")).status).toBe(200);
  });

  const token = await test.step("halvo health token rotate prints the token once", () =>
    rotateHealthTokenByCli());

  const root = await openSession("admin-health-root", { access: "privileged" });
  await loginAs(root, state.admin, "admin-password", "authenticated");

  const report =
    await test.step("with the token the probe answers what the fresh report says", async () => {
      const fresh = await apiOK<HealthReport>(root.page, url, "POST", `${HEALTH}/refresh`, 200);
      expect(fresh.stale, "a refresh just ran").toBe(false);
      return expectProbeMatchesReport(root, url, token);
    });

  await test.step("missing, wrong and repeated tokens say nothing about the token (D11, D52)", async () => {
    for (const [what, header, status, code] of [
      ["missing", undefined, 404, "not_found"],
      ["wrong", WRONG_TOKEN, 404, "not_found"],
      [
        "one character off",
        `${token.slice(0, -1)}${token.endsWith("A") ? "B" : "A"}`,
        404,
        "not_found",
      ],
      ["repeated", [token, token], 422, "validation_failed"],
    ] as const) {
      const r = await probe(header as string | string[] | undefined);
      expect({ status: r.status, code: r.body?.code }, what).toEqual({ status, code });
      expect(JSON.stringify(r.body ?? {}), `${what}: no check ID in a refusal`).not.toMatch(
        /"failed"/,
      );
    }
    // Credentials are ignored: the root session's cookie without the header.
    const withCookie = await root.page.request.get("/health");
    expect(withCookie.status(), "a session cookie is no token").toBe(404);
  });

  await test.step("halvo health exits by the stored status (D15)", async () => {
    const want = report.failed_count > 0 || report.stale ? 2 : report.warning_count > 0 ? 1 : 0;
    expect(await halvoHealthExit()).toBe(want);
  });

  await test.step("the API rotation needs the human root in sudo; the old token ends at once (D35)", async () => {
    expect(await refused(root.page, url, "POST", `${HEALTH}/token`), "without sudo").toMatchObject({
      status: 403,
      code: "sudo_required",
    });
    await sudoPassword(root, "admin-password");
    const res = await root.page.request.post(`${HEALTH}/token`, { headers: { Origin: url } });
    const created = (await res.json().catch(() => ({}))) as Partial<HealthTokenCreated>;
    if (typeof created.token === "string" && HEALTH_TOKEN_FORM.test(created.token)) {
      registerSecret("health-token", created.token);
    }
    expect(res.status(), "POST /api/application/health/token").toBe(201);
    expect(created.token).toMatch(HEALTH_TOKEN_FORM);
    expect(created.token).not.toBe(token);
    expect((await probe(token)).status, "the CLI's token stopped working").toBe(404);
    await expectProbeMatchesReport(root, url, created.token as string);
  });

  await test.step("a user without admin.health.read reads no report", async () => {
    const user = await openSession("admin-health-user", { access: "nonPrivileged" });
    await loginAs(user, state.user, "user-password", "authenticated");
    for (const [method, path] of [
      ["GET", HEALTH],
      ["POST", `${HEALTH}/refresh`],
    ] as const) {
      expect(await refused(user.page, url, method, path), `${method} ${path}`).toMatchObject({
        status: 403,
        code: "forbidden",
      });
    }
  });
});

// AC: SPEC-0010 AC-07
test("AC-07: panel logs from the run's HALVO_LOG_DIR: list, page, download, no secret (D12, D34, D50; S-13)", async ({
  run: state,
  openSession,
}, testInfo) => {
  const url = state.panelURL;
  const logDir = state.panelLogDir;
  if (logDir === undefined) throw new Error("the admin suite runs with a panel log directory");
  const today = todayUTC();
  const todayFile = join(logDir, `panel-${today}.jsonl`);

  await test.step("serve created the log directory 0700 and today's file 0600 (D34, D50)", async () => {
    expect(statSync(logDir).mode & 0o777, logDir).toBe(0o700);
    expect(statSync(todayFile).mode & 0o777, todayFile).toBe(0o600);
    expect(statSync(todayFile).size).toBeGreaterThan(0);
  });

  const root = await openSession("admin-logs-root", { access: "privileged" });
  await loginAs(root, state.admin, "admin-password", "authenticated");
  await sudoPassword(root, "admin-password");
  // A secret setting (root-only, write-only): its value must never reach a
  // log line (S-13); the change is logged by key name only.
  const secretSetting = `e2e-${runDir().slice(-6)}-${Date.now().toString(36)}-smtp-secret`;
  registerSecret("secret-setting", secretSetting);
  try {
    await test.step("store a secret setting", async () => {
      await apiOK(root.page, url, "PATCH", SETTINGS, 200, {
        values: { "mail.password": secretSetting },
      });
    });

    await test.step("the list holds today with its size; a page filters by level (D12)", async () => {
      const days = await apiOK<PanelLogDayList>(root.page, url, "GET", LOGS, 200);
      const day = days.data.find((d) => d.date === today);
      expect(day, `today (${today}) is listed`).toBeDefined();
      expect(day?.size_bytes).toBeGreaterThan(0);
      expect(day?.parts).toBeGreaterThanOrEqual(1);
      const page = await apiOK<PanelLogPage>(
        root.page,
        url,
        "GET",
        `${LOGS}/${today}?level=warn&limit=50`,
        200,
      );
      expect(page.date).toBe(today);
      expect(page.lines.length).toBeLessThanOrEqual(50);
      for (const line of page.lines) {
        const level = String((JSON.parse(line) as { level?: unknown }).level);
        expect(["WARN", "ERROR"], `level of a warn page line: ${level}`).toContain(level);
      }
      expect(await refused(root.page, url, "GET", `${LOGS}/2026-13-45`)).toMatchObject({
        status: 422,
        code: "validation_failed",
      });
      expect(await refused(root.page, url, "GET", `${LOGS}/2000-01-01`)).toMatchObject({
        status: 404,
        code: "logs_not_found",
      });
    });

    const saved = await test.step("the logs page downloads today's file", async () => {
      const { page } = root;
      await page.goto("/admin/logs");
      const link = page.getByRole("link", { name: "Download the day", exact: true });
      await expect(link).toBeVisible();
      const [download] = await Promise.all([page.waitForEvent("download"), link.click()]);
      expect(download.suggestedFilename()).toBe(`panel-${today}.jsonl`);
      const path = testInfo.outputPath(`panel-${today}.jsonl`);
      await download.saveAs(path);
      return path;
    });

    await test.step("the download is the day's file in HALVO_LOG_DIR, as JSON lines", async () => {
      const got = readFileSync(saved);
      const disk = readFileSync(todayFile); // read after the download: the file only grows
      expect(got.length).toBeGreaterThan(0);
      expect(disk.subarray(0, got.length).equals(got), "the download is a prefix of the file").toBe(
        true,
      );
      const complete = got.toString("utf8").split("\n").slice(0, -1);
      expect(complete.length).toBeGreaterThan(0);
      for (const line of complete) {
        expect(() => JSON.parse(line), "every line is one JSON record").not.toThrow();
      }
    });

    await test.step("neither the download nor the files carry a registered secret (S-13)", async () => {
      const files = readdirSync(logDir).map((f) => join(logDir, f));
      const findings = scanFiles([saved, ...files], readSecrets(), runDir());
      expect(findings.map((f) => `${f.label} in ${f.where}`)).toEqual([]);
    });

    await test.step("a user without admin.logs.read reads no log", async () => {
      const user = await openSession("admin-logs-user", { access: "nonPrivileged" });
      await loginAs(user, state.user, "user-password", "authenticated");
      for (const path of [LOGS, `${LOGS}/${today}`, `${LOGS}/${today}/download`]) {
        expect(await refused(user.page, url, "GET", path), path).toMatchObject({
          status: 403,
          code: "forbidden",
        });
      }
    });
  } finally {
    await apiOK(root.page, url, "PATCH", SETTINGS, 200, { values: { "mail.password": "" } });
  }
});
