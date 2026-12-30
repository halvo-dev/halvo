// MOCK BUILDS ONLY. TASK-0595: export, duplicate, the update marker, the bulk
// update and shell-mode imports as the contract describes them. Registered
// before the egg handlers of panel.ts, which answer everything else.
//
// Every scenario has export and duplicate. `?mock=<scenario>&mock-eggs=updates`
// also runs a "daily check": the first imported eggs get an update, with a
// different result each. Pasting or fetching an egg whose text contains
// "shell" gives a preview in shell mode, as TASK-0564 returns it. One whose text
// contains "child" takes its configuration and script from another egg
// (TASK-0566): its preview has errors until `parent_egg_id` names one. An egg whose
// name contains "old node" cannot be saved in shell mode or with a writable
// installer: the panel names a server on a node with an older daemon.
import { delay, type HttpHandler, HttpResponse, http } from "msw";
import type { EggImportPreview, EggRecord, EggSummary, Schemas } from "@/lib/api";
import type { CoreOpsContext } from "@/mocks/core-ops";
import { makeEggRecord, makeImportPreview, makePaperDefinition } from "@/mocks/fixtures";
import { json, onGet, onPost, onPut, problem } from "@/mocks/http";

type Lossy = Schemas["EggExportLossyEntry"];
type Outcome = Pick<Schemas["EggBulkUpdateItem"], "outcome" | "error_code">;

const FLAG = "halvo-mock-eggs";
const PREVIEWS = "halvo-mock-egg-previews";
const CHECKED_AT = "2026-11-24T03:15:00Z";
export const SHELL_LINE =
  'if [ -f update.sh ]; then bash update.sh; fi; java -Xms128M -jar {{var.SERVER_JARFILE}} --world "{{var.LEVEL_NAME}}" | tee logs/start.log';

/** What applyEggUpdates answers for the first imported eggs, in list order. */
const OUTCOMES: readonly Outcome[] = [
  { outcome: "updated", error_code: null },
  { outcome: "updated", error_code: null },
  { outcome: "unchanged", error_code: null },
  { outcome: "needs_review", error_code: null },
  { outcome: "failed", error_code: "egg_fetch_failed" },
];

/** `mock-eggs` counts for the visit that `mock` starts, like the scenario itself. */
function withUpdates(): boolean {
  const params = new URLSearchParams(window.location.search);
  if (!params.has("mock")) return window.sessionStorage.getItem(FLAG) === "updates";
  const on = params.get("mock-eggs") === "updates";
  if (on) window.sessionStorage.setItem(FLAG, "updates");
  else window.sessionStorage.removeItem(FLAG);
  return on;
}

/** The previews made here, kept over a reload; a visit with `mock` starts without any. */
function storedPreviews(): Record<string, EggImportPreview> {
  if (new URLSearchParams(window.location.search).has("mock")) {
    window.sessionStorage.removeItem(PREVIEWS);
  }
  return JSON.parse(window.sessionStorage.getItem(PREVIEWS) ?? "{}");
}

function summary(egg: EggRecord): EggSummary {
  const mode = egg.definition.startup_mode;
  return {
    id: egg.id,
    version: egg.version,
    name: egg.definition.name,
    tags: egg.definition.tags,
    image_count: egg.definition.images.length,
    server_count: egg.server_count,
    source_format: egg.source?.format ?? null,
    updated_at: egg.updated_at,
    icon_updated_at: egg.icon_updated_at ?? null,
    ...(egg.update_available !== undefined ? { update_available: egg.update_available } : {}),
    ...(mode !== undefined ? { startup_mode: mode } : {}),
  };
}

/** The entries of getEggExportReport that the mock eggs can cause. */
function report(egg: EggRecord, format: Schemas["EggExportFormat"], hidden: boolean) {
  const definition = egg.definition;
  const lossy: Lossy[] = [];
  const add = (pointer: string, code: Lossy["code"]) =>
    lossy.push({ pointer, code, message_key: `egg.export.${code}` });
  if (format !== "halvo") {
    for (const index of definition.startup.keys()) {
      if (index > 0 && format === "ptdl_v2") add(`/startup/${index}`, "startup_extra_dropped");
    }
    add("/default_port", "field_unsupported");
    add("/startup_timeout_seconds", "field_unsupported");
    for (const index of definition.started.regexes.keys()) {
      add(`/started/regexes/${index}`, "started_regex_dropped");
    }
    for (const [index, variable] of definition.variables.entries()) {
      if (variable.rules.patterns.some((pattern) => pattern.includes("|"))) {
        add(`/variables/${index}/rules/patterns/0`, "rule_unrepresentable");
      }
    }
    if (format === "ptdl_v2" && egg.icon_updated_at != null) add("/icon", "field_unsupported");
  }
  const blanked = hidden
    ? []
    : definition.variables
        .map((variable, index) => ({ variable, index }))
        .filter(({ variable }) => variable.user_access === "hidden" && variable.default !== "");
  for (const { index } of blanked) add(`/variables/${index}/default`, "hidden_default_blanked");
  if (/[?#]/.test(egg.source?.update_url ?? "")) add("/source/update_url", "update_url_has_query");
  return { format, lossy, hidden_defaults: blanked.map(({ variable }) => variable.env_name) };
}

function slug(name: string): string {
  return (
    name
      .toLowerCase()
      .replaceAll(/[^a-z0-9]+/g, "-")
      .replaceAll(/^-+|-+$/g, "")
      .slice(0, 64) || "egg"
  );
}

export function createEggParityHandlers(ctx: CoreOpsContext): HttpHandler[] {
  const updates = withUpdates();
  const outcomes: Record<string, Outcome> = {};
  const previews = storedPreviews();
  const keepPreviews = () => window.sessionStorage.setItem(PREVIEWS, JSON.stringify(previews));
  const root = () => ctx.signedIn() && ctx.user().root_admin;
  const refused = () => problem(ctx.signedIn() ? "forbidden" : "unauthorized");
  const find = (id: string) => ctx.eggs().find((egg) => egg.id === id);

  let checked = false;
  /** The daily check, once per page load; it keeps what an earlier visit stored. */
  function check() {
    if (!updates || checked) return;
    checked = true;
    const imported = ctx.eggs().filter((egg) => egg.source !== null);
    for (const [index, egg] of imported.entries()) {
      const outcome = OUTCOMES[index];
      if (outcome !== undefined) outcomes[egg.id] = outcome;
      if (egg.source === null || egg.update_checked_at !== undefined) continue;
      egg.source.update_url ??= `https://eggs.example.com/${slug(egg.definition.name)}.json?token=EXAMPLE`;
      egg.update_checked_at = CHECKED_AT;
      egg.update_available = outcome !== undefined;
    }
    ctx.save();
  }

  function shellPreview(id: string, update_url: string | null, match: EggRecord | undefined) {
    const paper = makePaperDefinition();
    const preview = makeImportPreview({
      id,
      update_url,
      definition: {
        ...paper,
        name: match?.definition.name ?? "Paper (shell)",
        startup_mode: "shell",
        startup: [{ label: "Default", argv: [SHELL_LINE] }],
        install: paper.install === null ? null : { ...paper.install, rootfs: "writable" },
      },
      issues: [
        {
          severity: "warning",
          code: "startup_shell_construct",
          source_pointer: "/startup",
          target_pointer: "/startup/0/argv",
          detail:
            "The startup command uses a shell construct: if, ; and |; the egg is imported in shell mode.",
        },
        ...makeImportPreview().issues,
      ],
      warning_count: 2,
      match: match === undefined ? null : { egg_id: match.id, version: match.version },
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
    });
    previews[id] = preview;
    keepPreviews();
    return json(preview, 201);
  }

  const isChild = (text: string) => text.toLowerCase().includes("child");

  /** Its script comes from another egg than its configuration. */
  const hasTwoParents = (text: string) => text.toLowerCase().includes("child-of-two");

  /** An egg that inherits from another one, with the parts of `parent` if it is given. */
  function childPreview(
    update_url: string | null,
    parent?: EggRecord,
    match?: EggRecord,
    twoParents = false,
  ) {
    const paper = makePaperDefinition();
    const unresolved = (source_pointer: string, detail: string): EggImportPreview["issues"] => [
      {
        severity: "error",
        code: "inheritance_unresolved",
        source_pointer,
        target_pointer: source_pointer === "/copy_script_from" ? "/install" : null,
        detail,
      },
    ];
    const copied = (source_pointer: string, parts: string): EggImportPreview["issues"] => [
      {
        severity: "info",
        code: "inheritance_dropped",
        source_pointer,
        target_pointer: null,
        detail: `Copied from the parent egg: ${parts}. Later changes of the parent do not reach this egg.`,
      },
    ];
    const install = twoParents ? null : (parent?.definition.install ?? null);
    const denied = parent?.definition.file_denylist ?? [];
    const issues =
      parent === undefined
        ? [
            ...unresolved(
              "/config_from",
              'The egg inherits its configuration from the parent egg "7" but lacks its own stop, startup or started detection. Import it with its parent egg.',
            ),
            ...unresolved(
              "/copy_script_from",
              'The egg inherits its install script from the parent egg "7" but has none of its own. Import it with its parent egg.',
            ),
          ]
        : [
            ...copied(
              "/config_from",
              `the stop, the started detection, the config files${denied.length > 0 ? ", the denied files" : ""}`,
            ),
            ...(install === null
              ? unresolved(
                  "/copy_script_from",
                  twoParents
                    ? 'The egg takes its configuration from the parent egg "7" and its install script from the parent egg "9", but an import has one parent. The script was not copied; add it before you save the egg.'
                    : 'The egg inherits its install script from the parent egg "7", but the chosen parent has none.',
                )
              : copied("/copy_script_from", "the install script with its image and shell")),
          ];
    const preview = makeImportPreview({
      id: ctx.nextId("eim"),
      update_url,
      definition: {
        ...paper,
        name: "Paper fork",
        config_files: parent?.definition.config_files ?? [],
        started: parent?.definition.started ?? { ...paper.started, substrings: [], regexes: [] },
        install,
        file_denylist: [...new Set([...denied, ...paper.file_denylist])],
      },
      issues,
      error_count: issues.filter((issue) => issue.severity === "error").length,
      warning_count: 0,
      match: match === undefined ? null : { egg_id: match.id, version: match.version },
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
    });
    previews[preview.id] = preview;
    keepPreviews();
    return json(preview, 201);
  }

  return [
    onGet("/api/application/eggs", () => {
      if (!root()) return undefined;
      check();
      return json({ data: ctx.eggs().map(summary), next_cursor: null });
    }),
    onGet("/api/application/eggs/{egg_id}", () => {
      if (root()) check();
      return undefined;
    }),

    onPut("/api/application/eggs/{egg_id}", async ({ params, request }) => {
      if (!root() || find(params.egg_id) === undefined) return undefined;
      // The handler of panel.ts reads the body again and saves the egg.
      const { definition } = await request.clone().json();
      const needsNewNode =
        definition.startup_mode === "shell" || definition.install?.rootfs === "writable";
      const server = ctx.servers()[0];
      if (!needsNewNode || server === undefined || !/old node/i.test(definition.name)) {
        return undefined;
      }
      return problem("feature_unavailable", {
        detail: `${server.id}: The egg uses shell mode, a writable installer, the native stop, SIGABRT or SIGKILL, the Hytale sign-in, or config files with a regular expression, array elements or placeholders in the file name, which require a NodeLink v1.13 or newer Hello.`,
      });
    }),

    onGet("/api/application/eggs/{egg_id}/export/report", ({ params, request }) => {
      if (!root()) return refused();
      const egg = find(params.egg_id);
      if (egg === undefined) return problem("not_found");
      const query = new URL(request.url).searchParams;
      const format = query.get("format") as Schemas["EggExportFormat"];
      return json(report(egg, format, query.get("include_hidden_defaults") === "true"));
    }),
    // A file, not JSON of the contract: the typed helper does not cover it.
    http.get("/api/application/eggs/:egg_id/export", ({ params, request }) => {
      if (!root()) return refused();
      const egg = find(String(params.egg_id));
      if (egg === undefined) return problem("not_found");
      const query = new URL(request.url).searchParams;
      const encoding = query.get("encoding") === "yaml" ? "yaml" : "json";
      if (encoding === "yaml" && query.get("format") === "ptdl_v2") {
        return problem("validation_failed", {
          errors: [{ pointer: "/encoding", code: "validation_failed" }],
        });
      }
      // JSON is valid YAML, which is enough for a download that nobody parses here.
      return new HttpResponse(
        `${JSON.stringify({ format: query.get("format"), definition: egg.definition }, null, 2)}\n`,
        {
          headers: {
            "Content-Type": `application/${encoding}`,
            "Content-Disposition": `attachment; filename="egg-${slug(egg.definition.name)}.${encoding}"`,
            "Cache-Control": "no-store",
          },
        },
      );
    }),

    onPost("/api/application/eggs/{egg_id}/duplicate", async ({ params, request }) => {
      if (!root()) return refused();
      const egg = find(params.egg_id);
      if (egg === undefined) return problem("not_found");
      const { name } = await request.json();
      if (name.trim() === "" || [...name].length > 64) {
        return problem("validation_failed", {
          errors: [{ pointer: "/name", code: "validation_failed" }],
        });
      }
      const copy = makeEggRecord({
        id: ctx.nextId("egg"),
        version: 1,
        definition: { ...structuredClone(egg.definition), name },
        source: null,
        server_count: 0,
        created_at: ctx.now(),
        updated_at: ctx.now(),
        ...(egg.icon_updated_at !== undefined ? { icon_updated_at: egg.icon_updated_at } : {}),
      });
      ctx.eggs().push(copy);
      ctx.save();
      return json(copy, 201);
    }),

    onPost("/api/application/egg-updates", async ({ request }) => {
      if (!root()) return refused();
      // Long enough to see the progress.
      await delay(300);
      const { egg_ids } = await request.json();
      const results = egg_ids.map((egg_id): Schemas["EggBulkUpdateItem"] => {
        const egg = find(egg_id);
        if (egg === undefined) {
          return { egg_id, outcome: "failed", version: null, error_code: "not_found" };
        }
        const { outcome, error_code } = outcomes[egg_id] ?? {
          outcome: "unchanged",
          error_code: null,
        };
        if (outcome === "updated") {
          egg.version += 1;
          egg.updated_at = ctx.now();
        }
        if (outcome === "updated" || outcome === "unchanged") {
          egg.update_available = false;
          outcomes[egg_id] = { outcome: "unchanged", error_code: null };
        }
        egg.update_checked_at = ctx.now();
        return { egg_id, outcome, version: egg.version, error_code };
      });
      ctx.save();
      return json({ results });
    }),

    // An update that needs a review is one that would switch shell mode on.
    onPost("/api/application/eggs/{egg_id}/refresh", ({ params }) => {
      const egg = root() ? find(params.egg_id) : undefined;
      const url = egg?.source?.update_url ?? null;
      if (egg !== undefined && url !== null && isChild(url))
        return childPreview(url, undefined, egg);
      if (egg === undefined || outcomes[egg.id]?.outcome !== "needs_review") return undefined;
      return shellPreview(ctx.nextId("eim"), egg.source?.update_url ?? null, egg);
    }),
    onPost("/api/application/egg-imports", async ({ request }) => {
      if (!root()) return undefined;
      // The handler of panel.ts reads the body again if this one is not in charge.
      const body = await request.clone().json();
      const source = `${body.content ?? ""}${body.url ?? ""}`;
      if (isChild(source)) {
        const parent = body.parent_egg_id == null ? undefined : find(body.parent_egg_id);
        if (body.parent_egg_id != null && parent === undefined) {
          return problem("validation_failed", {
            errors: [{ pointer: "/parent_egg_id", code: "validation_failed" }],
          });
        }
        return childPreview(body.url, parent, undefined, hasTwoParents(source));
      }
      if (!source.toLowerCase().includes("shell")) return undefined;
      return shellPreview(ctx.nextId("eim"), body.url, undefined);
    }),
    onGet("/api/application/egg-imports/{import_id}", ({ params }) => {
      const preview = root() ? previews[params.import_id] : undefined;
      return preview === undefined ? undefined : json(preview);
    }),
    onPost("/api/application/egg-imports/{import_id}/confirm", async ({ params, request }) => {
      const preview = root() ? previews[params.import_id] : undefined;
      if (preview === undefined || preview.definition === null) return undefined;
      const body = await request.json();
      const definition = body.definition ?? preview.definition;
      if (body.definition === null && preview.error_count > 0) return problem("egg_import_invalid");
      const target = body.target_egg_id ?? preview.match?.egg_id;
      const existing = target === undefined ? undefined : find(target);
      if (existing !== undefined && body.expected_version !== existing.version) {
        return problem("conflict");
      }
      delete previews[params.import_id];
      keepPreviews();
      if (existing !== undefined) {
        existing.definition = definition;
        existing.version += 1;
        existing.updated_at = ctx.now();
        existing.update_available = false;
        delete outcomes[existing.id];
        ctx.save();
        return json(existing, 200);
      }
      const egg = makeEggRecord({
        id: ctx.nextId("egg"),
        version: 1,
        definition,
        source: {
          format: preview.format,
          source_uuid: preview.source_uuid,
          update_url: preview.update_url,
          sha256: preview.sha256,
          imported_at: ctx.now(),
        },
        server_count: 0,
        created_at: ctx.now(),
        updated_at: ctx.now(),
      });
      ctx.eggs().push(egg);
      ctx.save();
      return json(egg, 201);
    }),
  ];
}
