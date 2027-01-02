# 05 – Frontend

As of: 2026-11-22 · Part of [Architecture v1](README.md)

**Fixed:** SPA with React + TypeScript for end users and admins ([ADR-0009](../decisions/0009-frontend-react-typescript-spa.md)). Lessons from Pterodactyl: one pattern for state/fetching, i18n from day 1, accessibility, permissions also for downloads and bulk actions, redirect on 401 (D3).

## 1. Stack

| Area | Recommendation | Rationale / status |
|---|---|---|
| Language | **TypeScript 7** for type checking (`tsc`), `strict` | TS 7 is the native Go version of the compiler, 8–12× faster builds, `strict` is the default. TS 7.0 does not yet have a **programmatic API** (comes with 7.1); tools that need the TS API run in parallel via the package `@typescript/typescript6` ([TypeScript blog, 07/2026](https://devblogs.microsoft.com/typescript/announcing-typescript-7-0/)). Before setup, check which of our tools (codegen, ESLint type rules) this affects. |
| UI library | **React 19.3** + **React Compiler 1.0** | React 19.3 (September 2026) brings View Transitions and support for Trusted Types; the compiler has been stable since October 2025 and makes manual `useMemo`/`useCallback` largely unnecessary ([React blog](https://react.dev/blog)). Trusted Types fits our strict CSP. **Status:** the compiler skips a function it cannot compile (for example `try … finally`, or parameter defaults under Babel 8) without a build warning; `pnpm compiler:check` lists the skipped functions and fails on new ones against `web/app/scripts/compiler-baseline.json` (audit WEB-03). View Transitions are not used. |
| Build | **Vite 8** | Since March 2026 with Rolldown as the only Rust bundler, 10–30× faster builds according to the project, `@vitejs/plugin-react` v6 without Babel (Babel runs only for the React Compiler, through `@rolldown/plugin-babel`); needs Node 20.19+ or 22.12+ ([Vite blog](https://vite.dev/blog/announcing-vite8)). No Next.js: we do not need SSR, the Go binary serves the SPA. |
| Routing | **TanStack Router** | Fully typed routes and search params, loader integration with TanStack Query ([comparison, tanstack.com](https://tanstack.com/router/latest/docs/framework/react/comparison)). Alternative: React Router v7 in SPA mode (more widespread, weaker types). |
| Server state | **TanStack Query** + generated OpenAPI client (01 §3) | **The one** fetch pattern (D3). No Redux. Local UI state with React state or a small store (Zustand) only where needed. |
| Components | **shadcn/ui on Base UI** + Tailwind CSS v4 | Since July 2026, shadcn uses Base UI instead of Radix as the default for new projects; Radix remains supported ([shadcn changelog](https://ui.shadcn.com/docs/changelog/2026-07-base-ui-default)). The code lives in the repo (no black box), agents know the pattern very well. Alternative with the strongest focus on accessibility: React Aria Components. |
| Forms | Plain React state per form; the panel validates, and its problem `pointer`s map to field errors (`lib/form-errors.ts`); egg variables from JSON Schema | Same rules as in the backend (P-BASE-02). React Hook Form + Zod were considered and are not used in v1 (audit WEB-14). |
| Console | **xterm.js 6** (`@xterm/xterm`) with the Fit addon (Search and WebGL addons not used in v1) | Current major version 6.0 ([newreleases](https://newreleases.io/project/npm/@xterm/xterm/release/6.0.0)); both reference projects use xterm.js. |
| Editor | **CodeMirror 6** | Modular, small, good on mobile devices and with screen readers; Replit and Sourcegraph switched from Monaco to CodeMirror ([Sourcegraph](https://sourcegraph.com/blog/migrating-monaco-codemirror), [Replit](https://replit.com/blog/codemirror)). Monaco (as in Pelican) is heavier and weaker on touch. |
| Charts | A small SVG chart of our own (`components/charts/usage-history-chart.tsx`) for live graphs (CPU/RAM/network) | No chart library in v1; uPlot remains the candidate if many simultaneous live curves are needed (audit WEB-14). |
| i18n | **Lingui** (ICU MessageFormat, extraction from code, compilation) | Source text lives in the code, missing translations surface in CI ([Lingui vs. i18next](https://lingui.js.org/misc/i18next)). Alternative: react-i18next (more widespread). 32 languages in v1: EN and DE reviewed, the others machine-translated and marked as such (P-BASE-12, ADR-0046). |
| Tests | Vitest + Testing Library, MSW mocks from OpenAPI, **Playwright** E2E with **axe-core** | Accessibility as an automatic gate. |

## 2. Structure

```
web/
  app/                  # the SPA
    src/routes/         # TanStack Router file routes (client/…, admin/…)
    src/features/<x>/   # one folder per domain, mirrors the panel modules
    src/components/ui/  # shadcn components (generated, customized)
    src/lib/            # api client wrapper, auth, i18n, ws
  api-client/           # generated from contracts/openapi, do not edit by hand
  ws-types/             # generated from contracts/ws
  permissions/          # generated from contracts/permissions.yaml
```

Agent rule: a frontend task works in exactly one `features/<x>` folder plus routes for it if needed.

## 3. Cross-cutting rules

- **Permissions in the UI** come from the same catalog as in the backend; the UI only hides, but never decides. Downloads and bulk actions first request a token with scope from the panel, the panel checks (D3).
- **401** → a global handler redirects to login and returns afterwards; **403/404** → uniform pages.
- **Conflict states** (installation, transfer, restore) lock pages centrally via the server state from the query cache (P-UI-03).
- **WebSocket** to the node: one connection per open server, token refresh before expiry, reconnect with backoff, a single notice on an expired token (fixes E3 bug).
- **Accessibility:** WCAG 2.2 AA as the target; visible focus, real buttons/links, focus trap in dialogs (handled by Base UI), keyboard operation of the console, `prefers-reduced-motion` for every animation (`motion-reduce`).
- **Units:** one formatting function for bytes (MiB vs. MB per setting) and times (the user's timezone) (P-BASE-12).
- **Security:** strict CSP without inline scripts, Trusted Types active, no `dangerouslySetInnerHTML` except in one reviewed sanitizer component (Markdown in descriptions).
