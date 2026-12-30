// SPEC-0011 AC-07 (TASK-0109 AC-1), T-B07: the admin mount pages, the admin
// server mount section and the client mounts page in the mock build — axe in
// both colour schemes for every designed state, reflow at 320 CSS px with long
// German text (Sie) and non-ASCII paths, and the flows with the keyboard only,
// including focus in dialogs.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";

const MAPS = "/admin/mounts/mnt_01jd0000000000000000000001";
const ARCHIVE = "/admin/mounts/mnt_01jd0000000000000000000003";
const LOBBY_MOUNTS = "/servers/srv_01jd0000000000000000000001/mounts";
const SURVIVAL_MOUNTS = "/servers/srv_01jd0000000000000000000002/mounts";

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "mount list",
    open: async (page) => {
      await page.goto("/admin/mounts?mock=transfers");
      await expect(page.locator("[data-mount]").first()).toBeVisible();
    },
  },
  {
    name: "mount list without mounts",
    open: async (page) => {
      await page.goto("/admin/mounts?mock=empty");
      await expect(page.locator("[data-empty=mounts]")).toBeVisible();
    },
  },
  {
    name: "new mount with field errors",
    open: async (page) => {
      await page.goto("/admin/mounts/new?mock=transfers");
      await expect(page.getByRole("checkbox", { name: "node-1" })).toBeVisible();
      await page.getByRole("button", { name: "Create mount" }).click();
      await expect(page.getByText("Enter a name.")).toBeVisible();
    },
  },
  {
    name: "mount editor with the narrowing warning",
    open: async (page) => {
      await page.goto(`${MAPS}?mock=transfers`);
      await page.getByRole("checkbox", { name: "node-1" }).check();
      await expect(page.locator("[data-warning=mount-narrowing]")).toBeVisible();
    },
  },
  {
    name: "delete refused while a server transfers",
    open: async (page) => {
      await page.goto(`${MAPS}?mock=transfers`);
      await pressButton(page, "Delete mount");
      const dialog = page.getByRole("alertdialog");
      await dialog.getByRole("button", { name: "Delete mount" }).click();
      await expect(dialog.getByRole("alert")).toBeVisible();
    },
  },
  {
    name: "admin server mounts",
    open: async (page) => {
      await page.goto(
        "/servers/srv_01jd0000000000000000000001/mounts?mock=transfers#server-mounts",
      );
      await expect(
        page.getByRole("region", { name: "Mounts" }).getByRole("checkbox").first(),
      ).toBeVisible();
      // Task: TASK-0677 AC-01
      await expect(page.locator("[data-skipped-mount]")).toBeVisible();
    },
  },
  {
    name: "client mounts",
    open: async (page) => {
      await page.goto(`${LOBBY_MOUNTS}?mock=transfers`);
      await expect(page.locator("[data-mount]").first()).toBeVisible();
    },
  },
  {
    name: "client mounts of a moving server",
    open: async (page) => {
      await page.goto(`${SURVIVAL_MOUNTS}?mock=transfers`);
      await expect(page.locator("[data-banner=transferring]")).toBeVisible();
      await expect(page.locator("[data-mount]").first()).toBeVisible();
    },
  },
  {
    name: "client mounts without mounts",
    open: async (page) => {
      await page.goto(`${LOBBY_MOUNTS}?mock=servers`);
      await expect(page.locator("[data-empty=mounts]")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0011 AC-07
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
      "mount list",
      "/admin/mounts?mock=transfers",
      async (page) => {
        await expect(
          page.getByRole("link", {
            name: "Gemeinsame-Weltkarten-für-alle-Lobbyserver-des-Netzwerks",
          }),
        ).toBeVisible();
      },
    ],
    [
      "mount editor with a long host path",
      `${MAPS}?mock=transfers`,
      async (page) => {
        await expect(page.getByRole("textbox", { name: "Host-Verzeichnis" })).toHaveValue(
          "/srv/halvo/mounts/weltkarten-für-alle-lobbyserver-des-gesamten-netzwerks",
        );
      },
    ],
    [
      "mount editor with non-ASCII paths",
      `${ARCHIVE}?mock=transfers`,
      async (page) => {
        await expect(page.getByRole("textbox", { name: "Host-Verzeichnis" })).toHaveValue(
          "/srv/halvo/mounts/Größe/Übersicht",
        );
      },
    ],
    [
      "client mounts",
      `${LOBBY_MOUNTS}?mock=transfers`,
      async (page) => {
        await expect(page.locator("[data-mount]").first()).toBeVisible();
      },
    ],
  ];
  // Task: TASK-0677 AC-01
  pages.push([
    "admin server mounts with one that the last start left out",
    `${LOBBY_MOUNTS}?mock=transfers#server-mounts`,
    async (page) => {
      await expect(page.locator("[data-skipped-mount]")).toBeVisible();
    },
  ]);
  for (const [name, path, ready] of pages) {
    // AC: SPEC-0011 AC-07
    test(`no horizontal scroll: ${name}`, async ({ page }) => {
      await page.goto(path);
      await ready(page);
      await expectNoHorizontalScroll(page);
    });
  }

  // AC: SPEC-0011 AC-07
  test("the German texts address the reader as Sie", async ({ page }) => {
    await page.goto(`${MAPS}?mock=transfers`);
    await expect(page.getByRole("textbox", { name: "Host-Verzeichnis" })).toBeVisible();
    const text = (await page.locator("main").textContent()) ?? "";
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

test.describe("keyboard only", () => {
  // AC: SPEC-0011 AC-07
  test("create a mount: the first invalid field gets the focus, then it is saved", async ({
    page,
  }) => {
    await page.goto("/admin/mounts/new?mock=transfers");
    await page.getByRole("textbox", { name: "Name" }).focus();
    await page.keyboard.type("Ressourcenpakete");
    const source = page.getByRole("textbox", { name: "Host directory" });
    await source.focus();
    await page.keyboard.type("/srv/halvo/mounts/pakete/");
    const target = page.getByRole("textbox", { name: "Path in the container" });
    await target.focus();
    await page.keyboard.press("End");
    await page.keyboard.type("pakete");
    await pressButton(page, "Create mount");
    await expect(source).toBeFocused();
    await expect(source).toHaveAccessibleDescription(/The path must not end with “\/”\./);
    await page.keyboard.press("Backspace");
    await expect(source).toHaveAccessibleDescription(/whole path: 24 of 4,096 bytes/);
    const nodeTwo = page.getByRole("checkbox", {
      name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02",
    });
    await nodeTwo.focus();
    await page.keyboard.press("Space");
    await pressButton(page, "Create mount");
    await expect(page.getByRole("heading", { name: "Ressourcenpakete", level: 1 })).toBeFocused();
    await expect(
      page.getByRole("checkbox", { name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02" }),
    ).toBeChecked();
  });

  // AC: SPEC-0011 AC-07
  test("a deletion refused while a server transfers keeps the reason in the dialog", async ({
    page,
  }) => {
    await page.goto(`${MAPS}?mock=transfers`);
    await pressButton(page, "Delete mount");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: "Delete mount" })).toBeFocused();
    await page.keyboard.press("Enter");
    await dialog.getByRole("button", { name: "Delete mount" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog.getByRole("alert")).toContainText(
      "A server that uses this mount is being moved to another node.",
    );
  });

  // AC: SPEC-0011 AC-07
  test("a user switches a user-mountable mount on; admin-set and moving servers stay locked", async ({
    page,
  }) => {
    await page.goto(`${LOBBY_MOUNTS}?mock=transfers`);
    const maps = page.getByRole("checkbox", {
      name: "Gemeinsame-Weltkarten-für-alle-Lobbyserver-des-Netzwerks Enabled",
    });
    await expect(maps).not.toBeChecked();
    const plugins = page.getByRole("checkbox", { name: "Plugins Enabled" });
    await expect(plugins).toBeChecked();
    await expect(plugins).toBeDisabled();
    await expect(plugins).toHaveAccessibleDescription(
      "Set by an admin The server last started without this mount Ask an admin if the server needs it.",
    );
    await maps.focus();
    await page.keyboard.press("Space");
    await expect(
      page
        .getByRole("status")
        .filter({ hasText: /is enabled\. It is available after the next start\./ }),
    ).toBeVisible();
    await expect(maps).toBeChecked();

    await page.goto(`${SURVIVAL_MOUNTS}?mock=transfers`);
    const moving = page.getByRole("checkbox", {
      name: "Gemeinsame-Weltkarten-für-alle-Lobbyserver-des-Netzwerks Enabled",
    });
    await expect(moving).toBeDisabled();
    await expect(moving).toHaveAccessibleDescription(
      "Not while the server is moving The server last started without this mount Ask an admin if the server needs it.",
    );
  });

  // AC: SPEC-0011 AC-07
  test("an admin sets the mounts of a server", async ({ page }) => {
    await page.goto("/servers/srv_01jd0000000000000000000001/mounts?mock=transfers#server-mounts");
    const section = page.getByRole("region", { name: "Mounts" });
    const maps = section.getByRole("checkbox", { name: /Gemeinsame-Weltkarten/ });
    await maps.focus();
    await page.keyboard.press("Space");
    await section.getByRole("button", { name: "Save mounts" }).focus();
    await page.keyboard.press("Enter");
    await expect(
      section
        .getByRole("status")
        .filter({ hasText: "Mounts saved. They apply at the server's next start." }),
    ).toBeVisible();
    await expect(section).not.toContainText("/srv/");
  });
});
