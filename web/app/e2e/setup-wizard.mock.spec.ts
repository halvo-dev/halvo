// SPEC-0012 AC-08 (TASK-0118 AC-1, AC-2, negative case 1), T-B07, T-I04: the
// setup wizard in the mock build. Without a setup session only the code form
// with the self-signed warning; every step and its errors; the recovery words
// and the master key stay on the terminal and only their confirmation is
// sent (D33); the handover token is read only from the fragment and dropped
// from the address, a `?token=` is refused (D35, D45(7)); the admin step
// hands over to the normal login (D45(8)); the SMTP step shows the delivery
// status (D45(10)). Axe in both colour schemes, reflow at 320 CSS px with long
// German text (Sie), and the whole flow with the keyboard only.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";

/** Must match MOCK_SETUP_CODE and MOCK_HANDOVER_TOKEN in src/mocks/update-setup.ts (fixtures). */
const SETUP_CODE = "ABCD-EFGH-2345";
const HANDOVER_TOKEN = "mock-handover-token-0123456789abcdef";
const ADMIN = {
  username: "root",
  email: "root@example.com",
  password: "a long passphrase for root",
};

type Step =
  | "language"
  | "instance"
  | "admin"
  | "mail"
  | "recovery"
  | "master_key"
  | "backup_target"
  | "node"
  | "eggs";

/**
 * Drives the mock panel through the API up to `step` (the MSW worker answers
 * the page's own fetches): the code, the steps before it, and for the steps
 * after the admin step the normal sign-in.
 */
async function advanceTo(page: Page, step: Step | "finish") {
  await page.goto("/setup?mock=setup");
  // The code field, in any locale.
  await expect(page.locator("input[name=setup-code]")).toBeVisible();
  await page.evaluate(
    async ({ code, target, admin }) => {
      const send = async (method: string, path: string, body?: unknown) => {
        const response = await fetch(path, {
          method,
          headers: { "Content-Type": "application/json" },
          body: body === undefined ? null : JSON.stringify(body),
        });
        if (!response.ok && response.status !== 409) throw new Error(`${path}: ${response.status}`);
      };
      await send("POST", "/api/setup/session", { code });
      const order = [
        "language",
        "instance",
        "admin",
        "mail",
        "recovery",
        "master_key",
        "backup_target",
        "node",
        "eggs",
      ];
      for (const current of order) {
        if (current === target) break;
        const body =
          current === "language"
            ? { action: "complete", language: "en" }
            : current === "instance"
              ? { action: "complete", name: "Halvo", domain: null }
              : current === "admin"
                ? { action: "complete", ...admin }
                : current === "mail" || current === "backup_target"
                  ? { action: "skip" }
                  : { action: "complete" };
        await send("PUT", `/api/setup/steps/${current}`, body);
        // The terminal steps refuse the first confirmation (the command had not run).
        if (current === "recovery" || current === "master_key") {
          await send("PUT", `/api/setup/steps/${current}`, body);
        }
        if (current === "admin") {
          await send("POST", "/api/client/auth/login", {
            identifier: admin.username,
            password: admin.password,
          });
        }
      }
    },
    { code: SETUP_CODE, target: step, admin: ADMIN },
  );
  await page.goto("/setup");
  await expect(
    page.locator(`[data-current-step="${step === "finish" ? "finish" : step}"]`),
  ).toBeVisible();
}

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "code form with the self-signed warning",
    open: async (page) => {
      await page.goto("/setup?mock=setup");
      await expect(page.locator("[data-warning=self-signed]")).toBeVisible();
    },
  },
  {
    name: "code form with a wrong code",
    open: async (page) => {
      await page.goto("/setup?mock=setup");
      await page.getByLabel("Setup code").fill("ZZZZ-ZZZZ-2222");
      await page.getByRole("button", { name: "Start the setup" }).click();
      await expect(page.getByText("The setup code is not correct.")).toBeVisible();
    },
  },
  {
    name: "before halvo setup code",
    open: async (page) => {
      await page.goto("/setup?mock=setup-uninitialized");
      await expect(page.locator("[data-setup=not-initialized]")).toBeVisible();
    },
  },
  {
    name: "setup already complete",
    open: async (page) => {
      await page.goto("/setup?mock=setup-completed");
      await expect(page.locator("[data-setup=completed]")).toBeVisible();
    },
  },
  { name: "language step", open: (page) => advanceTo(page, "language") },
  {
    name: "instance step with a failed certificate",
    open: async (page) => {
      await advanceTo(page, "instance");
      await page.getByLabel("Domain (optional)").fill("fail.example.com");
      await page.getByRole("button", { name: "Continue" }).click();
      await expect(page.getByText(/No certificate could be obtained/)).toBeVisible();
    },
  },
  {
    name: "admin step with field errors",
    open: async (page) => {
      await advanceTo(page, "admin");
      await page.getByRole("button", { name: "Create the admin account" }).click();
      await expect(page.getByText(/Use 3 to 32 lowercase letters/)).toBeVisible();
    },
  },
  {
    name: "SMTP step with the delivery status",
    open: async (page) => {
      await advanceTo(page, "mail");
      await expect(page.locator("[data-mail-status]")).toBeVisible();
    },
  },
  {
    name: "recovery step refused before the command ran",
    open: async (page) => {
      await advanceTo(page, "recovery");
      await page
        .getByRole("checkbox", {
          name: "I have written down the recovery words and stored them safely.",
        })
        .check();
      await page.getByRole("button", { name: "Confirm and continue" }).click();
      await expect(page.getByText(/Halvo has no recovery key yet/)).toBeVisible();
    },
  },
  { name: "master key step", open: (page) => advanceTo(page, "master_key") },
  {
    name: "node step with the prefilled local node",
    open: async (page) => {
      await advanceTo(page, "node");
      await expect(page.locator("[data-node-state=create]")).toBeVisible();
    },
  },
  {
    name: "node step after the node connected",
    open: async (page) => {
      await advanceTo(page, "node");
      await page.getByRole("button", { name: "Create the node" }).click();
      await expect(page.locator("[data-connected=true]")).toBeVisible();
    },
  },
  { name: "eggs step with the index", open: (page) => advanceTo(page, "eggs") },
  {
    name: "eggs step with the preview of the bundled eggs",
    open: async (page) => {
      await advanceTo(page, "eggs");
      await page.getByRole("button", { name: "Preview the selected eggs" }).click();
      await expect(page.getByRole("button", { name: "Import 3 eggs" })).toBeVisible();
    },
  },
  { name: "finish step with skipped steps", open: (page) => advanceTo(page, "finish") },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0012 AC-08
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  // AC: SPEC-0012 AC-08
  test("no horizontal scroll: code form", async ({ page }) => {
    await page.goto("/setup?mock=setup");
    await expect(page.locator("[data-warning=self-signed]")).toBeVisible();
    await expectNoHorizontalScroll(page);
  });

  for (const step of ["recovery", "master_key", "node", "eggs", "finish"] as const) {
    // AC: SPEC-0012 AC-08
    test(`no horizontal scroll: ${step}`, async ({ page }) => {
      await advanceTo(page, step);
      await expectNoHorizontalScroll(page);
    });
  }

  // AC: SPEC-0012 AC-08
  test("the German texts address the reader as Sie", async ({ page }) => {
    await advanceTo(page, "recovery");
    const text = (await page.locator("main").textContent()) ?? "";
    expect(text).toContain("Wiederherstellungswörter");
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

/** Storage of the app (the mock panel's own state key is the stand-in server, not the app). */
async function appStorage(page: Page): Promise<string> {
  return page.evaluate(() => {
    const out: Record<string, string> = {};
    for (const store of [window.localStorage, window.sessionStorage]) {
      for (let index = 0; index < store.length; index += 1) {
        const key = store.key(index);
        if (key !== null && key !== "halvo.mock-panel") out[key] = store.getItem(key) ?? "";
      }
    }
    return JSON.stringify(out);
  });
}

/**
 * The panel refuses the first try to finish the setup. The state read after it
 * says that the eggs step is missing or that the setup session has ended, or it
 * never comes.
 */
async function refuseFinish(page: Page, read: "eggs missing" | "session ended" | "never") {
  await page.evaluate((answer) => {
    const original = window.fetch.bind(window);
    let refused = false;
    window.fetch = async (input, init) => {
      const { url } = new Request(input, init);
      if (url.endsWith("/api/setup/state") && refused) {
        if (answer === "never") return new Promise<Response>(() => {});
        const state = (await (await original(input, init)).json()) as {
          steps: { step: string; state: string }[];
        };
        if (answer === "session ended") {
          return Response.json({ ...state, session: false, steps: [], current_step: null });
        }
        const steps = state.steps.map((step) =>
          step.step === "eggs" ? { ...step, state: "pending" } : step,
        );
        return Response.json({ ...state, steps, current_step: "eggs" });
      }
      if (!url.endsWith("/api/setup/complete") || refused) return original(input, init);
      refused = true;
      const [status, code] =
        answer === "session ended" ? [401, "token_invalid"] : [409, "conflict"];
      return new Response(JSON.stringify({ status, code }), {
        status,
        headers: { "Content-Type": "application/problem+json" },
      });
    };
  }, read);
}

test.describe("keyboard only", () => {
  // Task: TASK-0757 AC-01
  test("Enter on the finish button works again right after a refusal", async ({ page }) => {
    await advanceTo(page, "finish");
    await refuseFinish(page, "never");
    await pressButton(page, "Finish the setup");
    await expect(page.locator("[data-notice=setup-stale]")).toContainText(
      "A required step is not done yet.",
    );
    await expect(page.getByRole("button", { name: "Finish the setup" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/admin/);
  });

  // Task: TASK-0758 AC-01
  test("Enter on the button of a step works again after a refusal", async ({ page }) => {
    await advanceTo(page, "recovery");
    await page.getByRole("checkbox", { name: /I have written down the recovery words/ }).focus();
    await page.keyboard.press("Space");
    await pressButton(page, "Confirm and continue");
    await expect(page.getByText(/Halvo has no recovery key yet/)).toBeVisible();
    await expect(page.getByRole("button", { name: "Confirm and continue" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { name: "Master key backup", level: 2 })).toBeFocused();
  });

  // Task: TASK-0760 AC-03
  for (const [name, viewport] of [
    ["a desktop", { width: 1280, height: 720 }],
    ["a phone", { width: 320, height: 568 }],
  ] as const) {
    test(`the code form says that the setup session ended at the end, on ${name}`, async ({
      page,
    }) => {
      await page.setViewportSize(viewport);
      await advanceTo(page, "finish");
      await refuseFinish(page, "session ended");
      await pressButton(page, "Finish the setup");
      await expect(page.getByLabel("Setup code")).toBeFocused();
      const reason = page.getByText("The setup session ended.");
      await expect(reason).toHaveCount(1);
      await expect(reason).toBeInViewport({ ratio: 1 });
    });
  }

  // Task: TASK-0758 AC-04
  test("a phone shows the refusal while the state is still being read", async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 568 });
    await advanceTo(page, "finish");
    await refuseFinish(page, "never");
    await pressButton(page, "Finish the setup");
    await expect(page.getByText("A required step is not done yet.")).toBeInViewport({ ratio: 1 });
    await expect(page.getByRole("button", { name: "Finish the setup" })).toBeFocused();
  });

  // Task: TASK-0758 AC-04
  for (const [name, viewport] of [
    ["a desktop", { width: 1280, height: 720 }],
    ["a phone", { width: 320, height: 568 }],
  ] as const) {
    test(`the missing step says why the setup went back to it, on ${name}`, async ({ page }) => {
      await page.setViewportSize(viewport);
      await advanceTo(page, "finish");
      await refuseFinish(page, "eggs missing");
      await pressButton(page, "Finish the setup");
      await expect(page.locator("[data-current-step=eggs]")).toBeFocused();
      const reason = page.getByText("A required step is not done yet.");
      await expect(reason).toHaveCount(1);
      await expect(reason).toBeInViewport({ ratio: 1 });
    });
  }

  // AC: SPEC-0012 AC-08
  test("the whole setup: code, steps, sign-in, terminal confirmations, finish", async ({
    page,
  }) => {
    test.setTimeout(120_000);
    await page.goto("/setup?mock=setup");
    // Without a session the code form, with the fixed step order beside it (TASK-0298).
    await expect(
      page.getByRole("navigation", { name: "Setup steps" }).locator('[aria-current="step"]'),
    ).toHaveAttribute("data-setup-step", "code");
    await page.getByLabel("Setup code").focus();
    await page.keyboard.type(SETUP_CODE.toLowerCase());
    await page.keyboard.press("Enter");

    // Language: focus moves from the code form to the first step (WCAG 2.4.3).
    await expect(page.getByRole("heading", { name: "Language", level: 2 })).toBeFocused();
    const language = page.locator("main select").first();
    await language.focus();
    await page.keyboard.type("Eng");
    await expect(language).toHaveValue("en");
    await pressButton(page, "Continue");

    // Instance: no domain keeps the self-signed certificate.
    await expect(page.getByRole("heading", { name: "Name and address", level: 2 })).toBeFocused();
    await page.getByLabel("Name of this panel").focus();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("Spielwiese");
    await pressButton(page, "Continue");

    // Admin.
    await expect(page.getByRole("heading", { name: "Admin account", level: 2 })).toBeFocused();
    await page.getByLabel("Username").focus();
    await page.keyboard.type(ADMIN.username);
    await page.keyboard.press("Tab");
    await page.keyboard.type(ADMIN.email);
    await page.keyboard.press("Tab");
    await page.keyboard.type(ADMIN.password);
    await page.getByLabel("Repeat the new password").focus();
    await page.keyboard.type(ADMIN.password);
    await page.keyboard.press("Enter");

    // Mail: the admin signs in through the normal login and comes back (D45(8)).
    await expect(page.getByRole("heading", { name: "Mail server", level: 2 })).toBeFocused();
    await page.getByRole("link", { name: "Sign in" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { level: 1, name: "Sign in to Halvo" })).toBeVisible();
    await page.getByLabel("Username or email address").focus();
    await page.keyboard.type(ADMIN.username);
    await page.keyboard.press("Tab");
    await page.keyboard.type(ADMIN.password);
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/setup$/);
    await expect(page.locator("[data-mail-status=ok]")).toBeVisible();
    await pressButton(page, "Skip for now");

    // Recovery words: refused until the command ran, then confirmed (D33).
    await expect(page.getByRole("heading", { name: "Recovery words", level: 2 })).toBeFocused();
    await pressButton(page, "Confirm and continue");
    const box = page.getByRole("checkbox", {
      name: "I have written down the recovery words and stored them safely.",
    });
    await expect(box).toBeFocused();
    await page.keyboard.press("Space");
    await pressButton(page, "Confirm and continue");
    await expect(page.getByText(/Halvo has no recovery key yet/)).toBeVisible();
    await pressButton(page, "Confirm and continue");

    // Master key, likewise.
    await expect(page.getByRole("heading", { name: "Master key backup", level: 2 })).toBeFocused();
    await page
      .getByRole("checkbox", {
        name: "I have copied the exported master key to a safe place outside this server.",
      })
      .focus();
    await page.keyboard.press("Space");
    await pressButton(page, "Confirm and continue");
    await expect(page.getByText(/The master key was not exported yet/)).toBeVisible();
    await pressButton(page, "Confirm and continue");

    for (const name of ["Backup target", "This server as a node", "Eggs"]) {
      await expect(page.getByRole("heading", { name, level: 2, exact: true })).toBeFocused();
      await pressButton(page, "Skip for now");
    }

    // Finish: the skipped steps are listed; completing opens the dashboard.
    await expect(page.getByRole("heading", { name: "Finish the setup", level: 2 })).toBeFocused();
    await expect(page.locator("[data-setup=finish]")).toContainText("Backup target");
    // Negative case 1: nothing secret of the setup is in the app's storage.
    const stored = await appStorage(page);
    expect(stored).not.toContain(ADMIN.password);
    expect(stored).not.toMatch(/ABCD/i);
    await pressButton(page, "Finish the setup");
    await expect(page).toHaveURL(/\/admin$/);
    // The setup is closed now (D49(3)).
    await page.goto("/setup");
    await expect(page.locator("[data-setup=completed]")).toBeVisible();
  });

  // Audit J-05 (TASK-0216) and J-07 (TASK-0221): the node step creates the
  // local node and continues once it connected; the eggs step imports the
  // preselected bundled eggs through one preview and one confirmation.
  test("node and eggs steps: local node, then the preselected bundled eggs", async ({ page }) => {
    await advanceTo(page, "node");
    await expect(page.getByLabel("Name")).toHaveValue("Halvo");
    await expect(page.getByLabel(/Public URL/)).toHaveValue(/^https:\/\/[^/]+:8443$/);
    const next = page.getByRole("button", { name: "Continue" });
    await expect(next).toBeDisabled();
    await pressButton(page, "Create the node");
    await expect(page.getByTestId("install-command")).toContainText("--local");
    await expect(page.locator("[data-connected=true]")).toBeVisible();
    await expect(next).toBeEnabled();
    await pressButton(page, "Continue");

    await expect(page.getByRole("heading", { name: "Eggs", level: 2, exact: true })).toBeFocused();
    const group = page.getByRole("group", { name: "Eggs included with Halvo" });
    for (const name of ["Paper", "Velocity", "Vanilla"]) {
      await expect(group.getByRole("checkbox", { name: new RegExp(`^${name}`) })).toBeChecked();
    }
    await pressButton(page, "Preview the selected eggs");
    await expect(
      page.getByRole("list", { name: "Preview of the selected eggs" }).getByRole("listitem"),
    ).toHaveCount(3);
    await pressButton(page, "Import 3 eggs");
    await expect(page.getByText("3 eggs were imported.")).toBeVisible();
    await expect(page).toHaveURL(/\/setup$/);
  });

  // AC: SPEC-0012 AC-08
  test("handover: the token is read from the fragment and dropped from the address", async ({
    page,
  }) => {
    // The address the page shows while the handover request leaves (T-B07).
    const addressAtHandover: string[] = [];
    page.on("request", (request) => {
      if (request.url().includes("/api/setup/handover")) addressAtHandover.push(page.url());
    });
    await page.goto("/setup?mock=setup");
    await expect(page.getByLabel("Setup code")).toBeVisible();
    // A fresh document, as when the browser arrives from the old origin.
    await page.goto("about:blank");
    await page.goto(`/setup#token=${HANDOVER_TOKEN}`);
    await expect(page.getByRole("heading", { name: "Language", level: 2 })).toBeVisible();
    expect(new URL(page.url()).hash).toBe("");
    expect(page.url()).not.toContain(HANDOVER_TOKEN);
    expect(addressAtHandover).toHaveLength(1);
    expect(addressAtHandover[0]).not.toContain(HANDOVER_TOKEN);
    expect(new URL(addressAtHandover[0] ?? "").hash).toBe("");
    expect(await appStorage(page)).not.toContain(HANDOVER_TOKEN);
    // The token is single use: the same link again asks for the code.
    await page.goto("about:blank");
    await page.goto(`/setup#token=${HANDOVER_TOKEN}`);
    await expect(page.locator("[data-notice=handover-failed]")).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  test("a token in the query is refused and removed (D45(7))", async ({ page }) => {
    const handovers: string[] = [];
    page.on("request", (request) => {
      if (request.url().includes("/api/setup/handover")) handovers.push(request.url());
    });
    await page.goto(`/setup?mock=setup&token=${HANDOVER_TOKEN}`);
    await expect(page.locator("[data-notice=query-token]")).toBeVisible();
    expect(page.url()).not.toContain("token");
    expect(handovers).toEqual([]);
    await expect(page.getByLabel("Setup code")).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  test("the instance step with a domain moves to the domain with the token in the fragment", async ({
    page,
  }) => {
    await page.route("https://panel.example.com/**", (route) =>
      route.fulfill({ status: 200, contentType: "text/html", body: "<title>moved</title>" }),
    );
    await advanceTo(page, "instance");
    await page.getByLabel("Domain (optional)").focus();
    await page.keyboard.type("panel.example.com");
    await pressButton(page, "Continue");
    await page.waitForURL(/^https:\/\/panel\.example\.com\/setup#token=/);
    expect(new URL(page.url()).search).toBe("");
  });
});
