// Task: TASK-0690 AC-01, AC-02
// The build of a small app: which texts end up in the catalog of the signed-out pages.
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { lingui } from "@lingui/vite-plugin";
import { build, type Rolldown } from "vite";
import { afterEach, beforeEach, expect, it } from "vitest";
import { catalogSplit } from "../../scripts/catalog-split.ts";
import { parseCatalog } from "../../scripts/i18n-catalogs.ts";

let dir = "";
beforeEach(() => {
  dir = realpathSync(mkdtempSync(join(tmpdir(), "halvo-split-")));
});
afterEach(() => rmSync(dir, { recursive: true, force: true }));

const shows = (text: string, imports = "") =>
  `import { msg } from "@lingui/core/macro";\n${imports}\nexport const text = msg\`${text}\`;\nconsole.log(text);\n`;

const APP: Record<string, string> = {
  "src/routes/-app-entry.tsx": `
    export const pages = [
      () => import("./login.tsx?tsr-split=component"),
      () => import("./_app.tsx?tsr-split=component"),
      () => import("./_app/servers.tsx?tsr-split=component"),
    ];
    export const catalogs = import.meta.glob("../locales/*/messages.po", { query: "?signed-out" });
    export const others = import.meta.glob("../locales/*/messages.po", { query: "?signed-in" });
  `,
  "src/routes/login.tsx": shows(
    "Sign in",
    'import "../features/shared";\nexport const later = () => import("../features/captcha");',
  ),
  "src/routes/_app.tsx": shows("Sign out", 'import "../features/shared";'),
  "src/routes/_app/servers.tsx": shows("Servers", 'import "../../features/shared";'),
  "src/features/shared.ts": shows("Try again"),
  "src/features/captcha.ts": shows("Confirm that you are not a robot"),
};
const GERMAN: Record<string, string> = {
  "Sign in": "Anmelden",
  "Sign out": "Abmelden",
  Servers: "Server",
  "Try again": "Erneut versuchen",
  // "Confirm that …" has no translation yet.
};

function catalog(locale: string, origins: Record<string, string> = {}): string {
  const entries = Object.entries(APP).flatMap(([file, code]) => {
    const text = /msg`(.*)`/.exec(code)?.[1];
    if (text === undefined) return [];
    const translation = locale === "en" ? text : (GERMAN[text] ?? "");
    return [`#: ${origins[text] ?? file}\nmsgid "${text}"\nmsgstr "${translation}"\n`];
  });
  return [`msgid ""\nmsgstr ""\n"Language: ${locale}\\n"\n`, ...entries].join("\n");
}

/** Builds the app and returns the texts of each chunk of a catalog. */
async function built(files: Record<string, string>): Promise<Record<string, string[]>> {
  const config = {
    sourceLocale: "en",
    locales: ["en", "de"],
    catalogs: [{ path: "<rootDir>/src/locales/{locale}/messages", include: ["src"] }],
  };
  for (const [name, text] of Object.entries({
    "lingui.config.mjs": `export default ${JSON.stringify(config)};`,
    ...files,
  })) {
    mkdirSync(dirname(join(dir, name)), { recursive: true });
    writeFileSync(join(dir, name), text);
  }
  const { output } = (await build({
    root: dir,
    configFile: false,
    logLevel: "silent",
    plugins: [catalogSplit(), lingui({ cwd: dir, macroTransform: true })],
    build: {
      write: false,
      rolldownOptions: {
        input: join(dir, "src/routes/-app-entry.tsx"),
        external: /^@lingui/,
        preserveEntrySignatures: "strict",
      },
    },
  })) as Rolldown.RolldownOutput;
  const names = await parseCatalog("en", catalog("en"));
  const texts: Record<string, string[]> = {};
  for (const chunk of output) {
    if (chunk.type !== "chunk") continue;
    const part = /locales\/(.*)$/.exec(chunk.facadeModuleId ?? "")?.[1];
    if (part === undefined) continue;
    texts[part] = Object.keys(names)
      .filter((id) => chunk.code.includes(id))
      .map((id) => names[id]?.message ?? id)
      .sort();
    if (part.startsWith("de/")) {
      // What German lacks is there in English.
      for (const text of texts[part]) expect(chunk.code).toContain(GERMAN[text] ?? text);
    }
  }
  return texts;
}

const files = (en = catalog("en")) => ({
  ...APP,
  "src/locales/en/messages.po": en,
  "src/locales/de/messages.po": catalog("de"),
});

it("follows the imports of the signed-out pages, lazy ones too, and leaves the rest out", async () => {
  const signedOut = ["Confirm that you are not a robot", "Sign in", "Try again"];
  const signedIn = ["Servers", "Sign out"];
  expect(await built(files())).toEqual({
    "en/messages.po?signed-out": signedOut,
    "en/messages.po?signed-in": signedIn,
    "de/messages.po?signed-out": signedOut,
    "de/messages.po?signed-in": signedIn,
  });
});

it("takes a text as soon as a signed-out page imports what shows it", async () => {
  const page = APP["src/routes/login.tsx"] ?? "";
  const texts = await built({
    ...files(),
    "src/routes/login.tsx": `import "./_app/servers";\n${page}`,
  });
  expect(texts["en/messages.po?signed-out"]).toContain("Servers");
  expect(texts["en/messages.po?signed-in"]).toEqual(["Sign out"]);
});

it("fails when a text of a signed-out page is not found in its code", async () => {
  // As if the macro left the id of "Servers" in the sign-in page in another form.
  const en = catalog("en", { Servers: "src/routes/login.tsx" });
  await expect(built(files(en))).rejects.toThrow(
    'The signed-out catalog lacks 1 texts of its pages: "Servers" (src/routes/login.tsx)',
  );
});
