// Audit J-15 (TASK-0221): a subuser invite to a new email creates a
// setup_pending account (SPEC-0005 D17) whose setup mail needs SMTP. Without
// a mail server the admin is told so where it matters and is pointed to the
// existing way out (set a password on the user page), and the owner's invite
// dialog no longer promises the wrong thing.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type AdminUser = Schemas["AdminUser"];
type Setting = Schemas["Setting"];

const USER_ID = "usr_01jd0000000000000000000002";

function makeAdminUser(overrides: Partial<AdminUser> = {}): AdminUser {
  return {
    id: USER_ID,
    username: "neu-ab12",
    email: "neu@example.com",
    email_verified: false,
    root_admin: false,
    suspended: false,
    suspended_at: null,
    setup_pending: true,
    has_password: false,
    mfa_enabled: false,
    roles: [],
    created_at: "2026-11-23T09:00:00Z",
    ...overrides,
  };
}

function serveMailHost(host: string) {
  const setting: Setting = {
    key: "mail.host",
    type: "string",
    value: host,
    has_value: host !== "",
    source: host === "" ? "default" : "database",
    locked: false,
  };
  const served = { count: 0 };
  network.use(
    onGet("/api/application/settings", () => {
      served.count += 1;
      return json({ data: [setting] });
    }),
  );
  return served;
}

function serveUser(user: AdminUser = makeAdminUser()) {
  network.use(
    onGet("/api/application/users/{user_id}", () => json(user)),
    onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
  );
}

describe("setup_pending accounts without a mail server (J-15)", () => {
  it("tells the admin on the user page that no setup mail can reach the user and how to let them in", async () => {
    signIn();
    serveUser();
    serveMailHost("");
    renderApp(`/admin/users/${USER_ID}`);
    const section = await screen.findByRole("region", { name: "Account setup" });
    expect(
      await within(section).findByText(/No mail server is set up, so this user gets no setup mail/),
    ).toBeVisible();
    expect(within(section).getByText(/Set a password for them under Account/)).toBeVisible();
    expect(within(section).getByRole("link", { name: "Open the mail settings" })).toHaveAttribute(
      "href",
      "/admin/settings/mail",
    );
    expect(
      within(section).queryByRole("button", { name: "Resend the setup mail" }),
    ).not.toBeInTheDocument();
  });

  it("keeps the resend button while mail is set up", async () => {
    signIn();
    serveUser();
    serveMailHost("smtp.example.com");
    renderApp(`/admin/users/${USER_ID}`);
    const section = await screen.findByRole("region", { name: "Account setup" });
    expect(
      await within(section).findByRole("button", { name: "Resend the setup mail" }),
    ).toBeVisible();
    expect(within(section).queryByText(/No mail server is set up/)).not.toBeInTheDocument();
  });

  it("explains a mail_not_configured refusal of the resend with the way out", async () => {
    signIn();
    serveUser();
    // The settings are not readable (no admin.settings.read): the page cannot know beforehand.
    network.use(
      onGet("/api/application/settings", () => problem("forbidden")),
      onPost("/api/application/users/{user_id}/account-setup/resend", () =>
        problem("mail_not_configured"),
      ),
    );
    const { user } = renderApp(`/admin/users/${USER_ID}`);
    const section = await screen.findByRole("region", { name: "Account setup" });
    await user.click(within(section).getByRole("button", { name: "Resend the setup mail" }));
    expect(await within(section).findByRole("alert")).toHaveTextContent(
      /No mail server is set up, so this user gets no setup mail.*Set a password for them under Account/,
    );
  });

  it("warns on the user list while mail is not set up and a listed user waits for setup", async () => {
    signIn();
    serveMailHost("");
    network.use(
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/users", () =>
        json({
          data: [
            {
              id: USER_ID,
              username: "neu-ab12",
              email: "neu@example.com",
              root_admin: false,
              setup_pending: true,
              created_at: "2026-11-23T09:00:00Z",
              suspended: false,
              roles: [],
            },
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin/users");
    await screen.findByRole("table", { name: "Users" });
    const notice = await screen.findByRole("note", {
      name: "Invited users get no setup mail",
    });
    expect(notice).toHaveTextContent(/set a password for them/);
  });

  it("shows no warning on the user list while mail is set up", async () => {
    signIn();
    const settings = serveMailHost("smtp.example.com");
    network.use(
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/users", () =>
        json({
          data: [
            {
              id: USER_ID,
              username: "neu-ab12",
              email: "neu@example.com",
              root_admin: false,
              setup_pending: true,
              created_at: "2026-11-23T09:00:00Z",
              suspended: false,
              roles: [],
            },
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin/users");
    await screen.findByRole("table", { name: "Users" });
    await waitFor(() => expect(settings.count).toBeGreaterThan(0));
    expect(screen.queryByRole("note", { name: "Invited users get no setup mail" })).toBeNull();
  });
});
