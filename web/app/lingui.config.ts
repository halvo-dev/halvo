import { existsSync } from "node:fs";
import { defineConfig } from "@lingui/conf";
import { formatter } from "@lingui/format-po";
import names from "./src/locales/locales.json" with { type: "json" };

export default defineConfig({
  sourceLocale: "en",
  // The languages that have a catalog, by the names of their directories
  // (localeDirectory in src/lib/i18n.ts). Only en and de are extracted in full
  // (package.json, i18n:extract).
  locales: Object.keys(names)
    .map((locale) => locale.replaceAll("-", "_"))
    .filter((directory) =>
      existsSync(new URL(`./src/locales/${directory}/messages.po`, import.meta.url)),
    ),
  // No line numbers in origins, so moving code does not churn the catalogs.
  format: formatter({ lineNumbers: false }),
  catalogs: [
    {
      path: "<rootDir>/src/locales/{locale}/messages",
      include: ["src"],
      exclude: ["**/*.test.*", "**/routeTree.gen.ts", "src/test/**"],
    },
  ],
});
