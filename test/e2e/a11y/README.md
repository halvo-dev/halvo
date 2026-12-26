# Accessibility release gate

`task a11y` uses its own Playwright config and the installed
Playwright **1.65.1** / `@axe-core/playwright` **4.14.0**. It executes all
existing SPA mock flows and production flows in Chromium, including their
parameterized page/dialog states, keyboard-only flows, focus assertions,
German 320 CSS px reflow checks, errors, permissions and reduced motion.
The explicit stable entry-point registry is `routes.ts`; each entry also
gets Axe, 320 CSS px overflow and a visible keyboard focus check. New
surface-specific states belong in their existing flow and are picked up
without maintaining a second list of spec files. No grep or environment
flag excludes a surface. So this gate is the whole browser suite of the SPA,
although its name says accessibility. CI runs it in the job `a11y` of `ci.yml`,
which the required check `lint and test` covers, in three parallel parts
(`task a11y SHARD=1/3` to `SHARD=3/3`), which together are the whole test
list. There `HALVO_A11Y_ENGINES=all` adds the editor tests in WebKit and
Firefox at the beginning of the list ([docs/dev/ci.md](../../../docs/dev/ci.md#the-browser-suite-of-the-web-app)).
A report with the traces of failed tests is written to
`.task/release-gates/a11y-report`. Axe uses WCAG 2 A/AA, 2.1 A/AA, 2.2 AA and best
practice tags through the existing shared helper.

The mock build supplies deterministic API data, not a replacement UI.
The real-stack flows retain their existing Axe checks in
`test/e2e/harness/fixtures.ts`; this cheap gate does not create another
Docker stack. Screen-reader behavior still requires the project's manual
spot checks; Axe alone cannot establish full WCAG conformance.

`task release:gates:test` runs the isolated fixture config without a web
server and proves the same Axe assertion rejects an unnamed button and
passes after giving it an accessible name. Browser artifacts are disabled;
the fixture contains no user data.
