// SteamCMD online suite (TASK-0567 AC-02): community eggs that install a
// game with SteamCMD, imported unchanged from the importer corpus, against
// the real internet. An anonymous Steam login, no credentials. Runs after
// the M1 flow, on the node it enrolled, only with HALVO_E2E_STEAMCMD=1:
//
//   HALVO_E2E_STEAMCMD=1 task e2e:eggs       (.github/workflows/nightly.yml)
//
// Rust fits a free GitHub-hosted runner (Steam lists about 1.5 GB to download
// and 5.6 GB installed; the runner has about 85 GiB free) and starts in shell
// mode. Necesse is one of the smallest games (about 0.1 GB and 0.3 GB) and
// starts without a shell, so a failure of both points at SteamCMD or the
// installer and not at a game.
//
// An install script that ends with exit code 0 proves little: it runs its
// last lines also after SteamCMD failed. The proof is the egg's done string,
// which the daemon looks for: only it takes the server to `running`.

import { randomBytes } from "node:crypto";
import { daemonProblems } from "../harness/daemon.ts";
import {
  confirmPreviewWithRequest,
  createServer,
  type EggDefinition,
  importPreview,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { expect, login, test } from "../harness/fixtures.ts";
import { deleteServer } from "../harness/network.ts";
import {
  type EggRunReport,
  failingUpstream,
  findCorpusEgg,
  imageResults,
  upstreamURLs,
  writeReport,
} from "../harness/online.ts";
import { capture } from "../harness/proc.ts";
import { ONLINE_MEMORY_OVERALLOCATION, patchNodeSettings } from "../harness/resources.ts";
import { readState, registerSecret } from "../harness/run-state.ts";
import { power as powerButtons, routes } from "../harness/ui.ts";

interface SteamEgg {
  title: string;
  name: RegExp;
  corpusFile: string;
  /** The egg's done string, as its file has it. */
  done: string;
  limits: { memory_mib: number; cpu_percent: number; disk_mib: number };
  /** Values an operator sets; the egg itself stays as it is. */
  variables: () => Record<string, string>;
  startTimeout: number;
}

const EGGS: SteamEgg[] = [
  {
    title: "Necesse",
    name: /^necesse$/i,
    corpusFile: "pelican-eggs-games-steamcmd/necesse--egg-pterodactyl-necesse.json",
    done: "Type help for list of commands.",
    limits: { memory_mib: 2048, cpu_percent: 200, disk_mib: 3072 },
    variables: () => ({}),
    startTimeout: 10 * 60_000,
  },
  {
    title: "Rust",
    name: /^rust$/i,
    corpusFile: "pelican-eggs-games-steamcmd/rust--vanilla--egg-pterodactyl-rust.json",
    done: "Server startup complete",
    limits: { memory_mib: 10_240, cpu_percent: 400, disk_mib: 14_336 },
    // The egg requires an RCON password and has none. The smallest map keeps
    // its generation short.
    variables: () => {
      const password = randomBytes(18).toString("hex");
      registerSecret("rust-rcon-password", password);
      return { RCON_PASS: password, WORLD_SIZE: "1000", MAX_PLAYERS: "10" };
    },
    startTimeout: 30 * 60_000,
  },
];

// The importer gives an install script 30 minutes; the image pulls come on top.
const INSTALL_TIMEOUT = 45 * 60_000;
// An imported egg's stop timeout is 10 minutes, then the daemon kills.
const STOP_TIMEOUT = 11 * 60_000;
const userns = process.env.HALVO_E2E_USERNS_REMAP ?? "unknown";
const SUMMARY_HEADER = `## TASK-0567 SteamCMD eggs (userns-remap: ${userns})`;

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("no node in the run state: the M1 flow did not enroll one");
  return id;
}

/** Free space of the runner's root file system in MiB: what a game takes is part of the report. */
async function freeMiB(): Promise<number> {
  const out = await capture("df", ["-Pm", "/"], { log: "steamcmd-disk.log", timeoutMs: 30_000 });
  return Number(out.trim().split("\n").at(-1)?.trim().split(/\s+/)[3]);
}

for (const egg of EGGS) {
  // Task: TASK-0567 AC-02
  test(`AC-02: ${egg.title} from its unmodified SteamCMD egg: import, install, start to the done string`, async ({
    run: state,
    openSession,
  }) => {
    test.setTimeout(INSTALL_TIMEOUT + egg.startTimeout + STOP_TIMEOUT + 10 * 60_000);
    const corpusFile = findCorpusEgg(egg.name, "", egg.corpusFile);
    const session = await openSession(`steamcmd-${egg.title.toLowerCase()}`, {
      access: "privileged",
    });
    const { page } = session;
    await login(session, state.admin, "admin-password");

    const report: EggRunReport = {
      egg: egg.title,
      corpusFile,
      importedBy: "file upload",
      outcome: "failed before the import",
      importToRunningSeconds: null,
      images: [],
      urls: [],
    };
    let definition: EggDefinition | undefined;
    let installTail: string[] = [];
    let serverId = "";
    let failed = true;
    const variables = egg.variables();
    try {
      const importedAt = Date.now();
      await test.step("import without errors and save it as it is", async () => {
        const preview = await importPreview(page, { file: corpusFile });
        expect(
          preview.issues.filter((i) => i.severity === "error").map((i) => i.code),
          `${egg.title} import errors`,
        ).toEqual([]);
        const { egg: saved, sent } = await confirmPreviewWithRequest(page);
        expect(sent.definition, "the preview is confirmed without an edit").toBeNull();
        definition = saved.definition;
        expect(definition.started.substrings, "the egg's done string").toEqual([egg.done]);
        report.outcome = "saved";

        // SPEC-0004 D42: the panel counts the memory of stopped servers too.
        const settings = await patchNodeSettings(page, state.panelURL, nodeId(), {
          memory_overallocation_percent: ONLINE_MEMORY_OVERALLOCATION,
        });
        expect(settings.status, "node memory overallocation").toBe(200);
        ({ id: serverId } = await createServer(session, state.panelURL, {
          name: `e2e-steamcmd-${egg.title.toLowerCase()}`,
          node_id: nodeId(),
          egg_id: saved.id,
          limits: egg.limits,
          variables: Object.entries(variables).map(([env_name, value]) => ({ env_name, value })),
        }));
      });

      const freeBefore = await freeMiB();
      await test.step("install with SteamCMD", async () => {
        const done = await waitForInstallDone(page, serverId, INSTALL_TIMEOUT);
        installTail = done.install.log_tail;
        report.outcome = `provisioning ${done.server.provisioning}, install ${done.install.state}`;
        const reason = done.server.provisioning_error_type ?? done.install.error_type ?? "-";
        expect(
          [done.server.provisioning, done.install.state],
          `${egg.title}: ${reason}, exit ${done.install.exit_code ?? "-"}; daemon log:\n${daemonProblems(serverId)}`,
        ).toEqual(["ready", "succeeded"]);
      });
      const installedMiB = freeBefore - (await freeMiB());

      await test.step(`start: the done string "${egg.done}" takes the server to running`, async () => {
        await page.goto(routes.server(serverId));
        await expect(powerButtons(page).start).toBeEnabled({ timeout: 60_000 });
        await powerButtons(page).start.click();
        await waitForRuntime(page, serverId, "running", egg.startTimeout).catch((err: unknown) => {
          throw new Error(
            `${egg.title} did not reach its done string; daemon log:\n${daemonProblems(serverId)}`,
            { cause: err },
          );
        });
        report.importToRunningSeconds = (Date.now() - importedAt) / 1000;
        report.outcome = "running";
      });

      await test.step("stop", async () => {
        await powerButtons(page).stop.click();
        await waitForRuntime(page, serverId, "offline", STOP_TIMEOUT);
      });
      report.outcome = `succeeded (installed, started, stopped; images and game took ${installedMiB} MiB)`;
      failed = false;
    } finally {
      if (definition !== undefined) {
        const def = definition;
        report.images = await imageResults([
          ...def.images.slice(0, 1).map((i) => ({ ref: i.ref, role: "server" as const })),
          ...(def.install === null ? [] : [{ ref: def.install.image, role: "installer" as const }]),
        ]);
        report.urls = await upstreamURLs(def.install?.script ?? "", installTail, variables);
      }
      writeReport(report, SUMMARY_HEADER);
      if (failed) console.log(`${egg.title}: ${failingUpstream(report)}`);
      // The next game needs the disk. After a failure this is best effort, so
      // that the failure stays the reported one.
      if (serverId !== "") {
        const removal = deleteServer(page, state.panelURL, serverId, egg.title);
        if (failed) await removal.catch(() => undefined);
        else await removal;
      }
    }
  });
}
