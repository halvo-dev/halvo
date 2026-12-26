# Halvo web app design

The reference for the look of the app: direction "Alpenglow" (TASK-0640,
2026-12-25). It replaces "Nachtrelief" (TASK-0262); section 8 lists what stayed
from it. Tokens live in `src/styles.css`;
`src/components/ui/tokens-contrast.test.ts` parses that file and checks every
pair, so a value that fails contrast fails the tests.

## 1. Brief

- **Users.** Self-hosting admins who run game servers (mostly Minecraft
  networks) for themselves or for paying players, and the players and subusers
  they invite. They check in between other work, often at night on a laptop, or
  on a phone when something is down.
- **Core tasks.** See the state at a glance; start, stop and watch a server;
  edit files; take and restore backups; manage nodes, users and settings.
- **Mode.** Operate. Scanning, consistency and states come before expression.
- **Constraints.** shadcn-style components on Base UI; Tailwind 4 `@theme`;
  strict CSP (no inline style in HTML, no external or `data:` fonts); German
  copy with formal "Sie" and long compounds; WCAG 2.2 AA.

## 2. Direction: Alpenglow

Ink-blue work surfaces, one apricot light (the glow on the mountains after
sunset), and states drawn as map symbols. The fox on its ledge above the valley
is the one picture that carries the mood; everything a person works with stays
calm and flat. Panels are separated by a hairline and a step in surface, not by
shadow, gradient or glow.

## 3. Themes

- **Dark** is the designed theme and the default (`<html class="dark">` in
  `index.html`, `src/lib/theme.ts`). A stored "Light" or "System" wins once the
  app starts.
- **Light** is the same system on cool paper. The accent for text deepens to a
  burnt orange; the filled primary button stays apricot with dark text.
- **Klarsicht** (`.klarsicht`, with or without `.dark`) is high contrast: 7:1
  for text, 4.5:1 for control boundaries, symbols and chart lines. The Theme
  menu switches it; without a choice `prefers-contrast: more` does. It changes
  colours, a text stroke of 0.01em and the focus outline (3 px), **never a font
  weight, size, padding or border width**: `e2e/TASK-0445-klarsicht.mock.spec.ts`
  fails when a box moves. Use the `klarsicht:` variant for colours only.
- Decorative hairlines (`--border`), meter tracks, disabled controls and brand
  art are exempt from the contrast targets; whatever identifies a control uses
  `--input` or `--border-strong`.
- The console keeps its dark ground in both schemes. Klarsicht lifts its ANSI
  foregrounds to 7:1.

## 4. Tokens

Hex under `:root` (light) and `.dark`; utilities come from `@theme inline`.
Components use tokens, never hex values.

### Surfaces and text

| Token                          | Dark                  | Light                 | Use                                    |
| ------------------------------ | --------------------- | --------------------- | -------------------------------------- |
| `--background`                 | `#0B1016`             | `#ECF0F5`             | page                                   |
| `--sidebar`                    | `#0E151D`             | `#FAFBFC`             | navigation                             |
| `--card`, `--popover`          | `#121B24`             | `#FFFFFF`             | panels; menus and dialogs              |
| `--subtle`                     | `#0F171F`             | `#F4F7FA`             | table heads, chart frames              |
| `--secondary`, `--muted`       | `#1A2530`             | `#E6EDF2`             | soft buttons, tags, row hover          |
| `--accent`                     | `#25313C`             | `#D9E2EA`             | hover of a soft surface                |
| `--track`                      | `#25313C`             | `#D5DDE5`             | meter and skeleton tracks              |
| `--border` / `--border-strong` | `#25313C` / `#3A4A58` | `#D5DDE5` / `#B3C0CC` | hairlines / edges that need to be seen |
| `--input`                      | `#5F7688`             | `#75879A`             | form controls, ≥ 3:1                   |
| `--foreground`                 | `#EFF4FA`             | `#182733`             | text                                   |
| `--muted-foreground`           | `#9AAEBE`             | `#516577`             | secondary text                         |
| `--faint-foreground`           | `#879BAB`             | `#586B7C`             | counts, level labels                   |
| `--scrim`                      | `#03070C`             | `#03070C`             | behind dialogs and side sheets         |

### Accent and action

Two tokens with two jobs. Do not mix them.

| Token                        | Dark                  | Light                 | Use                                                            |
| ---------------------------- | --------------------- | --------------------- | -------------------------------------------------------------- |
| `--cta` / `--cta-foreground` | `#FFA575` / `#22160F` | `#FFA575` / `#22160F` | the filled primary action, nothing else                        |
| `--primary`                  | `#FFA575`             | `#AD480C`             | links, active tab and navigation icon, switches, checks, marks |
| `--ring`                     | `#FFA575`             | `#AD480C`             | focus                                                          |

In Klarsicht `--cta` follows `--primary`.

### Metrics

CPU `--chart-1` (apricot), memory `--chart-2` (blue), disk `--chart-3` (green),
in meters and in charts. A metric keeps its colour everywhere.

### Status

| State (symbol)                                      | Tone    | `--*-solid` dark / light |
| --------------------------------------------------- | ------- | ------------------------ |
| running, online (filled dot)                        | success | `#56DFB2` / `#097354`    |
| starting, stopping, setting up (half circle, fades) | warning | `#FFD078` / `#955500`    |
| installing (dashed ring)                            | info    | `#77B6FC` / `#225DA3`    |
| error, failed, suspended (crossed square)           | danger  | `#FA8086` / `#B53135`    |
| offline, unknown (empty ring)                       | neutral | `#8499A9` / `#66798A`    |

The shapes differ in greyscale and a label always names the state. `-soft` is
the tinted surface of tags and alerts, `-foreground` the text on it.

### Typography

- **Inter Variable** with its optical-size axis for text and titles;
  **Overpass Mono** for addresses, identifiers, versions and code. Both are
  OFL-1.1, self-hosted and unmodified (`docs/licenses.md`); Inter latin is
  preloaded.
- `Inter Fallback` (Arial, Liberation Sans) carries measured overrides: size
  106.3 %, ascent 91.1 %, descent 22.7 %. Measure again when the font changes;
  `e2e/typography.mock.spec.ts` allows 3 % difference in width.
- Scale: `text-title` 30/36 weight 650 −0.04em (h1), `text-section` 18/24 weight
  600 −0.03em, 14 px for controls and tables, 13 px for column heads and state
  labels, 12 px for metadata.
- Weights: buttons 530, primary and confirm buttons 620, values and names 500
  to 600. Nothing is bold for decoration.
- Figures are tabular in `output`, `time`, `kbd`, numeric table cells
  (`TableCell numeric`), usage values and other live numbers (`tabular-nums`).
  Names, addresses and free text use normal figures: Inter's tabular set also
  widens the hyphen, so a name would read "node - 1". Identifiers never
  hyphenate; body text does, in words of ten letters and more.

### Space, radius, elevation, motion

- 4 px grid. Panels are 20 px apart. Panel padding is 20 × 23 px from `sm` and
  16 px on phones; the first and last table column keep the panel's inset.
- Radius: `rounded-sm` 5 px (tags, marks), `rounded-md` and `rounded-lg` 8 px
  (controls, menu items, tiles), `rounded-xl` 15 px (panels, framed lists,
  dialogs). No arbitrary radii.
- Shadows only on what floats: `shadow-md` for menus, `shadow-lg` for dialogs.
- 200 ms `cubic-bezier(0.16, 1, 0.3, 1)`, for state changes only. The one loop
  is the slow fade of the "starting" symbol. `prefers-reduced-motion` turns
  motion off.

### Focus

A 2 px solid `--ring` outline with 2 px offset on every control (3 px in
Klarsicht; inputs draw it on their border, menu and navigation entries inside).
A heading that takes focus after navigation gets an underline
(`headingFocusClass`), a region keeps the ring (`regionFocusClass`).

## 5. Components

`src/components/ui` unless noted. `docs/design/patterns.md` says when to use
which.

- **Button**: `default` (the primary action, at most one per view), `outline`
  and `secondary` (the same soft button), `ghost`, `link`, `destructive` (soft
  button with danger text, on a page), `destructive-solid` (only the last step
  of a confirmation). 40 px high, icon buttons 34 px, at least 44 × 44 px on a
  coarse pointer. Unavailable `default` and destructive buttons become a
  borderless `--muted` slab; the others fade to 55 %. Pending is `aria-busy` and
  keeps the colour; `aria-disabled` keeps the focus.
- **ServerThumb**: the picture tile before a server's name, 32, 38 or 48 px. The
  server id picks one of four motifs. The motif says nothing about the game or
  the state; pass `src` when the server has its own image.
- **SegmentedControl / SegmentedLinks**: two to five exclusive choices that stay
  visible. The first switches on the page (`aria-pressed`), the second changes
  the URL (`aria-current`). **FilterChips** are for filters.
- **StateMark / StateLabel**: the map symbols of section 4. `variant="pill"`
  puts the label on a tinted, outlined pill, for server rows and the server page.
- **Badge** is a quiet tag for roles and kinds; **CountBadge** a number beside a
  title or tab, with `label` for screen readers.
- **EventList / EventRow**: icon tile, what happened, the subject, the time. A
  link as `title` covers the whole row.
- **UsageMeter / UsageBar / UsageText**: value and limit, 5 px bar. Pass
  `metric`. Amber from 85 %, red from 95 %, each with an icon and words.
- **Charts** (`components/charts`): a 2 px line over a fill that fades to the
  baseline, dashed grid, a dot at the newest sample. The second series is also
  dashed. Missing samples stay gaps. Values are available as text and with the
  arrow keys. `chart-look.tsx` is the one place for this drawing.
- **Card, Table, Input, Select**: panel surface with a hairline. Table heads sit
  on a `--subtle` band, rows are about 40 px (44 px on touch) and the hover is
  `--secondary`. `control.ts` has the classes for native selects and textareas.
- **Dialog, AlertDialog, SideSheet**: `size` on every call (dialogs `sm` 400,
  `md` 560, `lg` 720 px; sheets 480, 560, 640 px). Title and footer stay, the
  middle scrolls; a bottom sheet below 640 px. Confirmations use
  `ConfirmDialog` (or `SudoConfirmDialog`).
- **Alert, Callout, EmptyState**: tinted surface with title, one sentence and
  actions; long help sits in a closed disclosure. An empty state is a panel like
  the list it stands in for and offers the next step.
- **RowMenu, CopyButton, LoadMoreButton, SearchField, Skeleton**: one of each,
  guarded by `src/test/patterns.test.ts`.

### Imagery

- The valley panorama (`src/assets/alpenglow/valley-*.webp`) belongs to the
  dashboard and the sign-in pages. Text on it needs the dark gradient, and the
  fox stays visible in every crop. One exception: the setup wizard (`calm`). Its
  panel is wide and would cut the fox in half, so its crop shows the mountains only.
- Forms, files, logs and settings have no pictures. The server tiles are the
  only images in lists. All of them are decorative (`alt=""`).
- `FoxMark` (`components/layout/brand-mark.tsx`) is the one drawing of the logo.
  To change it, edit that file and `public/favicon.svg`, then run
  `node scripts/brand-icons.mjs`. `theme-color` in `index.html` follows
  `--background`.

## 6. Patterns

`docs/design/patterns.md` is the catalogue and
`docs/design/density-and-layout.md` is binding for density.

- **Page header**: title, short meta, one sentence, the primary action on the
  right.
- **Lists of things**: one framed list on the panel surface, name first,
  identifiers in mono, state as a symbol with its label. Numbers are
  right-aligned and tabular.
- **Filter bar** (`features/admin/admin-filters.tsx`): every admin list filters
  with `FilterBar`: the text search first, then `FilterSelect`s or chips, each
  with its label above it. Below it one line with the count (`role=status`),
  "Reset filters" while a filter is set, and facts or actions of the shown data.
- **Way back** (`BackLink` in `features/admin/admin-ui.tsx`): detail and create
  pages open with one quiet link to their list above the title, never a button.
- **Disclosure** (same file): secondary or technical content sits behind one
  quiet line with a chevron; no native triangles, no boxed summaries.
- **Panels in panels**: a list inside a card uses `flushListClass` (hairlines
  only). A danger zone tints the border of its cards, not a frame around them.
- **One action leads**: section forms save with `outline`; a save button turns
  into the primary one only while there are unsaved changes. A destructive
  button is soft on the page and solid only in the last confirmation.
- **States**: loading is a skeleton with the final layout plus a `role=status`
  label; an error says what failed and offers "Try again"; empty is EmptyState.
  Missing data is named and never drawn as zero or as healthy.

## 7. Do and don't

- Do use `bg-cta` for a filled action and `text-primary` for a link. Don't use
  `bg-primary` for a button.
- Do let one apricot button lead a view. Don't add a second accent.
- Do give a colour a second signal: a shape, a word, a dash.
- Do test long German labels, 320 px and Klarsicht before calling it done.
- Don't add shadows, gradients or glow to panels, or a picture to a work page.
- Don't write hex values, arbitrary radii or your own select, chip or meter.
- Don't change geometry in `klarsicht:`.

## 8. What stayed from Nachtrelief

The map symbols, the fox and the wordmark, Overpass Mono, dark as the default,
Klarsicht and its rules, the density rules, the behaviour of dialogs, sheets and
tables, and the pattern catalogue. Gone: Overpass for text, the warm paper
theme, the dusk wash behind the page, panels lit from the top and the contour
backdrop.

Not covered here: the terminal palette (`features/console/palette.ts`) and the
editor theme, which have their own contrast checks.
