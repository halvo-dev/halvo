import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import {
  followLink,
  MOCK_PASSWORD,
  openNavGroup,
  pressButton,
  RETRIED_ERROR_TIMEOUT,
  recordCspViolations,
} from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const PAPER = "egg_01jd0000000000000000000002";
const FILES = `${SERVER}/files`;
const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const OFFLINE_NODE = "/admin/nodes/node_01jd0000000000000000000002";
const LONG_FOLDER = "Sicherungskopien-der-Hauptwelt-vom-Wochenende-mit-sehr-langem-Namen";

/** Pastes an egg into the import page and waits for its preview. */
async function openImportPreview(page: Page, content: string) {
  await page.goto("/admin/eggs/import?mock=servers");
  await page.getByLabel(/Paste the content|Inhalt einfügen/).check();
  await page.getByLabel(/Egg content|Egg-Inhalt/).fill(content);
  await page.getByRole("button", { name: /Show preview|Vorschau anzeigen/ }).click();
  await expect(page.getByRole("region", { name: /Issues|Hinweise/ })).toBeVisible();
}

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "/login with an error",
    open: async (page) => {
      await page.goto("/login?mock=fresh");
      await page.getByLabel("Username or email address").fill("locked");
      await page.getByLabel("Password").fill("whatever password");
      await page.getByRole("button", { name: "Sign in", exact: true }).click();
      await expect(page.getByRole("alert")).toBeVisible();
    },
  },
  {
    name: "/servers filled",
    open: async (page) => {
      await page.goto("/servers?mock=servers");
      await expect(page.getByRole("link", { name: "Lobby" })).toBeVisible();
    },
  },
  {
    name: "/servers empty",
    open: async (page) => {
      await page.goto("/servers?mock=empty");
      await expect(page.getByRole("heading", { name: "No servers yet" })).toBeVisible();
    },
  },
  {
    name: "/servers loading",
    open: async (page) => {
      await page.goto("/servers?mock=loading");
      await expect(page.getByText("Loading servers…")).toBeAttached();
    },
  },
  {
    name: "/servers error",
    open: async (page) => {
      await page.goto("/servers?mock=error");
      // Two retries with backoff come first (5xx only).
      await expect(page.getByRole("alert")).toContainText("Servers could not be loaded", {
        timeout: RETRIED_ERROR_TIMEOUT,
      });
    },
  },
  {
    name: "/admin/nodes with the enrollment command",
    open: async (page) => {
      await page.goto("/admin/nodes?mock=servers");
      await pressButton(page, "Actions for node-1");
      await page.getByRole("menuitem", { name: "New enrollment token" }).press("Enter");
      await expect(page.getByTestId("enrollment-command")).toBeVisible();
    },
  },
  {
    name: "/admin/servers/new with field errors",
    open: async (page) => {
      await page.goto("/admin/servers/new?mock=servers");
      await page.getByLabel("Name", { exact: true }).fill("invalid");
      await page.getByLabel("Node", { exact: true }).selectOption({ label: "node-1" });
      await page.getByRole("button", { name: "Create server" }).click();
      await expect(page.getByLabel("RAM (container, MiB)")).toHaveAttribute("aria-invalid", "true");
    },
  },
  {
    name: "server page with the console",
    open: async (page) => {
      await page.goto(`${SERVER}?mock=servers`);
      await expect(page.getByRole("region", { name: "Console output" })).toContainText(
        "Halvo test server ready",
      );
      await page.getByLabel("Console command").fill("flood");
      await page.keyboard.press("Enter");
      await expect(page.getByRole("log", { name: "Console messages" })).toContainText("dropped");
    },
  },
  {
    name: "/admin/eggs filled",
    open: async (page) => {
      await page.goto("/admin/eggs?mock=servers");
      // TASK-0279: the card's link (the rail on wide screens links the egg too).
      await expect(page.locator("[data-egg]").getByRole("link", { name: "Paper" })).toBeVisible();
    },
  },
  {
    name: "/admin/eggs/$eggId editor with field errors and the delete dialog",
    open: async (page) => {
      // TASK-0313: the startup commands sit on the editor's "Startup and images" tab.
      await page.goto(`/admin/eggs/${PAPER}?tab=startup&mock=servers`);
      const program = page.getByRole("region", { name: "Startup" }).getByLabel("Program").first();
      await program.fill("/bin/sh");
      await page.getByRole("button", { name: "Save changes" }).click();
      await expect(program).toHaveAttribute("aria-invalid", "true");
      await page.getByRole("button", { name: "Delete egg" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "/admin/eggs/import preview with errors",
    open: async (page) => {
      await openImportPreview(page, "error");
      await expect(page.getByRole("heading", { name: "Errors (1)" })).toBeVisible();
    },
  },
  {
    name: "/admin/eggs/import edit before saving",
    open: async (page) => {
      await openImportPreview(page, "error");
      await page.getByRole("button", { name: "Edit before saving" }).click();
      await expect(page.getByText("1 field needs attention")).toBeVisible();
    },
  },
  {
    name: "/admin/servers/new with a Paper egg",
    open: async (page) => {
      await page.goto("/admin/servers/new?mock=servers");
      await page.getByLabel("Egg").selectOption({ label: "Paper" });
      await expect(page.getByRole("switch", { name: "Accept EULA" })).toBeVisible();
    },
  },
  {
    name: "/admin/servers/$serverId with the reinstall dialog",
    open: async (page) => {
      await page.goto(`/admin${SERVER}?mock=servers`);
      await page.getByRole("button", { name: "Reinstall" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  // SPEC-0004 (TASK-0034): node page, server resources, resource dialog, create form.
  {
    name: "node page with facts, cores, allocation and settings",
    open: async (page) => {
      await page.goto(`${NODE}?mock=servers`);
      await page.locator("[data-node-details] summary").click();
      await expect(page.getByText("Hard disk quotas active")).toBeVisible();
      await page.getByRole("tab", { name: "Settings" }).click();
      await page.getByLabel("Memory reserve for the host (MiB)").fill("1");
      await page.getByRole("button", { name: "Save settings" }).click();
      await expect(page.getByLabel("Memory reserve for the host (MiB)")).toHaveAttribute(
        "aria-invalid",
        "true",
      );
    },
  },
  {
    name: "offline node page before the first Hello",
    open: async (page) => {
      await page.goto(`${OFFLINE_NODE}?mock=servers`);
      await expect(page.getByText("The node is offline")).toBeVisible();
    },
  },
  {
    name: "server page with resources, OOM exit and restart required",
    open: async (page) => {
      await page.goto("/servers/srv_01jd0000000000000000000002?mock=servers");
      // TASK-0292: the resource facts sit in the "Diagnostics" disclosure.
      await page.locator("[data-diagnostics] > summary").click();
      await expect(page.getByText("Out of memory", { exact: true })).toBeVisible();
    },
  },
  {
    name: "/admin/servers/$serverId with the resource dialog",
    open: async (page) => {
      await page.goto(`/admin${SERVER}?tab=startup&mock=servers`);
      await page.getByRole("button", { name: "Edit resources" }).click();
      await expect(page.getByRole("dialog", { name: "Resources of Lobby" })).toBeVisible();
      await page.getByLabel("CPU mode").selectOption("dedicated");
      await expect(page.getByRole("spinbutton", { name: "Dedicated cores" })).toBeVisible();
    },
  },
  {
    name: "/admin/servers/new with dedicated cores",
    open: async (page) => {
      await page.goto("/admin/servers/new?mock=servers");
      await page.getByLabel("Node", { exact: true }).selectOption({ label: "node-1" });
      await expect(page.getByLabel("CPU mode")).toHaveAccessibleDescription(/can become dedicated/);
      await page.getByLabel("CPU mode").selectOption("dedicated");
      await expect(page.getByRole("spinbutton", { name: "Dedicated cores" })).toBeVisible();
    },
  },
  {
    name: "server page with a failed command",
    open: async (page) => {
      await page.goto("/servers/srv_01jd0000000000000000000002?mock=servers");
      await expect(page.getByText("Last command: Start, failed.")).toBeVisible();
    },
  },
  {
    name: "files page with a selection, uploads and an operation",
    open: async (page) => {
      await page.goto(`${FILES}?path=.&mock=servers`);
      await page.getByRole("checkbox", { name: "Select plugins" }).check();
      await page
        .locator("input[type=file]:not([webkitdirectory])")
        .setInputFiles([{ name: "a.txt", mimeType: "text/plain", buffer: Buffer.from("a") }]);
      await expect(
        page.getByRole("region", { name: "Uploads" }).getByText("Uploaded"),
      ).toBeVisible();
      await page.getByRole("button", { name: "Actions for broken.zip" }).click();
      await page.getByRole("menuitem", { name: "Extract" }).click({ scroll: "none" });
      await page.getByRole("button", { name: "Extract" }).click();
      await expect(
        page.getByRole("region", { name: "File operations" }).getByText("Extract: Failed"),
      ).toBeVisible({ timeout: 10_000 });
    },
  },
  {
    name: "files page with the move dialog",
    open: async (page) => {
      await page.goto(`${FILES}?path=.&mock=servers`);
      await page.getByRole("button", { name: "Actions for ops.json" }).click();
      await page.getByRole("menuitem", { name: "Move" }).click({ scroll: "none" });
      await expect(page.getByRole("dialog")).toBeVisible();
    },
  },
  {
    name: "files page with a partial delete result",
    open: async (page) => {
      await page.goto(`${FILES}?path=.&mock=servers`);
      await page.getByRole("button", { name: "Actions for huge-world" }).click();
      await page.getByRole("menuitem", { name: "Delete" }).click({ scroll: "none" });
      await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();
      await expect(page.getByRole("alert")).toBeVisible();
    },
  },
  {
    name: "files page: empty folder",
    open: async (page) => {
      await page.goto(`${FILES}?path=${encodeURIComponent(LONG_FOLDER)}&mock=servers`);
      await expect(page.getByText("This folder is empty.")).toBeVisible();
    },
  },
  {
    name: "files page: node offline",
    open: async (page) => {
      await page.goto(`${FILES}?mock=owner-offline`);
      await expect(page.getByRole("alert")).toContainText("offline");
    },
  },
  {
    name: "editor conflict dialog",
    open: async (page) => {
      await page.goto(`${FILES}/edit?path=changed-elsewhere.txt&mock=servers`);
      await page.locator(".cm-content").click();
      await page.keyboard.type("x");
      await page.getByRole("button", { name: "Save" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "server page with the SFTP panel (IPv6)",
    open: async (page) => {
      // TASK-0439: the SFTP details moved to Settings > About this server.
      await page.goto("/servers/srv_01jd0000000000000000000002/settings?mock=servers");
      await expect(
        page.getByRole("region", { name: "SFTP" }).getByText("[2001:db8::10]:2022"),
      ).toBeVisible();
    },
  },
  {
    name: "/account with field errors",
    open: async (page) => {
      await page.goto("/account?mock=servers");
      await page.getByRole("button", { name: "Change password" }).click();
      await expect(page.getByLabel("Current password")).toHaveAttribute("aria-invalid", "true");
    },
  },
  {
    name: "/account after a change",
    open: async (page) => {
      await page.goto("/account?mock=servers");
      await page.getByLabel("Current password").fill(MOCK_PASSWORD);
      await page.getByLabel("New password", { exact: true }).fill("a much longer new passphrase");
      await page.getByLabel("Repeat the new password").fill("a much longer new passphrase");
      await page.getByRole("button", { name: "Change password" }).click();
      await expect(page.getByText("Your password was changed")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  const pages: [string, (page: Page) => Promise<void>][] = [
    ["/login?mock=fresh", async () => {}],
    [
      "/servers?mock=servers",
      async (page) => {
        await expect(page.getByRole("link", { name: /Survival-Weltenbummler/ })).toBeVisible();
      },
    ],
    [
      "/servers?mock=error",
      async (page) => {
        await expect(page.getByRole("alert")).toBeVisible({ timeout: RETRIED_ERROR_TIMEOUT });
      },
    ],
    [
      "/admin/nodes?mock=servers",
      async (page) => {
        await pressButton(page, "Aktionen für node-1");
        await page.getByRole("menuitem", { name: "Neues Registrierungstoken" }).press("Enter");
        await expect(page.getByTestId("enrollment-command")).toBeVisible();
      },
    ],
    [
      "/admin/servers/new?mock=servers",
      async (page) => {
        await page.getByRole("button", { name: "Server anlegen" }).click();
        await expect(page.getByLabel("Name", { exact: true })).toHaveAttribute(
          "aria-invalid",
          "true",
        );
      },
    ],
    [
      `${SERVER}?mock=servers`,
      async (page) => {
        await expect(page.getByRole("region", { name: "Konsolenausgabe" })).toContainText("ready");
      },
    ],
    [
      "/servers/srv_01jd0000000000000000000002?mock=servers",
      async (page) => {
        await expect(page.getByText(/Letzter Befehl/)).toBeVisible();
      },
    ],
    [
      "/admin/eggs?mock=servers",
      async (page) => {
        await expect(
          page.locator("[data-egg]").getByText(/Minecraft-Netzwerk-Proxy/),
        ).toBeVisible();
      },
    ],
    [
      // TASK-0313: the install script and the variables sit on their editor tabs.
      `/admin/eggs/${PAPER}?tab=install&mock=servers`,
      async (page) => {
        await expect(page.getByLabel("Installationsskript", { exact: true })).toBeVisible();
      },
    ],
    [
      "/admin/eggs/egg_01jd0000000000000000000003?tab=variables&mock=servers",
      async (page) => {
        await expect(page.getByRole("region", { name: "Variablen" })).toBeVisible();
      },
    ],
    [
      "/admin/eggs/import?mock=servers",
      async (page) => {
        await openImportPreview(page, "error");
        await expect(page.getByRole("heading", { name: "Fehler (1)" })).toBeVisible();
      },
    ],
    [
      `/admin${SERVER}?mock=servers`,
      async (page) => {
        await expect(page.getByRole("region", { name: "Installation" })).toBeVisible();
      },
    ],
    [
      `${NODE}?mock=servers`,
      async (page) => {
        await page.locator("[data-node-details] summary").click();
        await expect(page.getByText("Harte Speicherquoten aktiv")).toBeVisible();
      },
    ],
    [
      `${OFFLINE_NODE}?mock=servers`,
      async (page) => {
        await expect(page.getByText("Der Knoten ist offline")).toBeVisible();
      },
    ],
    [
      `/admin${SERVER}?tab=startup&mock=servers&dialog=resources`,
      async (page) => {
        await page.getByRole("button", { name: "Ressourcen bearbeiten" }).click();
        await expect(page.getByRole("dialog")).toBeVisible();
      },
    ],
    [
      `${FILES}?path=.&mock=servers`,
      async (page) => {
        await expect(page.getByRole("link", { name: LONG_FOLDER })).toBeVisible();
        await page.getByRole("checkbox", { name: "plugins auswählen" }).check();
        await expect(page.getByText("1 ausgewählt")).toBeVisible();
      },
    ],
    [
      `${FILES}/edit?path=server.properties&mock=servers`,
      async (page) => {
        await expect(page.locator(".cm-content")).toBeVisible();
      },
    ],
    [
      "/account?mock=servers",
      async (page) => {
        await page.getByRole("button", { name: "Passwort ändern" }).click();
        await expect(page.getByLabel("Aktuelles Passwort")).toHaveAttribute("aria-invalid", "true");
      },
    ],
  ];

  for (const [path, ready] of pages) {
    test(`${path} does not scroll horizontally`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await ready(page);
      await expectNoHorizontalScroll(page);
    });
  }
});

test("the console works with the keyboard only", async ({ page }) => {
  await page.goto(`${SERVER}?mock=servers`);
  const input = page.getByLabel("Console command");
  await expect(input).toBeEnabled();
  await input.focus();
  await page.keyboard.type("list");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("region", { name: "Console output" })).toContainText("echo: list");
  await expect(input).toBeFocused();
  await followLink(page, "Servers");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeFocused();
});

test("pages without the console cause no CSP violation at all", async ({ page }) => {
  const violations = await recordCspViolations(page);
  await page.goto("/servers?mock=servers");
  await expect(page.getByRole("link", { name: "Lobby" })).toBeVisible();
  await openNavGroup(page, "Infrastructure");
  await followLink(page, "Nodes");
  await pressButton(page, "Actions for node-1");
  await page.getByRole("menuitem", { name: "New enrollment token" }).press("Enter");
  await expect(page.getByTestId("enrollment-command")).toBeVisible();
  // TASK-0280: the commands show in a modal dialog; Esc closes it.
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.getByRole("button", { name: "Theme" }).click();
  await expect(page.getByRole("menu")).toBeVisible();
  await page.keyboard.press("Escape");
  await followLink(page, "Servers");
  await followLink(page, "Create server");
  await page.getByRole("button", { name: "Create server" }).click();
  await expect(page.getByLabel("Name", { exact: true })).toHaveAttribute("aria-invalid", "true");
  expect(await violations()).toEqual([]);
});

test("the file manager works with the keyboard only", async ({ page }) => {
  await page.goto(`${FILES}?path=.&mock=servers`);
  const select = page.getByRole("checkbox", { name: "Select ops.json" });
  await select.focus();
  await page.keyboard.press("Space");
  await expect(select).toBeChecked();
  await expect(page.getByText("1 selected")).toBeVisible();

  // The row menu opens with Enter and its items are reached with the arrow keys.
  await page.getByRole("button", { name: "Actions for ops.json" }).focus();
  await page.keyboard.press("Enter");
  const rename = page.getByRole("menuitem", { name: "Rename" });
  await expect(page.getByRole("menu")).toBeVisible();
  while (!(await rename.evaluate((element) => element === document.activeElement))) {
    await page.keyboard.press("ArrowDown");
  }
  await page.keyboard.press("Enter");
  const field = page.getByLabel("New name");
  await expect(field).toBeFocused();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type("operators.json");
  await page.keyboard.press("Enter");
  await expect(page.getByText("Renamed.")).toBeVisible();
  // Focus returns into the page after the dialog closed; a folder opens with Enter.
  await followLink(page, "plugins");
  await expect(page.getByRole("link", { name: "config.yml" })).toBeVisible();
  await followLink(page, "config.yml");
  await expect(page.locator(".cm-content")).toBeVisible();
});
