// SPEC-0010 AC-06 (TASK-0095), T-B07: the role editor, the users admin, the
// catalog-driven settings with branding, the health page and badge, the logs
// viewer and the dashboard in the mock build — axe in both colour schemes for
// every designed state, reflow at 320 CSS px with long German text (Sie), and
// the main flows with the keyboard only, including focus in dialogs.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, pressButton } from "./helpers";

/** TASK-0312: the role editor's permission areas are closed disclosures; open one by keyboard. */
async function openArea(page: Page, group: string) {
  const area = page.locator(`details[data-group="${group}"]`);
  if ((await area.getAttribute("open")) !== null) return;
  await area.locator("summary").focus();
  await page.keyboard.press("Enter");
  await expect(area).toHaveAttribute("open", "");
}

const PROTECTED = "/admin/users/usr_01jd0000000000000000000008";
const PLAYER = "/admin/users/usr_01jd0000000000000000000002";
const SETUP_PENDING = "/admin/users/usr_01jd0000000000000000000005";

/** The mock panel answers sudo_required outside sudo mode; the sudo dialog asks once. */
async function confirmSudo(page: Page) {
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  await dialog
    .getByLabel("Password", { exact: true })
    .and(page.locator("input[type=password]"))
    .focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "dashboard with every widget",
    open: async (page) => {
      await page.goto("/admin?mock=servers");
      await expect(page.getByRole("region", { name: "Servers" })).toBeVisible();
      await expect(page.locator("[data-widget=health]")).toBeVisible();
    },
  },
  {
    name: "dashboard with setup hints",
    open: async (page) => {
      await page.goto("/admin?mock=empty");
      await expect(page.locator("[data-hint=mail]")).toBeVisible();
    },
  },
  {
    name: "dashboard of a user without admin rights",
    open: async (page) => {
      await page.goto("/admin?mock=subuser");
      await expect(page.getByRole("region", { name: "Your servers" })).toBeVisible();
    },
  },
  {
    name: "roles list",
    open: async (page) => {
      await page.goto("/admin/roles?mock=servers");
      await expect(page.getByRole("link", { name: "Frankfurt operators" })).toBeVisible();
    },
  },
  {
    name: "roles list empty",
    open: async (page) => {
      await page.goto("/admin/roles?mock=empty");
      await expect(page.locator("[data-empty=roles]")).toBeVisible();
    },
  },
  {
    name: "roles list loading",
    open: async (page) => {
      await page.goto("/admin/roles?mock=loading");
      await expect(page.getByText("Loading roles…")).toBeAttached();
    },
  },
  {
    name: "role editor restricted to nodes with implied keys",
    open: async (page) => {
      await page.goto("/admin/roles/new?mock=servers");
      await openArea(page, "servers");
      await openArea(page, "users");
      await page.locator('[data-permission="admin.servers.suspend"] input[type=checkbox]').check();
      await page.locator('[data-permission="admin.users.manage"] input[type=checkbox]').check();
      await page.getByRole("radio", { name: "Only the chosen nodes" }).check();
      await expect(page.locator("[data-warning=node-independent]")).toBeVisible();
      await expect(page.locator("[data-hint=dominance]")).toBeVisible();
    },
  },
  {
    name: "role with holders and a dominance refusal",
    open: async (page) => {
      await page.goto("/admin/roles/rol_01jd0000000000000000000002?mock=servers");
      await openArea(page, "servers");
      await page
        .locator('[data-permission="admin.servers.reinstall"] input[type=checkbox]')
        .check();
      await page.getByRole("button", { name: "Save role" }).click();
      await expect(
        page.getByRole("alert").filter({ hasText: /A holder of this role has rights/ }),
      ).toBeVisible();
    },
  },
  {
    name: "users list with filters",
    open: async (page) => {
      await page.goto("/admin/users?mock=servers");
      await expect(page.getByRole("link", { name: "gesperrt" })).toBeVisible();
    },
  },
  {
    name: "users list failing",
    open: async (page) => {
      await page.goto("/admin/users?mock=error");
      await expect(page.getByText("The users could not be loaded")).toBeVisible();
    },
  },
  {
    name: "user with setup pending",
    open: async (page) => {
      await page.goto(`${SETUP_PENDING}?mock=servers`);
      await expect(page.getByRole("button", { name: "Resend the setup mail" })).toBeVisible();
    },
  },
  {
    name: "own account",
    open: async (page) => {
      await page.goto("/admin/users/usr_01jd0000000000000000000001?mock=servers");
      await expect(page.getByText(/This is your own account/)).toBeVisible();
    },
  },
  {
    name: "new user with a password",
    open: async (page) => {
      await page.goto("/admin/users/new?mock=servers");
      await page.getByRole("radio", { name: /Set a password now/ }).check();
      await page.getByRole("button", { name: "Create user" }).click();
      await expect(page.getByText("Check the marked fields.")).toBeVisible();
    },
  },
  {
    name: "health with failed checks",
    open: async (page) => {
      await page.goto("/admin/health?mock=servers");
      await expect(page.locator("[data-check=daemons] [data-status=failed]")).toBeVisible();
    },
  },
  {
    name: "health before the first run",
    open: async (page) => {
      await page.goto("/admin/health?mock=empty");
      await expect(page.locator("[data-empty=health]")).toBeVisible();
    },
  },
  {
    name: "panel logs",
    open: async (page) => {
      await page.goto("/admin/logs?mock=servers");
      await expect(page.locator("[data-line]").first()).toBeVisible();
    },
  },
  {
    name: "panel logs empty",
    open: async (page) => {
      await page.goto("/admin/logs?mock=empty");
      await expect(page.locator("[data-empty=logs]")).toBeVisible();
    },
  },
  {
    name: "panel logs with the details of a 64 KiB line",
    open: async (page) => {
      await page.goto("/admin/logs?mock=servers");
      await page.locator('[data-line="7"] [data-row-toggle]').click();
      await page.locator('[data-details="7"] summary').click();
      await expect(page.locator('[data-details="7"] [data-whole-line]')).toBeVisible();
    },
  },
  {
    name: "panel logs with no matching line",
    open: async (page) => {
      await page.goto("/admin/logs?mock=servers");
      await page.getByRole("searchbox", { name: "Search the loaded lines" }).fill("no such line");
      await page.keyboard.press("Enter");
      await expect(page.locator("[data-empty=filter]")).toBeVisible();
    },
  },
  {
    name: "settings of a role holder who is not root",
    open: async (page) => {
      await page.goto("/admin/settings?mock=settings-admin#sign-in");
      await expect(
        page.locator('[data-setting="auth.captcha"] [data-badge=root-only]'),
      ).toBeVisible();
    },
  },
  {
    name: "mail settings of a role holder who is not root",
    open: async (page) => {
      await page.goto("/admin/settings/mail?mock=settings-admin");
      await expect(page.locator('[data-setting="mail.host"] [data-badge=root-only]')).toBeVisible();
    },
  },
  {
    name: "settings with branding",
    open: async (page) => {
      await page.goto("/admin/settings?mock=servers#appearance");
      await expect(page.locator("[data-branding=logo] [data-preview=present]")).toBeVisible();
      await expect(page.locator("[data-branding=favicon] [data-preview=absent]")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0010 AC-06
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  const pages: [string, string, (page: Page) => Promise<void>][] = [
    [
      "dashboard",
      "/admin?mock=servers",
      async (page) => {
        await expect(page.getByRole("heading", { name: "Übersicht", level: 1 })).toBeVisible();
      },
    ],
    [
      "roles",
      "/admin/roles?mock=servers",
      async (page) => {
        await expect(
          page.getByRole("link", {
            name: "Betreuung-der-Weltenbummler-Netzwerkknoten-im-Rechenzentrum-Nord",
          }),
        ).toBeVisible();
      },
    ],
    [
      "role editor",
      "/admin/roles/rol_01jd0000000000000000000003?mock=servers",
      async (page) => {
        await expect(page.locator("[data-node-picker]")).toBeVisible();
      },
    ],
    [
      "users",
      "/admin/users?mock=servers",
      async (page) => {
        await expect(page.getByRole("link", { name: "moderatorin" })).toBeVisible();
      },
    ],
    [
      "user",
      `${SETUP_PENDING}?mock=servers`,
      async (page) => {
        await expect(page.getByText(/moderatorin\.fuer\.die/).first()).toBeVisible();
      },
    ],
    [
      "health",
      "/admin/health?mock=servers",
      async (page) => {
        await expect(page.locator("[data-check=daemons]")).toBeVisible();
      },
    ],
    [
      "logs",
      "/admin/logs?mock=servers",
      async (page) => {
        await expect(page.locator("[data-line]").first()).toBeVisible();
      },
    ],
    [
      "settings of a role holder",
      "/admin/settings/mail?mock=settings-admin",
      async (page) => {
        await expect(
          page.locator('[data-setting="mail.host"] [data-badge=root-only]'),
        ).toBeVisible();
      },
    ],
    [
      "logs with the details of a 64 KiB line",
      "/admin/logs?mock=servers",
      async (page) => {
        await page.locator('[data-line="7"] [data-row-toggle]').click();
        await page.locator('[data-details="7"] summary').click();
        await expect(page.locator('[data-details="7"] [data-whole-line]')).toBeVisible();
      },
    ],
    [
      "settings",
      "/admin/settings?mock=servers#appearance",
      async (page) => {
        await expect(page.locator("[data-branding=logo]")).toBeVisible();
      },
    ],
  ];
  for (const [name, path, ready] of pages) {
    // AC: SPEC-0010 AC-06
    test(`no horizontal scroll: ${name}`, async ({ page }) => {
      await page.goto(path);
      await ready(page);
      await expectNoHorizontalScroll(page);
    });
  }

  // AC: SPEC-0010 AC-06
  test("the German texts address the reader as Sie", async ({ page }) => {
    await page.goto(`${PLAYER}?mock=servers`);
    await expect(page.getByRole("button", { name: "Benutzer sperren" })).toBeVisible();
    const text = (await page.locator("main").textContent()) ?? "";
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

test.describe("keyboard only", () => {
  // AC: SPEC-0010 AC-06
  test("create a role: implied key, node scope and save", async ({ page }) => {
    await page.goto("/admin/roles/new?mock=servers");
    await page.getByRole("textbox", { name: "Name" }).focus();
    await page.keyboard.type("Kundensupport");
    await openArea(page, "servers");
    const suspend = page.locator('[data-permission="admin.servers.suspend"] input[type=checkbox]');
    await suspend.focus();
    await page.keyboard.press("Space");
    await expect(
      page.locator('[data-permission="admin.servers.read"] input[type=checkbox]'),
    ).toBeChecked();
    await page.getByRole("radio", { name: "Only the chosen nodes" }).focus();
    await page.keyboard.press("Space");
    const node = page.getByRole("checkbox", { name: "node-1" });
    await node.focus();
    await page.keyboard.press("Space");
    await pressButton(page, "Create role");
    await expect(page.getByRole("heading", { name: "Kundensupport", level: 1 })).toBeFocused();
    // The saved role's summary counts the stored key and the key it implies.
    await expect(page.locator('details[data-group="servers"] [data-group-count]')).not.toHaveText(
      /^0 of/,
    );
    await expect(
      page.locator('[data-permission="admin.servers.suspend"] input[type=checkbox]'),
    ).toBeChecked();
  });

  // AC: SPEC-0010 AC-06
  test("suspend a user in the dialog; focus returns to the page", async ({ page }) => {
    await page.goto(`${PLAYER}?mock=servers`);
    await pressButton(page, "Suspend user");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toBeVisible();
    // Focus is inside the dialog and Escape closes it, back on the trigger.
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: "Suspend user" })).toBeFocused();
    await page.keyboard.press("Enter");
    await dialog.getByRole("button", { name: "Suspend user" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(
      page.getByRole("status").filter({ hasText: "player is suspended." }),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "Lift suspension" })).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  test("a user the admin does not dominate keeps the refusal in the dialog", async ({ page }) => {
    await page.goto(`${PROTECTED}?mock=servers`);
    await pressButton(page, "Delete user");
    const dialog = page.getByRole("alertdialog");
    await dialog.getByRole("button", { name: "Delete user" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog.getByRole("alert")).toContainText("has rights that you do not hold");
  });

  // AC: SPEC-0010 AC-06
  test("make a user root admin after the sudo dialog", async ({ page }) => {
    await page.goto(`${PLAYER}?mock=servers`);
    await pressButton(page, "Make root admin");
    const dialog = page.getByRole("alertdialog");
    await dialog.getByRole("button", { name: "Make root admin" }).focus();
    await page.keyboard.press("Enter");
    await confirmSudo(page);
    await expect(page.getByRole("button", { name: "Remove root admin" })).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  test("health: refresh once per minute and rotate the token after sudo", async ({ page }) => {
    await page.goto("/admin/health?mock=servers");
    await expect(page.getByRole("link", { name: /Health \(1 check failed\)/ })).toBeVisible();
    await pressButton(page, "Run checks now");
    await expect(
      page.getByRole("status").filter({ hasText: "The checks were run again." }),
    ).toBeVisible();
    await pressButton(page, "Run checks now");
    await expect(page.getByRole("alert").filter({ hasText: "Too many requests" })).toBeVisible();
    await pressButton(page, "Create a new token");
    const dialog = page.getByRole("alertdialog");
    await dialog.getByRole("button", { name: "Create token" }).focus();
    await page.keyboard.press("Enter");
    await confirmSudo(page);
    await expect(
      page.getByRole("heading", { name: "New monitoring token", exact: true }),
    ).toBeFocused();
    await expect(page.getByRole("textbox", { name: "Token", exact: true })).toHaveValue(
      /^[A-Za-z0-9_-]{43}$/,
    );
    await pressButton(page, "I have stored the token");
    await expect(page.getByRole("button", { name: "Create a new token" })).toBeFocused();
  });

  // AC: SPEC-0010 AC-06
  test("logs: the viewer scrolls with the keyboard and renders new rows", async ({ page }) => {
    await page.goto("/admin/logs?mock=servers");
    const viewport = page.getByRole("region", { name: "Log lines" });
    await expect(viewport.locator('[data-line="0"]')).toBeVisible();
    // T-B07: the hostile record is text, no element was created from it.
    await expect(viewport).toContainText("onerror=alert(1)");
    await expect(page.locator("main img")).toHaveCount(0);
    await viewport.focus();
    for (let step = 0; step < 6; step += 1) await page.keyboard.press("PageDown");
    await expect(viewport.locator('[data-line="0"]')).toHaveCount(0);
    expect(await viewport.locator("[data-line]").count()).toBeLessThan(80);
    await pressButton(page, "Load more lines");
    await expect(page.getByText("1,000 lines loaded, more available.")).toBeVisible();
    await page.getByRole("checkbox", { name: "Only errors (whole day)" }).check();
    await expect(page.locator("[data-fact=line-count]")).toHaveText("150 lines.");
  });

  // AC: SPEC-0010 AC-06
  test("branding: upload a PNG; the preview is the served file", async ({ page }) => {
    await page.goto("/admin/settings?mock=servers#appearance");
    const favicon = page.locator("[data-branding=favicon]");
    await expect(favicon.locator("[data-preview=absent]")).toBeVisible();
    await favicon.locator("input[type=file]").setInputFiles({
      name: "icon.png",
      mimeType: "image/png",
      buffer: Buffer.from(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==",
        "base64",
      ),
    });
    await expect(favicon.getByRole("status")).toHaveText("The favicon was saved (1 × 1 pixels).");
    await expect(favicon.locator("[data-preview=present]")).toBeVisible();
    await expect(favicon.getByRole("img")).toHaveAttribute("src", /^\/branding\/favicon\.png\?v=/);
    await favicon.locator("input[type=file]").setInputFiles({
      name: "icon.svg",
      mimeType: "image/svg+xml",
      buffer: Buffer.from("<svg xmlns='http://www.w3.org/2000/svg'/>"),
    });
    await expect(favicon.getByRole("alert")).toHaveText("Choose a PNG file.");
  });
});

test.describe("a role holder who is not root (mock settings-admin: admin.settings.*, health, logs)", () => {
  // AC: SPEC-0010 AC-06
  test("settings follow the panel: root-only keys read-only, other keys saved without sudo", async ({
    page,
  }) => {
    await page.goto("/admin/settings?mock=settings-admin#sign-in");
    const captcha = page.getByRole("region", { name: "Sign-in protection" });
    await expect(captcha.getByLabel("Captcha", { exact: true })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await expect(captcha.getByLabel("Captcha", { exact: true })).toHaveAccessibleDescription(
      /Only a root admin can change this setting/,
    );
    // Task: TASK-0305 AC-01
    await page.getByRole("link", { name: "Backups and logs" }).click();
    const activity = page.getByRole("region", { name: "Activity log" });
    const retention = activity.getByRole("textbox", {
      name: "Keep activity for (days)",
      exact: true,
    });
    // Locked by the environment in this seed; the webhooks key is editable.
    const webhooks = page.getByRole("region", { name: "Webhooks" });
    const days = webhooks.getByRole("textbox", {
      name: "Keep webhook deliveries for (days)",
      exact: true,
    });
    await days.focus();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("21");
    // TASK-0288: one save bar for the whole settings page instead of a button per section.
    const saveBar = page.getByRole("region", { name: "Unsaved changes" });
    await saveBar.getByRole("button", { name: "Save" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("status").filter({ hasText: "Settings saved." })).toBeVisible();
    await expect(page.getByRole("dialog", { name: "Confirm it is you" })).toHaveCount(0);
    await expect(retention).toHaveAttribute("readonly");
    await page.goto("/admin/settings/mail?mock=settings-admin");
    const server = page.getByRole("region", { name: "Mail server" });
    await expect(server.getByRole("textbox", { name: "SMTP server" })).toHaveAttribute("readonly");
    await expect(server.getByRole("textbox", { name: "Sender name" })).not.toHaveAttribute(
      "readonly",
    );
    await expect(
      server.getByText(/Only root admins can change the mail server connection/),
    ).toBeVisible();
  });

  // AC: SPEC-0010 AC-06
  test("dashboard widgets, health without the token, logs, and no access elsewhere", async ({
    page,
  }) => {
    await page.goto("/admin?mock=settings-admin");
    await expect(page.locator("[data-widget=health]")).toBeVisible();
    for (const name of ["Nodes", "Servers", "Users"]) {
      await expect(page.getByRole("region", { name, exact: true })).toHaveCount(0);
    }
    await page.goto("/admin/health?mock=settings-admin");
    await expect(page.locator("[data-check=daemons]")).toBeVisible();
    await expect(page.getByRole("button", { name: "Create a new token" })).toHaveCount(0);
    await page.goto("/admin/logs?mock=settings-admin");
    await expect(page.locator('[data-line="0"]')).toBeVisible();
    for (const [path, text] of [
      ["/admin/users", "You do not have permission to see the users."],
      ["/admin/roles", "You do not have permission to see the roles."],
    ] as const) {
      await page.goto(`${path}?mock=settings-admin`);
      await expect(page.getByText(text)).toBeVisible();
    }
    await expectNoAxeViolations(page);
  });
});

// AC: SPEC-0010 AC-06
test("logs: bidi controls in a line are shown as visible markers", async ({ page }) => {
  await page.goto("/admin/logs?mock=servers");
  const viewport = page.getByRole("region", { name: "Log lines" });
  await viewport.locator('[data-line="9"] [data-row-toggle]').click();
  await expect(viewport.locator('[data-details="9"] [data-fields]')).toContainText(
    "⟨U+202E⟩42.0.113.302⟨U+202C⟩",
  );
});
