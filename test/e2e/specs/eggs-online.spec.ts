// SPEC-0002 online suite (`task e2e:eggs`, CI job e2e-eggs, D22; TASK-0020
// criterion 2): the community Paper, Vanilla and Velocity eggs of the
// importer corpus against the real internet: image pulls through the
// default prefixes (D46) and the downloads of their install scripts. Runs
// after the M1 flow, on the node it enrolled; CI runs it with Docker's
// userns-remap off and on (ADR-0028).
//
// AC-41: Paper and Vanilla: import → "Edit before saving": a boolean
// MINECRAFT_EULA variable (true/false, default false) and an eula.txt
// properties edit eula = {{var.MINECRAFT_EULA}} → create with true →
// install → start → the egg's started line in the console → stop.
// Velocity (D58: the maintained PLCN_v3 egg): import (by URL, with a token
// in the URL, AC-43) → "Edit before saving": a default for USER_AGENT
// (a default_invalid warning in the corpus summary) → create on Java 25 → install →
// start → started line → stop. The pinned PTDL_v2 Velocity egg's upstream
// (sunset PaperMC v2 API) is probed and reported, not installed. Game versions are pinned through
// the eggs' variables. Each egg's upstream URLs, images, results and the
// time from import to `running` go to artifacts/online-summary.md.

import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import {
  confirmPreviewWithRequest,
  createServer,
  type EggDefinition,
  type EggImportPreview,
  type ImportSource,
  importPreview,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { daemonProblems } from "../harness/daemon.ts";
import { expect, expectNoAxeViolations, login, type Session, test } from "../harness/fixtures.ts";
import {
  type EggRunReport,
  failingUpstream,
  findCorpusEgg,
  imageResults,
  SUNSET,
  scriptAssignments,
  upstreamRawURL,
  upstreamURLs,
  writeReport,
} from "../harness/online.ts";
import { deleteServer } from "../harness/network.ts";
import { ONLINE_MEMORY_OVERALLOCATION, patchNodeSettings } from "../harness/resources.ts";
import { readState, registerSecret } from "../harness/run-state.ts";
import {
  addBooleanVariable,
  addConfigFileEdit,
  consoleOutput,
  eggImport,
  power as powerButtons,
  routes,
  serverState,
  setVariableDefault,
} from "../harness/ui.ts";

// Minecraft servers need more than the test server; one at a time.
const LIMITS = { memory_mib: 2048, cpu_percent: 200, disk_mib: 3072 };
// Upstream downloads and first starts can take minutes (TASK-0020 "Do not").
const INSTALL_TIMEOUT = 20 * 60_000;
const START_TIMEOUT = 10 * 60_000;
const STOP_TIMEOUT = 3 * 60_000;

interface OnlineEgg {
  title: string;
  name: RegExp;
  overrideEnv: string;
  import: "file" | "paste" | "url";
  eula: boolean;
  /** Pinned game versions (and other values an operator sets), by the variable names of the corpus egg. */
  pins: Record<string, string>;
  /** The corpus file, when the corpus has more than one egg of that name. */
  corpusFile?: string;
  /** The egg's image label, when its first image cannot run the server. */
  image?: string;
  /**
   * Default warnings the corpus summary records for this egg (AC-10), each
   * settled in the editor by giving the variable a default before saving.
   */
  fixDefaults?: Record<string, string>;
}

/** No contact data: PaperMC asks for an identifying user agent, nothing more. */
const VELOCITY_USER_AGENT = "halvo-e2e-online-suite";

/** The pinned PTDL_v2 Velocity egg (AC-10 golden), whose upstream is sunset (D58). */
const PTDL_VELOCITY =
  "pelican-eggs-minecraft--proxy--java--velocity--egg-pterodactyl-velocity.json";

const EGGS: OnlineEgg[] = [
  {
    title: "Paper",
    name: /^paper$/i,
    overrideEnv: "HALVO_E2E_EGG_PAPER",
    import: "file",
    eula: true,
    pins: { MINECRAFT_VERSION: "1.21.4", BUILD_NUMBER: "latest" },
  },
  {
    title: "Vanilla",
    name: /^vanilla( minecraft)?$/i,
    overrideEnv: "HALVO_E2E_EGG_VANILLA",
    import: "paste",
    eula: true,
    pins: { VANILLA_VERSION: "1.21.4" },
  },
  {
    title: "Velocity",
    name: /^velocity$/i,
    overrideEnv: "HALVO_E2E_EGG_VELOCITY",
    import: "url",
    eula: false,
    // D58: the maintained PLCN_v3 egg (fill v3 API). The pinned PTDL_v2
    // copy downloads through the sunset PaperMC v2 API; its upstream is
    // probed and reported by the test below. The fill API needs a user
    // agent: USER_AGENT is required, admin-only and has an empty default,
    // which the importer reports as a default_invalid warning (corpus
    // summary). The admin sets a default in the editor, so that no server
    // needs a value of its own. The script reads MINECRAFT_VERSION,
    // which the egg does not declare, so it installs the latest Velocity
    // whatever VELOCITY_VERSION says.
    corpusFile: "pelican-eggs-minecraft--proxy--java--velocity--egg-velocity.json",
    pins: {
      VELOCITY_VERSION: "3.4.0-SNAPSHOT",
      BUILD_NUMBER: "latest",
      USER_AGENT: VELOCITY_USER_AGENT,
    },
    fixDefaults: { USER_AGENT: VELOCITY_USER_AGENT },
    // Both Velocity eggs list Java 8 first. The script installs the latest
    // Velocity, whose classes need Java 25 (class file 69); Java 21 fails
    // with UnsupportedClassVersionError. Java 25 is the egg's newest image.
    image: "Java 25",
  },
];

const EULA = { env: "MINECRAFT_EULA", name: "Minecraft EULA" };
const userns = process.env.HALVO_E2E_USERNS_REMAP ?? "unknown";
const SUMMARY_HEADER = `## SPEC-0002 online egg suite (userns-remap: ${userns})`;

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) {
    throw new Error("no node in the run state: the M1 flow did not enroll one");
  }
  return id;
}

async function importEgg(
  session: Session,
  egg: OnlineEgg,
  corpusFile: string,
): Promise<{ preview: EggImportPreview; importedBy: string }> {
  let source: ImportSource;
  let importedBy: string;
  const raw = egg.import === "url" ? upstreamRawURL(corpusFile) : null;
  if (raw !== null) {
    // AC-43: an import URL with a token; GitHub ignores the query.
    const token = randomBytes(24).toString("base64url");
    registerSecret("url-import-token", token);
    const url = `${raw}?halvo_e2e_token=${token}`;
    source = { url };
    importedBy = `URL ${url}`;
  } else if (egg.import === "paste") {
    source = { paste: readFileSync(corpusFile, "utf8") };
    importedBy = "paste";
  } else {
    source = { file: corpusFile };
    importedBy =
      egg.import === "url" ? "file upload (no SOURCES.md row for a raw URL)" : "file upload";
  }
  const preview = await importPreview(session.page, source);
  return { preview, importedBy };
}

function variableValues(def: EggDefinition, given: Record<string, string>): Record<string, string> {
  const values: Record<string, string> = {};
  for (const v of def.variables) {
    values[v.env_name] = given[v.env_name] ?? v.default;
  }
  return values;
}

for (const egg of EGGS) {
  // AC: SPEC-0002 AC-41
  test(`AC-41: ${egg.title} from the community corpus: import, install, start, stop`, async ({
    run: state,
    openSession,
  }) => {
    test.setTimeout(INSTALL_TIMEOUT + START_TIMEOUT + STOP_TIMEOUT + 10 * 60_000);
    const corpusFile = findCorpusEgg(egg.name, egg.overrideEnv, egg.corpusFile);
    const session = await openSession(`online-${egg.title.toLowerCase()}`, {
      access: "privileged",
    });
    const { page } = session;
    await login(session, state.admin, "admin-password");

    const report: EggRunReport = {
      egg: egg.title,
      corpusFile,
      importedBy: "-",
      outcome: "failed before the import",
      importToRunningSeconds: null,
      images: [],
      urls: [],
    };
    let definition: EggDefinition | undefined;
    let eggId = "";
    let values: Record<string, string> = {};
    let installTail: string[] = [];
    let serverId = "";
    let failed = true;
    try {
      const importedAt = Date.now();
      const fixes = Object.keys(egg.fixDefaults ?? {});
      await test.step("import without errors; only the default warnings the corpus summary records (AC-10)", async () => {
        const { preview, importedBy } = await importEgg(session, egg, corpusFile);
        report.importedBy = importedBy;
        const errors = preview.issues.filter((i) => i.severity === "error");
        expect(
          errors.map((i) => i.code),
          `${egg.title} import errors`,
        ).toEqual([]);
        expect(preview.error_count).toBe(0);
        expect(
          preview.issues.filter((i) => i.code === "default_invalid").map((i) => i.severity),
          `${egg.title} default warnings`,
        ).toEqual(fixes.map(() => "warning"));
        expect(preview.definition).not.toBeNull();
        for (const name of Object.keys(egg.pins)) {
          expect(
            preview.definition?.variables.map((v) => v.env_name),
            `${egg.title} has the pinned variable ${name}`,
          ).toContain(name);
        }
        report.outcome = "imported";
      });

      const edits = [
        ...(egg.eula ? ["MINECRAFT_EULA and eula.txt"] : []),
        ...fixes.map((name) => `a default for ${name}`),
      ];
      await test.step(
        edits.length > 0 ? `edit before saving: ${edits.join(", ")}` : "confirm",
        async () => {
          if (edits.length > 0) {
            await eggImport(page).editBeforeSaving.click();
          }
          for (const [name, value] of Object.entries(egg.fixDefaults ?? {})) {
            await setVariableDefault(page, name, value);
          }
          if (egg.eula) {
            await addBooleanVariable(page, { ...EULA, defaultValue: "false" });
            await addConfigFileEdit(page, {
              path: "eula.txt",
              parser: "properties",
              key: "eula",
              value: `{{var.${EULA.env}}}`,
            });
          }
          const { egg: saved, sent } = await confirmPreviewWithRequest(page);
          eggId = saved.id;
          definition = saved.definition;
          for (const [name, value] of Object.entries(egg.fixDefaults ?? {})) {
            expect(sent.definition, "confirm sends the edited definition").not.toBeNull();
            expect(definition.variables.find((v) => v.env_name === name)?.default).toBe(value);
          }
          if (egg.eula) {
            expect(sent.definition, "confirm sends the edited definition").not.toBeNull();
            const eula = definition.variables.find((v) => v.env_name === EULA.env);
            expect(eula?.default).toBe("false");
            expect(definition.config_files.map((f) => f.path)).toContain("eula.txt");
          }
          report.outcome = "saved";
        },
      );

      const def = definition as EggDefinition;
      const given = { ...egg.pins, ...(egg.eula ? { [EULA.env]: "true" } : {}) };
      values = variableValues(def, given);
      // SPEC-0004 D42: the panel admits memory for every server, stopped
      // ones included; these servers run one at a time, so the node
      // overallocates its memory (an operator setting) and the suite fits
      // an 8 GiB node.
      expect(
        (
          await patchNodeSettings(session.page, state.panelURL, nodeId(), {
            memory_overallocation_percent: ONLINE_MEMORY_OVERALLOCATION,
          })
        ).status,
        "node memory overallocation",
      ).toBe(200);
      ({ id: serverId } = await createServer(session, state.panelURL, {
        name: `e2e-online-${egg.title.toLowerCase()}`,
        node_id: nodeId(),
        egg_id: eggId,
        limits: LIMITS,
        ...(egg.image !== undefined ? { image_label: egg.image } : {}),
        variables: Object.entries(given).map(([env_name, value]) => ({ env_name, value })),
      }));

      await test.step("install", async () => {
        const done = await waitForInstallDone(page, serverId, INSTALL_TIMEOUT);
        installTail = done.install.log_tail;
        report.outcome = `provisioning ${done.server.provisioning}, install ${done.install.state}`;
        if (done.server.provisioning !== "ready" || done.install.state !== "succeeded") {
          const reason =
            done.server.provisioning_error_type ?? done.install.error_type ?? "unknown";
          report.images = await imageResults(images(def, egg.image));
          report.urls = await upstreamURLs(def.install?.script ?? "", installTail, values);
          throw new Error(
            `${egg.title}: ${report.outcome} (${reason}, exit ${done.install.exit_code ?? "-"}); ` +
              `${failingUpstream(report)}; daemon log:\n${daemonProblems(serverId)}`,
          );
        }
      });

      await test.step("start: the egg's started line appears in the console", async () => {
        await page.goto(routes.server(serverId));
        await expect(powerButtons(page).start).toBeEnabled({ timeout: 60_000 });
        await expectNoAxeViolations(page, `${egg.title} server (offline)`);
        await powerButtons(page).start.click();
        const started = def.started.substrings[0];
        if (started !== undefined) {
          await expect(consoleOutput(page, started)).toBeVisible({ timeout: START_TIMEOUT });
        }
        await waitForRuntime(page, serverId, "running", START_TIMEOUT);
        report.importToRunningSeconds = (Date.now() - importedAt) / 1000;
        await expect(serverState(page, "running")).toBeVisible({ timeout: 30_000 });
        report.outcome = "running";
      });

      await test.step("stop", async () => {
        await powerButtons(page).stop.click();
        await waitForRuntime(page, serverId, "offline", STOP_TIMEOUT);
        report.outcome = "succeeded (installed, started, stopped)";
      });
      failed = false;
    } finally {
      if (definition !== undefined && report.images.length === 0) {
        report.images = await imageResults(images(definition, egg.image));
        report.urls = await upstreamURLs(definition.install?.script ?? "", installTail, values);
      }
      writeReport(report, SUMMARY_HEADER);
      // Like features-online (review F8): a measured-quota node holds each
      // server's 3 GiB disk limit, so a finished project must not count
      // against the later ones. Asserted on success; after a failure it is
      // best effort, so the failure stays the reported one.
      if (serverId !== "") {
        const removal = deleteServer(page, state.panelURL, serverId, egg.title);
        if (failed) await removal.catch(() => undefined);
        else await removal;
      }
    }
  });
}

/** The server image the run used (the chosen label, else the egg's first) and the installer. */
function images(def: EggDefinition, label: string | undefined) {
  const server = label === undefined ? def.images[0] : def.images.find((i) => i.label === label);
  return [
    ...(server !== undefined ? [{ ref: server.ref, role: "server" as const }] : []),
    ...(def.install !== null ? [{ ref: def.install.image, role: "installer" as const }] : []),
  ];
}

/**
 * D58: the pinned PTDL_v2 Velocity egg (the AC-10 golden, imported offline)
 * cannot install anywhere: it downloads through the sunset PaperMC v2 API.
 * Its upstream URLs are probed and the sunset is reported in the online
 * summary, never silently passed. If the API answers again, this test fails
 * so that D58 is revisited.
 */
test("D58: the upstream of the pinned PTDL_v2 Velocity egg is reported", async () => {
  const corpusFile = findCorpusEgg(/^velocity$/i, "HALVO_E2E_EGG_VELOCITY_PTDL", PTDL_VELOCITY);
  const egg = JSON.parse(readFileSync(corpusFile, "utf8")) as {
    scripts: { installation: { script: string } };
    variables: Array<{ env_variable: string; default_value: string }>;
  };
  const script = egg.scripts.installation.script;
  const values = {
    ...Object.fromEntries(egg.variables.map((v) => [v.env_variable, v.default_value])),
    ...scriptAssignments(script),
  };
  const urls = await upstreamURLs(script, [], values);
  const sunset = urls.filter((u) => u.result.includes(SUNSET));
  writeReport(
    {
      egg: "Velocity (pinned PTDL_v2 egg)",
      corpusFile,
      importedBy: "none online (D58; AC-10 imports it offline)",
      outcome:
        sunset.length > 0
          ? `${SUNSET}, not installed (D58): ${sunset.map((u) => u.url).join(", ")}`
          : "upstream answers again: revisit D58",
      importToRunningSeconds: null,
      images: [],
      urls,
    },
    SUMMARY_HEADER,
  );
  expect(
    sunset.map((u) => u.url),
    "the PaperMC v2 API of the PTDL_v2 Velocity egg is sunset (D58)",
  ).not.toEqual([]);
});
