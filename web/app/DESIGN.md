# Halvo web app design

Owners: TASK-0254 (brief, critique), TASK-0262 (direction C "Nachtrelief",
2026-11-30). This file is the design brief, the critique the work came from,
and the reference for tokens and components. Tokens live in
`src/styles.css`; `src/components/ui/tokens-contrast.test.ts` checks their
contrast, so the numbers below can never drift from what ships.

## 1. Brief

- **Users.** Self-hosting admins who run game servers (mostly Minecraft
  networks: Paper/Velocity) for themselves or paying players, plus the players
  and subusers they invite. Admins check in between other work, often on a
  laptop at night or on a phone when something is down.
- **Core tasks.** See server state at a glance; start, stop and watch a server
  in the console; edit files; take and restore backups. Admins also manage
  nodes, users and settings, and run the setup wizard once.
- **Mode.** Operate: the person is in a task. Scanability, consistency and the
  states (running, starting, failed) outrank expression.
- **Constraints.** shadcn-style components on Base UI; Tailwind 4 `@theme`
  tokens; strict CSP (`font-src 'self'`, no inline style, no external font
  host); German copy uses formal Sie and long compounds; WCAG 2.2 AA; the brand
  is open (ADR-0040) and the fox references in `docs/brand/` are the only
  identity input.
- **Success.** A category-fluent admin trusts every screen at first sight, a
  state is readable in under a second from colour and label, and nothing reads
  as a template.

## 2. Critique of the incumbent UI (before TASK-0254)

> ⚠️ DEGRADED: single-context. Run as an Orca worker, which may not start
> sub-agents, so Assessment A (design review) and Assessment B (the `impeccable
> detect` scan) ran in one context, A first. Screenshots: mock build, de-DE,
> light and dark, 1440 and 390 px (dashboard, server list and its empty,
> loading and error states, server console, files, admin users, admin nodes,
> setup wizard, login).

**Design-specificity verdict:** generic. With the shadcn neutral preset
unchanged (`oklch(L 0 0)` greys, black primary), the panel could have been any
CRUD admin. No trace of the fox or of the game-server world.

Priority issues:

1. **No colour system for state.** Server, install, node and health states
   used raw Tailwind palette colours (`emerald-600`, `amber-500`, `sky-600`)
   scattered over ~30 files, each badge with its own shape (rounded-full
   pills next to rounded-md badges). State, the thing admins come for, had no
   hierarchy.
2. **Everything in a card.** The server list was a stack of separate cards, one
   per server; the dashboard was five equal cards of label/value pairs. The
   "cards as structure" tell, and the server list wasted the right half of the
   row.
3. **Affordances too faint.** Outline buttons had a border at 92 % lightness on
   white (the empty-state "Create a server" read as plain text); input borders
   sat under 3:1.
4. **Flat type hierarchy.** Page title 24 px, card titles 18 px semibold,
   labels 14 px: card headings competed with the page title. Numbers in
   dashboard facts were proportional and left-aligned in a second column.
5. **Underlines everywhere.** Every secondary link ("Details", "All nodes",
   user names) was underlined, which made calm screens look busy.

Detector (Assessment B): `impeccable detect --json` on `src/styles.css`,
`src/components/ui`, `src/features/servers`, `src/features/admin-dashboard`,
`src/components/layout` and on `/servers?mock=servers` at 1440×900: `[]` (no
deterministic findings). The issues above are judgement, not lint.

Heuristics (0–4): visibility of system status 2, match with the real world 3,
user control 3, consistency 2, error prevention 3, recognition over recall 3,
flexibility 2, aesthetic and minimalist design 1, error recovery 3, help 3.

## 3. Direction: C "Nachtrelief"

Jonas chose direction C from the TASK-0259 mockups on 2026-11-30
(mockup C "Nachtrelief" and its stylesheet, kept in the maintainers'
internal design notes). It replaces
"Arctic ink" (TASK-0254).

**The network as terrain at night.** Blue-black night surfaces, terrain
neutrals, one alpenglow accent (the pink-orange light on mountains after
sunset) for action, selection and focus, and states drawn as map symbols. It
carries the mood admins like in Pterodactyl (dark, atmospheric, console
first) with none of its devices: no slate + mid-blue, no dither glow, no
uppercase coloured power trio, no icon-square stat tiles. No glow, no neon,
no looping backgrounds (the contour backdrop settles once and rests).

The mockup's references (Supabase, Linear, Snowflake, Stripe Workbench,
Replit, README §5) still apply; Pelican/Pterodactyl are the baseline to beat,
not a source.

Page-specific signatures of C (the dashboard relief with one contour per
12.5 % CPU, the console's elevation-profile strip, the full-width log) belong
to the page tasks that follow; this foundation gives every page the tokens,
type, shell and components.

### Light theme: "Tageskarte"

The mockup is dark only. The app keeps its theme toggle, so the light theme
is the same terrain as a paper topo map by day: paper and stone neutrals
(`#F3F1EC` page, `#FBFAF7` panels), the night ink `#0F161C` as text, and the
alpenglow deepened to a burnt orange `#AC4315` so it carries white text and
reads as a link on paper (4.5:1). The fox keeps its bright alpenglow side
(`--fox-glow`, decorative). The dusk becomes a faint morning wash at the top.

**Default theme.** Dark. Without a stored choice `src/lib/theme.ts` falls
back to dark, and `index.html` ships `<html class="dark">`, so the first
paint is already the night (no inline script; the CSP allows none). A stored
"Light" or "System" choice wins once the app starts. The e2e projects store
"System" so their light/dark checks follow `emulateMedia`;
`e2e/theme-default.mock.spec.ts` covers a fresh visit.

### High contrast: "Klarsicht"

TASK-0445 implements the approved `09-klarsicht.html` wow mockup. It serves
admins who need stronger separation on dim displays or have low vision,
while keeping the Nachtrelief surfaces, shapes and density. The acceptance
targets are 7:1 for text, 4.5:1 for control boundaries and symbols, a 3 px
keyboard focus outline, and stable layout when switching.

The existing Theme menu has a "High contrast" checkbox with the description
"Klarsicht: stronger lines and text". It applies to both Light and Dark;
"System" still controls the color scheme. Until the user toggles contrast,
`prefers-contrast: more` controls it. `halvo.contrast` stores `more` or
`normal` in this browser; clearing that choice resumes system contrast.
Changes in another tab apply immediately. Blocked storage keeps the choice
for the current tab. Account display preferences have no theme setting, so
the theme remains in the existing menu.

The `.klarsicht` and `.dark.klarsicht` token blocks retain the mockup's
surfaces and secondary text. Light accent, status and syntax ink are deeper
where the mockup misses 7:1; control borders are stronger where needed for
4.5:1. Body and utility weights gain 50, page titles use 700 and section
titles/actions 650. Font sizes, line heights, padding and border widths
stay fixed. Page headings focused after navigation keep the shared underline style,
increased to 3 px; control outlines are 3 px outside the layout box.
Programmatic `tabindex="-1"` targets retain their normal focus treatment,
so the skip link does not outline the entire main region. Menu-item outlines
sit inside their boxes to avoid clipping in scrolling popups. Primary hover
adds a 2 px inset edge in `primary-foreground`, in addition to the color
change; keyboard focus keeps the outer ring.
CodeMirror inherits the same 3 px focus through its shadow stylesheet.
Selection, search matches and bracket matches use opaque theme surfaces,
so syntax colors remain at 7:1 even over the active line. CSS-variable
fallbacks preserve the original colors and 2 px editor focus in normal themes.
The module bundle applies contrast and browser chrome colors under the
existing CSP. Reduced-motion behavior and keyframes are unchanged.

`tokens-contrast.test.ts` checks both full token sets, syntax and the
terminal's 256 foregrounds. Decorative dividers (`border`, `sidebar-border`)
and meter tracks retain the quieter mockup values: they group content but
do not identify a control. Interactive boundaries use `input` or
`border-strong`. Disabled controls and decorative brand artwork retain the
existing treatment and are exempt from text/UI contrast requirements.

The console retains its established dark ground in either page scheme.
Klarsicht raises ANSI foregrounds to 7:1 against that ground, keeps dim text
opaque and strengthens the scrollbar. Explicit ANSI backgrounds and
inverse/color combinations are server output; arbitrary color pairs cannot
all satisfy 7:1 without discarding that information. The default and its
inverse satisfy 7:1. Static generated CSS applies the palette to already
rendered output, preserving the socket, scroll position and CSP.

Guidance: [MDN prefers-contrast](https://developer.mozilla.org/en-US/docs/Web/CSS/Reference/At-rules/@media/prefers-contrast),
[WCAG enhanced contrast](https://www.w3.org/WAI/WCAG22/Understanding/contrast-enhanced.html)
and [focus appearance](https://www.w3.org/WAI/WCAG22/Understanding/focus-appearance.html).
Modern Web Guidance informed the preference override, cross-tab behavior
and visible outlines; the app's CSP requires bundle initialization.

## 4. Tokens

All in `src/styles.css`, light under `:root`, dark under `.dark`, as hex (the
mockup's own values in dark). Utilities come from `@theme inline`
(`bg-success-soft`, `text-warning`, `shadow-xs`, `bg-panel`, …).

### Surfaces and text

| Token                          | Dark (Nachtrelief)    | Light (Tageskarte)    | Use                                              |
| ------------------------------ | --------------------- | --------------------- | ------------------------------------------------ |
| `--background`                 | `#0A0F13`             | `#F3F1EC`             | page canvas                                      |
| `--horizon`                    | `#1B1919`             | `#F6EBE1`             | top of the dusk wash behind the page             |
| `--card` / `--card-top`        | `#0F161C` / `#121B22` | `#FBFAF7` / `#FEFDFB` | panels; `bg-panel` fades top → card (top-lit)    |
| `--popover` / `--secondary`    | `#152029`             | `#FFFFFF` / `#E9E6DF` | raised: menus, dialogs, outline buttons (dark)   |
| `--subtle`                     | `#080C10`             | `#ECE9E2`             | sunken: empty states, chart frames, table heads  |
| `--muted` / `--accent`         | `#17222B` / `#1C2933` | `#E9E6DF` / `#E4E0D7` | quiet fills / hover                              |
| `--track`                      | `#1D2B35`             | `#DCD7CD`             | meter and skeleton tracks                        |
| `--border` / `--border-strong` | `#1C2832` / `#2B3B47` | `#DAD5CB` / `#BCB5A8` | hairlines / control and popup edges              |
| `--input`                      | `#5E7684`             | `#827B6F`             | control borders, ≥ 3:1 on every surface          |
| `--foreground`                 | `#E4ECF0`             | `#0F161C`             | text                                             |
| `--muted-foreground`           | `#95A8B2`             | `#4B5961`             | secondary text, ≥ 4.5:1 on every surface         |
| `--faint-foreground`           | `#7D909A`             | `#59666E`             | tertiary text (counts), ≥ 4.5:1 on page surfaces |

`--input` in dark is a step lighter than the mockup's `#536977`, which falls
under 3:1 on raised surfaces.

### Accent: alpenglow (the only one)

| Token                     | Dark                  | Light                 |
| ------------------------- | --------------------- | --------------------- |
| `--primary` / hover       | `#FF9E6B` / `#FFB58E` | `#AC4315` / `#923812` |
| `--primary-foreground`    | `#1E0E05`             | `#FFFFFF`             |
| `--ring` (focus, 2 px)    | `#FFAD82`             | `#AC4315`             |
| `--chart-1` / `--chart-2` | `#FFAD82` / `#86BCFF` | `#AC4315` / `#285CA8` |

It marks the primary action (with a top highlight and a soft drop,
`shadow-primary`), the current page in the navigation (its icon), the active
tab, links in widgets, the fox and focus.

### Status: map symbols

| State (symbol)                                                 | Tone    | Symbol `-solid` dark / light | Label                |
| -------------------------------------------------------------- | ------- | ---------------------------- | -------------------- |
| running, online, installed (filled dot)                        | success | `#4FCB9B` / `#23895F`        | `--foreground`       |
| starting, stopping, setting up (half-filled circle, slow fade) | warning | `#EBC54A` / `#9F7608`        | `--foreground`       |
| installing (dashed ring)                                       | info    | `#6EAAF5` / `#3A72C4`        | `--foreground`       |
| error, failed, suspended (crossed square)                      | danger  | `#FF6479` / `#D0334B`        | `--destructive`      |
| offline, unknown (empty ring)                                  | neutral | `#8A9BA5` / `#6F7B82`        | `--muted-foreground` |

Each shape differs in greyscale; the label always names the state (WCAG
1.4.1). Soft surfaces (`--*-soft`) and text (`--*-foreground`) stay for tags
and alerts.

### Typography

- **Overpass** (text and titles) and **Overpass Mono** (addresses, node
  names, identifiers, versions), both OFL-1.1, The Overpass Project Authors
  (Red Hat), type pairing "Wegweiser" (TASK-0277). Jonas chose it on
  2026-11-30 from five specimens (Wegweiser, IBM Plex, Atkinson Hyperlegible,
  Recursive and the then-current Archivo/Martian Mono), because Archivo and
  Martian Mono still read like the default type of AI-generated interfaces.
  Overpass descends from Highway Gothic, the lettering of US road signs: type
  made to be read at a glance on the way somewhere, which is what Nachtrelief
  is about (the network as a map, states as map symbols, the panel as the
  signpost). Avoid swapping it for Inter, Geist, Archivo, Space Grotesk or
  similar AI-default faces.
- Self-hosted variable WOFF2 (Overpass wght 100–900, Overpass Mono 300–700),
  the unmodified Google Fonts subsets `latin`, `latin-ext` and a small
  `symbols` file (← → ≤ ≥ ⟨ ⟩ ⌘) selected by `unicode-range`, so a German page
  loads only the two `latin` files (61 KB; Archivo + Martian Mono were 58 KB).
  Files in `src/assets/fonts/` and `public/fonts/` (symbols, licence text);
  provenance in `docs/licenses.md`. `font-display: swap`; Overpass latin is
  preloaded (`index.html`).
- Vertical metrics: Overpass's own ascent/descent put the caps about 0.1 em
  above the centre of a line box. The `@font-face` rules override them to
  90 % / 22 % (ascent − descent ≈ cap height), which centres text in buttons
  and tags. The fallbacks `Overpass Fallback` (Arial/Liberation Sans,
  `size-adjust` 100.3 %) and `Overpass Mono Fallback` (Courier New/Liberation
  Mono, 102.7 %) carry the same line box, so the swap does not shift the
  layout (e2e `typography.mock.spec.ts`).
- The console terminal keeps its own font preference (`system` = the system
  monospace, or a bundled console font); Overpass Mono sets everything around
  it.
- Scale: `text-xs` 12, `text-sm` 14 (UI default), `text-section` 16/22
  semibold, `text-title` 30/36 weight 650, −0.02em (page h1).
- The wordmark: Overpass bold, uppercase, +0.14em.
- Figures: `table`, `dd`, `output`, `time`, `kbd` use tabular numbers
  (Overpass has `tnum`; Overpass Mono is monospaced).
- Identifiers and code never hyphenate; body text does.

### Space, radius, elevation, motion

- Spacing: Tailwind's 4 px grid; page padding 28/32 px (16 px on phones).
- Radius: 4 px (marks, tags), 7 px (controls, menu items), 10 px (panels,
  framed lists, popups, alerts).
- Elevation: dark uses deep, soft, neutral shadows with a faint top highlight
  (`shadow-sm` on panels, `shadow-md` on menus, `shadow-lg` on dialogs);
  light uses soft ink-tinted shadows.
- Motion: 200 ms `cubic-bezier(0.16, 1, 0.3, 1)`, colour/border/shadow only.
  The one loop is the slow fade of the "starting" symbol
  (`animate-state-pulse`). TASK-0272 adds three one-shot motions, all on
  transform/opacity/colour: a state mark that changes on screen settles in
  (`animate-state-in`, 180 ms), the dashboard relief rings fade between
  readings (200 ms, 30 ms stagger) and the contour backdrop drifts once into
  place (4.5 s, under WCAG 2.2.2's 5 s). `prefers-reduced-motion` turns all
  of it off.

### The dusk and the header

`body` carries a linear gradient from `--horizon` into `--background` over
the first 360 px. It scrolls with the page (no `background-attachment:
fixed`, no repaint on scroll) and never animates; `--horizon` is in the
contrast test like any surface. The header is a translucent bar
(`bg-background/92`, 10 px backdrop blur) over it.

### Sign-in layout

The login card grows downward from a viewport-based top anchor, using `svh`
so browser bars do not move it. Captcha errors keep the username and password
in place; the check remains in the form with its explanation, polite live
region and retry action. The 40rem reference approximates the ordinary brand
and card stack; taller captcha states grow downward from that anchor.

### Focus and browser surfaces

One focus style for every control: a 2 px solid `--ring` outline, 2 px
offset (inputs draw it on their border, navigation entries inside). A heading
that takes focus after navigation or a step change is not a control: it gets
a 2 px `--ring` underline under the text instead of the box
(`headingFocusClass`, and `h1[tabindex="-1"]` in `styles.css`), with a
transparent outline kept for forced-colours mode. A region that takes focus
(a settings section, an opened webhook delivery) keeps the ring
(`regionFocusClass`). Selection, caret and scrollbars take the palette.

## 5. Components (`src/components/ui`, `src/components/layout`)

- **Shell**: fixed translucent header with the fox (`FoxMark`, traced from
  `docs/brand/`) and the spaced uppercase wordmark; no search field (the app
  has no global search). Sidebar on the bare night ground; the current page
  is a raised plate with a hairline and its icon in the alpenglow; group
  headings 12 px semibold with the chevron at the right edge. TASK-0253's
  structure and behaviour are unchanged (sticky header, independent sidebar
  scroll, collapsible groups, mobile drawer, top-bar layout).
- **StateMark / StateLabel** (`state-mark.tsx`): the map symbols, the one
  reusable state component. `Badge dot` and `StatusDot` draw them, so every
  existing state badge shows the symbol plus its label without a pill.
- **Badge** without `dot`: a quiet 4 px tag (roles, counts, kinds).
- **Button**: `default` (alpenglow, lit), `outline` (raised plate, firm
  edge), `secondary`, `ghost`, `destructive` (soft danger surface), `link`;
  semibold, 40 px high on fine pointers. Every button size, including
  `buttonVariants` used by header triggers and action links, has a 44 × 44 px
  minimum on coarse pointers; the layout reserves that space so targets do
  not overlap. Unavailable `default` and `destructive` buttons use a borderless
  `--muted` slab with a `--muted-foreground` label, opacity 1 and no shadow.
  Removing their action colour marks them unavailable; omitting the edge keeps
  them distinct from enabled outline buttons. `outline`, `secondary`, `ghost`
  and `link` retain their existing neutral or transparent surface at 55 %
  opacity: fading preserves their outline/link shape without adding a slab.
  None of these unavailable states responds to hover.
  **Pending** uses `aria-busy="true"` alongside `disabled` or `aria-disabled`:
  filled actions retain their normal accent/danger tone and show the progress
  cursor while the label names the work. **Unavailable** uses the neutral
  treatment above. `aria-disabled="true"` keeps keyboard focus and the shared
  focus outline; callers must guard its action. Apply these rules to pending
  power controls (TASK-0433) and incident actions (TASK-0432).
- **Card**: `bg-panel` (lit from the top), 10 px radius, hairline border.
- **Alert**: tinted surfaces; the destructive one keeps its title in the
  foreground and the icon in red.
- **Callout** (`callout.tsx`, TASK-0308): the compact notice of density
  rule 10, on the same tinted surfaces as Alert. Icon, one-line title, one
  short sentence, actions on the right at ≥ 640 px (below on phones), and
  long help behind a native `details` disclosure, closed by default. No live
  region unless the caller passes `role="alert"` for an error after an
  action. Long help in alerts is collapsed by default; errors that block the
  task keep their one-line cause visible.
- **EmptyState**: an unmapped area: dashed sunken field, text from the left,
  a small quiet icon on the heading line, actions below. With `vignette`
  (TASK-0272) a small contour island with a map symbol replaces the icon,
  beside the text (above it on phones); decorative, the text stays the
  message. Servers, nodes, backups, schedules, databases, subusers, users and
  empty filter results use it.
- **Illustrations** (`src/components/illustrations`, TASK-0272): the contour
  backdrop behind sign-in, setup and the status pages, the relief vignettes,
  and the `Illustration` slots for Jonas's raster art
  (`docs/design/illustrations.md`).
- **Table** (`table.tsx`): framed sheet, 12 px muted heads, hairline rows,
  `numeric` cells right-aligned. Rows are 36 px with one line of text and
  44 px on a coarse pointer (TASK-0302). `<TableHeader sticky>` keeps the
  column heads under the app header (`--shell-top`) while a long table
  scrolls with the page; the frame clips instead of scrolling while the table
  fits, so the sticky heads work, and scrolls sideways (heads not sticky) once
  it overflows.
- **Dialog/AlertDialog/DropdownMenu**: raised `--popover` with a
  `--border-strong` edge, 10 px radius; the backdrop is the night at 60 %.
- **Dialog sizes** (TASK-0302, density rule 7, `dialog-layout.ts`): `size`
  `sm` 400 px (confirmations, one or two fields), `md` 560 px (the Dialog
  default: short forms up to ~6 fields) or `lg` 720 px (grouped forms,
  previews); AlertDialog defaults to `sm`. Height fits the content up to
  `min(85dvh, 720px)`. The title sticks to the top and the footer to the
  bottom, so only the content between them scrolls; a hairline appears above
  the footer while it does (`data-overflowing`), and `scroll-padding` keeps a
  focused field clear of both. Below 640 px every dialog is a bottom sheet
  (full width, rounded top, clear of the home indicator). Scrolling never
  chains to the page (`overscroll-contain` on popup and backdrop). Every call
  site names its size; nothing sets `max-w-*` on a dialog.
- **SideSheet** (`side-sheet.tsx`, TASK-0302): for details, logs, long or
  multi-step forms and filters (rule 7). Right edge, full height, `size`
  `sm` 480 / `md` 560 (default) / `lg` 640 px, full width on phones; a Base
  UI Dialog, so focus is trapped, Escape and the backdrop close it and focus
  returns to the trigger. Parts: `SideSheetHeader` (title, description and a
  named close button), `SideSheetBody` (the only part that scrolls; a
  keyboard stop while it overflows), `SideSheetFooter`.
- **PageHeader** (`layout/page-header.tsx`, TASK-0302, rule 2): one row,
  `title` + `meta` (a count, a state, an identifier, muted) on the left,
  `action` on the right; `description` is one short sentence (≤ 70 ch);
  longer help goes into `info`, an **InfoPopover** (`ui/info-popover.tsx`:
  a small info button named by `infoLabel`, a Base UI Popover portaled with
  the menus). 24 px to the content.
- **Shared action components** (TASK-0314, `docs/design/patterns.md`):
  `ConfirmDialog` (`components/confirm-dialog.tsx`, and `SudoConfirmDialog`
  in `features/account/account-ui.tsx` for sudo actions) for every
  confirmation; `RowMenu` (`ui/row-menu.tsx`) for a row with two or more
  actions; `CopyButton` (`ui/copy-button.tsx`) for every copy to the
  clipboard; `LoadMoreButton` (`ui/load-more.tsx`) for pagination;
  `SaveRow` and `SettingsSaveBar` (`layout/settings-layout.tsx`) for the
  sticky save of editors and settings. `src/test/patterns.test.ts` fails when
  a feature builds one of them by hand.
- **Skeleton**: `--track` bars with a slow fade.
- **LiveChart**: framed on the sunken surface; series in `--chart-1`
  (alpenglow) and `--chart-2` (dashed, info blue).

### Logo and favicons

- `FoxMark` (`src/components/layout/brand-mark.tsx`) is the one drawing of the
  fox in the app: seven flat polygons on the 1024 grid of
  `docs/brand/halvo-fox-*-reference.png`. Variants: `alpenglow` (direction C:
  `--fox-shade`, `--fox-glow`, …) and `original` (Jonas's two-tone fox blue
  from the brand icons: `--fox-original-*`, on-dark colours in dark, on-light
  in light). Always decorative; the wordmark names the brand.
- `BrandLockup` (fox + spaced uppercase wordmark, `md`/`lg`) heads the login
  and auth cards, the setup wizard header and the status/404/error pages;
  `BrandMark` is the same lockup as the header link (also in the drawer).
- Favicons in `public/`: `favicon.svg` (same geometry, light and dark colours
  via `prefers-color-scheme`), `favicon.ico` (32 px) and
  `apple-touch-icon.png` (180 px, fox on the night ground), rendered from the
  SVG by `node scripts/brand-icons.mjs`. `theme-color` follows the page
  colour per scheme.
- Changing the logo (ADR-0040): edit `brand-mark.tsx` and `public/favicon.svg`,
  then run the script.

## 6. Patterns

The canonical catalogue is `docs/design/patterns.md` (TASK-0314, density
rule 11): one component and one way per pattern, with the reference
implementation, the German glossary and the guards. The notes below are the
short version.

- **Page header**: h1 in `text-title`, short meta beside it, one short muted
  sentence (longer help in the info popover), the primary action on the
  right; one row at ≥ 1280 px (`docs/design/density-and-layout.md`).
- **Density**: `docs/design/density-and-layout.md` is binding (viewport
  budget, use of the width, tables over cards, progressive disclosure,
  dialog sizes, calm not crowded). the maintainers' page-audit script
  records `scrollHeight / innerHeight` per route and the size of every open
  dialog at 1440×900, 1280×800 and 390×844.
- **Lists of things**: one framed list on the panel surface, name first,
  identifiers in mono, state as a map symbol with its label.
- **Tables**: framed, quiet heads, numbers right-aligned and tabular.
- **States**: loading = layout-matched skeleton plus a `role=status` label;
  error = destructive alert with what failed and "Try again"; empty =
  EmptyState.

## 7. Not covered here

- Page layouts of direction C (dashboard relief, server list columns, console
  profile strip, files, admin pages, wizard): later tasks.
- The console's terminal palette (`features/console/palette.ts`,
  `terminal.css`) and the code editor theme keep their own, already
  contrast-checked colours.
- A final logo (ADR-0040); the fox mark is the reference trace.
