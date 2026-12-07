// TASK-0011 criterion 7 / SPEC-0001 AC-49, SPEC-0002 AC-43 (TASK-0020
// criterion 4): no artifact of the run contains a secret.
//
// Runs after the flow projects (Playwright project dependencies), when their
// traces, HAR files and screenshots are final. It copies the daemon's
// install logs into artifacts/logs, then reads every file under
// test/e2e/artifacts (test results, harness and product logs, install logs,
// the runner log, the online summary) and every entry of every trace
// archive, and fails on any registered secret value: passwords, tokens, the
// hidden egg variable values (the one-byte value as a token next to its
// variable name) and the egg-import URL token. The global teardown repeats
// the scan after a failed run.
//
// SPEC-0003 AC-47 (TASK-0026): also every files token, the changed and the
// wrong SFTP password, and the download form body: the browser's download
// POST must be in a HAR, with its token field redacted.
//
// SPEC-0009 (TASK-0089, negative case 1): no TOTP secret, recovery code, API
// key, OAuth code or state, IdP client secret or SSH private key; once no
// auth step is pending, each of these kinds must have been registered.
//
// SPEC-0010 (TASK-0096, negative case 1): no health token or secret setting
// value; the panel's log files of HALVO_LOG_DIR are copied into
// artifacts/logs first, so the scan reads them unredacted.

import { readFileSync } from "node:fs";
import { ACTIVITY_SECRET_KINDS, PLANTED_LABELS } from "../harness/activity.ts";
import { ADMIN_SECRET_KINDS, copyPanelLogs } from "../harness/admin.ts";
import { AUTH_PENDING_SECRET_KINDS, AUTH_SECRET_KINDS } from "../harness/auth.ts";
import { copyInstallLogs } from "../harness/daemon.ts";
import { expect, test } from "../harness/fixtures.ts";
import { downloadPosts, fsCredentialLeaks, tokenRedacted } from "../harness/har.ts";
import { PARITY_SECRET_KINDS } from "../harness/parity.ts";
import { runPending, WAITS_FOR } from "../harness/pending.ts";
import { countMarkers, listFiles, scanTree } from "../harness/redact.ts";
import { ARTIFACTS_DIR, readPlanted, readSecrets, TEST_RESULTS_DIR } from "../harness/run-state.ts";
import { TRANSFER_SECRET_KINDS } from "../harness/transfers.ts";

const M1_KINDS = [
  "admin-password",
  "user-password",
  "postgres-password",
  "database-url",
  "session-cookie",
  "enrollment-token",
  "enrollment-command",
  "console-token",
];
/** Registered by the deterministic egg flow (eggs-flow.spec.ts). */
const EGG_KINDS = ["hidden-variable", "hidden-variable-one-byte", "url-import-token"];
/** Registered by the M3 flow (m3-files.spec.ts, deterministic suite). */
const M3_KINDS = [
  "files-token",
  "user-password-new",
  "sftp-wrong-password",
  // TASK-0133's download session (review F3 of TASK-0126).
  "download-session-cookie",
];
/**
 * SPEC-0005 (TASK-0046): the accounts of the core-operations flows and the
 * lifecycle server's hidden value. AC-39: the owner's and the subuser's
 * sessions were also scanned for hidden values before redaction
 * (harness/access.ts, `access: "nonPrivileged"`).
 */
const CORE_KINDS = ["owner-password", "subuser-password", "hidden-variable-core"];

// AC: SPEC-0003 AC-47
// AC: SPEC-0002 AC-43
// AC: SPEC-0004 AC-44
test("no artifact contains a secret of the run", async ({ run: state }) => {
  const installLogs = await copyInstallLogs(state);
  // SPEC-0010 D50 (TASK-0096): the panel's own log files.
  const panelLogs = state.panelLogDir === undefined ? 0 : copyPanelLogs(state.panelLogDir);
  /** The full deterministic chain ran (not one of the focused suites). */
  const fullChain =
    state.suite === "deterministic" &&
    !state.backupsOnly &&
    !state.schedDb &&
    !state.activity &&
    !state.auth &&
    !state.adminSuite &&
    !state.transfers &&
    !state.network &&
    !state.parity;
  if (fullChain) {
    // Server A and B (no install), the egg server and the failing server (two attempts).
    expect(installLogs, "install logs copied for the scan").toBeGreaterThan(0);
  }

  const secrets = readSecrets();
  const kinds = new Set(secrets.map((s) => s.label.replace(/#\d+$/, "")));
  // The scan is only meaningful if every kind of secret was seen during the run.
  const required = fullChain ? [...M1_KINDS, ...EGG_KINDS, ...M3_KINDS, ...CORE_KINDS] : M1_KINDS;
  // SPEC-0011 (TASK-0110): the transfer suite uses the fixture panel for its
  // gateway backups only; its own kinds are listed below.
  if (state.backupsEnabled && !state.transfers)
    required.push(
      "backup-server-key",
      "backup-recovery-password",
      "backup-gateway-credential",
      "backup-s3-secret",
      "backup-recovery-words",
    );
  if (state.transfers) required.push("backup-recovery-words", ...TRANSFER_SECRET_KINDS);
  // SPEC-0007 (TASK-0066): the MariaDB root password and the database
  // passwords before and after the rotation (db-flow.spec.ts).
  if (state.schedDb) required.push("database-root-password", "database-password");
  // SPEC-0008 (TASK-0075): the SMTP credential, the mail link tokens, the
  // passwords chosen on the setup and reset pages and the webhook secrets
  // (mail-flow.spec.ts, activity-flow.spec.ts).
  if (state.activity) required.push(...ACTIVITY_SECRET_KINDS);
  // SPEC-0009 (TASK-0089): the run's auth account passwords and the values
  // of the flows that run; those of the pending steps once none is pending.
  if (state.auth) {
    required.push("auth-totp-password", "auth-root-password", ...AUTH_SECRET_KINDS);
    if (runPending() || Object.keys(WAITS_FOR).length === 0) {
      required.push(...AUTH_PENDING_SECRET_KINDS);
    }
  }
  // SPEC-0010 (TASK-0096): the admin accounts' passwords; the health tokens
  // and the secret setting once no admin step is pending.
  if (state.adminSuite) {
    required.push("admin-delegate-password", "admin-root2-password");
    if (runPending() || Object.keys(WAITS_FOR).length === 0) {
      required.push(...ADMIN_SECRET_KINDS);
      expect(panelLogs, "panel log files copied for the scan").toBeGreaterThan(0);
    }
  }
  // SPEC-0014 (TASK-0138): the parity flow's files tokens (the File API, the
  // browser's session form), the download-session cookies and the console
  // tokens of its socket checks (parity-flow.spec.ts).
  if (state.parity) required.push(...PARITY_SECRET_KINDS);
  expect([...kinds].sort()).toEqual(expect.arrayContaining(required));
  // SPEC-0008 D39, AC-23: the planted console values are scanned for, not redacted.
  const planted = readPlanted();
  if (state.activity) {
    expect(planted.map((p) => p.label).sort(), "planted values of the D39 flow").toEqual(
      [...PLANTED_LABELS].sort(),
    );
  }

  const files = listFiles(TEST_RESULTS_DIR);
  expect(files.filter((f) => /-trace-\d+\.zip$/.test(f)).length, "trace archives").toBeGreaterThan(
    0,
  );
  expect(files.filter((f) => f.endsWith(".har")).length, "HAR files").toBeGreaterThan(0);
  expect(
    files.filter((f) => f.endsWith("-enrollment-masked.png")).length,
    "masked screenshot",
  ).toBe(1);
  // Secrets did reach the recordings (cookies, tokens, hidden values in the
  // admin server view) and were replaced there.
  expect(countMarkers(TEST_RESULTS_DIR), "redaction markers").toBeGreaterThan(0);

  if (fullChain) {
    // AC-47: the download form body reached a HAR and its token was redacted.
    const posts = files
      .filter((f) => f.endsWith(".har"))
      .flatMap((f) => downloadPosts(readFileSync(f, "utf8")));
    expect(posts.length, "download form POSTs recorded in HAR files").toBeGreaterThan(0);
    expect(
      posts.filter((p) => !tokenRedacted(p)).map((p) => p.url),
      "download form POSTs with a token field that is not redacted",
    ).toEqual([]);
  }

  // A credential never travels in a File API URL or its Referer (every suite).
  expect(
    files
      .filter((f) => f.endsWith(".har"))
      .flatMap((f) => fsCredentialLeaks(readFileSync(f, "utf8")).map((l) => `${l} in ${f}`)),
    "File API URLs or Referers with a token",
  ).toEqual([]);

  const findings = scanTree(ARTIFACTS_DIR, [...secrets, ...planted]);
  expect(findings.map((f) => `${f.label} in ${f.where}`)).toEqual([]);
});

if (process.env.HALVO_E2E_BACKUP_FIXTURE === "1" && process.env.HALVO_E2E_TRANSFERS !== "1") {
  // AC: SPEC-0006 AC-38
  test("backup artifacts contain no repository or recovery secret", async ({ run: state }) => {
    // Another suite's generic scan cannot prove that these credentials were exercised.
    expect(state.backupsEnabled).toBe(true);
    expect(state.transfers).not.toBe(true);
    const secrets = readSecrets();
    const kinds = new Set(secrets.map((secret) => secret.label.replace(/#\d+$/, "")));
    expect([...kinds]).toEqual(
      expect.arrayContaining([
        "backup-server-key",
        "backup-recovery-password",
        "backup-gateway-credential",
        "backup-s3-secret",
        "backup-recovery-words",
      ]),
    );
    const findings = scanTree(ARTIFACTS_DIR, [...secrets, ...readPlanted()]);
    expect(findings.map((finding) => `${finding.label} in ${finding.where}`)).toEqual([]);
  });
}
