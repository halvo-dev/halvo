// TASK-0690: each message catalog is built as two chunks. `messages.po?signed-out`
// holds the texts of the pages that need no session (sign-in, setup, password),
// `messages.po?signed-in` all others. The build finds the first ones itself, by
// following the imports of those pages, so there is no list to maintain: a route
// outside src/routes/_app is a signed-out page.
import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { createCompiledCatalog, getCatalogForFile, getCatalogs } from "@lingui/cli/api";
import { getConfig } from "@lingui/conf";
import type { Plugin } from "vite";
import { parseCatalog } from "./i18n-catalogs.ts";

const PART = /^(.*\/locales\/[^/]+\/messages\.po)\?(signed-out|signed-in)$/;

/** What a signed-out page never runs, although the graph of the app reaches it. */
const NOT_FOLLOWED = [
  // The pages below _app render only after its beforeLoad, which waits for every text.
  /\/src\/routes\/_app(?:\.tsx|\/[^?]*)\?tsr-split=component$/,
  /\/src\/mocks\//,
  /\/node_modules\//,
];
const CODE = /\.[cm]?[jt]sx?(?:\?|$)/;

interface ModuleGraph {
  load(options: { id: string; resolveDependencies: true }): Promise<{
    code: string | null;
    importedIds: readonly string[];
    dynamicallyImportedIds: readonly string[];
  }>;
}

/** The code of every module a signed-out page can run, by module id. */
export async function signedOutModules(
  graph: ModuleGraph,
  roots: readonly string[],
): Promise<Map<string, string>> {
  const modules = new Map<string, string>();
  const seen = new Set<string>();
  const visit = async (id: string): Promise<void> => {
    if (seen.has(id) || !CODE.test(id) || NOT_FOLLOWED.some((skip) => skip.test(id))) return;
    seen.add(id);
    const { code, importedIds, dynamicallyImportedIds } = await graph.load({
      id,
      resolveDependencies: true,
    });
    modules.set(id, code ?? "");
    await Promise.all([...importedIds, ...dynamicallyImportedIds].map(visit));
  };
  await Promise.all(roots.map(visit));
  return modules;
}

/** The ids of `known` that `code` names; the Lingui macros leave each as a string. */
export function messageIds(code: string, known: ReadonlySet<string>): string[] {
  return [...code.matchAll(/(["'`])([\w+/=-]+)\1/g)]
    .map(([, , id = ""]) => id)
    .filter((id) => known.has(id));
}

export function catalogSplit(): Plugin {
  let root = "";
  let building = false;
  let signedOut: Promise<Set<string>> | undefined;
  let lingui: ReturnType<typeof getConfig>;
  let catalogs: ReturnType<typeof getCatalogs> | undefined;

  async function findSignedOut(graph: ModuleGraph): Promise<Set<string>> {
    const english = await parseCatalog(
      "en",
      readFileSync(join(root, "src/locales/en/messages.po"), "utf8"),
    );
    const known = new Set(Object.keys(english));
    const modules = await signedOutModules(graph, [join(root, "src/routes/-app-entry.tsx")]);
    const ids = new Set([...modules.values()].flatMap((code) => messageIds(code, known)));
    // `lingui extract` read the same files on its own: if a text of theirs was
    // not found in the built code, a page would show its id.
    const files = new Set([...modules.keys()].map((id) => relative(root, id.split("?")[0] ?? id)));
    const lost = Object.entries(english).filter(
      ([id, { origin }]) => !ids.has(id) && origin?.some(([file]) => files.has(file)),
    );
    if (lost.length > 0) {
      throw new Error(
        `The signed-out catalog lacks ${lost.length} texts of its pages: ` +
          lost
            .slice(0, 5)
            .map(
              ([id, { message, origin }]) =>
                `${JSON.stringify(message ?? id)} (${origin?.[0]?.[0]})`,
            )
            .join(", "),
      );
    }
    return ids;
  }

  return {
    name: "halvo-catalog-split",
    enforce: "pre",
    configResolved(config) {
      root = config.root;
      building = config.command === "build";
      lingui = getConfig({ cwd: root });
    },
    buildStart() {
      signedOut = undefined;
      catalogs = undefined;
    },
    // The dev server and Vitest have no graph of the whole app: there the first
    // part is the catalog as it is, and the second one is empty.
    resolveId: {
      filter: { id: /messages\.po\?(?:import&)?signed-out$/ },
      handler(source, importer) {
        if (building) return null;
        return this.resolve(source.replace(/\?.*$/, ""), importer);
      },
    },
    load: {
      filter: { id: PART },
      async handler(id) {
        const [, file = "", part] = PART.exec(id) ?? [];
        if (!building) return "export const messages = {};";
        signedOut ??= findSignedOut(this);
        catalogs ??= getCatalogs(lingui);
        const [ids, all] = await Promise.all([signedOut, catalogs]);
        const found = getCatalogForFile(relative(lingui.rootDir, file), all);
        if (found === null || found === undefined) throw new Error(`Not a catalog: ${file}`);
        const { messages } = await found.catalog.getTranslations(found.locale, {
          fallbackLocales: lingui.fallbackLocales,
          sourceLocale: lingui.sourceLocale,
          missingBehavior: "resolved",
        });
        const { source, errors } = createCompiledCatalog(
          found.locale,
          Object.fromEntries(
            Object.entries(messages).filter(([key]) => ids.has(key) === (part === "signed-out")),
          ),
          { namespace: "es" },
        );
        if (errors.length > 0) throw new Error(`${file}: ${errors[0]?.error.message}`);
        return { code: source, moduleType: "js" };
      },
    },
  };
}
