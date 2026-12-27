// SPEC-0011 AC-07 (TASK-0109 AC-1, AC-2, negative case 1), T-B07: the transfer
// section of the admin server page, the start dialog with the node-local
// repository warning, cancel and revert, the transfer list, batches and batch
// cancel in the mock build — axe in both colour schemes for every designed
// state, reflow at 320 CSS px with long German text (Sie), and the flows with
// the keyboard only, including focus in dialogs.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { pressButton } from "./helpers";

const LOBBY = "/admin/servers/srv_01jd0000000000000000000001";
const SURVIVAL = "/admin/servers/srv_01jd0000000000000000000002";
const CREATIVE = "/admin/servers/srv_01jd0000000000000000000003";
const MINIGAMES = "/admin/servers/srv_01jd0000000000000000000004";
const BATCH = "/admin/transfers/batches/tfb_01jd0000000000000000000001";
const NODE_3 = "node_01jd0000000000000000000003";
/** The mock advances a started transfer one state per 2 s poll. */
const FINISH = { timeout: 45_000 };

function transferSection(page: Page) {
  return page.getByRole("region", { name: /^(Transfer|Übertragung)$/ });
}

async function openStartDialog(page: Page) {
  await page.goto(`${LOBBY}?tab=lifecycle&mock=transfers`);
  await expect(transferSection(page).getByText("Last transfer")).toBeVisible();
  await pressButton(page, "Move to another node");
  const dialog = page.getByRole("dialog", { name: "Move Lobby to another node" });
  await expect(dialog).toBeVisible();
  return dialog;
}

/** Moves Lobby and Survival with their node-local backups; the panel refuses Survival. */
async function refuseRepositories(
  page: Page,
  names: { target: string; take: string; start: string },
) {
  await page.getByRole("checkbox", { name: /^Lobby/ }).check();
  await page.getByRole("checkbox", { name: /^Survival/ }).check();
  await page.getByRole("combobox", { name: names.target }).selectOption(NODE_3);
  const take = page.getByRole("checkbox", { name: names.take });
  await take.check();
  await pressButton(page, names.start);
  await expect(take).toBeFocused();
}

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "server with its last transfer",
    open: async (page) => {
      await page.goto(`${LOBBY}?tab=lifecycle&mock=transfers`);
      await expect(transferSection(page).locator('[data-transfer-state="done"]')).toBeVisible();
    },
  },
  {
    name: "start dialog with chosen allocations and the deletion warning",
    open: async (page) => {
      const dialog = await openStartDialog(page);
      await dialog.getByRole("combobox", { name: "Target node" }).selectOption(NODE_3);
      await dialog
        .getByRole("radio", { name: "Choose free allocations of the target node" })
        .check();
      await dialog.getByRole("checkbox", { name: "198.51.100.7:25565" }).check();
      await expect(dialog.locator("[data-warning=node-local-deleted]")).toBeVisible();
    },
  },
  {
    name: "start dialog with a refusal",
    open: async (page) => {
      const dialog = await openStartDialog(page);
      await dialog.getByRole("button", { name: "Start transfer" }).click();
      await expect(dialog.getByText("Choose the node to move the server to.")).toBeVisible();
    },
  },
  {
    name: "a streaming transfer with progress",
    open: async (page) => {
      await page.goto(`${MINIGAMES}?tab=lifecycle&mock=transfers`);
      await expect(transferSection(page).locator("[data-progress]")).toBeVisible();
      await expect(page.locator("[data-badge=transferring]")).toBeVisible();
    },
  },
  {
    name: "a committing transfer: cancel disabled with the reason",
    open: async (page) => {
      await page.goto(`${CREATIVE}?tab=lifecycle&mock=transfers`);
      await expect(transferSection(page).locator("[data-reason=committing]")).toBeVisible();
    },
  },
  {
    name: "a commit_failed transfer with revert",
    open: async (page) => {
      await page.goto(`${SURVIVAL}?tab=lifecycle&mock=transfers`);
      await expect(page.getByRole("button", { name: "Revert to the source node" })).toBeVisible();
    },
  },
  {
    name: "revert confirmation",
    open: async (page) => {
      await page.goto(`${SURVIVAL}?tab=lifecycle&mock=transfers`);
      await pressButton(page, "Revert to the source node");
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "transfer list",
    open: async (page) => {
      await page.goto("/admin/transfers?mock=transfers");
      await expect(page.locator("[data-transfer]").first()).toBeVisible();
    },
  },
  {
    name: "transfer list without transfers",
    open: async (page) => {
      await page.goto("/admin/transfers?mock=empty");
      await expect(page.locator("[data-empty=transfers]")).toBeVisible();
    },
  },
  {
    name: "batch with its summary",
    open: async (page) => {
      await page.goto(`${BATCH}?mock=transfers`);
      await expect(page.locator("[data-summary=batch]")).toBeVisible();
    },
  },
  {
    name: "new batch with field errors",
    open: async (page) => {
      await page.goto("/admin/transfers/new?mock=transfers");
      await expect(page.getByText("Lobby", { exact: true })).toBeVisible();
      await page.getByRole("button", { name: "Start the transfers" }).click();
      await expect(page.getByText("Choose at least one server.")).toBeVisible();
    },
  },
  {
    // Task: TASK-0660 AC-01
    name: "new batch refused for backups in two node-local targets",
    open: async (page) => {
      await page.goto("/admin/transfers/new?mock=transfers");
      await refuseRepositories(page, {
        target: "Target node",
        take: "Move the node-local backups along",
        start: "Start the transfers",
      });
      await expect(page.getByText(/^Nothing was started: Survival-Weltenbummler/)).toBeVisible();
    },
  },
  {
    name: "a moving server seen by its owner",
    open: async (page) => {
      await page.goto("/servers/srv_01jd0000000000000000000002?mock=transfers");
      await expect(page.locator("[data-banner=transferring]")).toBeVisible();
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
      "commit failed",
      `${SURVIVAL}?tab=lifecycle&mock=transfers`,
      async (page) => {
        await expect(
          page.getByRole("button", { name: "Auf den Quellknoten zurücksetzen" }),
        ).toBeVisible();
        await expect(transferSection(page)).toContainText(
          "Rechenzentrum-Helsinki-Süd-Ersatzknoten-03",
        );
      },
    ],
    [
      "streaming",
      `${MINIGAMES}?tab=lifecycle&mock=transfers`,
      async (page) => {
        await expect(transferSection(page).locator("[data-progress]")).toBeVisible();
      },
    ],
    [
      "transfer list",
      "/admin/transfers?mock=transfers&state=all",
      async (page) => {
        await expect(page.getByRole("link", { name: /Minigames-Turnierwochenende/ })).toBeVisible();
      },
    ],
    [
      "batch",
      `${BATCH}?mock=transfers`,
      async (page) => {
        await expect(page.locator("[data-summary=batch]")).toBeVisible();
      },
    ],
    [
      "new batch",
      "/admin/transfers/new?mock=transfers",
      async (page) => {
        await expect(
          page.getByText("Survival-Weltenbummler-Hauptserver-mit-sehr-langem-Namen"),
        ).toBeVisible();
      },
    ],
    [
      "new batch refused for backups in two node-local targets",
      "/admin/transfers/new?mock=transfers",
      async (page) => {
        await refuseRepositories(page, {
          target: "Zielknoten",
          take: "Backups auf dem Knoten mitnehmen",
          start: "Übertragungen starten",
        });
        await expect(page.getByText(/^Es wurde nichts gestartet: Survival-/)).toBeVisible();
      },
    ],
    [
      "moving server",
      "/servers/srv_01jd0000000000000000000002?mock=transfers",
      async (page) => {
        await expect(page.locator("[data-banner=transferring]")).toBeVisible();
      },
    ],
  ];
  for (const [name, path, ready] of pages) {
    // AC: SPEC-0011 AC-07
    test(`no horizontal scroll: ${name}`, async ({ page }) => {
      await page.goto(path);
      await ready(page);
      await expectNoHorizontalScroll(page);
    });
  }

  // AC: SPEC-0011 AC-07
  test("no horizontal scroll in the start dialog", async ({ page }) => {
    await page.goto(`${LOBBY}?tab=lifecycle&mock=transfers`);
    await expect(transferSection(page).getByText("Letzte Übertragung")).toBeVisible();
    await pressButton(page, "Auf anderen Knoten verschieben");
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "Zielknoten" }).selectOption(NODE_3);
    await expect(dialog.locator("[data-warning=node-local-deleted]")).toBeVisible();
    await expectNoHorizontalScroll(page);
    // TASK-0306: the side sheet slides in; measure it once it has settled.
    await waitForAnimations(page);
    const box = await dialog.boundingBox();
    expect(box?.width ?? 0).toBeLessThanOrEqual(320);
  });

  // AC: SPEC-0011 AC-07
  test("the German texts address the reader as Sie", async ({ page }) => {
    await page.goto(`${CREATIVE}?tab=lifecycle&mock=transfers`);
    await expect(transferSection(page).locator("[data-reason=committing]")).toBeVisible();
    const text = (await page.locator("main").textContent()) ?? "";
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

test.describe("keyboard only", () => {
  // AC: SPEC-0011 AC-07
  test("start a transfer: focus stays in the dialog, the warning follows the switch, the transfer finishes", async ({
    page,
  }) => {
    const dialog = await openStartDialog(page);
    // Escape closes the dialog and returns focus to its trigger.
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: "Move to another node" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeVisible();
    // An empty submit focuses the target select.
    await pressButton(page, "Start transfer");
    const target = dialog.getByRole("combobox", { name: "Target node" });
    await expect(target).toBeFocused();
    await target.selectOption(NODE_3);
    await expect(dialog.locator("[data-warning=node-local-deleted]")).toBeVisible();
    await dialog.getByRole("checkbox", { name: "Move the node-local backups along" }).focus();
    await page.keyboard.press("Space");
    await expect(dialog.locator("[data-warning=node-local-deleted]")).toBeHidden();
    await dialog
      .getByRole("checkbox", {
        name: "Start the server on the target node when the transfer succeeded",
      })
      .focus();
    await page.keyboard.press("Space");
    await pressButton(page, "Start transfer");
    await expect(dialog).toBeHidden();
    // The trigger is gone while the transfer runs: focus lands on the section heading.
    await expect(page.getByRole("heading", { name: "Transfer", level: 2 })).toBeFocused();
    await expect(
      transferSection(page).getByRole("status").filter({ hasText: "The transfer was started." }),
    ).toBeVisible();
    await expect(page.locator("[data-badge=transferring]")).toBeVisible();
    await expect(transferSection(page).locator('[data-transfer-state="done"]')).toBeVisible(FINISH);
    await expect(page.locator("[data-badge=transferring]")).toBeHidden();
  });

  // AC: SPEC-0011 AC-07
  test("cancel is disabled with its reason once the commit started (negative case 1)", async ({
    page,
  }) => {
    await page.goto(`${CREATIVE}?tab=lifecycle&mock=transfers`);
    const cancel = page.getByRole("button", { name: "Cancel transfer" });
    await expect(cancel).toBeDisabled();
    await expect(cancel).toHaveAccessibleDescription(
      /The commit on the target node has started, so the transfer can no longer be canceled\./,
    );
  });

  // AC: SPEC-0011 AC-07
  test("cancel a streaming transfer in its dialog", async ({ page }) => {
    await page.goto(`${MINIGAMES}?tab=lifecycle&mock=transfers`);
    await pressButton(page, "Cancel transfer");
    const dialog = page.getByRole("alertdialog", { name: /Cancel the transfer of Minigames/ });
    await expect(dialog).toBeVisible();
    await dialog.getByRole("button", { name: "Cancel transfer" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    // The cancel button is disabled now: focus lands on the section heading (F4).
    await expect(page.getByRole("heading", { name: "Transfer", level: 2 })).toBeFocused();
    await expect(
      transferSection(page)
        .getByRole("status")
        .filter({ hasText: "The transfer is being canceled." }),
    ).toBeVisible();
    await expect(transferSection(page).locator('[data-transfer-state="canceled"]')).toBeVisible(
      FINISH,
    );
  });

  test("revert a failed commit (AC-2)", async ({ page }) => {
    await page.goto(`${SURVIVAL}?tab=lifecycle&mock=transfers`);
    await expect(transferSection(page)).toContainText("The node is offline.");
    await pressButton(page, "Revert to the source node");
    const dialog = page.getByRole("alertdialog", { name: /Revert Survival/ });
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: "Revert to the source node" })).toBeFocused();
    await page.keyboard.press("Enter");
    await dialog.getByRole("button", { name: "Revert", exact: true }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("heading", { name: "Transfer", level: 2 })).toBeFocused();
    await expect(transferSection(page).locator('[data-transfer-state="reverted"]')).toBeVisible(
      FINISH,
    );
  });

  test("move several servers, then cancel the batch (AC-2)", async ({ page }) => {
    await page.goto("/admin/transfers/new?mock=transfers");
    await page.getByRole("checkbox", { name: /^Lobby/ }).focus();
    await page.keyboard.press("Space");
    await expect(page.getByText("1 of at most 100 servers chosen")).toBeVisible();
    await page.getByRole("combobox", { name: "Target node" }).selectOption(NODE_3);
    await pressButton(page, "Start the transfers");
    await expect(page.getByRole("heading", { name: "Transfer batch", level: 1 })).toBeFocused();
    await pressButton(page, "Cancel the batch");
    const dialog = page.getByRole("alertdialog", { name: "Cancel the batch?" });
    await dialog.getByRole("button", { name: "Cancel the batch" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("heading", { name: "Transfer batch", level: 1 })).toBeFocused();
    await expect(
      page.getByRole("status").filter({ hasText: "The batch is being canceled." }),
    ).toBeVisible();
    await expect(page.locator('[data-transfer-state="canceled"]')).toBeVisible(FINISH);
  });

  // AC: SPEC-0011 AC-07
  test("the seeded batch: only the streaming transfer is canceled, the committing one continues", async ({
    page,
  }) => {
    await page.goto(`${BATCH}?mock=transfers`);
    await expect(page.locator("[data-summary=batch]")).toContainText("Running2");
    await pressButton(page, "Cancel the batch");
    const dialog = page.getByRole("alertdialog");
    await dialog.getByRole("button", { name: "Cancel the batch" }).focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("heading", { name: "Transfer batch", level: 1 })).toBeFocused();
    await expect(page.locator('[data-transfer-state="canceled"]')).toBeVisible(FINISH);
    await expect(page.locator('[data-transfer-state="committing"]')).toBeVisible();
    const cancel = page.getByRole("button", { name: "Cancel the batch" });
    await expect(cancel).toBeDisabled();
    await expect(cancel).toHaveAccessibleDescription(/nothing can be canceled any more/);
  });
});
