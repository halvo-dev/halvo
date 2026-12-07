/// <reference types="vitest/config" />
import { appendFileSync } from "node:fs";
import { fileURLToPath, URL } from "node:url";
import { lingui } from "@lingui/vite-plugin";
import babel from "@rolldown/plugin-babel";
import tailwindcss from "@tailwindcss/vite";
import { tanstackRouter } from "@tanstack/router-plugin/vite";
import react, { reactCompilerPreset } from "@vitejs/plugin-react";
import { msw } from "msw/vite";
import { defineConfig } from "vite";
import { entryBudget } from "./scripts/entry-budget.ts";

/**
 * The preview server sends a CSP without 'unsafe-inline' like the panel (AC-14),
 * so the e2e suite proves the bundle needs no inline script or style. `ws:` is
 * only for the mocked daemon console of the MSW-backed preview.
 */
const PREVIEW_CSP = [
  "default-src 'self'",
  "script-src 'self'",
  // 'report-sample' only adds the first 40 characters to violation reports (e2e allowlist).
  "style-src 'self' 'report-sample'",
  "img-src 'self' data:",
  "font-src 'self'",
  // A node on another origin, as the panel lists enrolled nodes in connect-src
  // and form-action (internal/panel/httpapi ContentSecurityPolicy) and nowhere
  // else, so no frame-src: the `parity-remote` mock scenario puts its File API
  // there (127.0.0.1 is another origin than the localhost preview, TASK-0137).
  "connect-src 'self' ws://localhost:* http://127.0.0.1:* ws://127.0.0.1:*",
  "worker-src 'self'",
  // Trusted Types as in the panel (TASK-0230, audit WEB-07): only the app's
  // "halvo" policy (src/lib/trusted-types.ts) creates sink values; the mock
  // build registers its MSW service worker through it (src/mocks/browser.ts).
  "require-trusted-types-for 'script'",
  "trusted-types halvo",
  "object-src 'none'",
  "base-uri 'none'",
  "form-action 'self' http://127.0.0.1:*",
  "frame-ancestors 'none'",
].join("; ");

/**
 * Audit WEB-03: React Compiler skips a function it cannot compile without a
 * build diagnostic. With HALVO_REACT_COMPILER_LOG set (scripts/compiler-check.mjs),
 * every compiled or skipped function is appended to that file as a JSON line.
 */
const compilerLog = process.env.HALVO_REACT_COMPILER_LOG;
const compilerOptions =
  compilerLog === undefined || compilerLog === ""
    ? undefined
    : {
        logger: {
          logEvent(filename: string | null, event: { kind: string } & Record<string, unknown>) {
            if (event.kind !== "CompileSuccess" && event.kind !== "CompileError") return;
            const loc = event.fnLoc as { start?: { line?: number } } | null;
            const detail = event.detail as { reason?: unknown } | undefined;
            appendFileSync(
              compilerLog,
              `${JSON.stringify({
                kind: event.kind,
                file: filename,
                line: loc?.start?.line ?? null,
                reason: detail === undefined ? null : String(detail.reason ?? detail),
              })}\n`,
            );
          },
        },
      };

export default defineConfig(({ mode }) => ({
  plugins: [
    entryBudget(mode),
    // The router plugin must run before the React plugin. Vitest imports the
    // route tree whole: with split chunks a test's first render of a route
    // transformed its module graph inside the 10 s findBy wait, which CI load
    // pushed past 10 s (TASK-0300). Dev and production builds still split.
    tanstackRouter({ target: "react", autoCodeSplitting: process.env.VITEST === undefined }),
    react(),
    // Native Lingui macro transform; must run before the React Compiler (Lingui docs).
    lingui({ macroTransform: true }),
    babel({ presets: [reactCompilerPreset(compilerOptions)] }),
    tailwindcss(),
    // Only the MSW-backed e2e build (`--mode mock`) ships the mock service worker.
    ...(mode === "mock" ? [msw({ mode: "worker-only" })] : []),
  ],
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  build: {
    rolldownOptions: {
      preserveEntrySignatures: false,
      output: {
        strictExecutionOrder: true,
        codeSplitting: {
          // Avoid a request for tiny shared helpers/icons. The bounded
          // duplication keeps large route libraries and catalogs separate.
          experimentalInlineCommonChunks: { maxSize: 2048 },
          // TASK-0458: React and TanStack Query stay in one chunk each. The
          // upload tray loads lazily (components/upload-tray/lazy-upload-tray.tsx);
          // without these groups its new dynamic entry re-cut both libraries
          // into more chunks, so the sign-in graph rose from 38 to 41 scripts
          // and the editor route from 102 to 105 static requests.
          groups: [
            { name: "react", test: /node_modules[\\/](react|react-dom|scheduler)[\\/]/ },
            { name: "query", test: /node_modules[\\/]@tanstack[\\/](query-core|react-query)[\\/]/ },
            // The shell's static upload guard (components/upload-tray/upload-guard.tsx):
            // its queue state, the leave guard and the router's blocker in one
            // chunk, and the session state in exactly one copy.
            {
              name: "upload-guard",
              // Only these modules: their dependencies stay where the sign-in
              // graph already has them (with the default, /login rose to 41).
              includeDependenciesRecursively: false,
              test: /(src[\\/]features[\\/]files[\\/]upload-session\.ts|src[\\/]lib[\\/]unsaved\.ts|@tanstack[\\/]react-router[\\/]dist[\\/]esm[\\/]useBlocker\.js)$/,
            },
          ],
        },
      },
      treeshake: {
        // Audit WEB-11: the generated activity catalog (about 70 kB of event
        // descriptions) has no side effects. Saying so lets the bundler drop
        // it from the shared chunk every page preloads, where it lands only
        // through the api-client index's `export *`; the activity and webhook
        // chunks that use it still get it.
        moduleSideEffects: [{ test: /\/web\/api-client\/src\/activity\.ts$/, sideEffects: false }],
      },
    },
  },
  preview: {
    headers: { "Content-Security-Policy": PREVIEW_CSP },
  },
  test: {
    environment: "jsdom",
    globals: false,
    setupFiles: ["./src/test/setup.ts"],
    include: ["src/**/*.test.{ts,tsx}"],
    css: false,
    // Upper bound per test, above the 10 s Testing Library waits (src/test/setup.ts),
    // so a test under heavy machine load fails on its assertion, not on the clock.
    testTimeout: 30_000,
  },
}));
