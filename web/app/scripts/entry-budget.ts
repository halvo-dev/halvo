import { spawnSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import type { Plugin } from "vite";

export const ENTRY_BYTES_LIMIT = 350_000;
export const LOGIN_SCRIPT_LIMIT = 40;
// Whole decoded graphs, including the texts of the signed-out pages; approximately
// 5% above the reviewed baselines (en 736,092 B; de 748,814 B, TASK-0690).
export const LOGIN_BYTES_LIMITS = { en: 773_000, de: 786_000 } as const;

interface Chunk {
  fileName: string;
  isEntry: boolean;
  code: string;
  imports: string[];
  dynamicImports: string[];
  moduleIds?: readonly string[];
  modules: Record<string, { renderedLength: number }>;
}

/** Includes Rolldown's bounded copies of small shared modules. */
function moduleIds(chunk: Chunk): string[] {
  return [...new Set([...(chunk.moduleIds ?? []), ...Object.keys(chunk.modules)])];
}

/** Count the complete static graph, including dependencies preloaded by Vite. */
export function staticGraph(chunks: Chunk[], roots: string[]): Set<string> {
  const byName = new Map(chunks.map((chunk) => [chunk.fileName, chunk]));
  const seen = new Set<string>();
  function visit(name: string) {
    if (seen.has(name)) return;
    const chunk = byName.get(name);
    if (chunk === undefined) throw new Error(`Missing script dependency: ${name}`);
    seen.add(name);
    for (const dependency of chunk.imports) visit(dependency);
  }
  for (const root of roots) visit(root);
  return seen;
}

// Task: TASK-0437 AC-02
export function checkEntryBudget(chunks: Chunk[]) {
  const entry = chunks.find((chunk) => chunk.isEntry);
  const bootstrap = chunks.find((chunk) =>
    moduleIds(chunk).some((id) => id.endsWith("/src/main.tsx")),
  );
  const application = chunks.find((chunk) =>
    moduleIds(chunk).some((id) => id.endsWith("/routes/-app-entry.tsx")),
  );
  const login = chunks.find((chunk) =>
    moduleIds(chunk).some((id) => /\/routes\/login\/index\.tsx\?tsr-split=component$/.test(id)),
  );
  if (
    entry === undefined ||
    bootstrap === undefined ||
    application === undefined ||
    login === undefined
  ) {
    throw new Error("Login budget: production entry, application or lazy login component missing");
  }
  const entryBytes = Buffer.byteLength(entry.code);
  if (entryBytes > ENTRY_BYTES_LIMIT) {
    throw new Error(`Entry budget: ${entryBytes} decoded bytes > ${ENTRY_BYTES_LIMIT}`);
  }
  const bootstrapBytes = Buffer.byteLength(bootstrap.code);
  if (bootstrapBytes > ENTRY_BYTES_LIMIT) {
    throw new Error(`Bootstrap budget: ${bootstrapBytes} decoded bytes > ${ENTRY_BYTES_LIMIT}`);
  }
  const applicationBytes = Buffer.byteLength(application.code);
  if (applicationBytes > ENTRY_BYTES_LIMIT) {
    throw new Error(`Application budget: ${applicationBytes} decoded bytes > ${ENTRY_BYTES_LIMIT}`);
  }
  const scripts: Record<string, number> = {};
  const decodedBytes: Record<string, number> = {};
  for (const locale of ["en", "de"] as const) {
    const part = (query: string) =>
      chunks.find((chunk) =>
        moduleIds(chunk).some((id) => id.endsWith(`/locales/${locale}/messages.po?${query}`)),
      );
    const catalog = part("signed-out");
    const signedIn = part("signed-in");
    if (catalog === undefined || signedIn === undefined || catalog === signedIn) {
      throw new Error(`Login budget: separate ${locale} catalog missing`);
    }
    const graph = staticGraph(chunks, [
      entry.fileName,
      application.fileName,
      login.fileName,
      catalog.fileName,
    ]);
    scripts[locale] = graph.size;
    if (graph.size > LOGIN_SCRIPT_LIMIT) {
      throw new Error(`Login budget (${locale}): ${graph.size} scripts > ${LOGIN_SCRIPT_LIMIT}`);
    }
    decodedBytes[locale] = chunks
      .filter((chunk) => graph.has(chunk.fileName))
      .reduce((sum, chunk) => sum + Buffer.byteLength(chunk.code), 0);
    if (decodedBytes[locale] > LOGIN_BYTES_LIMITS[locale]) {
      throw new Error(
        `Login bytes budget (${locale}): ${decodedBytes[locale]} decoded bytes > ${LOGIN_BYTES_LIMITS[locale]}`,
      );
    }
    for (const chunk of chunks.filter((item) => graph.has(item.fileName))) {
      const heavy = moduleIds(chunk).find((id) =>
        /\/(?:@xterm|@codemirror|@lezer)\/|\/components\/charts\/|\/features\/console\/fonts\/|\/api-client\/src\/activity\.ts$/.test(
          id,
        ),
      );
      if (heavy !== undefined) throw new Error(`Login budget: route-only module loaded: ${heavy}`);
    }
    const eager = staticGraph(chunks, [entry.fileName, application.fileName, login.fileName]);
    if (eager.has(catalog.fileName) || graph.has(signedIn.fileName)) {
      throw new Error(`Login budget: ${locale} catalog is eagerly loaded`);
    }
  }
  const mock = chunks
    .flatMap(moduleIds)
    .find((id) => /\/src\/mocks\/|\/node_modules\/(?:msw|@mswjs)\//.test(id));
  if (mock !== undefined) throw new Error(`Production bundle contains mock code: ${mock}`);
  // Task: TASK-0602 AC-02
  // The pseudo-locales of the mock build (src/mocks/pseudo-text.ts).
  const pseudo = chunks.find((chunk) => /\b(?:en-XA|ar-XB)\b/.test(chunk.code));
  if (pseudo !== undefined) {
    throw new Error(`Production bundle contains a pseudo-locale: ${pseudo.fileName}`);
  }
  return {
    entry: entry.fileName,
    entryBytes,
    bootstrapBytes,
    applicationBytes,
    scripts,
    decodedBytes,
  };
}

/** Runs in every production build, including compiler:check and e2e builds. */
export function entryBudget(mode: string): Plugin {
  let base = "/";
  let appRoot = "";
  return {
    name: "halvo-login-entry-budget",
    apply: "build",
    configResolved(config) {
      base = config.base;
      appRoot = config.root;
    },
    buildStart() {
      // task web:check already builds the app. Keep these tests in that CI
      // path, including direct Vite builds, without changing CI configuration.
      const tests = spawnSync(process.execPath, ["--test", "scripts/entry-budget.test.mjs"], {
        cwd: appRoot,
        stdio: "inherit",
      });
      if (tests.error !== undefined) this.error(tests.error);
      if (tests.status !== 0) this.error(`Entry budget tests failed (exit ${tests.status})`);
    },
    transformIndexHtml: {
      order: "post",
      handler(_html, context) {
        // Every page needs the application runtime. Discover it from HTML
        // while the small bootstrap starts the language catalog separately.
        const application = Object.values(context.bundle ?? {}).find(
          (chunk) =>
            chunk.type === "chunk" &&
            moduleIds(chunk).some((id) => id.endsWith("/routes/-app-entry.tsx")),
        );
        if (application === undefined) return;
        return [
          {
            tag: "link",
            attrs: {
              rel: "modulepreload",
              crossorigin: "",
              href: `${base}${application.fileName}`,
            },
            injectTo: "head",
          },
        ];
      },
    },
    // Vite adds module-preload dependency maps in generateBundle. Measure
    // the final emitted code, rather than the smaller pre-injection chunk.
    writeBundle(_options, bundle) {
      const chunks = Object.values(bundle).filter((chunk) => chunk.type === "chunk");
      const report = process.env.HALVO_BUNDLE_REPORT;
      if (report) {
        writeFileSync(
          report,
          JSON.stringify(
            chunks.map((chunk) => ({
              file: chunk.fileName,
              entry: chunk.isEntry,
              bytes: Buffer.byteLength(chunk.code),
              imports: chunk.imports,
              dynamicImports: chunk.dynamicImports,
              modules: Object.entries(chunk.modules).map(([id, module]) => ({
                id,
                bytes: module.renderedLength,
              })),
            })),
            null,
            2,
          ),
        );
      }
      if (mode === "mock") return;
      const result = checkEntryBudget(chunks);
      this.info(
        `entry-budget: entry ${result.entryBytes}, bootstrap ${result.bootstrapBytes}, application ${result.applicationBytes}/${ENTRY_BYTES_LIMIT} decoded bytes; login scripts ${JSON.stringify(result.scripts)}/${LOGIN_SCRIPT_LIMIT}; login decoded bytes ${JSON.stringify(result.decodedBytes)}/${JSON.stringify(LOGIN_BYTES_LIMITS)}`,
      );
    },
  };
}
