# Density and layout rules

Status: binding for the web app from 2026-12-01 (coordinator, after Jonas's
review on the live VPS: "Man muss immer noch viel scrollen", "Modals werden
manchmal größer als notwendig"). Applies on top of web/app/DESIGN.md.
Rules 2, 3, 4 and 6 follow the Alpenglow redesign since 2026-12-26 (TASK-0640).

## Research summary

- Index pages and data tables are information-rich and need high-density
  layouts; low-density content and a high-density component can share one
  card (Shopify Polaris, Layout → Density).
- Density is the ratio of visible information to available space; a compact
  mode helps people who want more on screen (Cloudscape, Density settings).
- Progressive disclosure: show what most people need, defer secondary and
  advanced content to a secondary surface (Nielsen Norman Group).
- Dialog sizes in mature design systems are a small fixed set and are chosen
  by content, not by default: GitHub Primer (≈320/480/640 px), Red Hat
  (35/52.5/70 rem), JetBrains (350/500/750 px), Volvo (45ch/70ch). Long or
  complex forms and details belong in a side sheet or a page, not a large
  modal (Innovaccer, Volvo, Primer). Modals with scrolling content hide
  context when focus moves inside (GitLab Pajamas); titles fit on one line
  (Elastic EUI).

## Rules

1. **Viewport budget.** Reference viewports: 1440×900, 1280×800 and 390×844.
   At 1280×800 the page's primary task is visible without scrolling: list
   pages show the toolbar and at least 8 rows; detail pages show identity,
   state, primary actions and the key facts; dashboards show every summary
   widget. Scrolling is fine for long lists, logs, files and long forms, not
   for chrome, explanations or whitespace.
2. **Page header.** One row: title, short meta, primary actions on the right.
   Description at most one line (move longer help into an info popover or a docs
   link). No hero blocks inside the app; the dashboard's panorama banner is the
   one exception. Pages that share a tab row put the tabs right under the title
   row (with the tab's action) and the tab's description below the tabs, so the
   row never moves (TASK-0320, patterns.md "Pages that share tabs"). Cards side
   by side share the row height (`card-row`, patterns.md "Card rows").
3. **Use the width.** The page is 94 % of the main area wide, by default at
   most 1600 px. The account may choose another limit (TASK-0600): narrow
   1024 px, wide 1920 px, or none. A page works with each of them and sets no
   limit of its own.
   At ≥1280 px, forms and settings use two columns (label column + control, or
   two sections side by side); facts use a 3–4 column grid. A data table gets
   the full width: what accompanies it (summary, activity, a tip) follows below
   it. Elsewhere secondary content goes into a right rail instead of below. No
   page gets a `max-w` reading column; only the account's choice above narrows
   the page (text paragraphs keep ~70ch).
4. **Tables over card stacks.** More than three items of the same kind are a
   table or a list with 40 px rows (44 px touch targets on coarse pointers;
   server rows with two lines up to 56 px). Toolbars and table headers are
   sticky inside the content area.
5. **Progressive disclosure.** Raw data, advanced options, long help,
   history: behind a disclosure, a tab, a popover or a side sheet. Empty
   states are compact (illustration ≤ 160 px tall inside lists).
6. **Spacing scale.** Panels 20 px apart, panel padding 20 × 23 px (16 px on
   phones), control gap 8–12 px at desktop; avoid stacked paddings (card in
   card).
7. **Dialogs.** Three sizes only, chosen by content:
   - `sm` 400 px: confirmations, one or two fields.
   - `md` 560 px (default): short forms up to ~6 fields.
   - `lg` 720 px: forms with groups, previews.
   Height fits the content, capped at `min(85dvh, 720px)`; header and footer
   stay fixed, only the body scrolls. Titles one line. No illustrations,
   no repeated explanations. Anything longer or needing the page behind it
   (details, logs, multi-step config, filters) is a **side sheet** (right,
   480–640 px, full height) or its own page. On phones dialogs become bottom
   sheets with the same rules.
8. **Calm, not crowded.** Density means less wasted space, not more things
   on screen. Each page keeps one clear focal point and a visible hierarchy;
   group related items and separate groups with whitespace (20 px between
   panels), not with extra borders or boxes. At most one accent
   colour per view, at most two levels of emphasis per group, no more than
   one primary action per region. Secondary metadata uses muted text, not
   more badges. When a page would need more than ~7 distinct blocks above
   the fold, move the least important ones behind a tab or disclosure
   instead of shrinking everything. Check every page with a squint test
   (blurred screenshot: is the focal point still obvious?) and the impeccable
   critique for clutter.
9. **Measure.** Every touched page records `scrollHeight / innerHeight` at
   the three viewports with realistic mock data (and dialog bounding boxes)
   before and after; regressions above the budget need a reason.

10. **Compact notices.** An alert or notice is one compact banner by
    default: icon, a one-line title, one short sentence (the cause or the
    next step) and its actions, primary first. Long help (why it happens,
    browser-specific steps, commands, background) sits behind one native
    `details` disclosure ("How to fix this", "Details"), closed by default.
    Errors that block the task keep their one-line cause visible; only the
    help collapses. Security-relevant steps (for example "compare the
    fingerprint before you trust it") move into the disclosure with the other
    steps and are never dropped. A disclosure may open by itself only when the
    short version already failed the user (they tried once and it still
    fails); once the user opens or closes it, keep that choice for the tab.
    `role="alert"` only for errors that appear after an action or a failed
    load, never for static hints. Use `Callout` (`components/ui/callout.tsx`)
    for this pattern; `Alert` stays for short messages that need no
    disclosure. The node trust hint (TASK-0308) is the reference.

## One product, one way (Jonas, 2026-12-01)

"Die komplette Web App soll durchweg ein einheitliches Design und
Funktionalität verfolgen. Keine neuen Workflows, wenn irgendwo ein ähnlicher
Workflow existiert; Workflows wiederverwenden, damit sich eine
Produktidentität durchsetzt."

11. **Reuse before you build.** Before adding a page, dialog, sheet, list,
    form, filter, empty state, notice or action pattern, find the existing
    one in docs/design/patterns.md (the canonical catalogue) and reuse it as
    is, including its component, copy style and keyboard behaviour. A new
    pattern needs a written reason in the task Results and an entry in the
    catalogue; a variation of an existing one is a bug.
    `web/app/src/test/patterns.test.ts` enforces what it can see (hand-built
    confirmations, row menus, copy buttons, pagination, save bars, unsaved
    guards, the German glossary); its allowlists carry the justified
    deviations, each also listed in the catalogue.

## Sources

- Shopify Polaris, Layout → Density: https://polaris-react.shopify.com/design/layout/density
- Cloudscape, Density settings: https://cloudscape.design/patterns/general/density-settings/
- Nielsen Norman Group, Progressive disclosure: https://www.nngroup.com/articles/progressive-disclosure/
- WAI-ARIA APG, Disclosure pattern: https://www.w3.org/WAI/ARIA/apg/patterns/disclosure/
- GitHub Primer, Dialog: https://primer.style/components/dialog
- Red Hat Design System, Dialog guidelines: https://ux.redhat.com/elements/dialog/guidelines
- JetBrains, Window sizes: https://plugins.jetbrains.com/docs/intellij/window-sizes.html
- Volvo Cars design system, Dialog and Sheet: https://designsystem.volvocars.com/web/components/dialog/usage/
- Innovaccer, Modals usage: https://design.innovaccer.com/components/modals/usage/
- GitLab Pajamas, Modal: https://design.gitlab.com/components/modal
- Elastic EUI, Modal guidelines: https://eui.elastic.co/pr_8499/new-docs/docs/layout/modal/guidelines
