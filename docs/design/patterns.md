# Pattern catalogue: one product, one way

Status: binding for the web app from 2026-12-01 (TASK-0314, density rule 11 in
`docs/design/density-and-layout.md`), brought up to date with the Alpenglow
redesign on 2026-12-26 (TASK-0640; the look itself is in `web/app/DESIGN.md`).
Derived from the code; every entry names the one component, how to use it and
the reference implementation. Before you build a page, dialog, sheet, list,
form, filter, empty state, notice or action, find it here and reuse it as is,
including its copy and keyboard behaviour. A new pattern needs a written reason
in the task Results and an entry here; a variation of an existing one is a bug.
`src/test/patterns.test.ts` fails on the deviations it can see (see
[Guards](#guards)).

Paths are relative to `web/app/src/`.

## Contents

1. [Page header and meta](#page-header-and-meta)
2. [List page](#list-page)
3. [Table rows and row actions](#table-rows-and-row-actions)
4. [Filters and search](#filters-and-search)
5. [Pagination](#pagination)
6. [Detail page with tabs](#detail-page-with-tabs)
   - [Server page (one page for users and admins)](#server-page-one-page-for-users-and-admins)
   - [Pages that share tabs](#pages-that-share-tabs)
   - [Card rows](#card-rows)
7. [Create flow](#create-flow)
8. [Edit flow and unsaved changes](#edit-flow-and-unsaved-changes)
   - [Text field with suggestions](#text-field-with-suggestions)
9. [Settings with a save bar](#settings-with-a-save-bar)
10. [Delete and other destructive actions](#delete-and-other-destructive-actions)
11. [Bulk actions](#bulk-actions)
12. [Dialog or side sheet, and their sizes](#dialog-or-side-sheet-and-their-sizes)
13. [Empty, loading and error states](#empty-loading-and-error-states)
14. [Notices](#notices)
15. [Feedback after an action (no toasts)](#feedback-after-an-action-no-toasts)
16. [Copy to clipboard](#copy-to-clipboard)
    - [Resizable console](#resizable-console)
    - [Console toolbar and crash summary](#console-toolbar-and-crash-summary)
    - [Server overview](#server-overview)
17. [Status marks](#status-marks)
18. [Usage meter](#usage-meter)
19. [Times and actors in lists](#times-and-actors-in-lists)
    - [Pictures of accounts](#pictures-of-accounts)
20. [Toolbar menus](#toolbar-menus)
21. [Button style "Icon only"](#button-style-icon-only)
22. [Keyboard and focus](#keyboard-and-focus)
    - [Wegweiser palette (Ctrl/⌘ K)](#wegweiser-palette-ctrl-k)
23. [Words: action verbs and the German glossary](#words-action-verbs-and-the-german-glossary)
24. [Justified deviations](#justified-deviations)
25. [Guards](#guards)

## Page header and meta

- Component: `PageHeader` (`components/layout/page-header.tsx`).
- Use: one row with `title`, short muted `meta` (a count, a state, an
  identifier), the primary action on the right (`action`, at most one primary
  button; secondary actions as outline buttons). `description` is one
  sentence of at most ~70 characters; longer help goes into `info` (an
  `InfoPopover`). No hero blocks, no illustrations.
- Reference: `features/admin-users/user-list-pages.tsx` (`UsersPage`),
  `features/updates/updates-page.tsx` (with `info`).
- Two pages have a header of their own:
  - The server frame (`features/servers/server-frame.tsx`), the same on every
    server tab: back arrow, server picture, the `<h1>` (the server's name, or
    the last step of the path on a deeper page, with the path above it), the
    state pill and uptime, badges only for what needs attention, the address
    with copy under it, the power controls and the page's action on the right.
    An incident callout stands between it and the tab bar (`ServerTabs`).
  - The dashboard's banner (`DashboardBanner`,
    `features/admin-dashboard/dashboard-banner.tsx`): the panorama with the
    `<h1>`, two lines of numbers and "Create server".
- A page of a tab group passes its tab row as `tabs`; see
  [Pages that share tabs](#pages-that-share-tabs).
- Since your last visit (TASK-0455, SPEC-0015 D37): the landing page (`/admin`
  with any admin grant, `/servers` otherwise) shows one muted line,
  `SinceLastVisitLine` (`features/account/since-last-visit.tsx`), never a box:
  in the `description` slot on `/servers`, under the banner on `/admin`. "Since
  yesterday, 22:10:" then at most three linked items, heaviest first (crashes
  and failures with the error mark, node outages, access changes, restores,
  restarts, backups), then "and N more". Items link to the audit log filtered by
  event and the visit (`admin.audit.read`), otherwise to the server's activity.
  First visit: `/servers` keeps its normal description, `/admin` shows no line;
  nothing notable: one calm sentence; loading: one skeleton bar; failure: the
  compact `LoadError` below the header (on `/admin` after the other notices).
  The line names the range the panel counted ("In the last 31 days, since …"
  when clamped) and says "at least" when the summary was cut. Only the landing
  page marks the visit, once per mount, also when the viewer comes back to it.

## List page

- Shape: `PageHeader` with "New {thing}" → toolbar (`<search>` with the
  filters, see below) → one framed `Table` (`components/ui/table.tsx`,
  `TableFrame`, `<TableHeader sticky>`) → `LoadMoreButton` while the panel
  has another page. Three or fewer items of a kind may be a framed list
  (`framedListClass` in `features/admin/admin-ui.tsx`); more are a table
  (rule 4). Servers are the server table, whatever their number (see
  [Server table](#server-table-one-layout-for-any-count)); on `/servers` the
  user can choose cards instead.
- States: loading `LoadingFrame` + `TableSkeleton`, error `LoadError`,
  empty `EmptyState` (with `vignette` on top-level lists); see
  [states](#empty-loading-and-error-states). `AdminQueryFrame` wires the
  three for admin pages, `QueryFrame` for account pages.
- Reference: `features/backups/server-backups-page.tsx`,
  `features/admin-users/user-list-pages.tsx`.

## Table rows and row actions

- Row: 40 px, one line of text (44 px on coarse pointers). The name cell
  is a `<th scope="row">` with the name in semibold and its badges inline in
  one wrapping line (`flex flex-wrap items-center gap-x-2 gap-y-1`).
  Identifiers in `Mono`. State as `StateMark`/`StateLabel` in its own column.
  A problem of the row is a **row flag**: a small icon in the name cell with
  an `sr-only` sentence ("The details say why it failed.") and the reason in
  the row's details, not a second line of text.
- Row details: a disclosure button "Details" (`aria-expanded`,
  `aria-controls`) at the end of the row opens a full-width expansion row on
  the `bg-subtle` surface; raw identifiers sit behind a closed
  "Technical details" `<details>` inside it.
- Row actions:
  - One action: an inline ghost icon button (`size-10`) with an accessible
    name that names the row ("Remove SSH key {name}"), e.g.
    `features/account/ssh-keys-page.tsx`. Its label shows next to the icon
    in the stacked (phone) layout.
  - Two or more actions: `RowMenu` (`components/ui/row-menu.tsx`): 34 px ghost
    button (44 px on touch) with the horizontal ellipsis, named "Actions for
    {row}", or "More actions for {row}" when one primary action stays visible
    next to it (`features/network/network-page.tsx`). Destructive items come
    last, after a `DropdownMenuSeparator`, with `variant="destructive"`.
  - Dialogs opened from a menu item are controlled and get the menu's
    `triggerRef` as `finalFocus`, so focus returns to the row.
  - An item that leads to another page is a `DropdownMenuLinkItem`
    (`components/ui/dropdown-menu.tsx`) rendering a router `Link`, so it
    opens in a new tab with Cmd/Ctrl+click ("Open admin settings", "Open
    console" in `features/admin-servers/admin-server-list-page.tsx`).
  - Edit from a row reuses the edit form of the object's own page in a
    `SideSheet` (`surface="sheet"` on `DetailsForm`,
    `features/admin-servers/edit-server-sheet.tsx`): same fields, checks,
    save and status line; the sheet asks before it drops unsaved changes.
  - Quick actions (server rows and cards only, TASK-0432): the two or three
    things people open a row for (console, start/stop, files) as a group of 32
    px icon buttons inside a `<fieldset aria-label="Actions for {row}">`, next
    to the row menu, which then is "More actions for {row}" and repeats them.
    With a fine pointer the group floats over the row's end and shows on row
    hover and `focus-within`; Escape hides it until the pointer or the focus
    comes back. On a touch screen (`pointer: coarse`) it is a line of the row
    with 44 px targets. In a table narrower than 40 rem (phones) the row menu
    has them, with the ID and the address, so a row stays near 90 px. A card names the first one ("Open console"). A
    pending or blocked action stays focusable (`aria-disabled`) and the row's
    `role="status"` line says what happened ("Start command sent …", then the
    new state); a failed command reuses `LastCommandStatus` from
    `power-controls.tsx`. While a command is followed, its button stays (named
    "Starting…"), even if the new state offers an action the viewer may not
    take; when the line has resolved and no allowed action is left, the focus
    moves to the row menu before the button goes.
- Reference: `features/backups/server-backups-page.tsx` (details +
  menu), `features/allocations/ports-table.tsx` (menu + bulk selection).

### Server table (one layout for any count)

- Component: `ServerTable`, `ServerTableRow`, `ServerListSkeleton` and
  `ServerListLayout` (`features/servers/server-list.tsx`, TASK-0432), used
  by `/servers` and `/admin/servers` (rule 11). Columns: server (picture,
  name, a muted line "egg · node · access", address with copy), state (pill),
  node (only for viewers who may read nodes), CPU, memory, disk, uptime, row
  menu. `/admin/servers` shows address, node and owner instead of the usage,
  which its API does not deliver. Up to three servers get roomier rows with
  the same columns.
- The table measures its own container, not the window. Below 40 rem one
  usage column shows the most critical value and the address moves into the
  row menu; at 21.5 rem the usage sits under the state.
- Cards are opt-in and only on `/servers` (TASK-0587, decided by Jonas on
  2026-12-22): the icon-only `SegmentedControl` "Layout" in the toolbar stores
  the account's `dashboard_layout`; the table is the default and stays it for
  every account that never chose. `server-cards.tsx` builds a card from the same
  parts as a row, so both show the same facts and actions. Admin lists have no
  cards.
- `table-fixed` with fixed column widths; the server column takes the rest.
  Compact rows are at most 56 px high. Summary, activity and tip follow the
  list instead of standing beside it, so the table has the full width.
- The skeleton is the same table and the same row cells with placeholder
  lines (`ServerTableSkeleton`), in the shape the list had the last time this
  user saw it in this browser (`halvo.list-shape`: rows, roomy, access,
  aliases, summary with or without usage; per filter on the admin list);
  without a hint, four compact rows. Lines that could wrap (disk, phone meter,
  usage totals) do not: their bars shrink first. `e2e/TASK-0432-*` holds the
  list request and compares the table, the column heads, the first row and the
  strip below it.
- Advisories (restart required, unlimited limits, suspended, node not reachable)
  are one **row flag** icon for the most severe one plus one muted line with all
  reasons ("Restart required: RAM · Unlimited disk"), in the error colour when a
  reason is severe; in a narrow table the line is short ("2 notices") and the
  row menu has the reasons in full. No boxed tags: the viewer's access (owner,
  subuser, admin) is muted text in the facts line, left out when every listed
  server is the viewer's own.
- Summary strip below it: the five states as fixed columns in a fixed order
  (zero muted, never hidden), numbers not sentences; memory and disk "in
  use / limit" only where the viewer sets the limits (no subuser access);
  no live values are a dash with "no live values", without an empty track.
  "State unknown" has a place only when a server is in it. On the dashboard the
  states are chips in the head of the server table, counted from its rows (from
  the API above five servers); health, users and nodes share the line below.
- "Erstes Licht" (TASK-0442): when the viewer's own start brings a row's
  server up, the state mark settles in and one alpenglow hairline runs once
  along the row's top edge (600 ms, transform/opacity,
  `components/state-transition.tsx`); never on a first load, never for a
  change nobody here asked for. Every start entry point notes the start with
  `noteStart` (`features/console/power-intent.ts`). The console's head tints
  "Connected" and runs the same line once. For a minute (with or without
  motion) the row adds "Running since just now" under the state; a card says it
  in place of the uptime. The power status line stays the one announcement,
  read but not shown.
- Pictures (TASK-0571): `ServerThumb` (`components/ui/server-thumb.tsx`) shows
  the server's own picture, else its egg's, else one of four drawn tiles picked
  by the server ID. It is decorative (`alt=""`): the name beside it says
  everything. The address comes from `serverIconSrc`
  (`features/icons/icon-api.ts`) and always points at the panel's own copy; a
  picture that does not load falls back to the tile. A tall picture keeps its
  top (`object-top`): game covers have their title there.
  `PictureField` sets it, on the egg page (side sheet) and in the server
  settings: the picture of a known game, a file or an https address. The game
  pictures belong to their publishers, so the repository holds only their
  addresses (`features/icons/game-pictures.ts`) and the panel downloads one
  only after a click, never by itself. The egg list offers all known ones that
  are missing in one step, ten at a time (the panel's limit).
- A middle dot " · " is plain text everywhere.
- Under the summary: recent activity and one tip, side by side from `lg`. A tip
  is dismissible per user (`localStorage`, wrapped in try/catch; the focus moves
  to the rail) and only promotes what the viewer may do (the SFTP tip needs
  `server.files.sftp` and leads to Settings > About this server, where the whole
  connection is).

## Filters and search

- Component: a `<search aria-label="Filter {things}">` toolbar above the table.
  Admin lists use `FilterBar` (`features/admin/admin-filters.tsx`): the text
  search first, the other filters beside it, below them the result line
  (`role="status"`) and "Reset filters". Enumerations with up to ~6 values are
  `FilterChip`s in a `FilterChipGroup` (`components/ui/filter-chips.tsx`;
  `aria-pressed`, a visually hidden legend); two to five exclusive choices that
  always show (whose servers, table or cards, the console's level) are a
  `SegmentedControl`. Large or open sets (node, role, egg, target) are a
  `select` whose first option names the filter ("Any role"). Chips and selects
  apply at once.
- A set too large to load as options (an owner from the user directory) is
  a labelled toggle button in the same row that reads like a select ("Any
  owner"; `aria-expanded`) and opens the `OwnerPicker` in a panel under the
  row; Escape closes it and returns to the toggle. The chosen value shows
  under the row with a way back ("Show the servers of every owner").
- In a toolbar with several filters, every control has its visible label
  above it, so the search input and the filters line up on one line
  (`features/admin-users/user-list-pages.tsx`). The two server lists are the
  exception (`server-list-toolbar.tsx`, TASK-0587, decided by Jonas on
  2026-12-22; `admin-server-list-page.tsx`): label and hint of the search are
  visually hidden, the placeholder and the icon name the field on screen. On
  `/servers` whose servers (left) and the layout (right) stand above the
  search. On `/admin/servers` node, egg and owner sit behind the "Filters"
  button, which counts the active ones, with their labels visible in the panel.
- Text search: `SearchField` (`components/ui/search-field.tsx`), one way for
  every list: a labelled search input and an outline "Search" button. Typing
  sends nothing; Enter or the button applies the text (into the URL), so a
  screen reader hears the list's one `role="status"` result line per search,
  not one per keystroke, and the panel gets one request. A refused text (too
  short, not an ID) shows its error under the field and keeps the focus
  there. `clearOnSearch` when the text becomes a filter chip (the audit log's
  ID search), `actions` for "Clear search" (file names), `pending` while a
  slow search runs. Several text fields in one filter (the port filter's
  address and port) share one "Search" button.
- **State lives in the URL** (`validateSearch` on the route, `replace: true`,
  `resetScroll: false`), so a filtered list can be linked and survives a
  reload. Tabs (`?tab=`) work the same way.
- Reset: a ghost button "Reset filters" while any filter is set; the
  empty result is an `EmptyState` that offers the same reset.
- Reference: `features/backups/admin-backups-page.tsx` +
  `routes/_app/admin/backups/index.tsx`;
  `features/admin-servers/admin-server-list-page.tsx` +
  `routes/_app/admin/servers/index.tsx` (`?q=&state=&node=&egg=&owner=`); `features/webhooks/delivery-log.tsx`
  (`?deliveries=`), `routes/_app/admin/users/index.tsx`
  (`?q=&status=&kind=&role=`), `features/nodes/nodes-page.tsx` (`?tags=`),
  `features/admin-logs/logs-page.tsx` (`?day=&level=&errors=&q=`).

## Pagination

- Component: `LoadMoreButton` (`components/ui/load-more.tsx`) under the
  list: "Load more {things}", "Loading…" while it fetches. It stays focusable
  while it loads (`aria-disabled`, not `disabled`), so the keyboard focus does
  not drop to the page. A failure is a `role="alert"` line under it.
- "Show more" is only for revealing rows that are already loaded (the webhook
  delivery log shows ten at a time).
- Reference: `features/admin-users/user-list-pages.tsx`,
  `features/activity/activity-feed.tsx` (moves focus to the first new entry).

## Detail page with tabs

- Detail and create pages open with `BackLink` (`features/admin/admin-ui.tsx`),
  one quiet link to their list above the title.
- Component: `AdminTabs` (`features/admin/admin-tabs.tsx`): tabs linked by
  `?tab=`, a tab with unsaved changes says so in its label ("(unsaved)").
  Identity, state, primary actions and key facts on the first screen (rule 1);
  facts in a `FactGrid` (as many columns of at least 10 rem as fit).
  Destructive lifecycle actions in a danger zone at the end
  (`AdminServerSection danger`).
- Reference: `features/eggs/egg-editor.tsx`, `features/nodes/node-page.tsx`.
  nothing between the header and the tablist depends on the selected tab, so
  the tablist never moves when the tab changes (TASK-0320).

### Server page (one page for users and admins)

TASK-0435 (Jonas, 2026-12-05: "Ja, zusammenführen"). A server has one page,
`/servers/$id/*`; there is no separate admin page. `/admin/servers/$id`
redirects to the tab that holds the same sections
(`ADMIN_TAB_TARGETS` in `routes/-entry-search.ts`).

- Tab row: `ServerTabs` (`features/servers/server-tabs.tsx`), links with
  `aria-current`, not a tablist (TASK-0322). At most seven entries: when a
  viewer has more sections, Databases, Network, Subusers, Mounts, Activity
  and Webhooks fold into a "More" menu button (set up once or checked now and
  then; Overview, Files, Backups, Schedules, Startup and Settings stay). The
  menu button shows the open section's name when one of them is open, so the
  current section is always visible. On phones the row scrolls sideways,
  fades at the edge with more tabs and scrolls the current tab into view.
  German labels: "Starteinstellungen" (never "Start", next to the "Starten"
  button), "Mehr".
- Admin sections: `AdminGroup` / `AdminSections`
  (`features/eggs/admin-server-page.tsx`) at the end of the tab where they
  belong, behind `admin.servers.read`: one hairline, the quiet `AdminTag`
  ("Admin") with one muted line, then the sections. Settings: placement and
  ownership, owner and external ID, install, lifecycle (transfer, suspend,
  delete) as the danger zone. Startup: resources and limits, crash policy.
  Network: ports. Mounts, Databases, Backups: their admin section. On Mounts
  and Databases it takes the place of the owner's list; when the admin data
  fails to load, the owner's list stands below the error for whoever may read
  it. The AdminServer response stays in the tab's own state (S-13).
- An admin looking at someone else's server sees them open; on a server of
  their own (owner or subuser) they are folded behind "Show admin sections"
  (a switch in the group's header, remembered per viewer) so the everyday
  view stays the owner's. A link to an admin section (`#server-lifecycle`,
  the redirects) opens them.
- Fields one viewer may not change stay visible, read-only, with the reason
  ("Read only: only an admin can change the startup command.").

### Pages that share tabs

Routes that form one group with a tab row (account, admin settings, backups,
database hosts) each render their own `PageHeader`. The tab row must stay at
the same height on every page of the group (TASK-0320; Jonas found the
backup tabs jumping when one description wrapped).

- Component: `SectionTabs` (`components/layout/section-tabs.tsx`) with
  `sectionTabClass` links, passed to `PageHeader` as `tabs`. One row of
  quiet labels on a hairline, the current one (`aria-current="page"`)
  underlined; the row scrolls sideways on phones instead of wrapping, and the
  current tab scrolls into view.
- Order: title row (title, meta, the current tab's action on the right), then
  the tabs, then the current tab's description. The title row is as high as a
  button with or without one, so neither an action nor a longer description
  moves the tabs. Titles stay short (one line at 390 px).
- The description is still one line at 1280 px (rule 2, ≤ ~70 characters in
  English and German); longer help goes into `info`.
- The frames `AdminBackupsFrame` (`features/backups/admin-backups-nav.tsx`),
  `DatabaseAdminFrame` (`features/databases/database-admin-nav.tsx`),
  `SettingsFrame` (`features/admin-settings/settings-frame.tsx`) and the
  account pages (`features/account/account-nav.tsx`) do this; a new group
  does the same.
- Reference: `features/backups/suspicious-page.tsx` (short description with
  `info`), `features/databases/database-hosts-page.tsx` (with an action).

### Card rows

Cards side by side in one grid row end at one bottom edge (TASK-0320; the
dashboard's Health and Users cards and the server settings' "Name and
description" and "Danger zone" ended at different heights).

- Mechanism: the `card-row` utility (`styles.css`) on the grid. Its items
  stretch to the row height; an item that is a column (`flex-col`: a stack of
  cards, a list item around one card) lets its last child grow, so the last
  card reaches the bottom edge too. A card keeps its content at the top; the
  extra space sits inside the card, under the content.
- Use it for every grid whose items are cards (`Card`, `SectionCard`,
  `PreviewSection`, a danger zone) or columns of cards. Never switch the
  stretch off with `items-start` on such a grid.
- The dashboard's grid is such a row too: usage beside activity from 781 px
  (`features/admin-dashboard/dashboard-columns.ts`), and health, users and
  server states in one row below the servers.
- A one-column card grid sets `grid-cols-1` (not the implicit track), so a
  long select option or value cannot widen the card past 320 px (TASK-0441).
- Not for grids of form fields (fields stay top aligned with their labels)
  and not for a main column with a right rail (the rail is as tall as its
  content, the main column may be a long table).
- Places: the dashboard's grid and its health/users/states row, server
  settings, server startup, node overview, node ports and node
  settings, role editor, egg editor (startup and files), mount editor,
  transfer form, webhook form, mail settings, and every `AccountColumns`
  page.

## Create flow

Chosen by the size of the form, not by the page it starts from:

| Form | Pattern | Reference |
| --- | --- | --- |
| A top-level object with groups of fields (server, user, role, egg, mount, webhook, sign-in provider) | Its own page `/…/new`, opened from "New {thing}" in the `PageHeader`; one primary submit, "Cancel" links back | `features/servers/create-server-page.tsx`, `features/admin-users/user-list-pages.tsx` (`NewUserPage`) |
| Up to ~6 fields, belongs to a list on the current page (database, backup, ports) | `Dialog` `md` | `features/databases/database-list.tsx` (`DatabaseCreateDialog`) |
| Longer or multi-step, needs the page behind it (schedule, subuser invite, backup target, database host, transfer) | `SideSheet` `md`/`lg` | `features/schedules/schedule-dialog.tsx` |

Optional and advanced settings sit behind one closed disclosure in the form
(`OptionalSection` in `create-server-page.tsx`: unlimited resources, Java
settings, backup and database limits); a field error opens it before the
field takes focus.

## Edit flow and unsaved changes

- Settings-style forms (many independent values) use the
  [save bar](#settings-with-a-save-bar).
- Editors whose submit button is always shown (they also create, or a page
  has several section forms) use `SaveRow`
  (`components/layout/settings-layout.tsx`): the submit button first, then
  secondary actions; with unsaved changes the row sticks to the bottom of the
  viewport and says "Unsaved changes" (sections: "Unsaved changes in this
  section"). Reference: `features/eggs/egg-editor.tsx`,
  `features/admin-servers/admin-server-sections.tsx`.
- **Every page form guards unsaved changes** with `useUnsavedChangesGuard`
  (`lib/unsaved.ts`): "Discard your unsaved changes?" on navigation, the
  browser prompt on reload. A page with several section forms guards once
  (`useAdminView`, `features/eggs/admin-server-page.tsx`); an editor whose draft lives above its tabs passes
  `keepOnSamePage` so a tab switch does not ask (`egg-editor.tsx`).
- **Every side-sheet form asks too** (`components/ui/side-sheet.tsx`): once a
  field inside the sheet changed, Escape, the backdrop, the close button or a
  `SideSheetClose` Cancel ask "Discard your unsaved changes?" first; opening
  starts clean and a sheet that closes itself after saving never asks. A form
  that knows better passes `dirty` to `SideSheet` (the webhook editor) or
  calls `useSheetDirty(dirty)` inside (a sheet that stays open after saving,
  the backup mails). Short dialogs (rule 7) close without asking.
- A row's edit uses the same surface as its create (dialog or sheet).

### Text field with suggestions

`SuggestInput` (`features/nodes/suggest-input.tsx`, Base UI Autocomplete) is a
text field that suggests values but takes any text: the address of a listener or
of new ports, the time zone of a node. A suggestion may carry a note ("wg0") and
a warning ("has ports"); the notes are searched too.

- Use it when a value the panel does not know is valid too. When only the listed
  values are valid, use a `<select>`, or `TimezoneCombobox` for the account's
  time zone.
- The label of the field has the ID `${id}-label`: while the list is open, the
  rest of the page is hidden from assistive technology and the field takes its
  name from there. `triggerLabel` names the button that opens the whole list.
- The first Escape closes the list and keeps the text, the next one belongs to
  the dialog.

## Settings with a save bar

- Component: `SettingsSection`, `SettingsRow` and `SettingsSaveBar`
  (`components/layout/settings-layout.tsx`): the areas are pages behind one
  `SectionTabs` row, label left and control right once the panel is 42 rem wide,
  one sticky save bar that appears on change: "{n} unsaved changes · Discard ·
  Save". The status line stays in the accessibility tree so the result is
  announced.
- Reference: `features/admin-settings/settings-form.tsx`,
  `features/account/preferences-page.tsx`.
- The server's startup editor (`features/startup/startup-page.tsx`,
  TASK-0435) is one form for owners, subusers and admins and saves through
  `SettingsSaveBar` ("Save startup settings"). Its command template and the
  effective command line are one wrapped monospace block each
  (`CommandLine`, `features/startup/command-template.tsx`) with the `{{…}}`
  placeholders highlighted inline, not one chip per argument.

## Delete and other destructive actions

- Component: `ConfirmDialog` (`components/confirm-dialog.tsx`); for
  actions that need sudo mode (account and admin changes)
  `SudoConfirmDialog` (`features/account/account-ui.tsx`), which adds the
  sudo retry and hides while the sudo dialog asks.
- Behaviour: `AlertDialog` `sm` (`md` only for a confirmation with options or a
  typed name, `size="md"`); title is the question ("Delete {name}?"), the
  description says what happens and what stays; Cancel (outline) then the action
  (`destructive-solid`; the trigger on the page is the soft `destructive`; the
  verb of the trigger: "Delete egg"); the pending label ("Deleting…"). The
  dialog stays open while the request runs and keeps the failure inside it
  (`onConfirm` resolves to the error text); Escape and Cancel cannot close it
  meanwhile; focus returns to the trigger (or `finalFocus`).
- Trigger mode (`trigger`) for a button on a page, controlled mode (`open`,
  `onOpenChange`, `finalFocus`) for a row menu item.
- Reference: `features/eggs/egg-page.tsx` (`DeleteEggDialog`, trigger),
  `features/allocations/ports-table.tsx` (`RowActions`, controlled),
  `features/nodes/node-decommission.tsx` (sudo, `md`, typed name).

### Restore with a safety rope (Sicherungsseil)

TASK-0456 (SPEC-0015 D38/D39). The one restore dialog of a server backup
(`RestoreDialog` in `features/backups/server-backups-page.tsx`, pieces in
`features/backups/safety-rope.tsx`), also opened from the way back.

- Order: the route "Jetzt" → dashed rope with the distance → the backup as
  the waymark (name, weekday date in mono, age, size); then how the files are
  restored (merge or replace, replace with its confirmation); then the rope
  "Vorher aktuellen Stand sichern", preselected; then "Was sich ändert"; then
  the consequence line. The mode comes before the rope so the first field
  keeps taking focus.
- The rope is a bordered checkbox panel with one hint line: what it creates
  and how many backups are used afterwards. Unavailable (no create
  permission, every backup used, backups off, after a failed restore) it is
  unchecked and disabled and the hint says why; every backup used adds
  "Backups verwalten". With the rope the action is primary ("Sichern und …"),
  without it destructive ("Ohne Sicherung …").
- "Was sich ändert" is a closed `details`; opening it asks the node for the
  comparison (never on open of the dialog: it is rate-limited). Rows show
  counts and bytes, never versions or line diffs; a node too old for it gets
  a calm muted hint, never an alert, and the restore stays available.
- While it runs the restore banner shows two steps (back up, restore with
  progress). Afterwards a success `Callout` on the backups page offers
  "Zurück zum Stand von {time}" (the same dialog with the pre-backup) and
  "Ausblenden"; the pre-backup carries the "Vor Wiederherstellung" tag. A
  pre-backup that was unusable gives a warning `Callout` "Es wurde nichts
  wiederhergestellt" with the cause.
- After a start the trigger is disabled, so focus moves to the status line
  next to it.

## Bulk actions

- A checkbox column ("Select {row}", "Select all … shown"); with a selection,
  a sticky bar over the table: "{n} selected", "Clear selection" (ghost), then
  the bulk action ("Delete {n} selected", opens `ConfirmDialog` with the
  number; files also list the names); after clearing, focus goes to the section
  heading.
- The bar is `sticky bottom-4` over the table's end; while it shows, the
  table's focusables keep a bottom scroll margin of its measured height
  (WCAG 2.4.11), and the sticky table head a top one (`scroll-mt-12`).
- Reference: `features/allocations/ports-table.tsx`,
  `features/files/file-browser.tsx`.

## Dialog or side sheet, and their sizes

Density rule 7. `Dialog`/`AlertDialog` (`components/ui/dialog.tsx`,
`alert-dialog.tsx`): `sm` 400 px (confirmations, one or two fields), `md`
560 px (short forms up to ~6 fields), `lg` 720 px (grouped forms, previews);
every call site names its size, nothing sets `max-w-*`. Anything longer, or
that needs the page behind it (details, logs, multi-step configuration), is a
`SideSheet` (`components/ui/side-sheet.tsx`: `sm` 480, `md` 560, `lg` 640 px,
header/body/footer). Phones get bottom sheets. The allowlist of dialogs that
hold forms is in `src/test/patterns.test.ts`.

## Empty, loading and error states

- Empty: `EmptyState` (`components/ui/empty-state.tsx`): a panel like the list
  it stands in for, text on the left (what will appear here and the next step),
  the picture beside it; `vignette` on top-level lists, `icon` elsewhere.
  Inside a section panel a smaller list uses `EmptyNote`
  (`features/account/account-ui.tsx`), a flat field with a hairline at text
  size. Empty filter results: `EmptyState` with "Reset filters".
- Loading: a layout-matched skeleton inside `LoadingFrame`
  (`features/admin/admin-ui.tsx`: `aria-busy`, a `role="status"` label),
  `TableSkeleton` or `ListSkeleton` for lists. The dashboard loads as
  `DashboardLoading` (`features/admin-dashboard/dashboard-loading.tsx`): its
  panels in their real frames. After the first failed try `RetryingNote`
  (`components/load-error.tsx`) adds the quiet status line "Retrying the
  connection…" (`QueryFrame` and `AdminQueryFrame` pass the query's
  `failureCount`); the query client retries network errors and 5xx twice, 500 ms
  and 1 s apart (`lib/query-client.ts`), so the error shows within about 3 s.
- Error: `LoadError` (`components/load-error.tsx`): destructive `Alert`
  with what failed as the title, the cause (the error's problem text,
  `fallback`, or a `description` of the caller's own) and an outline "Try
  again"; a page that cannot recover leaves out `onRetry` and may offer
  `actions` (a link back). `compact` is the same in a rail, a panel row or a
  form field: one destructive line and a small "Try again", `role="alert"`.
  `QueryFrame`/`AdminQueryFrame` render it for a query; 403 renders
  `NoAccess` (no retry), 404 a `Notice`. Reference:
  `features/servers/server-frame.tsx` (with a link back),
  `features/nodes/nodes-rail.tsx` (compact).
- Trying again (TASK-0760): the message stays until the answer is there, also
  while the page reloads in the background. A failed query that loads again
  stays `isError` (`keepFailures`, `lib/query-client.ts`), so `isPending` is the
  first load only; a load outside the query client keeps its error and passes
  `retrying`, a console socket uses `ConnectionTrustHint`. The button
  (`components/retry-button.tsx`) waits as described under
  [Keyboard and focus](#keyboard-and-focus). If the try succeeds, the focus
  moves from the button to the heading or the region of the content.

## Notices

- `Callout` (`components/ui/callout.tsx`, rule 10): icon, a one-line title,
  one short sentence, actions; long help behind one closed `details`.
  `role="alert"` only for an error after an action or a failed load.
  Reference: `components/node-trust-hint.tsx`.
- `Alert` only for short messages that need no disclosure.
- Incident (a node does not respond): `IncidentCallout`
  (`components/incident-callout.tsx`, TASK-0434), the one answer on the
  server frame (between header and tabs) and on `/admin` (first in the alert
  slot, above security nudges such as the second-factor warning). Destructive
  `Callout`: cause and since when (relative, the absolute time in the
  `<time>` title), the affected servers as state marks (dashboard) or "this
  server", "Open node" only with `admin.nodes.read` (otherwise "Please let
  the operator of this panel know"), the node card's
  `NodeTroubleshootingSteps` behind "How to fix this". Several nodes are one
  callout with a count. When the node answers again the callout becomes one
  `role="status"` line (`RecoveryLine`: "node-1 is reachable again (14 min
  outage)") until "Dismiss" or navigation. A node in maintenance is not an
  incident; its maintenance notice speaks. Reference:
  `features/servers/server-frame.tsx`,
  `features/admin-dashboard/dashboard-incidents.tsx`.
- Nachtwache (TASK-0455, SPEC-0015 D36): the incident has a state icon in a
  tinted tile. On the dashboard it adds "Last contact at 23:12." and, for one
  outage under a day, a decorative bar from the last contact to an open ring at
  "now". The minutes count on once a minute without a live region. The recovery
  line keeps the line with its end and length and returns after a reload from
  `Node.last_outage_*` (finished within 24 h) until dismissed in this browser.
  The alarm needs a confirmation: for node readers the panel's open stored
  window, otherwise two minutes of the page's own watch; until then a neutral
  `Callout` "Node node-1 is not reporting right now" (a panel restart looks like
  that until the next report). Recovery lines come only from a finished stored
  window.

## Feedback after an action (no toasts)

Halvo has no toasts. The result of an action is a `role="status"` line next to
the control that caused it (or `role="alert"` for a failure), so it is read
where the person looks and stays until the next action: the save bar's status
line, `CopyButton`'s status, "The reinstall was queued." next to the button.
A list change after a dialog is announced by the list's status line.

## Copy to clipboard

- Component: `CopyButton` (`components/ui/copy-button.tsx`) on
  `useCopyFeedback` (`lib/copy.ts`): outline `sm` button "Copy" (or a specific
  label such as "Copy password"), the icon swaps to a check, the status line
  next to it says "Copied" or why it failed and clears after 3 s; the button
  never disables. `iconOnly` for inline facts (status before the icon),
  `variant="default"` only where copying is the primary step (the enrollment
  command). `onFailed` selects the text (`selectContents` for a block, `select()`
  for an input) and the message says so.
- Reference: `features/nodes/enrollment-panel.tsx`,
  `features/webhooks/secret-panel.tsx` (one-time secret).
- A list of copyable connection values uses `CopyRow`
  (`features/console/server-overview-connect.tsx`: term above, the value in
  mono, an `iconOnly` `CopyButton`). The SFTP connection is one component,
  `SftpConnectionFacts` with `SftpSignInHint`, used by Settings > About this
  server (TASK-0322); the menu in the server's header links there from every tab
  ("Connection (SFTP)", TASK-0433). Do not render SFTP values by hand elsewhere.

### Resizable console

- Component: `ConsoleResizeHandle` with `useConsoleHeight`
  (`features/console/console-height.tsx`, TASK-0322). The console box fills the
  page from its top to the bottom of the small viewport (`100svh`, so a phone's
  address bar does not make it jump) and is at least 320 px tall; below 768 px
  it takes at least 60 % of the screen. Its bottom edge is a WAI-ARIA window
  splitter: a focusable `<hr>` with
  `aria-valuenow`/`aria-valuemin`/`aria-valuemax`, `aria-controls` the box; drag
  with the pointer; ArrowDown/ArrowUp 40 px, PageDown/PageUp 200 px, Home the
  minimum, End the maximum; a double click fits the window again. The chosen
  height is stored per browser (`localStorage`, wrapped in try/catch); without
  storage it lasts for the page.
- Why a new pattern: the console is the one surface whose useful size
  depends on the person's task (reading a long start-up log vs. glancing at
  the state). Nothing else in the app resizes; do not add resize edges to
  tables, editors or panels without a catalogue entry.

### Console toolbar and crash summary

- Component: `ConsolePanel` (`features/console/console-panel.tsx`) with
  `useConsoleView` (`use-console-view.ts`) between the socket's stream and
  xterm, and the plain-text helpers in `console-log.ts` (TASK-0433).
- One head row: the title, the connection, the CPU profile, then the tools: a
  find field ("Find…"; Ctrl/⌘+F anywhere inside the console focuses it; Enter
  next, Shift+Enter previous, Escape clears; previous/next buttons appear with a
  query) whose count ("3 of 12", "No matches") is the only `aria-live="polite"`
  text; then one WAI-ARIA `role="toolbar"` (one tab stop, arrow keys, Home/End)
  with the level `SegmentedControl` "All / Warnings / Errors" (Warnings include
  errors; read from the level word of each line, client-side over the kept
  lines), fit to window, "Follow" (`aria-pressed`; the word shows while it is
  paused), "Copy all" and "Download". Below 672 px of console width the find
  field opens with a button, below 448 px fit, copy and download move into "More
  console actions". "Copy selection" floats over the output while text is
  selected.
- Follow: turning it off holds new lines; scrolling up (or jumping to a find
  match) keeps the view. Either way a "N new lines" button floats at the
  bottom of the output and returns to the end.
- The find field is not `SearchField`: it searches as you type in the
  rendered output, does not filter a list and sends nothing (see Justified
  deviations).
- Crash summary: when a running server goes offline without a recent stop,
  restart or kill from the panel, a callout above the console replaces the
  line about the last exit: time, exit code (from `last_exit` once reloaded),
  the last error line in mono, "Restart" (outline; the power group keeps the
  accent) and "Show in log" (selects the line). It does not move or animate.
  A last exit "stopped" or "killed" hides it; a new start clears it.
- xterm's helper textarea is no tab stop (`tabindex="-1"`); the output keeps
  its label and screen-reader row list.

### Server overview

`/servers/$id` (`features/servers/server-page.tsx`, TASK-0433), one column at
every width: the live usage as tiles (CPU, memory, disk, network; two beside
each other, four from 42 rem), the history behind one "History (24 h)"
disclosure (loaded when first opened), the last exit or the crash summary, the
console as the focal point, and the closed "Diagnostics" disclosure. State and
controls are in the server frame's header; its menu has the quiet entries (copy
the server ID, "Connection (SFTP)" and, for admins, "Install and lifecycle
(admin)").

The tiles follow the live samples (up to one per second). Each value has the
room of its longest form, so a new sample moves nothing, and no live region
reads it out. Rates (network, disk access) come from two samples; after a
restart or a gap a dash stands there until the next pair. "Disk access" (read,
written) is a quiet line at the end of the history disclosure's row, not a
fifth tile; a node that does not send it shows no line, and the note about
missing or old values takes its place (TASK-0590).

## Status marks

`StateMark` / `StateLabel` (`components/ui/state-mark.tsx`): the map symbols
with their label (running, starting, installing, error, offline).
`variant="pill"` puts the label on a tinted pill, in server rows and the server
header. `Badge dot` and `StatusDot` draw them; `Badge` without `dot` is a quiet
tag (roles, counts, kinds). Secondary metadata uses muted text, not more badges
(rule 8).

## Usage meter

`UsageMeter` / `UsageText` / `UsageBar` (`components/ui/usage-meter.tsx`,
TASK-0342): the one way to show the usage of a limited resource against its
limit (CPU, memory, disk) of a server or a node, and the disk quota of the
files page.

- In a list of facts one row: the name left, **value / limit** right ("5,9 GiB
  / 8 GiB"), tabular figures; the value is medium weight, the limit smaller and
  muted; a thin bar (5 px) under both. Tiles stack name, value and bar. Table
  cells put value and limit over the bar; in a narrow table the limit is for
  screen readers only. Rows of one `<dl>` share their height and right edge.
- Below 85 % the bar takes the colour of its `metric`: `cpu` apricot
  (`chart-1`), `memory` blue (`chart-2`), `disk` green (`chart-3`); without a
  `metric` it stays neutral (`foreground/55`). It turns amber from 85 %
  (`USAGE_NEAR`) and red from 95 % (`USAGE_FULL`), and the value takes the same
  colour. Amber and red add a warning icon and the state in words for screen
  readers ("nahe am Limit", "am Limit"); colour is never the only signal.
- Without a limit: "ohne Limit" and no bar (a track would claim a scale).
  Without a value: a dash with "Keine Daten" for screen readers; server rows
  say why ("Offline", "keine Live-Werte"). `UsageMeter` draws no bar and no
  empty track then, because that would read as zero; the row keeps its height.
  While the first value loads (`loading`) the track stays under the skeleton.
- Live readings add a tick at the period's peak when it is clearly above the
  value, and the peak in words for screen readers, with the period named
  once. Values that are no longer current are dimmed, and a note says why.
- The bar is decorative (`aria-hidden`); the text carries the same numbers.
  SVG attributes only, no inline styles (CSP).
- History: one `UsageHistoryChart` (`components/charts/usage-history-chart.tsx`)
  under the meters, not a sparkline per row; on the server overview it sits
  behind one "History (24 h)" disclosure (TASK-0433). Filter chips pick the metric and
  the range. The axis is scaled to the limit where there is one (dashed line
  at the top), missing samples stay gaps (the line breaks, a band marks the
  span, a note says how many minutes), the live values continue the line at
  the right edge. A readout above the plot shows the newest values; hover or
  the arrow keys (Home, End, Escape) move a cursor and the readout follows.
  Network has two lines: received solid, sent dashed.
- The dashboard uses the same chart, large and with axes, for CPU (solid) and
  memory (dashed) of the nodes.
- Not this pattern: capacity stacks (allocated / used / allowed on nodes and
  resources, assigned / free in allocations).

## Times and actors in lists

TASK-0438. One time label for every list (activity, files):
`formatListTime` (`lib/format.ts`).

- Recent moments read relative ("jetzt", "vor 5 Min."), today and yesterday
  as the day word and the clock time ("heute 14:05", "gestern 11:05"), older
  ones as a date ("28. Nov.", the year only when it differs). Never seconds.
  A list already grouped by day (the activity timeline) passes `withinDay` and
  shows the clock time.
- The label sits in `<time dateTime={iso} title={formatDateTime(…)}>`: the
  full stamp (with seconds) is the tooltip and lives in the details. Lists
  follow the minute clock (`subscribeMinute`/`getMinute` with
  `useSyncExternalStore`), so "vor 5 Min." moves on while the page stays open.
- Who caused an event is always a name (`actorLabel` in
  `features/activity/activity-model.ts`), never a raw ID: the name, else
  "Unbekannter Unterbenutzer", "Gelöschter Benutzer", "SFTP-Zugang" (an SFTP
  event without identity), "System", "API-Schlüssel", "Knoten". The server
  projection names no subuser (`sub_…` only); the server activity names them
  by e-mail from the subuser list when the viewer may read it
  (`withSubuserNames`). The ID stays in the entry's details.
- Reference: `features/activity/activity-event-list.tsx`,
  `features/files/file-browser.tsx` (column "Geändert", the usage line).
- Also the `/admin/nodes` rail, the activity under `/servers` and the dashboard.

### Pictures of accounts

TASK-0601. One component for an account's picture: `Avatar`
(`components/avatar.tsx`).

- `src` is the `avatar_url` of the read model, unchanged; the app never builds
  an address. Without one, and when the picture does not load, the initials
  (`avatarInitials`) stand in the same circle, so nothing moves.
- One size per place: `xl` at the head of `/account`, `lg` before the title of
  a user page (`PageHeader picture`), `md` in list rows and the account block
  of the sidebar, `sm` in the header button, `xs` before the actor of an
  activity entry. `own` is only for the signed-in account in the shell.
- It is decoration (`aria-hidden`): the name always stands beside it.
- The rows of a dense log show the picture only when there is one; repeated
  initials would add nothing. The details of an entry always show it.

## Toolbar menus

TASK-0438. A toolbar keeps one primary action; related actions fold into a
menu button instead of standing side by side.

- A menu button is a `Button` (primary or outline) with a leading icon, a
  short verb ("Hochladen", "Neu") and a trailing `ChevronDownIcon`
  (`data-icon="inline-end"`), rendered as the `DropdownMenuTrigger`. Items are
  nouns under the verb ("Dateien", "Ordner", "Von URL herunterladen") with
  their icon. Menus: Enter/Space/ArrowDown open, arrows move, Escape closes
  and returns to the button.
- A secondary action without words of its own (refresh) is an outline icon
  button (`size-10`) with `aria-label` and `title`; while pending it stays
  focusable (`aria-disabled`) and its icon spins (`motion-safe`).
- The group is a `fieldset` with a visually hidden `legend` ("Ordneraktionen").
- Reference: `features/files/file-browser.tsx` ("Neu", "Hochladen", refresh);
  justified deviation from "row menus use RowMenu" below.
- The file list: the folder path (with a folder icon, also at the top
  folder) and the toolbar share one row; under it "In diesem Ordner filtern"
  (`SearchField`, `?filter=` in the URL, a `role="status"` count "3 von 12
  Einträgen angezeigt", the search empty state with "Filter zurücksetzen")
  beside the name search of subfolders. A link's note ("Verknüpfung (wird
  nicht verfolgt)") sits by its name in muted text, so the size column never
  wraps. Row checkboxes have a 24 px hit area (WCAG 2.5.8, 40 px on coarse
  pointers); the table head is sticky and the bulk bar follows
  [Bulk actions](#bulk-actions) with the measured bottom scroll margin
  (WCAG 2.4.11). The disk quota is a `UsageMeter` in the filter's row from `xl`,
  below it on narrower screens.

## Button style "Icon only"

TASK-0600. The account may choose buttons that show only their icon. Pages do
nothing for it: `Button` and `buttonVariants` mark every size with a label
(`labelled-button`), `styles.css` hides the label of a button with a leading
icon, and one popup in the shell (`components/layout/button-labels.tsx`) shows
it on hover and on keyboard focus. The text stays the accessible name.

- These keep their label: buttons without an icon, everything in dialogs and
  side sheets, a button at work (`aria-busy`), devices without a hover, the
  `destructive` variants, and icons that only say "opens" or "leads elsewhere".
- Add `keeps-label` to a button (or to the group around it) that ends, cancels,
  revokes, resets, rotates or stops something, and to a button whose text is
  information ("12 new lines"). Add it to the list in `button.test.tsx` too.
- An icon must say what the button does without its text. If two states of a
  button share one icon, the button needs `keeps-label`.
- Reference: `features/transfers/transfer-section.tsx`,
  `features/servers/power-controls.tsx` (group).

## Keyboard and focus

- Mixed navigation (TASK-0600): the everyday entries sit in the top bar and the
  admin groups in the sidebar, each entry in one place; below `md` all of them
  are in the one drawer.
- One focus ring (2 px `--ring`, 2 px offset); headings that take focus after
  navigation are underlined in the same colour (`headingFocusClass`), regions
  keep the ring (`regionFocusClass`, `lib/focus.ts`).
- Dialogs and sheets trap focus, close on Escape and return focus to the
  trigger or `finalFocus` (the row's menu button). The first field of a form
  dialog takes focus (`initialFocus`).
- Menus (`RowMenu`): Enter/Space/ArrowDown open, arrows move, Escape closes.
- A button that waits for the answer to its own press is `aria-busy` and
  `aria-disabled`, never `disabled`, and its handler ignores a second press: a
  browser takes the focus away from a `disabled` button, so after an error
  Enter would do nothing. The action button of a confirmation follows the same
  rule. An action that is unavailable (not pending) is `disabled` and, if it
  would be the primary, drawn neutral (outline).
  `components/ui/pending-buttons.test.ts` reads the source and fails for a
  button that is `disabled` by its own wait.
- After an action the focus never falls to the page (`lib/action-focus.ts`):
  the trigger while it exists, the next or previous row after a removal
  (`useRemovalFocus`), else the add button or the heading; `useFocusKeeper`
  for a control that another one replaces.
- After a form error, focus goes to the error summary or the first invalid
  field; a field inside a closed disclosure opens it first.
- Lists that load more move focus to the first new row.

### Wegweiser palette (Ctrl/⌘ K)

- Component: `PaletteTrigger` (`components/command-palette/palette-trigger.tsx`)
  in the header, and `CommandPalette` (`command-palette.tsx`, model in
  `palette-model.ts`), TASK-0443 after
  wow mockup 05 "Wegweiser-Palette" (2026-12-05 design archive). The one way to jump
  anywhere by keyboard; no page builds its own quick switcher.
- Opens on Ctrl+K or ⌘K (`isPaletteShortcut`, `lib/keyboard.ts`) and from the
  header trigger ("Jump to …" with the shortcut; an icon below `md`); a second
  press or Escape closes it and returns the focus to where it was. A choice
  that navigates hands the focus to the new page's heading.
- A Base UI Dialog with a Base UI Autocomplete rendered inline: the input is the
  combobox, the highlighted row is its `aria-activedescendant`, groups are
  labelled, a polite status says how many results there are. From `md` a
  640 px panel 88 px from the top; on phones a full-height sheet.
- Groups: "Go to" (server › section, the server tabs the viewer may open),
  "Servers" (with their state mark), "Pages" (the main navigation's entries),
  "Actions" (start, restart, stop when the state allows them and the viewer
  holds the key). Every word prefix matches, in any order ("Lobby con"), at
  most four rows per group, recent targets first; empty, it shows the recent
  targets (per viewer, in this browser) and the open server's actions.
- One alpenglow accent: the highlighted row's icon. Matched prefixes are bold,
  stop is the destructive colour and says "with confirmation": it opens the
  shared `ConfirmDialog`. Start and restart send at once and open the server,
  whose status line reports the command; a refusal stays in the palette as a
  `role="alert"` line.
- Data: only the server list the panel already serves (all pages, refreshed
  every 10 s while the palette is open, never per keystroke) and the
  viewer's permissions.

## Words: action verbs and the German glossary

English labels are short imperatives; the German UI uses formal "Sie" and the
infinitive on buttons ("Server anlegen").

| Action | English | German | Note |
| --- | --- | --- | --- |
| Create a configured object | Create {thing} / New {thing} | {Ding} anlegen / Neuer … | servers, users, roles, webhooks, schedules, databases, mounts, eggs, nodes |
| Create a produced artifact | Create {thing} | {Ding} erstellen | backup, key, token, passkey, recovery codes |
| Add to a list or form | Add {thing} | … hinzufügen | |
| Delete (the record is gone) | Delete | Löschen | |
| Remove (it lives on elsewhere) | Remove | Entfernen | a subuser from a server, an SSH key or passkey from your account (the key stays on your device), a port from a server |
| Save | Save / Save {thing} | Speichern | |
| Discard changes | Discard | Verwerfen | |
| Cancel a dialog | Cancel | Abbrechen | |
| Retry a failed load | Try again | Erneut versuchen | |
| Rotate a secret | Rotate | Erneuern | |
| Reset filters | Reset filters | Filter zurücksetzen | the one reset label |
| Paginate | Load more {things} | Weitere {Dinge} laden | "Show more" only reveals loaded rows |
| Copy | Copy / Copy {thing} | Kopieren | status "Copied" / "Kopiert" |
| Pending | {Verb}ing… | Wird …t … | German puts a space before "…" ("Wird geladen …") |

Quotes: a label, a name or a single character in a sentence stands in curly
quotes: “Try again”, in German „Erneut versuchen“. A quoted label is the exact
text of the button or field. Straight quotes stay in code that a person copies.

Terms: "Knoten" (never "Node" in German text), "Registrierungstoken",
"Backup" (not "Sicherung"), "Server", "Port" (an allocation), "Egg",
"Berechtigung" (a permission; "Recht" only for a right), "Protokoll" (a log),
"Arbeitsspeicher" (memory; "Speicher" and "Speicherlimit" are disk space, the
device is a "Datenträger"), "Rechner" (a machine), "Passwort", "ausschalten",
"selbstsigniert". People have one form: "Benutzer", "Besitzer", "Admin". Product
names and identifiers stay as they are.

## Justified deviations

| Place | Deviation | Why |
| --- | --- | --- |
| `features/servers/power-controls.tsx` | Own `DropdownMenuTrigger` (ghost, horizontal ellipsis) | The overflow of the server header (restart while offline, kill, copy the server ID, SFTP, admin lifecycle), not a row |
| `features/files/file-browser.tsx` | Own `DropdownMenuTrigger` (toolbar menu buttons "Upload", "New") | Toolbar menus (see [Toolbar menus](#toolbar-menus)), not a row |
| `features/servers/server-tabs.tsx` | Own `DropdownMenuTrigger` (the tab row's "More") | Navigation between the server's sections (see [Server page](#server-page-one-page-for-users-and-admins)), not a row |
| `features/files/editor-page.tsx` | Own `useBlocker` | The code editor keeps "dirty" in a ref (no render per keystroke); same message and behaviour as `useUnsavedChangesGuard` |
| `features/files/file-dialogs.tsx` (`UploadConflictDialog`), `editor-page.tsx` (save conflict) | `AlertDialog` without `ConfirmDialog` | A choice between two or three outcomes, not a confirmation |
| `components/upload-tray/leave-guard.tsx` | `AlertDialog` without `ConfirmDialog`, held navigation via `useLeaveGuard` (`lib/unsaved.ts`) | Three outcomes when leaving a server with running uploads (keep uploading, cancel them, stay); ConfirmDialog's fixed "Cancel" next to "Cancel uploads" would be ambiguous |
| `features/account/delete-account-section.tsx` | `AlertDialog` with a form | The confirmation asks for the password or a passkey |
| `features/nodes/macvlan-pool-form.tsx` | The refusal shows in the form, the dialog closes | The refusal is about the pool's addresses, shown next to the pool |
| `features/notifications/notification-center.tsx` | `LoadMoreButton` full width | Inside the notification popover |
| `features/webhooks/delivery-log.tsx` | "Show more deliveries" | Reveals ten loaded rows at a time, then loads |
| `features/activity/activity-event-list.tsx` | Details in a `Dialog` | Phones only; wider screens show them inline |
| `features/account/account-ui.tsx` (`EmptyNote`) | A second empty state | A flat field at text size inside a section panel |
| `features/files/file-browser.tsx` | `RowMenu dense` (32 px, 44 px on coarse pointers) | Keeps the rows of the file list at about 40 px (rule 4) |
| `features/servers/server-frame.tsx` | No `PageHeader` | The server frame is the header of every server tab |
| `features/admin-dashboard/dashboard-banner.tsx` | No `PageHeader` | The panorama banner carries the dashboard's title |
| `features/servers/server-tabs.tsx` | Own tab row, not `SectionTabs` | The server frame's tabs: the frame is the one header of every server tab, so the row cannot move |
| `features/admin-servers/owner-picker.tsx`, `features/webhooks/event-picker.tsx` | Search input outside `SearchField` | A combobox that suggests users; a filter of a checklist inside a form. Neither searches a list |
| `features/auth/mfa-page.tsx` | Load failure as `AuthOutcome` | The sign-in card before the app shell exists |
| `features/transfers/transfer-dialog.tsx` | A field's option source shows its failure in the field hint | The hint is where the field speaks; "Try again" sits under it |
| `features/console/console-panel.tsx` (`ConsoleToolbar`) | Find field outside `SearchField`, live as you type | It finds in the rendered console output (like a browser's find), filters no list and sends no request |
| `components/command-palette/command-palette.tsx` | Base UI Dialog with its own frame, not `Dialog` sizes | A navigation surface anchored under the header (mockup 05), not a form; full-height sheet on phones |
| `components/node-trust-hint.tsx`, `components/layout/error-page.tsx` | `RetryButton` outside `LoadError` | A trust check inside a Callout (rule 10); the route error page |

## Guards

`src/test/patterns.test.ts` (vitest, part of `pnpm test`) fails when:

- a file imports `components/ui/alert-dialog` outside the confirmation
  components and the allowlist above;
- a feature imports `components/ui/dialog` outside the short-form allowlist;
- code calls `navigator.clipboard` or `useCopyFeedback` outside `lib/copy.ts`
  and `CopyButton`;
- a feature renders its own `DropdownMenuTrigger` (use `RowMenu`);
- code calls `useBlocker` outside `lib/unsaved.ts` (and the file editor);
- a click handler calls `fetchNextPage()` directly (use `LoadMoreButton`);
- code sets `scrollPaddingBottom` outside `SettingsSaveBar`/`SaveRow`;
- a destructive `Button` sits in a feature file that opens no confirmation;
- code calls `window.confirm` outside the page guard, the side-sheet guard
  and the file editor;
- an `<input type="search">` sits outside `SearchField` (and the two
  pickers and the console's find field);
- a feature with a filter toolbar (`<search>` or `FilterChip`) keeps a filter
  in `useState` (`filter`, `query`, `level`, `tags`, `text`, …) instead of the
  URL;
- a "Try again" is not the shared `RetryButton`, or a `RetryButton` sits outside
  `LoadError` (and the four exceptions above);
- a `<nav>` labelled "… sections" sits outside `SectionTabs` (and the server
  tabs);
- the English catalog holds a retired label ("Clear filters", "Reset the
  filter(s)", "Loading more…", "Show more {things}") or straight quotes outside
  of code;
- the German catalog breaks the glossary (a word the terms above replaced, a
  double form for people, quotes other than „…“, "Node", an attached "…",
  "wechseln" for rotate, "erstellen" for a configured object, a "Delete"
  without "löschen", a "Remove" without "entfernen", a "Load more" that is
  not "Weitere … laden", or another word for Cancel, Save, Try again, Reset
  filters, Discard, Copied).

Each allowlist entry carries its reason; a stale entry (the file no longer
does it) fails too. To add a justified deviation, add it to the rule's
allowlist and to [Justified deviations](#justified-deviations).
