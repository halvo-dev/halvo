// SPEC-0013 AC-07 (TASK-0126, D12, D30(6); T-E01): the EULA and
// Java-version flows on the community Paper egg in the online suite
// (`task e2e:eggs`), against the real image pulls and downloads.
//
// The Paper egg of the importer corpus enables `eula`, `java_version` and
// `pid_limit` and lists Java 21, 17, 16, 11 and 8. It is imported unchanged
// except for its name (the online egg flow imports the same egg). A server
// of the owner with Paper 1.21.4 on "Java 17" cannot start: Paper's launcher
// is compiled for Java 21, so the JVM prints UnsupportedClassVersionError
// and exits; after the crash policy's one restart (SPEC-0014 D1) the server
// is offline and crash-locked, with the Java-version notice. The owner's
// dialog switches to "Java 21" and starts it (a manual start clears the
// lock); Paper then stops because the EULA is not accepted (the egg has no
// EULA variable here, on purpose), the EULA notice follows, and the owner's
// dialog writes eula=true and starts it; Paper reaches its started line.
// The result goes to artifacts/online-summary.md like every online egg
// (D22): an upstream failure is reported there and in the test failure.

import { readFileSync } from "node:fs";
import { daemonProblems } from "../harness/daemon.ts";
import {
  confirmPreview,
  createServer,
  type EggDefinition,
  importPreview,
  waitForInstallDone,
} from "../harness/eggs.ts";
import { expect, login, type Session, test } from "../harness/fixtures.ts";
import {
  clientServer,
  type CoreServer,
  deleteServer,
  userId,
  waitForCoreServer,
} from "../harness/network.ts";
import {
  type EggRunReport,
  failingUpstream,
  findCorpusEgg,
  imageResults,
  upstreamURLs,
  writeReport,
} from "../harness/online.ts";
import { ONLINE_MEMORY_OVERALLOCATION, patchNodeSettings } from "../harness/resources.ts";
import { readState } from "../harness/run-state.ts";
import { consoleInput, consoleReady, featureUi, routes } from "../harness/ui.ts";

const EGG_NAME = "Paper (SPEC-0013 egg features)";
const SERVER_NAME = "e2e-online-paper-features";
const LIMITS = { memory_mib: 2048, cpu_percent: 200, disk_mib: 3072 };
const PINS = { MINECRAFT_VERSION: "1.21.4", BUILD_NUMBER: "latest" };
const OLD_JAVA = "Java 17";
const NEW_JAVA = "Java 21";
const INSTALL_TIMEOUT = 20 * 60_000;
const START_TIMEOUT = 10 * 60_000;
const userns = process.env.HALVO_E2E_USERNS_REMAP ?? "unknown";
const SUMMARY_HEADER = `## SPEC-0002 online egg suite (userns-remap: ${userns})`;

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("no node in the run state: the M1 flow did not enroll one");
  return id;
}

/**
 * Waits until `feature`'s notice is shown and the server stays offline: the
 * crash policy (SPEC-0014 D1) restarts a crashed server once and locks it at
 * the next crash within 60 s, so only a crash-locked offline server waits for
 * the dialog's start (a start during the policy's restart would be refused).
 */
async function offlineWithNotice(
  owner: Session,
  serverId: string,
  feature: string,
  what: string,
): Promise<CoreServer> {
  const ui = featureUi(owner.page);
  await expect(ui.notice(feature), what).toBeVisible({ timeout: START_TIMEOUT });
  return waitForCoreServer(
    owner.page,
    readState().panelURL,
    serverId,
    `${what}: offline and crash-locked`,
    (s) => s.runtime_state === "offline" && s.crash_locked === true,
    START_TIMEOUT,
  );
}

// AC: SPEC-0013 AC-07
test("AC-07 (D30(6)): Paper: Java-version switch, then the EULA, then running", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(INSTALL_TIMEOUT + 4 * START_TIMEOUT);
  const url = state.panelURL;
  const corpusFile = findCorpusEgg(/^paper$/i, "HALVO_E2E_EGG_PAPER");
  const report: EggRunReport = {
    egg: "Paper (SPEC-0013 EULA and Java-version flows)",
    corpusFile,
    importedBy: "paste (renamed)",
    outcome: "failed before the import",
    importToRunningSeconds: null,
    images: [],
    urls: [],
  };
  let definition: EggDefinition | undefined;
  let installTail: string[] = [];
  let serverId = "";
  let failed = false;
  const admin = await openSession("features-online-admin", { access: "privileged" });
  try {
    await login(admin, state.admin, "admin-password");
    const importedAt = Date.now();
    const raw = JSON.parse(readFileSync(corpusFile, "utf8")) as Record<string, unknown>;
    const preview = await importPreview(admin.page, {
      paste: JSON.stringify({ ...raw, name: EGG_NAME }, null, 2),
    });
    expect(preview.error_count, JSON.stringify(preview.issues)).toBe(0);
    expect(preview.definition?.features).toEqual(
      expect.arrayContaining(["eula", "java_version"]),
    );
    const egg = await confirmPreview(admin.page);
    definition = egg.definition;
    report.outcome = "saved";
    expect(
      (
        await patchNodeSettings(admin.page, url, nodeId(), {
          memory_overallocation_percent: ONLINE_MEMORY_OVERALLOCATION,
        })
      ).status,
      "node memory overallocation",
    ).toBe(200);
    serverId = (
      await createServer(admin, url, {
        name: SERVER_NAME,
        node_id: nodeId(),
        egg_id: egg.id,
        owner_id: await userId(admin.page, url, state.owner.email),
        limits: LIMITS,
        image_label: OLD_JAVA,
        variables: Object.entries(PINS).map(([env_name, value]) => ({ env_name, value })),
      })
    ).id;
    const done = await waitForInstallDone(admin.page, serverId, INSTALL_TIMEOUT);
    installTail = done.install.log_tail;
    report.outcome = `provisioning ${done.server.provisioning}, install ${done.install.state}`;
    if (done.server.provisioning !== "ready" || done.install.state !== "succeeded") {
      throw new Error(`Paper: ${report.outcome}; daemon log:\n${daemonProblems(serverId)}`);
    }

    const owner = await openSession("features-online-owner", { access: "nonPrivileged" });
    await login(owner, state.owner, "owner-password");
    const ui = featureUi(owner.page);
    await owner.page.goto(routes.server(serverId));
    await consoleReady(owner.page);
    const start = await owner.page.request.post(`/api/client/servers/${serverId}/power`, {
      headers: { Origin: url },
      data: { action: "start" },
    });
    expect(start.status(), "start on Java 17").toBe(202);

    await test.step("Java version: the notice, the switch to Java 21 and a start", async () => {
      await offlineWithNotice(owner, serverId, "java_version", "Paper on Java 17");
      report.outcome = "java_version detected";
      await ui.review("java_version").click();
      await ui.imageRadio(NEW_JAVA).check();
      await ui
        .dialog("java_version")
        .getByRole("button", { name: ui.switchImage })
        .click();
      await expect(ui.outcome("java_version")).toHaveText(ui.imageRestarting, {
        timeout: 60_000,
      });
      const startup = await owner.page.request.get(`/api/client/servers/${serverId}/startup`);
      expect(((await startup.json()) as { image_label: string | null }).image_label).toBe(
        NEW_JAVA,
      );
    });

    await test.step("EULA: the notice, eula=true and a start → running", async () => {
      await owner.page.reload();
      await consoleReady(owner.page);
      await offlineWithNotice(owner, serverId, "eula", "Paper on Java 21 without the EULA");
      report.outcome = "eula detected";
      await ui.review("eula").click();
      await ui.dialog("eula").getByRole("button", { name: ui.acceptEula }).click();
      await expect(ui.outcome("eula")).toHaveText(ui.eulaRestarting, { timeout: 60_000 });
      await waitForCoreServer(
        owner.page,
        url,
        serverId,
        "Paper runs after the EULA",
        (s) => s.runtime_state === "running",
        START_TIMEOUT,
      );
      report.importToRunningSeconds = (Date.now() - importedAt) / 1000;
      report.outcome = "running";
      // The egg's started line, on Java 21 with the EULA accepted.
      const started = definition?.started.substrings[0];
      expect(started, "the Paper egg has a started line").toBeDefined();
      // Paper's first-start banner pushes the started line out of the visible
      // xterm rows, so search the retained output with the console's Find.
      await consoleInput(owner.page).focus();
      await owner.page.keyboard.press("Control+f");
      const find = owner.page.getByRole("searchbox", { name: "Find in the console output" });
      await expect(find).toBeFocused();
      await find.fill(started as string);
      await expect(owner.page.locator("[data-find-count]")).toHaveText(/ of /, {
        timeout: 60_000,
      });
    });

    const stop = await owner.page.request.post(`/api/client/servers/${serverId}/power`, {
      headers: { Origin: url },
      data: { action: "stop" },
    });
    expect(stop.status(), "stop").toBe(202);
    await waitForCoreServer(
      owner.page,
      url,
      serverId,
      "Paper stopped",
      (s: CoreServer) => s.runtime_state === "offline",
      START_TIMEOUT,
    );
    report.outcome = "succeeded (Java-version switch, EULA accepted, running, stopped)";
    expect((await clientServer(owner.page, url, serverId)).runtime_state).toBe("offline");
  } catch (err) {
    failed = true;
    if (definition !== undefined) {
      report.images = await imageResults(
        [OLD_JAVA, NEW_JAVA]
          .map((label) => definition?.images.find((i) => i.label === label))
          .filter((i): i is { label: string; ref: string } => i !== undefined)
          .map((i) => ({ ref: i.ref, role: "server" as const }))
          .concat(
            definition.install !== null
              ? [{ ref: definition.install.image, role: "installer" as const }]
              : [],
          ),
      );
      report.urls = await upstreamURLs(definition.install?.script ?? "", installTail, PINS);
    }
    throw new Error(
      `${err instanceof Error ? err.message : String(err)}\nupstream: ${failingUpstream(report)}` +
        (serverId === "" ? "" : `\ndaemon log:\n${daemonProblems(serverId)}`),
    );
  } finally {
    writeReport(report, SUMMARY_HEADER);
    // Review F8: the 2 GiB/3 GiB server must not count against the node's
    // admission and disk reserve for the other online projects. Asserted on
    // success; after a failure it is best effort, so the failure stays the
    // reported one.
    if (serverId !== "") {
      const removal = deleteServer(admin.page, url, serverId, "Paper");
      if (failed) await removal.catch(() => undefined);
      else await removal;
    }
  }
});
