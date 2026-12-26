// Forms of the administration and account pages: Enter in a search field only
// searches, a failed save is seen where the button is, a save says so, and
// entered data is never lost without a question.
import { expect, type Page, test } from "@playwright/test";

interface Answer {
  method: string;
  /** Matches the path. */
  path: string;
  status: number;
  code?: string;
  errors?: { pointer: string; code: string; detail: string }[];
  /** How often it answers; always when left out. */
  times?: number;
}

interface Sent {
  method: string;
  path: string;
  body: string;
}

/** Replaces answers of the mock and records what the page sends. */
async function answerWith(page: Page, answers: Answer[]): Promise<() => Promise<Sent[]>> {
  await page.addInitScript((initial) => {
    const state = window as unknown as { __answers: Answer[]; __sent: Sent[] };
    state.__answers = initial;
    state.__sent = [];
    const send = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const request = input instanceof Request ? input : new Request(input, init);
      const path = new URL(request.url, location.href).pathname;
      if (request.method !== "GET" && path.startsWith("/api/")) {
        state.__sent.push({ method: request.method, path, body: await request.clone().text() });
      }
      const found = state.__answers.find(
        (answer) =>
          answer.method === request.method &&
          new RegExp(answer.path).test(path) &&
          (answer.times === undefined || answer.times-- > 0),
      );
      if (found === undefined) return send(input, init);
      return new Response(
        JSON.stringify({
          type: "about:blank",
          title: "Error",
          status: found.status,
          code: found.code,
          errors: found.errors,
        }),
        { status: found.status, headers: { "content-type": "application/problem+json" } },
      );
    };
  }, answers);
  return () => page.evaluate(() => (window as unknown as { __sent: Sent[] }).__sent);
}

const main = (page: Page) => page.getByRole("main");
const button = (page: Page, name: string) => main(page).getByRole("button", { name, exact: true });

async function fillProvider(page: Page) {
  await page.getByLabel("Name on the sign-in page").fill("Keycloak");
  await page.getByLabel("Client ID").fill("halvo");
  await page.getByLabel("Client secret").fill("not-a-secret");
  await page.getByLabel("Issuer", { exact: true }).fill("https://id.example.com/realms/x");
}

test.describe("Enter in a search field", () => {
  test("does not create a server for the wrong owner", async ({ page }) => {
    const sent = await answerWith(page, []);
    await page.goto("/admin/servers/new?mock=servers");
    await page.getByLabel("Name", { exact: true }).fill("Neu 1");
    await page.getByLabel("Node", { exact: true }).selectOption({ label: "node-1" });
    const owner = page.getByLabel("Find a user by name or email");
    await owner.fill("play");
    await owner.press("Enter");
    await expect(owner).toBeFocused();
    await expect(main(page).getByRole("button", { name: /play/i }).first()).toBeVisible();
    expect(await sent()).toEqual([]);

    // A typed name nobody picked is not silently the signed-in admin.
    await button(page, "Create server").click();
    await expect(page.getByText("Pick a user from the list, or clear the search.")).toBeVisible();
    await expect(owner).toBeFocused();
    expect(await sent()).toEqual([]);
  });

  test("does not submit the webhook form", async ({ page }) => {
    await page.goto("/admin/webhooks/new?mock=servers");
    const filter = page.getByLabel("Filter events");
    await filter.fill("crash");
    await filter.press("Enter");
    await expect(filter).toBeFocused();
    await expect(filter).toHaveValue("crash");
    await expect(main(page).locator("[aria-invalid=true]")).toHaveCount(0);
  });
});

for (const width of [390, 1280]) {
  test.describe(`a failed save at ${width}px is seen beside the button`, () => {
    test.use({ viewport: { width, height: 800 } });

    test("new sign-in provider", async ({ page }) => {
      await answerWith(page, [
        { method: "POST", path: "identity-providers$", status: 409, code: "conflict" },
      ]);
      await page.goto("/admin/identity-providers/new?mock=servers");
      await fillProvider(page);
      await button(page, "Create provider").click();
      const alert = main(page).getByRole("alert");
      await expect(alert).toContainText("there are already 64 sign-in providers");
      await expect(alert).toBeInViewport({ ratio: 1 });
      await expect(button(page, "Create provider")).toBeFocused();
    });

    test("new API key", async ({ page }) => {
      await answerWith(page, [
        { method: "POST", path: "api-keys$", status: 500, code: "internal_error" },
      ]);
      await page.goto("/admin/api-keys?mock=servers");
      await button(page, "New API key").click();
      await page.getByLabel("Description", { exact: true }).fill("CI");
      await main(page).getByRole("checkbox").first().check();
      await button(page, "Create key").click();
      const alert = main(page).getByRole("alert");
      await expect(alert).toBeInViewport({ ratio: 1 });
      await expect(button(page, "Create key")).toBeFocused();
    });

    test("saved sign-in provider", async ({ page }) => {
      const sent = await answerWith(page, []);
      await page.goto("/admin/identity-providers?mock=servers");
      await main(page).getByRole("link", { name: "Firmen-Login" }).click();
      const save = button(page, "Save changes");
      await save.click();
      const status = main(page).getByRole("status").filter({ hasText: /\S/ });
      await expect(status).toHaveText("Nothing to save: nothing was changed.");
      expect(await sent()).toEqual([]);
      await page.getByLabel("Name on the sign-in page").fill("Firmen-Login 2");
      await save.click();
      await expect(status).toHaveText("The provider was saved.");
      await expect(status).toBeInViewport({ ratio: 1 });
      await expect(save).toBeFocused();
    });
  });
}

const FORMS: { name: string; path: string; open?: string; field: string }[] = [
  { name: "create server", path: "/admin/servers/new?mock=servers", field: "Name" },
  { name: "new user", path: "/admin/users/new?mock=servers", field: "Username" },
  {
    name: "user account",
    path: "/admin/users/usr_01jd0000000000000000000002?mock=servers",
    field: "Username",
  },
  { name: "new role", path: "/admin/roles/new?mock=servers", field: "Name" },
  { name: "new mount", path: "/admin/mounts/new?mock=servers", field: "Name" },
  {
    name: "new sign-in provider",
    path: "/admin/identity-providers/new?mock=servers",
    field: "Client ID",
  },
  {
    name: "new API key",
    path: "/admin/api-keys?mock=servers",
    open: "New API key",
    field: "Description",
  },
  {
    name: "egg-index source",
    path: "/admin/egg-index?mock=servers",
    field: "Index address",
  },
  {
    name: "new transfer",
    path: "/admin/transfers/new?mock=transfers",
    field: "Lowest port (optional)",
  },
];

test.describe("entered data is not lost without a question", () => {
  for (const { name, path, open, field } of FORMS) {
    test(name, async ({ page }) => {
      await page.goto(path);
      if (open !== undefined) await button(page, open).click();
      const input = main(page).getByLabel(field, { exact: true });
      await input.fill("25600");
      const questions: string[] = [];
      page.once("dialog", (dialog) => {
        questions.push(dialog.message());
        void dialog.dismiss();
      });
      await page.getByRole("link", { name: "Audit log" }).first().click();
      await expect.poll(() => questions).toEqual(["Discard your unsaved changes?"]);
      await expect(input).toHaveValue("25600");
    });
  }

  test("egg import: Back finds the pasted egg again", async ({ page }) => {
    await page.goto("/admin/eggs/import?mock=servers");
    await page.getByLabel("Paste the content").check();
    await page.getByLabel("Egg content").fill('{"meta":{"version":"PTDL_v2"}}');
    await button(page, "Show preview").click();
    await expect(page.getByRole("heading", { level: 1, name: "Review import" })).toBeVisible();
    await page.goBack();
    await expect(page.getByLabel("Egg content")).toHaveValue('{"meta":{"version":"PTDL_v2"}}');
  });
});

test("a conflict names the action, not a change by somebody else", async ({ page }) => {
  await answerWith(page, [
    {
      method: "POST",
      path: "/users$",
      status: 409,
      code: "conflict",
      errors: [{ pointer: "/username", code: "taken", detail: "taken" }],
    },
  ]);
  await page.goto("/admin/users/new?mock=servers");
  await page.getByLabel("Username").fill("spieler");
  await page.getByLabel("Email address").fill("neu@example.com");
  await button(page, "Create user").click();
  await expect(page.getByText("The user was not created.")).toBeVisible();
  await expect(page.getByLabel("Username")).toBeFocused();
  await expect(page.getByText(/Someone else changed this/)).toHaveCount(0);
});

test("create server: a failed node list is said in the form and loads again there", async ({
  page,
}) => {
  await answerWith(page, [{ method: "GET", path: "/nodes$", status: 500 }]);
  await page.goto("/admin/servers/new?mock=servers");
  await page.getByLabel("Name", { exact: true }).fill("Neu 1");
  const retry = main(page).getByRole("button", { name: "Try again" });
  await expect(retry).toBeVisible();
  await page.evaluate(() => {
    (window as unknown as { __answers: Answer[] }).__answers = [];
  });
  await retry.click();
  await expect(
    page.getByLabel("Node", { exact: true }).getByRole("option", { name: "node-1" }),
  ).toBeAttached();
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Neu 1");
});

test("create server: Cancel leads to the list the back link names", async ({ page }) => {
  await page.goto("/admin/servers/new?mock=servers");
  await main(page).getByRole("link", { name: "Cancel" }).click();
  await expect(page).toHaveURL(/\/admin\/servers(\?|$)/);
});

test("role: an old name error does not stand beside a successful save", async ({ page }) => {
  await answerWith(page, [
    {
      method: "PATCH",
      path: "/roles/",
      status: 409,
      code: "conflict",
      errors: [{ pointer: "/name", code: "taken", detail: "taken" }],
      times: 1,
    },
  ]);
  await page.goto("/admin/roles?mock=servers");
  await main(page).getByRole("link", { name: "Support" }).click();
  const name = page.getByLabel("Name", { exact: true });
  await name.fill("Support 2");
  const save = main(page).getByRole("button", { name: /^Save/ });
  await save.click();
  await expect(name).toHaveAttribute("aria-invalid", "true");
  await save.click();
  await expect(main(page).getByText(/was saved/)).toBeVisible();
  await expect(name).not.toHaveAttribute("aria-invalid", "true");
});
