# @halvo/app

The Halvo Panel SPA. Stack and rules: `docs/architecture/05-frontend.md`, `AGENTS.md` §8.

## Commands

Run from `web/app` after `pnpm install --frozen-lockfile` at the repository root.

| Script         | Command                                                      | Purpose                                                              |
| -------------- | ------------------------------------------------------------ | -------------------------------------------------------------------- |
| `dev`          | `vite`                                                       | Dev server                                                           |
| `build`        | `tsc --noEmit && vite build && node scripts/precompress.mjs` | Type-check, enforce the login budget, bundle and precompress `dist/` |
| `typecheck`    | `tsc --noEmit`                                               | TypeScript 7 native compiler, strict                                 |
| `lint`         | `biome check .`                                              | Lint, format check and import order                                  |
| `test`         | `vitest run`                                                 | Unit tests (Vitest + Testing Library, jsdom)                         |
| `e2e`          | `playwright test`                                            | Playwright + axe against the production and the MSW-backed preview   |
| `i18n:extract` | `lingui extract --clean`                                     | Update the PO catalogs in `src/locales/`                             |
| `i18n:check`   | `node scripts/i18n-check.mjs`                                | Fails on stale catalogs or missing translations                      |

After a merge that touched `src/locales/`, run `pnpm i18n:extract` and commit the result: git merges the PO catalogs line by line, so two branches that add neighbouring strings can leave an entry out of lingui's order, which `i18n:check` rejects. On failure `i18n:check` prints the diff, says whether only the order changed, and names the fix command.

`e2e` needs Chromium, WebKit and Firefox (`pnpm exec playwright install chromium webkit firefox`). A missing or broken browser fails the run; nothing is skipped.

Playwright has two projects. Both previews send a CSP without `'unsafe-inline'` (`vite.config.ts`, like the panel, AC-14):

- `production` (`*.prod.spec.ts`) runs against a fresh `vite build` + `vite preview` (port 4173) and also inspects `dist/` (no mock code in the bundle).
- `mock` (`*.mock.spec.ts`) runs against `vite build --mode mock` (`dist-mock/`, port 4174). In that build `src/mocks/` replaces the panel and one daemon console with MSW; `?mock=<scenario>` picks the starting state (`fresh`, `servers`, `empty`, `loading`, `error`, `owner-offline`, see `src/mocks/panel.ts`). The mock password is `correct horse battery staple`.

`mock-webkit` and `mock-firefox` run `editor.mock.spec.ts` (the CodeMirror editor in its shadow root, SPEC-0003 AC-42) in those engines against the same preview.

CI runs the projects `production`, `mock`, `mock-webkit` and `mock-firefox` in the job `accessibility (part 1/3)` to `(part 3/3)` of `ci.yml` for every change of the app or of these tests, and a red test blocks the merge ([the browser suite of the web app](../../docs/dev/ci.md#the-browser-suite-of-the-web-app)). Run them locally:

```sh
pnpm exec playwright test --project=mock files.mock.spec.ts             # one file, in web/app
pnpm exec playwright test --project=mock-webkit --project=mock-firefox  # the 14 tests in the other engines, in web/app
task a11y                                                               # everything CI runs in Chromium, at the repository root
HALVO_A11Y_ENGINES=all task a11y                                        # with WebKit and Firefox, as in CI
```

`task a11y` has higher time limits (60 s per test, 10 s per expectation), as in CI. Click an item of an open menu with `click({ scroll: "none" })`: while the menu opens, Playwright retries the click and scrolls the page, which moves the menu under the pointer.

Screenshots in `docs/screenshots/` come from `node scripts/screenshots.mjs` against the mock preview (`pnpm exec vite build --mode mock --outDir dist-mock && pnpm exec vite preview --mode mock --outDir dist-mock --port 4174`); they contain only the visibly fake mock tokens.

## Login entry budget and measurements

Every production `vite build` checks both the final bootstrap and application
chunks against **350,000 decoded bytes each**, and the login's dependency graph
against **40 scripts**, including the application, lazy login component and
either language catalog. The complete decoded JS graph also has a byte cap:
**773,000 bytes for English**, **786,000 bytes for German**, including the
texts of the signed-out pages and counting shared chunks once. These caps are about
5% above the measured 736,092 / 748,814 bytes. The check runs
after Vite inserts its module-preload maps. It also rejects console, editor,
chart and console-font modules in that graph, eager language catalogs and mock
modules anywhere in production. The MSW build is exempt from the graph caps. The production e2e
checks the actual cold-login script requests in English and German.

The build makes two chunks of each language catalog (`scripts/catalog-split.ts`):
the texts of the pages that need no session, and all others. It finds the first ones
by following the imports of every route outside `src/routes/_app`, so nothing has to
be listed or kept in order. The build fails if a text that `lingui extract` found in
one of those files is not among them. The other texts load in the background of the
sign-in page; the `_app` route waits for them before a page below it renders. The dev
server and Vitest have all texts in the first chunk.

`scripts/precompress.mjs` keeps the catalogs (`assets/messages-*.js`) in `dist/` only as
`.br` and `.gz`, because 32 uncompressed catalogs would add about 19 MB to the panel
binary. The panel unpacks the `.gz` while it answers a client that accepts neither
(`internal/panel/webui`). `vite preview` cannot serve such a `dist/`; it needs the output
of `vite build` alone, as the e2e configuration does it.

The small bootstrap starts the language catalog while HTML preloads the React
application and route tree (`src/routes/-app-entry.tsx`). Route components use the existing
automatic TanStack splitting. Critical search
validation must import no feature UI: a tab constant imported from a page can
pull that page and its dependencies into the entry. `src/routes/-entry-search.ts`
holds the small matching helpers; its tests compare them with the feature
validators and tab lists. These copies respect the task's restriction on feature
edits; move them into shared, UI-free feature modules when those files can change.
Rolldown inlines common chunks of at most 2 KiB transformed source to avoid
requests for tiny helpers and icons. This uses its experimental inlining option
with strict execution order; it trades bounded duplication on later routes for
fewer first-load requests. Large libraries and the dynamic catalogs remain split.

Every Vite build starts with `node --test scripts/entry-budget.test.mjs`;
`task web:check` already calls that build in CI. A failing budget unit test
stops the build, including mock builds. Run the same command directly for the
boundary and rejection tests. For a dependency report, run
`HALVO_BUNDLE_REPORT=/absolute/path/bundle.json pnpm build`. The report lists each
chunk's final decoded bytes, imports and constituent modules. Module
`renderedLength` values describe the rendered code before minification; they
explain contributors and do not add up to the final chunk size.

To repeat the 2026-12-05 audit's applied-throttle measurement, serve production
on port 4398 and the mock build on port 4399, then run:

```sh
node scripts/measure-entry.mjs /absolute/path/artifacts after
```

All three measurement scripts accept `HALVO_E2E_PROD_PORT` and
`HALVO_E2E_MOCK_PORT`, defaulting to 4398 and 4399. Set them to the preview
ports when working in parallel; the Lighthouse proxy uses the mock port.

This captures the mock login/dashboard API replies and replays them into fresh
production contexts without MSW. It records traces, screenshots, resource sizes,
LCP and CLS at 390×844, 150 ms latency, 204800 B/s down, 84000 B/s up and 4× CPU,
with cache disabled and the audit's five-second observation window. Run it while
other builds/tests are idle. These are local lab samples; API replay excludes
backend latency, and they establish neither field p75 nor INP.

Before replacing the retained pre-change mock build, run
`node scripts/measure-layout.mjs /absolute/path/artifacts` to compare it with
production and the captured fixtures at 1440×900, 1280×800 and 390×844. It records
scroll-height ratios and compares rendered PNGs in memory.

For Lighthouse mobile simulated throttling, stop the mock preview to free port
4399, keep production on 4398, then run:

```sh
CHROME_PATH=/path/to/chromium node scripts/measure-lighthouse.mjs /absolute/path/artifacts after
```

The script uses Lighthouse 13.6.0 through `pnpx`, with its default 150 ms RTT,
1638.4 Kbps and 4× CPU mobile simulation (412×823). A local proxy replays the
captured API replies so the dashboard renders; production assets and CSP pass
through. The original audit's dashboard Lighthouse attempt lacked API replies
and could not measure that page. Keep simulated and applied results separate.

## Decisions

- **Biome instead of ESLint.** TypeScript 7.0 has no programmatic API (05 §1); `typescript-eslint` 8 needs `typescript <6.1`, so ESLint would need a second TypeScript 6 install wired in through overrides. Biome does not depend on the TypeScript API, lints and formats in one tool, and enforces `noExplicitAny`, `noNonNullAssertion` and `noDangerouslySetInnerHtml` as errors. Trade-off: no React Compiler lint rules from `eslint-plugin-react-hooks`; revisit when TypeScript 7.1 ships its API.
- **React Compiler** runs through `@rolldown/plugin-babel` (`reactCompilerPreset`); Lingui macros use the native transform of `@lingui/vite-plugin` (`macroTransform: true`), which runs before the compiler.
- **Theme**: `src/lib/theme.ts` follows `prefers-color-scheme` until the user picks Light or Dark; the choice is stored in `localStorage`. It is applied from the module bundle, not an inline script, to stay compatible with a strict CSP.
- **API access**: every request goes through `src/lib/api.ts` (the generated `@halvo/api-client` plus one middleware). A 401 from any operation except login/logout clears the query cache and redirects to `/login?next=<route>`; `next` is only followed after `safeNext` accepted it as a same-origin path. Failures become `ApiError` with the catalog code; queries retry only network errors and 5xx.
- **Secrets in the browser** (S-13): the password, the enrollment token and the data-path token never enter React Query (no `useMutation` for them), storage or URLs. The enrollment command lives in the nodes page state until its panel closes; the console token lives only inside `ConsoleSocket` (`src/lib/ws.ts`) for one auth message.
- **Mocks**: `src/mocks/` holds MSW handlers typed from the generated client (`onGet`/`onPost` take the contract path; bodies are type-checked) and fixtures. Vitest uses them per test with `server.use`; the `mock` build mode uses the stateful `panel.ts`. `src/routes/-app-entry.tsx` imports them only when `import.meta.env.MODE === "mock"`, so production bundles contain none of it (checked by `e2e/production.prod.spec.ts`).
- **Console**: xterm.js 6 is read-only (`disableStdin`) with `screenReaderMode` on, so the output rows are exposed as an accessibility list plus a live region; commands go through a separate labelled input with ↑/↓ history. Output is only ever terminal data. xterm's DOM renderer injects `<style>` elements at runtime, which a CSP without `'unsafe-inline'` blocks (and xterm 6 has no nonce option; architecture 01 wants a nonce-free CSP anyway). The static `terminal.css` (layout) and the generated `terminal-colors.css` (all 256 palette classes, the inverse class 257, bold, italic, dim, cursor; generated from `palette.ts`, checked by `palette.test.ts`) replace them; underline, overline and strikethrough come from `xterm.css`. 24-bit colours would be inline `style` attributes, so `downgradeTrueColor` (`ansi.ts`) maps `38;2`/`48;2` to the nearest 256-colour index before writing; 256-colour output is shown exactly, true colour approximately. The e2e suite allows only the blocked xterm `<style>` elements (`unexpectedCspViolations` in `e2e/helpers.ts`, with `'report-sample'` in the preview CSP) and checks that `ESC[31m` renders red. Known xterm limitation (present before TASK-0433, verified on `integration/m5`): when text in the output is selected, xterm 6's DOM renderer writes the selection colour into each selected cell as a `style` attribute (`background-color:#525557;`), which the CSP blocks and reports as `style-src-attr`; the selection still shows through `.xterm-selection` (`terminal.css`) and copying works. It is not on the shared allowlist; `e2e/TASK-0433-server-overview-console.mock.spec.ts` covers the selection path and accepts only that exact sample. The console's find mark (TASK-0433) is its own overlay positioned through the CSSOM, so finding does not select.
- **Display preferences** (SPEC-0009 D25): `src/features/account/applied-preferences.ts` reads the navigation layout and the console font, size and scrollback from the account query. The `_app` route loads the account right after the session (at most 1.5 s), so the shell's first render already has the layout (no sidebar-to-top jump); if the account is slow or fails, the layout this browser last saw for the user (`localStorage` `halvo.navigation.<user id>`, a per-viewer hint only) is used, then the sidebar. The preferences page writes each save into the query (this tab applies it at once) and announces it on the `halvo.account` BroadcastChannel (a marker only), so other tabs refetch the account and an open console there changes without a reload. An unknown option falls back to the default, a number is clamped to the contract range. The layout `top` shows the sidebar's entries in one row; what does not fit (measured with an invisible, `inert` copy) is in a "More" menu, whose trigger also shows the badge of a hidden entry (a failed health check); below `md` it is the sidebar's phone list. The terminal applies a change through `terminal.options`, so the socket and the output stay.
- **Console fonts**: the four bundled families (`@fontsource`, OFL-1.1, `docs/licenses.md`) are one chunk each under `src/features/console/fonts/`, imported only when a console asks for that family. The faces (latin and latin-ext, 400 and 700) are registered with the CSS Font Loading API, because the package's subset stylesheets carry no `unicode-range`; the files come from this origin (`font-src 'self'`). xterm switches family once the latin faces are loaded; `terminal.css` picks the matching fixed stack from `data-console-font` and the size from `--halvo-terminal-font-size` (set through the CSSOM, which the CSP allows). The package's license text is in the family's chunk (OFL-1.1 §2) rather than a separate `LICENSE` asset, whose generated name would end in a dot, which `go:embed` rejects.
- **Logout**: only a 204 or a 401 count as signed out. A network error or any other answer keeps the user on the page with "Sign-out failed" and a retry, because the HttpOnly session may still be valid.
- **Focus**: after every client-side navigation to another path, focus moves to the page `<h1>` (`src/lib/focus.ts`), with a visible `:focus-visible` outline.
- `src/components/ui/` is shadcn output (Base UI, style `base-nova`). A Biome override turns off formatting and import sorting there so `shadcn add` updates stay diffable; all lint rules, including `noExplicitAny` and `noDangerouslySetInnerHtml`, still apply.
- **Menus** are portaled into an element inside the banner landmark (`src/components/layout/portal-container.tsx`), not into `<body>`, so an open menu is not content outside a landmark.
- **Files (SPEC-0003 § 7)**: `src/features/files/`. Every File API call goes through the generated `createDaemonClient`; `FilesApi` only picks the token of the endpoint's scope (a `files.read` token for listing, reading and downloads, a `files.write` token for everything else) and turns results into `DaemonError`s. Tokens live only in a private field of `FilesTokenSource` (never React state, the query cache, storage or a URL), are renewed 2 min before expiry, and a `token_expired`/`session_revoked` answer gets exactly one new token and one retry. A 403 on the write token only means "read only". The UI offers actions from the token `perms`; the daemon decides (S-01).
- **Uploads** report progress through an XMLHttpRequest transport passed as the `fetch` option of the generated daemon client (`fetch` has no upload progress); the request itself is the one the generated client built.
- **Downloads** are a hidden form `POST` to `<base_url>/download` with a fresh `files.read` token requested from the panel right before each download (SPEC-0003 D49); the renewing page token is never used for it. The token goes into the form right before `submit()` and the form is removed right after (D8). The daemon accepts each download token once (TASK-0023), so a form re-submitted from session history fails; the app does not claim the browser keeps no copy of the submitted form. An error answer of the daemon replaces the page (a form navigation).
- **Editor**: CodeMirror 6 in an open ShadowRoot (`EditorView({ root })`), so style-mod uses `adoptedStyleSheets` and the CSP stays as it is (D39). The theme uses the app's CSS custom properties (they inherit into the shadow root) and the contrast-checked `--syntax-*` tokens of `styles.css`; highlight tags come from `defaultHighlightStyle.specs` with remapped colors, because `@lezer/highlight` is not a direct dependency. `Esc` then `Tab` leaves the editor through a capture listener on the shadow root, because CodeMirror's own tab focus mode keeps the focus inside the shadow root in Firefox. Browsers without adopted stylesheets in shadow roots get the textarea editor (`TextareaEditor`, same contract).
