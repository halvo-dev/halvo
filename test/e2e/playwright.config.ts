// Playwright configuration of the E2E suites (SPEC-0001 AC-47–AC-50,
// TASK-0011; SPEC-0002 AC-39 E, AC-40–AC-43, TASK-0020; SPEC-0003 AC-42 E,
// AC-43 E, AC-44–AC-47, TASK-0026; SPEC-0004 AC-37 E, AC-41–AC-44, AC-54,
// TASK-0036; SPEC-0005 AC-35 E, AC-36–AC-39, TASK-0046).
//
// Real panel, daemon (as root), Docker and PostgreSQL, brought up by the
// global setup. Tracing, HAR and screenshots are managed by
// harness/fixtures.ts so that secrets can be kept out of them; the built-in
// recorders stay off.
//
// Two suites share the stack and the M1 flow, which enrolls the node:
//   deterministic (default, `task e2e`): m1 → eggs → m3 → resources-pages →
//     [resources-hard | resources-measured] → resources-update →
//     core-network → core-subusers → core-pages → core-lifecycle →
//     features → [core-network-restart → nodelink-v113, artifacts];
//     owner-parity (parity-v1-owner-*.spec.ts, TASK-0609) runs after m1 only;
//     local test images only, no internet (SPEC-0002 D22). m3 is the
//     SPEC-0003 files, SFTP and revocation flow (TASK-0026); the resources
//     projects are SPEC-0004 (TASK-0036): resources-hard runs on the
//     xfs-prjquota and ext4-project data filesystem tiers, resources-measured
//     on ext4-noproject, neither on the default tier (HALVO_E2E_DATA_FS,
//     harness/datafs.ts).
//   online (HALVO_E2E_SUITE=online, `task e2e:eggs`): m1 → [eggs-online →
//     resources-online, features-online] → artifacts; community and default
//     eggs, image pulls and downloads; features is SPEC-0013's EULA and
//     Java-version flows (TASK-0126), features-online the same on Paper.
//     With HALVO_E2E_STEAMCMD=1 (TASK-0567, nightly.yml): m1 →
//     eggs-steamcmd → artifacts instead, which downloads whole games.
//   schedules and databases (HALVO_E2E_SCHED_DB=1, `task e2e:sched-db`,
//     SPEC-0007/TASK-0066): m1 → [schedules, databases] → artifacts, on the
//     schedule-clock panel (tools/schedpanel) with a MariaDB host on the node.
//   activity, mail and webhooks (HALVO_E2E_ACTIVITY=1, `task e2e:activity`,
//     SPEC-0008/TASK-0075): m1 → [mail, activity] → artifacts, on the
//     shipped `halvo serve` with a loopback SMTP sink and webhook receiver.
//   authentication and account (HALVO_E2E_AUTH=1, `task e2e:auth`,
//     SPEC-0009/TASK-0089): m1 → [auth-factors, auth-oidc, auth-sftp-keys,
//     auth-revocation, auth-account] → auth-enforcement → artifacts, on
//     the shipped `halvo serve` with the public URL on localhost (passkeys,
//     D6), a fake OIDC provider on loopback (tools/fakeidp) and Chromium's
//     virtual authenticator.
//   network (HALVO_E2E_NETWORK=1, `task e2e:network`, SPEC-0013/TASK-0126):
//     m1 → network-macvlan → artifacts, on the shipped `halvo serve` in the
//     sudo node mode, with halvod's --macvlan-parent on the D29 veth topology
//     (harness/macvlan.ts).
//   administration (HALVO_E2E_ADMIN=1, `task e2e:admin`,
//     SPEC-0010/TASK-0096): m1 → [admin-roles, admin-health-logs,
//     compat-foundation, admin-parity] → artifacts, on the shipped `halvo serve` with
//     HALVO_LOG_DIR in the run directory (D50). admin-parity is
//     parity-v1-admin-*.spec.ts (TASK-0610).
//   transfers and mounts (HALVO_E2E_TRANSFERS=1 with the backup fixture,
//     `task e2e:transfers`, SPEC-0011/TASK-0110): m1 → transfers →
//     artifacts, with a second node in docker:dind (harness/node2.ts).
//   parity remainder (HALVO_E2E_PARITY=1, `task e2e:parity`,
//     SPEC-0014/TASK-0138): m1 → parity → artifacts, on the shipped
//     `halvo serve` (public URL on localhost) with a halvo_e2e halvod and
//     the TASK-0110 second node (harness/parity.ts).

import { defineConfig, devices, type Project } from "@playwright/test";
import { activityFromEnv } from "./harness/activity.ts";
import { adminSuiteFromEnv } from "./harness/admin-accounts.ts";
import { authFromEnv } from "./harness/auth-accounts.ts";
import { dataFsFromEnv } from "./harness/datafs.ts";
import { networkSuiteFromEnv } from "./harness/macvlan.ts";
import { transfersFromEnv } from "./harness/node2.ts";
import { parityFromEnv } from "./harness/parity.ts";
import { suiteFromEnv, TEST_RESULTS_DIR } from "./harness/run-state.ts";
import { schedDbFromEnv } from "./harness/scheddb.ts";

const suite = suiteFromEnv();
const backupsEnabled = process.env.HALVO_E2E_BACKUP_FIXTURE === "1";
const backupsOnly = process.env.HALVO_E2E_ONLY_BACKUPS === "1";
// SPEC-0007 (TASK-0066, `task e2e:sched-db`): M1, then the schedule and
// database flows on the schedule-clock panel; no earlier flow projects.
const schedDb = schedDbFromEnv();
// SPEC-0008 (TASK-0075, `task e2e:activity`): M1, then the mail and the
// activity/webhook flows; no earlier flow projects.
const activity = activityFromEnv();
// SPEC-0009 (TASK-0089, `task e2e:auth`): M1, then the auth flows; no
// earlier flow projects.
const auth = authFromEnv();
// SPEC-0010 (TASK-0096, `task e2e:admin`): M1, then the admin flows; no
// earlier flow projects.
const adminSuite = adminSuiteFromEnv();
// SPEC-0011 (TASK-0110, `task e2e:transfers`): M1, then the transfer and
// mount flow with a second node in docker:dind, on the backup fixture
// panel; no earlier flow projects and no backup project.
const transfers = transfersFromEnv();
// SPEC-0013 (TASK-0126, `task e2e:network`): M1, then the macvlan flow in
// the sudo node mode on the D29 topology; no earlier flow projects.
const network = networkSuiteFromEnv();
// SPEC-0014 (TASK-0138, `task e2e:parity`): M1, then the parity flow; no
// earlier flow projects.
const parity = parityFromEnv();
const dataFs = dataFsFromEnv();
const flow = suite === "online" ? "eggs-online" : "eggs";
const steamcmd = suite === "online" && process.env.HALVO_E2E_STEAMCMD === "1";
const chrome = { ...devices["Desktop Chrome"] };

/** SPEC-0009 (TASK-0089): the auth projects before the enforcement flow. */
const AUTH_PROJECTS = [
  { name: "auth-factors", spec: /auth-factors\.spec\.ts$/ },
  { name: "auth-oidc", spec: /auth-oidc\.spec\.ts$/ },
  { name: "auth-sftp-keys", spec: /auth-sftp-keys\.spec\.ts$/ },
  { name: "auth-revocation", spec: /auth-revocation\.spec\.ts$/ },
  { name: "auth-account", spec: /auth-account\.spec\.ts$/ },
];

/** SPEC-0010 (TASK-0096): the admin projects, each after M1 and independent of the other. */
const ADMIN_PROJECTS = [
  { name: "admin-roles", spec: /admin-roles\.spec\.ts$/ },
  { name: "admin-health-logs", spec: /admin-health-logs\.spec\.ts$/ },
  { name: "compat-foundation", spec: /compat-foundation\.spec\.ts$/ },
  // TASK-0610: one project for all, so a new file cannot be left out.
  { name: "admin-parity", spec: /parity-v1-admin-[^/]*\.spec\.ts$/ },
];

/** One project per flow, each after the previous one (they share the node). */
function chain(flows: Array<{ name: string; spec: RegExp }>, after: string): Project[] {
  let previous = after;
  return flows.map(({ name, spec }) => {
    const project: Project = { name, testMatch: spec, dependencies: [previous], use: chrome };
    previous = name;
    return project;
  });
}

const tierFlow =
  dataFs === "xfs-prjquota" || dataFs === "ext4-project"
    ? [{ name: "resources-hard", spec: /resources-hard\.spec\.ts$/ }]
    : dataFs === "ext4-noproject"
      ? [{ name: "resources-measured", spec: /resources-measured\.spec\.ts$/ }]
      : [];

const later =
  suite === "online"
    ? chain([{ name: "resources-online", spec: /resources-online\.spec\.ts$/ }], flow)
    : chain(
        [
          // SPEC-0003 (deterministic suite only): files, SFTP and revocation
          // on the node of the M1 flow, with the native egg it imported.
          { name: "m3", spec: /m3-files\.spec\.ts$/ },
          { name: "resources-pages", spec: /resources-pages\.spec\.ts$/ },
          ...tierFlow,
          { name: "resources-update", spec: /resources-update\.spec\.ts$/ },
          // SPEC-0005 (TASK-0046): network, subusers, the changed pages, then
          // the lifecycle flow, which deletes its server.
          { name: "core-network", spec: /core-network\.spec\.ts$/ },
          { name: "core-subusers", spec: /core-subusers\.spec\.ts$/ },
          { name: "core-pages", spec: /core-pages\.spec\.ts$/ },
          { name: "core-lifecycle", spec: /core-lifecycle\.spec\.ts$/ },
          // SPEC-0013 AC-07 (TASK-0126): the EULA and Java-version flows on
          // the test server, and a failed backup's notification.
          { name: "features", spec: /features-flow\.spec\.ts$/ },
        ],
        flow,
      );
/**
 * TASK-0609: the server-owner features on the real stack. One project for
 * every parity-v1-owner-*.spec.ts, so a new file cannot be left out. The
 * specs need nothing but the node of M1, create and delete their own servers
 * and run one after the other in the suite's one worker. The deterministic
 * suite on the host's own filesystem only: none of them depends on the data
 * filesystem, so the tiers, the focused suites and the online suite leave
 * them out.
 */
const OWNER_PARITY: Project[] =
  suite === "deterministic" && dataFs === "default"
    ? [
        {
          name: "owner-parity",
          testMatch: /parity-v1-owner-[^/]*\.spec\.ts$/,
          dependencies: ["m1"],
          use: chrome,
        },
      ]
    : [];
/** The project the artifact scan runs after: the last flow of the suite. */
const last = later[later.length - 1]?.name ?? flow;
/**
 * SPEC-0005 AC-36's restart (TASK-0046): after the last flow, beside the
 * artifact scan, so a failing restart skips neither the earlier SPEC-0005
 * projects nor the scan (the teardown scans its recordings too). The online
 * suite has no restart project; its slot holds SPEC-0013's Paper flows.
 */
const restart: Project[] =
  suite === "online"
    ? [
        // SPEC-0013 AC-07 (TASK-0126, D30(6)): the EULA and Java-version
        // flows on the community Paper egg, after M1 only, so an upstream
        // failure of another online egg does not skip them.
        {
          name: "features-online",
          testMatch: /features-online\.spec\.ts$/,
          dependencies: ["m1"],
          use: chrome,
        },
      ]
    : [
        {
          name: "core-network-restart",
          testMatch: /core-network-restart\.spec\.ts$/,
          dependencies: [last],
          use: chrome,
        },
        // TASK-0674: the features of NodeLink v1.13. It restarts the daemon
        // with other flags and deletes every server of the node, so it comes
        // after the last project that needs one.
        {
          name: "nodelink-v113",
          testMatch: /nodelink-v113\.spec\.ts$/,
          dependencies: ["core-network-restart"],
          use: chrome,
        },
      ];

export default defineConfig({
  testDir: "./specs",
  outputDir: TEST_RESULTS_DIR,
  globalSetup: "./harness/global-setup.ts",
  // One stack per run, one worker: the flow tests share the node and servers.
  workers: 1,
  fullyParallel: false,
  forbidOnly: process.env.CI !== undefined,
  retries: 0,
  timeout: 5 * 60_000,
  expect: { timeout: 15_000 },
  reporter: [["./harness/reporter.ts"]],
  use: {
    trace: "off",
    screenshot: "off",
    video: "off",
    locale: "en-US",
    // An action on a locator that never matches fails here instead of
    // waiting out the whole test timeout (up to 43 min in the online suite).
    // Long waits are explicit expect timeouts in the specs.
    actionTimeout: 60_000,
  },
  projects: [
    {
      name: "m1",
      testMatch: /m1-flow\.spec\.ts$/,
      use: { ...devices["Desktop Chrome"] },
    },
    ...(!backupsOnly &&
    !schedDb &&
    !activity &&
    !auth &&
    !adminSuite &&
    !transfers &&
    !parity &&
    !network &&
    !steamcmd
      ? [
          {
            name: flow,
            testMatch: suite === "online" ? /eggs-online\.spec\.ts$/ : /eggs-flow\.spec\.ts$/,
            dependencies: ["m1"],
            use: { ...devices["Desktop Chrome"] },
          },
          ...later,
          ...restart,
          ...OWNER_PARITY,
        ]
      : []),
    ...(steamcmd
      ? [
          {
            name: "eggs-steamcmd",
            testMatch: /eggs-steamcmd-online\.spec\.ts$/,
            dependencies: ["m1"],
            use: chrome,
          },
        ]
      : []),
    ...(backupsEnabled && !transfers
      ? [
          {
            name: "backups",
            testMatch: /backups-flow\.spec\.ts$/,
            dependencies: [backupsOnly ? "m1" : "core-network-restart"],
            use: chrome,
          },
        ]
      : []),
    ...(schedDb
      ? [
          // AC-16 and AC-17: both after M1 enrolled the node; one worker
          // runs them one after the other.
          {
            name: "schedules",
            testMatch: /sched-flow\.spec\.ts$/,
            dependencies: ["m1"],
            use: chrome,
          },
          { name: "databases", testMatch: /db-flow\.spec\.ts$/, dependencies: ["m1"], use: chrome },
        ]
      : []),
    ...(activity
      ? [
          // AC-15, AC-23: both after M1 enrolled the node; independent of
          // each other, so a failure in one does not skip the other.
          { name: "mail", testMatch: /mail-flow\.spec\.ts$/, dependencies: ["m1"], use: chrome },
          {
            name: "activity",
            testMatch: /activity-flow\.spec\.ts$/,
            dependencies: ["m1"],
            use: chrome,
          },
        ]
      : []),
    ...(auth
      ? [
          // AC-16: each after M1 enrolled the node and independent of the
          // others, so a failure in one does not skip the rest. Chromium
          // only (CDP virtual authenticator).
          ...AUTH_PROJECTS.map(({ name, spec }) => ({
            name,
            testMatch: spec,
            dependencies: ["m1"],
            use: chrome,
          })),
          // Last: `auth.mfa_required = admins` covers every root admin
          // without a factor (the run's e2e-admin included) until it is
          // reset, so no other auth project may run beside or after it.
          {
            name: "auth-enforcement",
            testMatch: /auth-enforcement\.spec\.ts$/,
            dependencies: AUTH_PROJECTS.map((p) => p.name),
            use: chrome,
          },
        ]
      : []),
    ...(adminSuite
      ? // AC-07: both after M1 enrolled the node; a failure in one does not
        // skip the other.
        ADMIN_PROJECTS.map(({ name, spec }) => ({
          name,
          testMatch: spec,
          dependencies: ["m1"],
          use: chrome,
        }))
      : []),
    ...(transfers
      ? [
          {
            name: "transfers",
            testMatch: /transfers-flow\.spec\.ts$/,
            dependencies: ["m1"],
            use: chrome,
          },
        ]
      : []),
    ...(network
      ? [
          // AC-07 (D29): after M1 enrolled the node with --macvlan-parent.
          {
            name: "network-macvlan",
            testMatch: /network-macvlan\.spec\.ts$/,
            dependencies: ["m1"],
            use: chrome,
          },
        ]
      : []),
    ...(parity
      ? [{ name: "parity", testMatch: /parity-flow\.spec\.ts$/, dependencies: ["m1"], use: chrome }]
      : []),
    {
      name: "artifacts",
      testMatch: /artifacts\.spec\.ts$/,
      dependencies: transfers
        ? ["transfers"]
        : parity
          ? ["parity"]
          : schedDb
            ? ["schedules", "databases"]
            : activity
              ? ["mail", "activity"]
              : auth
                ? ["auth-enforcement"]
                : adminSuite
                  ? ADMIN_PROJECTS.map((p) => p.name)
                  : network
                    ? ["network-macvlan"]
                    : suite === "online"
                      ? steamcmd
                        ? ["eggs-steamcmd"]
                        : [last, "features-online"]
                      : [
                          backupsEnabled ? "backups" : last,
                          ...(backupsOnly || OWNER_PARITY.length === 0 ? [] : ["owner-parity"]),
                        ],
    },
  ],
});
