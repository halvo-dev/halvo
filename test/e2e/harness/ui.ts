// Routes and locators of the SPA (web/app, TASK-0010 and TASK-0019).
//
// The suite runs against the real SPA, which TASK-0010 and TASK-0019 build
// in parallel. Every assumption about routes, labels and texts lives in this
// one file: role- and label-based locators from their task files (M1 routes
// /login, /servers, /admin/nodes, /admin/servers/new; SPEC-0002 routes
// /admin/eggs, /admin/eggs/$eggId, /admin/eggs/import, /admin/servers/$serverId;
// SPEC-0003 routes /servers/$serverId/files, /servers/$serverId/files/edit,
// /account; a labelled console command input; "connected" on the node page).
// Adjust here, not in the specs, when the SPA settles on different names.

import { expect, type Locator, type Page } from "@playwright/test";

export const routes = {
  login: "/login",
  servers: "/servers",
  nodes: "/admin/nodes",
  newServer: "/admin/servers/new",
  server: (id: string) => `/servers/${id}`,
  // TASK-0435/TASK-0439: the merged server page's Settings tab ("About this
  // server" with the SFTP details, the admin sections, reinstall).
  serverSettings: (id: string) => `/servers/${id}/settings`,
  eggs: "/admin/eggs",
  eggImport: "/admin/eggs/import",
  // TASK-0313: the egg editor is split into tabs (?tab=); "general" is the default.
  egg: (id: string, tab?: string) =>
    tab === undefined ? `/admin/eggs/${id}` : `/admin/eggs/${id}?tab=${tab}`,
  // TASK-0304: the page is split into tabs (?tab=); the overview is the default.
  adminServer: (id: string, tab?: string) =>
    tab === undefined ? `/admin/servers/${id}` : `/admin/servers/${id}?tab=${tab}`,
  // SPEC-0003 § 7.1 (TASK-0025).
  files: (id: string, dir = ".") =>
    dir === "." ? `/servers/${id}/files` : `/servers/${id}/files?path=${encodeURIComponent(dir)}`,
  editFile: (id: string, path: string) =>
    `/servers/${id}/files/edit?path=${encodeURIComponent(path)}`,
  account: "/account",
  // SPEC-0008 (TASK-0100): the reset request page.
  passwordReset: "/password-reset",
  // SPEC-0004 (TASK-0034): the node page with host facts, core map, usage and settings.
  node: (id: string, tab?: string) =>
    tab === undefined ? `/admin/nodes/${id}` : `/admin/nodes/${id}?tab=${tab}`,
};

/** Matches the enrollment command or a bare enrollment token on screen (masked in screenshots). */
export const ENROLLMENT_TEXT = /halvod enroll|halvo_enroll_/;

export const loginForm = (page: Page) => ({
  identifier: page.getByLabel(/username|e-?mail|identifier/i),
  password: page.getByLabel(/password/i),
  // Anchored: the login page also has "Sign in with a passkey" and one
  // "Sign in with <provider>" button per identity provider (TASK-0088).
  submit: page.getByRole("button", { name: /^(sign in|log in)$/i }),
});

/** Signs out through the header's user menu (web/app components/layout/user-menu.tsx). */
export async function logOut(page: Page): Promise<void> {
  await page.getByRole("button", { name: /user menu/i }).click();
  await page.getByRole("menuitem", { name: /sign out|log out/i }).click();
}

/**
 * "Add a node" (TASK-0280, features/nodes/node-enroll-dialog.tsx): the page
 * header's button opens a dialog with the create form; once the node exists
 * the same dialog shows the enrollment commands. An empty node list repeats
 * the button in its empty state, so the header's (first) one is used.
 */
export const nodeForm = (page: Page) => {
  const dialog = page.getByRole("dialog", { name: "Add a node", exact: true });
  return {
    open: page.getByRole("button", { name: "Add a node", exact: true }).first(),
    dialog,
    name: dialog.getByLabel("Name", { exact: true }),
    publicURL: dialog.getByLabel("Public URL", { exact: true }),
    submit: dialog.getByRole("button", { name: "Create node", exact: true }),
  };
};

/** The element that shows the enrollment command (the smallest one containing it). */
export const enrollmentCommand = (page: Page) => page.getByText(/halvod enroll /).last();

export const nodeConnected = (page: Page) => page.getByText(/^connected$/i).first();

export const serverForm = (page: Page) => ({
  name: page.getByLabel(/^name$/i),
  node: page.getByLabel(/^node$/i),
  egg: page.getByLabel(/^egg$/i),
  // SPEC-0004 (TASK-0034) labels the limits "RAM (container, MiB)", "CPU (%)"
  // and "Disk (MiB)" and adds "CPU mode", "Unlimited CPU" and "Unlimited
  // disk" next to them; the number fields are the spinbuttons.
  memory: page.getByRole("spinbutton", { name: /^(RAM \(container, MiB\)|memory.*)$/i }),
  cpu: page.getByRole("spinbutton", { name: /^cpu( \(%\))?$/i }),
  disk: page.getByRole("spinbutton", { name: /^disk( \(MiB\))?$/i }),
  submit: page.getByRole("button", { name: /create( server)?$/i }),
  // SPEC-0002 (TASK-0019 AC-37): container port and one field per egg variable,
  // labelled with the variable's display name.
  containerPort: page.getByLabel(/container port/i),
  variable: (displayName: string) => page.getByLabel(displayName, { exact: true }),
});

/**
 * The egg import page (TASK-0019 AC-36, web/app features/eggs/import-page.tsx):
 * a "Source" radio group (file, paste, URL), one labelled field per source,
 * "Show preview", then the preview with "Save egg" (or "Update egg") and
 * "Edit before saving", whose editor confirms with "Confirm and save egg".
 */
export const eggImport = (page: Page) => {
  const submit = page.getByRole("button", { name: "Show preview", exact: true });
  const source = (name: string) => page.getByRole("radio", { name, exact: true });
  return {
    async chooseFile(path: string) {
      await source("Upload a file").check();
      await page.getByLabel("Egg file", { exact: true }).setInputFiles(path);
      await submit.click();
    },
    async paste(text: string) {
      await source("Paste the content").check();
      await page.getByRole("textbox", { name: "Egg content", exact: true }).fill(text);
      await submit.click();
    },
    async url(url: string) {
      await source("Fetch from a URL").check();
      await page.getByRole("textbox", { name: "Egg URL", exact: true }).fill(url);
      await submit.click();
    },
    preview: page.getByRole("heading", { name: "Import preview", exact: true }),
    confirm: page.getByRole("button", {
      name: /^(save egg|update egg|confirm and save egg|confirm and update egg)$/i,
    }),
    editBeforeSaving: page.getByRole("button", { name: "Edit before saving", exact: true }),
  };
};

/**
 * Selects the tab named `name` of a tab bar (features/admin/admin-tabs.tsx:
 * the admin server, node and egg pages, the egg editor of the import page),
 * from the keyboard as a user would: focus the tab, press Enter. A tab with
 * unsaved changes or errors carries a suffix ("Variables (unsaved)"), so
 * the name matches from the start.
 */
export async function openTab(page: Page | Locator, name: string): Promise<void> {
  const tab = page.getByRole("tab", { name: new RegExp(`^${escapeRegExp(name)}\\b`) }).first();
  await expect(tab).toBeVisible();
  if ((await tab.getAttribute("aria-selected")) !== "true") {
    await tab.focus();
    await tab.press("Enter");
  }
  await expect(tab).toHaveAttribute("aria-selected", "true");
}

/**
 * The entries of a ListField (features/eggs/list-field.tsx): a fieldset named
 * by its legend whose own `<ol>` holds one `<li>` per entry.
 */
const listEntries = (scope: Page | Locator, legend: string) =>
  scope.getByRole("group", { name: legend, exact: true }).locator(":scope > ol > li");

/**
 * The egg editor (TASK-0019 AC-35, features/eggs/egg-editor.tsx), also
 * opened by "Edit before saving". Lists are fieldsets named by their legend;
 * each entry is a list item. Since TASK-0313 its sections are tabs
 * (`eggEditorTabs`); a field is only visible in its tab (`openTab`).
 */
export const eggEditor = (page: Page) => ({
  /** In the "Install" tab. */
  installScript: page.getByRole("textbox", { name: "Install script", exact: true }),
  save: page.getByRole("button", {
    name: /^(save changes|confirm and save egg|confirm and update egg)$/i,
  }),
  /** In the "Variables" tab. */
  addVariable: page.getByRole("button", { name: "Add variable", exact: true }),
  /** In the "Config files" tab. */
  addConfigFile: page.getByRole("button", { name: "Add config file", exact: true }),
  /**
   * The last entry of the list named `legend`, after "add" appended it. Only
   * the list's own items: entries hold nested lists (a config file's edits),
   * whose items come later in document order.
   */
  lastEntry: (legend: string) => listEntries(page, legend).last(),
});

/** The egg editor's tab names (TASK-0313, egg-editor.tsx `tabLabels`). */
export const eggEditorTabs = {
  general: "General",
  startup: "Startup and images",
  variables: "Variables",
  install: "Install",
  files: "Config files",
};

/**
 * Adds a boolean variable (literals true/false) in the editor
 * (SPEC-0002 AC-41: MINECRAFT_EULA, default false).
 */
export async function addBooleanVariable(
  page: Page,
  v: { env: string; name: string; defaultValue: string },
): Promise<void> {
  const editor = eggEditor(page);
  await openTab(page, eggEditorTabs.variables);
  await editor.addVariable.click();
  const entry = editor.lastEntry("Environment variables");
  await entry.getByLabel("Environment name", { exact: true }).fill(v.env);
  await entry.getByLabel("Display name", { exact: true }).fill(v.name);
  await choose(entry.getByLabel("Value type", { exact: true }), /^switch \(two values\)$/i);
  await entry.getByLabel("Value when on", { exact: true }).fill("true");
  await entry.getByLabel("Value when off", { exact: true }).fill("false");
  await entry.getByLabel("Default value", { exact: true }).fill(v.defaultValue);
}

/**
 * Sets the default value of an existing variable in the editor, found by its
 * environment name (D58: USER_AGENT of the PLCN_v3 Velocity egg).
 */
export async function setVariableDefault(page: Page, env: string, value: string): Promise<void> {
  await openTab(page, eggEditorTabs.variables);
  const entries = listEntries(page, "Environment variables");
  await expect(entries.first()).toBeVisible();
  const count = await entries.count();
  for (let i = 0; i < count; i++) {
    const entry = entries.nth(i);
    if ((await entry.getByLabel("Environment name", { exact: true }).inputValue()) === env) {
      await entry.getByLabel("Default value", { exact: true }).fill(value);
      return;
    }
  }
  throw new Error(`no variable ${env} in the editor`);
}

/** Adds a config file with one edit in the editor (AC-41: eula.txt, eula = {{var.MINECRAFT_EULA}}). */
export async function addConfigFileEdit(
  page: Page,
  f: { path: string; parser: string; key: string; value: string },
): Promise<void> {
  const editor = eggEditor(page);
  await openTab(page, eggEditorTabs.files);
  await editor.addConfigFile.click();
  const entry = editor.lastEntry("Files patched before every start");
  await entry.getByLabel("Path", { exact: true }).fill(f.path);
  await choose(entry.getByLabel("Parser", { exact: true }), new RegExp(`^${f.parser}$`, "i"));
  const create = entry.getByLabel("Create the file if it is missing", { exact: true });
  if (!(await create.isChecked())) {
    await create.check();
  }
  // A new config file starts with one empty edit (min 1).
  const edit = listEntries(entry, "Edits").last();
  await edit.getByLabel("Key", { exact: true }).fill(f.key);
  await edit.getByLabel("Value", { exact: true }).fill(f.value);
}

/** Install states as the SPA names them (features/servers/install-state-badge.tsx). */
const INSTALL_STATE_LABELS: Record<string, string> = {
  pending: "Install pending",
  running: "Installing",
  succeeded: "Installed",
  failed: "Install failed",
  skipped: "Install skipped",
};

/** The admin server page (TASK-0019 AC-38, features/eggs/admin-server-page.tsx). */
export const adminServerPage = (page: Page) => ({
  installState: (state: string) => {
    const label = INSTALL_STATE_LABELS[state];
    if (label === undefined) {
      throw new Error(`unknown install state ${state}`);
    }
    return page.getByText(label, { exact: true }).first();
  },
  logLine: (text: string) => page.getByText(text, { exact: false }).first(),
  /** The "Exit code" fact of the install section (a dt/dd pair). */
  exitCode: (code: number) => page.locator(`dt:text-is("Exit code") + dd:text-is("${code}")`),
  reinstall: page.getByRole("button", { name: "Reinstall", exact: true }),
  // Base UI AlertDialog: role alertdialog.
  confirmReinstall: page
    .getByRole("alertdialog")
    .getByRole("button", { name: "Reinstall", exact: true }),
});

/**
 * userns_remap on the node page (TASK-0019 AC-38): a dt/dd pair in its
 * "Technical details" (`openNodeDetails`).
 */
export const nodeUsernsRemap = (page: Page) =>
  page.locator("[data-node-details]").locator('dt:text-is("User namespaces") + dd');

/**
 * TASK-0640: the node page keeps the host facts (quota mode, user namespaces,
 * runtime) in the closed "Technical details" disclosure. Opens it from the
 * keyboard, as a user would, if it is closed.
 */
export async function openNodeDetails(page: Page): Promise<void> {
  const details = page.locator("[data-node-details] details").first();
  const summary = details.locator("summary").first();
  await expect(summary).toBeVisible({ timeout: 30_000 });
  if (!(await details.evaluate((el) => (el as HTMLDetailsElement).open))) {
    await summary.focus();
    await page.keyboard.press("Enter");
  }
  await expect(details).toHaveAttribute("open", "");
}

export const power = (page: Page) => ({
  start: page.getByRole("button", { name: /^start$/i }),
  stop: page.getByRole("button", { name: /^stop$/i }),
});

/** A server state as the UI shows it (`offline`, `running`, …). */
export const serverState = (page: Page, state: string) =>
  page.getByText(new RegExp(`^${state}$`, "i")).first();

export const consoleOutput = (page: Page, text: string) =>
  page.getByText(text, { exact: false }).first();

export const consoleInput = (page: Page) => page.getByRole("textbox", { name: /command/i });

/**
 * Waits until the console of a server is connected and its "Send" button has
 * settled, so axe does not scan the button mid-transition. Since TASK-0292
 * an offline server takes no commands: there "Send" stays disabled once
 * connected, on a running server it turns enabled.
 */
export async function consoleReady(page: Page): Promise<void> {
  await expect(page.locator('[role="status"][data-connection="open"]')).toBeVisible({
    timeout: 30_000,
  });
  const send = page.getByRole("button", { name: "Send", exact: true });
  const offline = page.getByText(/^offline$/i).first();
  await expect
    .poll(async () => (await send.isEnabled()) || (await offline.isVisible()), {
      message: "Send is enabled, or the server is offline",
      timeout: 30_000,
    })
    .toBe(true);
}

export const notFound = (page: Page) => page.getByRole("heading", { name: /not found/i });

/**
 * Picks an option in a labelled field, whether the SPA renders a native
 * <select> or an ARIA combobox (Base UI Select).
 */
export async function choose(field: Locator, option: RegExp): Promise<void> {
  await expect(field).toBeVisible();
  const tag = await field.evaluate((el) => el.tagName.toLowerCase());
  if (tag === "select") {
    // The options may come from the API after the select is on the page.
    let value: string | undefined;
    await expect
      .poll(
        async () => {
          const values = await field.locator("option").evaluateAll((options) =>
            options.map((o) => ({
              value: (o as HTMLOptionElement).value,
              text: o.textContent ?? "",
            })),
          );
          value = values.find((o) => option.test(o.text) || option.test(o.value))?.value;
          return value !== undefined;
        },
        { message: `no option matching ${option} in the select` },
      )
      .toBe(true);
    await field.selectOption(value ?? "");
    return;
  }
  await field.click();
  await field.page().getByRole("option", { name: option }).first().click();
}

/** Fills a field only if the SPA did not prefill it. */
export async function fillIfEmpty(field: Locator, value: string): Promise<void> {
  if ((await field.count()) === 0) {
    return;
  }
  if ((await field.inputValue()) === "") {
    await field.fill(value);
  }
}

// SPEC-0003 § 7 (TASK-0025): the file manager, the editor, the SFTP panel and
// the account page. Built from the spec's wording (§ 7.2 actions and
// toolbar, § 7.6 conflict dialog, § 7.8 SFTP fields, § 7.9 password form);
// the SPA's final labels are matched here only.

/** The file browser of /servers/$serverId/files (§ 7.2). */
export const fileBrowser = (page: Page) => ({
  table: page.getByRole("table"),
  /** An empty folder shows this state instead of the table (SPEC-0003 § 7.10). */
  empty: page.getByText(/^this folder is empty\.$/i),
  row: (name: string) =>
    page.getByRole("row").filter({ has: page.getByRole("cell", { name, exact: true }) }),
  /**
   * TASK-0438: the "Folder actions" toolbar has a "New" menu (Folder, File)
   * and an "Upload" menu (Files, Folder, From a URL) instead of one button
   * per action; the refresh button is icon-only ("Refresh the folder").
   */
  newMenu: page.getByRole("button", { name: "New", exact: true }),
  /** Opens "New" and picks "Folder" or "File"; the name dialog opens. */
  async create(kind: "folder" | "file"): Promise<void> {
    await page.getByRole("button", { name: "New", exact: true }).click();
    await page.getByRole("menuitem", { name: kind === "folder" ? "Folder" : "File", exact: true }).click();
  },
  refresh: page.getByRole("button", { name: "Refresh the folder", exact: true }),
  /** The hidden file input behind "Upload" > "Files" (not the folder input with webkitdirectory). */
  uploadInput: page.locator('input[type="file"]:not([webkitdirectory])'),
  /** The disk usage meter beside the filter. */
  usage: page.locator("[data-files-usage]"),
});

/** A row action (open, download, move/rename, delete, change mode, compress, extract). */
export async function rowAction(page: Page, name: string, action: RegExp): Promise<void> {
  const row = fileBrowser(page).row(name);
  await expect(row).toBeVisible();
  await row.getByRole("button", { name: /actions|more/i }).click();
  await page.getByRole("menuitem", { name: action }).click();
}

/** The open (alert)dialog of a file action. */
export const fileDialog = (page: Page) =>
  page.getByRole("dialog").or(page.getByRole("alertdialog"));

/** The archive format select of the compress dialog (tar.gz or zip; the name gets its extension). */
export const archiveFormat = (page: Page) => fileDialog(page).getByLabel(/^format$/i);

/** Fills the single text field of the open dialog and confirms with `confirm`. */
export async function submitDialog(
  page: Page,
  value: string | null,
  confirm: RegExp,
): Promise<void> {
  const dialog = fileDialog(page);
  await expect(dialog).toBeVisible();
  if (value !== null) {
    const field = dialog.getByRole("textbox").first();
    await field.fill(value);
  }
  await dialog.getByRole("button", { name: confirm }).click();
  await expect(dialog).toBeHidden();
}

export const fileActions = {
  /** Folders only; a file opens in the editor with `edit`. */
  open: /^open$/i,
  edit: /^edit$/i,
  download: /^download$/i,
  /** A new name in the same folder; "Move" is its own action with a target folder. */
  rename: /^rename$/i,
  mode: /^(change mode|permissions|change permissions)$/i,
  compress: /^compress$/i,
  extract: /^extract$/i,
  delete: /^delete$/i,
};

export const dialogConfirm = {
  create: /^create( folder)?$/i,
  rename: /^(rename|move)$/i,
  mode: /^change permissions$/i,
  compress: /^(compress|create archive)$/i,
  extract: /^extract$/i,
  /** The button names what goes: one entry or several. */
  delete: /^delete (entry|entries)$/i,
};

/** The CodeMirror editor of /servers/$serverId/files/edit (§ 7.6, D39). */
export const fileEditor = (page: Page, fileName: string) => ({
  /** The content element: role textbox, aria-label with the file name; inside the open shadow root. */
  content: page.getByRole("textbox", { name: new RegExp(escapeRegExp(fileName)) }),
  /** `.cm-editor` inside the shadow root (Playwright's CSS engine pierces open shadow roots). */
  root: page.locator(".cm-editor"),
  save: page.getByRole("button", { name: /^save$/i }),
  tabToggle: page
    .getByRole("checkbox", { name: /tab inserts indentation/i })
    .or(page.getByRole("switch", { name: /tab inserts indentation/i })),
});

/** The 412 file_changed dialog with its three choices (D35). */
export const conflictDialog = (page: Page) => {
  const dialog = page.getByRole("dialog").or(page.getByRole("alertdialog"));
  return {
    dialog,
    reload: dialog.getByRole("button", { name: /^reload$/i }),
    overwrite: dialog.getByRole("button", { name: /^overwrite the file$/i }),
    downloadMine: dialog.getByRole("button", { name: /^download my version$/i }),
  };
};

/**
 * The SFTP details of the server page (§ 7.8). Since TASK-0439 they live in
 * Settings > "About this server" (`routes.serverSettings`): a region named by
 * its "SFTP" sub-heading with the address, host, port, username and the host
 * key fingerprint as dt/dd pairs (features/settings/settings-page.tsx
 * `AboutSftp`). The overview only links there ("Connection (SFTP)").
 */
export const sftpPanel = (page: Page) => {
  const region = page
    .getByRole("region", { name: "About this server", exact: true })
    .getByRole("region", { name: "SFTP", exact: true });
  return {
    region,
    heading: region.getByRole("heading", { name: "SFTP", exact: true }),
    /**
     * The value of the detail labelled `label`: a dt/dd pair, a disclosure
     * whose summary is the label (opened first, its first dd), or a labelled
     * field. A dd also holds the value's controls (the copy button and its
     * status line); their text is not part of the value (TASK-0038).
     */
    async detail(label: RegExp): Promise<string> {
      const valueOf = (dd: Locator) =>
        dd.evaluate((el) => {
          const value = el.cloneNode(true) as Element;
          for (const control of value.querySelectorAll("button, [role=status]")) {
            control.remove();
          }
          return (value.textContent ?? "").trim();
        });
      const term = region.locator("dt").filter({ hasText: label });
      if ((await term.count()) > 0) {
        return await valueOf(term.first().locator("xpath=following-sibling::dd[1]"));
      }
      const disclosure = region
        .locator("details")
        .filter({ has: page.locator("summary").filter({ hasText: label }) });
      if ((await disclosure.count()) > 0) {
        const details = disclosure.first();
        if (!(await details.evaluate((el) => (el as HTMLDetailsElement).open))) {
          await details.locator("summary").first().click();
        }
        const dd = details.locator("dd").first();
        await expect(dd).toBeVisible();
        return await valueOf(dd);
      }
      const field = region.getByLabel(label);
      const tag = await field.first().evaluate((el) => el.tagName.toLowerCase());
      return tag === "input"
        ? await field.first().inputValue()
        : ((await field.first().textContent()) ?? "").trim();
    },
  };
};

export const sftpLabels = {
  host: /^host$/i,
  port: /^port$/i,
  username: /^user ?name$/i,
  fingerprint: /fingerprint/i,
};

/** The password form of /account (§ 7.9). */
export const passwordForm = (page: Page) => ({
  current: page.getByLabel(/current password/i),
  next: page.getByLabel(/^new password$/i),
  confirm: page.getByLabel(/confirm (the )?new password|repeat (the )?new password/i),
  submit: page.getByRole("button", { name: /^change password$/i }),
  /**
   * The notice that all other sessions, SFTP and file sessions were ended
   * (the SPA's Alert has role alert; a status region would do as well).
   */
  done: page
    .getByRole("alert")
    .or(page.getByRole("status"))
    .filter({ hasText: /sessions/i }),
});

/**
 * SPEC-0009 sudo dialog (TASK-0088, D9): an account change answered with
 * `sudo_required` opens "Confirm it is you"; with only a password the
 * dialog shows the password form directly, otherwise the method is chosen
 * first.
 */
export const sudoDialog = (page: Page) => {
  const dialog = page.getByRole("dialog", { name: /confirm it is you/i });
  return {
    dialog,
    method: (name: RegExp) => dialog.getByRole("radio", { name }),
    password: dialog.getByLabel(/^password$/i),
    confirm: dialog.getByRole("button", { name: /^confirm$/i }),
  };
};

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/**
 * SPEC-0004 resources (TASK-0034, web/app features/resources and
 * features/nodes). The SPA marks machine-readable states with data
 * attributes (`data-quota-mode`, `data-disk-state`, `data-last-exit`,
 * `data-exit-reason`); the locators use them where they exist and the
 * visible English texts otherwise.
 */
export const resources = (page: Page) => ({
  /**
   * Node page: the quota mode fact (`project_quota` shows "Hard disk quotas active").
   * The soft-quota warning callout (TASK-0330) carries the same attribute plus
   * `data-warning`, so it is excluded here and has its own locator below.
   */
  quotaMode: (mode: string) => page.locator(`[data-quota-mode="${mode}"]:not([data-warning])`),
  /** Node page: the TASK-0330 warning callout for measured (soft) disk quotas. */
  quotaWarning: (mode: string) => page.locator(`[data-warning="disk-quota-mode"][data-quota-mode="${mode}"]`),
  hardQuotas: page.getByText("Hard disk quotas active", { exact: true }),
  /** The doctor hint next to a mode that is not hard (node page). */
  doctorHint: page.getByText("halvod doctor", { exact: true }),
  /** Server page: the disk state pill of the latest sample. */
  diskState: (state: "ok" | "warning" | "exceeded" | "unknown") =>
    page.locator(`[data-disk-state="${state}"]`),
  /** Server page: the last-exit line of the power card. */
  lastExit: (reason: string) => page.locator(`[data-last-exit="${reason}"]`),
  /** Section and fact labels that show the SPEC-0004 parts of a page rendered. */
  // The host fact, not the check of the same name in the folded checks list.
  diskQuotasFact: page
    .locator("[data-node-details]")
    .getByText("Disk quotas", { exact: true })
    .first(),
  resourcesSection: page.getByText("Resources", { exact: true }).first(),
  /** Exit and failure texts (resource-ui.tsx, server-resources.tsx). */
  outOfMemory: page.getByText("Out of memory", { exact: true }).first(),
  stoppedDiskExceeded: page.getByText("Stopped: disk limit exceeded", { exact: true }).first(),
  failedChange: page.getByText("The last resource change failed", { exact: true }).first(),
  settingsSaved: page.getByText("The settings were saved.", { exact: true }).first(),
  /** "RAM 1 GiB · heap 256 MiB" in the limits facts. */
  heap: (text: string) => page.getByText(new RegExp(`heap ${text}`)),
  effectiveCommandLine: page.getByText("Effective command line", { exact: true }),
  restartRequired: page.getByText(/^Restart required/).first(),
  unlimitedDisk: page.getByText(/^Unlimited disk — /).first(),
  /** The resource edit dialog of the admin server page. */
  edit: page.getByRole("button", { name: "Edit resources", exact: true }),
  dialog: page.getByRole("dialog", { name: /^Resources of / }),
  dialogField: {
    memory: page.getByRole("dialog").getByLabel("RAM (container, MiB)", { exact: true }),
    cpu: page.getByRole("dialog").getByLabel("CPU (%)", { exact: true }),
    disk: page.getByRole("dialog").getByLabel("Disk (MiB)", { exact: true }),
    jvmMode: page.getByRole("dialog").getByLabel("JVM mode", { exact: true }),
    jvmProfile: page.getByRole("dialog").getByLabel("JVM profile", { exact: true }),
    unlimitedDisk: page.getByRole("dialog").getByLabel("Unlimited disk", { exact: true }),
    extraFlags: page.getByRole("dialog").getByLabel("Extra JVM flags", { exact: true }),
  },
  apply: page.getByRole("dialog").getByRole("button", { name: "Apply", exact: true }),
  /** Create form (SPEC-0004 AC-36). */
  cpuMode: page.getByLabel("CPU mode", { exact: true }),
  jvmMode: page.getByLabel("JVM mode", { exact: true }),
  /** Node settings form (SPEC-0004 AC-53). */
  nodeSettings: {
    memoryOverallocation: page.getByLabel("Memory overallocation (%)", { exact: true }),
    diskOverallocation: page.getByLabel("Disk overallocation (%)", { exact: true }),
    save: page.getByRole("button", { name: "Save settings", exact: true }),
  },
});

/**
 * TASK-0292: the server page keeps its resource facts (limits, last sample,
 * last exit, command line and JVM) in the closed "Diagnostics" disclosure
 * (`details#server-resources`); it starts open only while a resource change
 * is open. Opens it from the keyboard, as a user would, if it is closed.
 */
export async function openDiagnostics(page: Page): Promise<void> {
  const details = page.locator("details#server-resources");
  const summary = details.locator("summary").first();
  await expect(summary).toBeVisible({ timeout: 30_000 });
  if (!(await details.evaluate((el) => (el as HTMLDetailsElement).open))) {
    await summary.focus();
    await page.keyboard.press("Enter");
  }
  await expect(details).toHaveAttribute("open", "");
}

/**
 * WCAG 1.4.10 reflow (SPEC-0004 AC-37): at 320 CSS px the page scrolls
 * only vertically. Restores the previous viewport.
 */
export async function expectReflowAt320(page: Page, where: string): Promise<void> {
  const before = page.viewportSize();
  await page.setViewportSize({ width: 320, height: 720 });
  try {
    await expect
      .poll(
        () =>
          page.evaluate(
            () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
          ),
        { message: `horizontal overflow at 320 CSS px on ${where}` },
      )
      .toBeLessThanOrEqual(0);
  } finally {
    if (before !== null) {
      await page.setViewportSize(before);
    }
  }
}

/**
 * SPEC-0005 (TASK-0045, web/app features/network, subusers, startup,
 * settings, allocations, admin-servers and servers/server-ui.tsx). Badges
 * and banners carry data attributes (`data-badge`, `data-banner`,
 * `data-permission`); the locators use them where they exist.
 */
export const coreRoutes = {
  network: (id: string) => `/servers/${id}/network`,
  subusers: (id: string) => `/servers/${id}/subusers`,
  startup: (id: string) => `/servers/${id}/startup`,
  settings: (id: string) => `/servers/${id}/settings`,
  nodeAllocations: (id: string) => `/admin/nodes/${id}/allocations`,
  adminServers: "/admin/servers",
};

export const coreUi = (page: Page) => ({
  /**
   * The server list's row of the server `id` (server-list.tsx
   * `data-server-row`). TASK-0432 (AC-03) replaced the boxed access badge with
   * muted text at the end of the row's meta line (`data-row-meta`: egg · node
   * · access), shown only when the list mixes access kinds; the access part
   * is its own element, `data-row-access=<owner|subuser|admin>` (TASK-0484).
   */
  serverRow: (id: string) => page.locator(`[data-server-row="${id}"]`),
  /** The access text of the row of server `id`, by its own hook, never by the egg or node name. */
  rowAccess: (id: string, access: keyof typeof ACCESS_LABELS) =>
    page.locator(`[data-server-row="${id}"] [data-row-meta] [data-row-access="${access}"]`),
  /** "Restart to apply changes" (`config_pending_restart`). */
  pendingRestart: page.locator('[data-badge="config-pending-restart"]').first(),
  suspendedBanner: page.locator('[data-banner="suspended"]'),
  /** The console's connection status (console-panel.tsx), also for read-only consoles. */
  consoleConnected: page.locator('[role="status"][data-connection="open"]'),
  consoleReadOnly: page.getByText("You can read this console but not send commands.", {
    exact: true,
  }),
  /** The server's tab bar (server-tabs.tsx). */
  tab: (name: RegExp) =>
    page.getByRole("navigation", { name: "Server sections", exact: true }).getByRole("link", { name }),
  /** Network page: the primary marker and the add button. */
  primaryMarker: page.getByText("Primary", { exact: true }).first(),
  addPort: page.getByRole("button", { name: "Add a port", exact: true }),
  /** Subusers page: the invite dialog and the permission matrix. */
  invite: page.getByRole("button", { name: "Invite a subuser", exact: true }),
  inviteDialog: page.getByRole("dialog", { name: /^Invite a subuser to / }),
  inviteEmail: page.getByRole("dialog").getByLabel("Email address", { exact: true }),
  permission: (key: string) => page.locator(`[role="dialog"] [data-permission="${key}"] input`),
  /**
   * TASK-0294: the matrix groups permissions by area in closed disclosures;
   * this is the summary of the group that holds `key`.
   */
  permissionGroup: (key: string) =>
    page
      .locator('[role="dialog"] details')
      .filter({ has: page.locator(`[data-permission="${key}"]`) })
      .locator("summary")
      .first(),
  sendInvite: page.getByRole("dialog").getByRole("button", { name: "Invite", exact: true }),
  /** Admin server page: delete with its confirmation (lifecycle-section.tsx). */
  deleteServer: page.getByRole("button", { name: "Delete server", exact: true }),
  confirmDialog: page.getByRole("alertdialog").or(page.getByRole("dialog")),
});

/** The access words of the server list's meta line (server-ui.tsx `useAccessText`). */
export const ACCESS_LABELS = { owner: "Owner", subuser: "Subuser", admin: "Admin access" } as const;

/**
 * TASK-0432: on a list of only the viewer's own servers the row of server
 * `id` shows no access at all: no `data-row-access` element and no access
 * word as the last fact of its meta line (also if the hook went missing).
 */
export async function expectNoAccessText(page: Page, id: string): Promise<void> {
  const row = page.locator(`[data-server-row="${id}"]`);
  await expect(row).toBeVisible();
  await expect(row.locator("[data-row-access]")).toHaveCount(0);
  const meta = row.locator("[data-row-meta]");
  for (const text of await meta.allTextContents()) {
    const last = text.split(" · ").at(-1)?.trim() ?? "";
    expect(Object.values(ACCESS_LABELS) as string[], `access text "${last}" in the row`).not.toContain(last);
  }
}

/**
 * TASK-0302: closing a side sheet or leaving a form with unsaved changes asks
 * "Discard your unsaved changes?" through window.confirm (components/ui/
 * side-sheet.tsx, the unsaved-changes guard). Runs `close`, expects exactly
 * that prompt and accepts it, as a user would with Enter.
 */
export async function expectDiscardPrompt(page: Page, close: () => Promise<void>): Promise<void> {
  const prompt = page.waitForEvent("dialog", { timeout: 10_000 });
  const closing = close();
  const dialog = await prompt;
  expect(dialog.type()).toBe("confirm");
  expect(dialog.message()).toBe("Discard your unsaved changes?");
  await dialog.accept();
  await closing;
}

/** Opens the matrix group that holds `key` (if closed) and checks the permission. */
export async function grantPermission(page: Page, key: string): Promise<void> {
  const ui = coreUi(page);
  const group = ui.permissionGroup(key);
  if (!(await group.evaluate((el) => (el.parentElement as HTMLDetailsElement).open))) {
    await group.click();
  }
  await ui.permission(key).check();
}

/**
 * SPEC-0008 (TASK-0100) auth pages: `/password-reset`, `/password-reset/confirm#token=…`
 * and `/account-setup#token=…` (web/app/src/features/auth). Used by the mail
 * flow of TASK-0075.
 */
export const authUi = (page: Page) => ({
  forgotLink: page.getByRole("link", { name: /forgot your password/i }),
  email: page.getByLabel(/^email address$/i),
  sendResetLink: page.getByRole("button", { name: /^send reset link$/i }),
  checkInbox: page.getByRole("heading", { name: /check your inbox/i }),
  newPassword: page.getByLabel(/^new password$/i),
  repeatPassword: page.getByLabel(/^repeat the new password$/i),
  setupTitle: page.getByRole("heading", { level: 1, name: /set up your account/i }),
  setupSubmit: page.getByRole("button", { name: /^set up account$/i }),
  setupDone: page.getByRole("heading", { name: /your account is set up/i }),
  setupInvalid: page.getByRole("heading", { name: /this setup link does not work/i }),
  resetTitle: page.getByRole("heading", { level: 1, name: /choose a new password/i }),
  saveNewPassword: page.getByRole("button", { name: /^save new password$/i }),
  resetDone: page.getByRole("heading", { name: /your password was reset/i }),
  resetInvalid: page.getByRole("heading", { name: /this reset link does not work/i }),
});

/**
 * SPEC-0009 AC-15 (TASK-0088, web/app features/auth/mfa-page.tsx): the
 * login's second step at /login/mfa after a correct password (D1, D7). The
 * first offered factor is preselected (TOTP before passkey, email and the
 * recovery code), so a TOTP user sees the code form at once.
 */
export const mfaStep = (page: Page) => ({
  code: page.getByLabel(/^6-digit code$/i),
  submit: page.getByRole("button", { name: /^confirm$/i }),
});

/**
 * SPEC-0013 (TASK-0125, web/app features/egg-features/feature-dialogs.tsx):
 * the egg feature notices above the console and their dialogs (D12, D34).
 * Each notice carries `data-feature=<id>`, its dialog
 * `data-feature-dialog=<id>`, the outcome of an action
 * `data-feature-outcome=<id>`.
 */
export const featureUi = (page: Page) => ({
  notice: (feature: string) => page.locator(`[data-feature="${feature}"]`),
  review: (feature: string) =>
    page.locator(`[data-feature="${feature}"]`).getByRole("button", { name: /^review$/i }),
  dialog: (feature: string) => page.locator(`[data-feature-dialog="${feature}"]`),
  outcome: (feature: string) => page.locator(`[data-feature-outcome="${feature}"]`),
  eulaTitle: /the minecraft eula needs to be accepted/i,
  javaTitle: /the server needs a different java version/i,
  acceptEula: /^i accept the eula(, (re)?start the server)?$/i,
  eulaRestarting: /^the eula was accepted and the server is (re)?starting\.$/i,
  eulaAskOwner: /you cannot change files of this server\. ask the server's owner or an admin/i,
  imageRadio: (label: string) => page.getByRole("radio", { name: new RegExp(`^${label}`) }),
  switchImage: /^switch the image( and (re)?start)?$/i,
  imageRestarting: /^the image was changed and the server is (re)?starting\.$/i,
});

/**
 * SPEC-0013 D13 (TASK-0125, web/app features/notifications): the bell in
 * the header (`data-notification-bell`, its name "Notifications" plus the
 * unread count) and the popover list (`data-notification-center`, one
 * `li[data-kind]` per notification).
 */
export const notificationUi = (page: Page) => ({
  bell: page.locator("[data-notification-bell]"),
  center: page.locator("[data-notification-center]"),
  item: (kind: string) => page.locator(`[data-notification-center] li[data-kind="${kind}"]`),
  backupFailedText: (serverName: string) => `A backup of ${serverName} failed.`,
  transferFinishedText: (serverName: string) => `${serverName} was moved to its new node.`,
});
