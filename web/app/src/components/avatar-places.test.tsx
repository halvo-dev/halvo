// The places that show an account's picture. Each one follows the
// `avatar_url` of its read model; without one it looks as it did before.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { ServerActivityEvent } from "@/features/activity/activity-model";
import type { Schemas } from "@/lib/api";
import { mockServerActivity } from "@/mocks/activity-webhooks";
import {
  makeAccount,
  makeDirectoryUser,
  makeServer,
  makeSubuser,
  makeUser,
} from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const PICTURE = "/api/client/avatars/avt_01jd0000000000000000000001?v=0a1b2c3d";
const SERVER_ID = "srv_01jd0000000000000000000001";
const USER_ID = "usr_01jd0000000000000000000002";

const pictures = (element: HTMLElement) =>
  [...element.querySelectorAll("[data-slot=avatar] img")].map((image) => image.getAttribute("src"));

/** Signed in as anna.berg, whose account read has this picture. */
function signInAs(avatar_url?: string | null) {
  const user = signIn(makeUser({ username: "anna.berg" }));
  network.use(
    onGet("/api/client/account", () =>
      json(
        makeAccount({
          id: user.id,
          username: user.username,
          ...(avatar_url === undefined ? {} : { avatar_url }),
        }),
      ),
    ),
    onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
  );
}

// Task: TASK-0601 AC-01
describe("the shell", () => {
  it("shows the own picture in the account block", async () => {
    signInAs(PICTURE);
    renderApp("/servers");
    const sidebar = await screen.findByRole("complementary", { name: "Sidebar" });
    const block = within(sidebar).getByRole("button", { name: /^User menu/ });
    await waitFor(() => expect(pictures(block)).toEqual([PICTURE]));
    // Decoration: the button is still named by the account alone.
    expect(block).toHaveAccessibleName(/^User menu anna\.berg/);
  });

  it.each([undefined, null])("keeps the initials without a picture (%s)", async (avatar_url) => {
    signInAs(avatar_url);
    renderApp("/account");
    const identity = await screen.findByRole("region", { name: "Your account" });
    expect(within(identity).getByText("AB")).toHaveAttribute("aria-hidden", "true");
    expect(document.querySelector("[data-slot=avatar] img")).toBeNull();
  });
});

// Task: TASK-0601 AC-01
describe("the other places", () => {
  it("shows the picture at the head of the account page", async () => {
    signInAs(PICTURE);
    renderApp("/account");
    expect(pictures(await screen.findByRole("region", { name: "Your account" }))).toEqual([
      PICTURE,
    ]);
  });

  it("shows it beside the name on the user page of an admin", async () => {
    signIn();
    const user: Schemas["AdminUser"] = {
      id: USER_ID,
      username: "player",
      email: "player@example.com",
      email_verified: true,
      root_admin: false,
      suspended: false,
      suspended_at: null,
      setup_pending: false,
      has_password: true,
      mfa_enabled: false,
      roles: [],
      created_at: "2026-11-23T09:00:00Z",
      avatar_url: PICTURE,
    };
    network.use(
      onGet("/api/application/users/{user_id}", () => json(user)),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    );
    renderApp(`/admin/users/${USER_ID}`);
    const title = await screen.findByRole("heading", { level: 1, name: "player" });
    expect(pictures(title.parentElement as HTMLElement)).toEqual([PICTURE]);
  });

  it("shows it in the admin's list of users, and initials for the others", async () => {
    signIn();
    network.use(
      onGet("/api/application/users", () =>
        json({
          data: [
            makeDirectoryUser({ id: USER_ID, username: "mia.lang", avatar_url: PICTURE }),
            // A panel without pictures does not send the field.
            makeDirectoryUser({ id: "usr_01jd0000000000000000000003", username: "ben" }),
          ],
          next_cursor: null,
        }),
      ),
      onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/admin/users");
    const mia = await screen.findByRole("row", { name: /mia\.lang/ });
    expect(pictures(mia)).toEqual([PICTURE]);
    const ben = screen.getByRole("row", { name: /ben/ });
    expect(pictures(ben)).toEqual([]);
    expect(within(ben).getByText("BE")).toHaveAttribute("aria-hidden", "true");
  });

  it("shows it in the subuser list, and initials for the others", async () => {
    signIn();
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer())),
      onGet("/api/client/servers/{server_id}/subusers", () =>
        json({
          data: [
            makeSubuser({ email: "mia.lang@example.com", avatar_url: PICTURE }),
            makeSubuser({
              id: "sub_01jd0000000000000000000002",
              email: "ben@example.com",
              avatar_url: null,
            }),
          ],
        }),
      ),
    );
    renderApp(`/servers/${SERVER_ID}/subusers`);
    const mia = await screen.findByRole("row", { name: /mia\.lang@example\.com/ });
    expect(pictures(mia)).toEqual([PICTURE]);
    const ben = screen.getByRole("row", { name: /ben@example\.com/ });
    expect(pictures(ben)).toEqual([]);
    expect(within(ben).getByText("BE")).toBeInTheDocument();
  });

  it("shows it before the actor of an activity entry, and in its details", async () => {
    signIn();
    const [first, second] = mockServerActivity(SERVER_ID);
    if (first === undefined || second === undefined) throw new Error("no events");
    const actor = { kind: "user", id: "sub_1", name: "mia.lang@example.com" } as const;
    const events: ServerActivityEvent[] = [
      { ...first, actor: { ...actor, avatar_url: PICTURE } },
      { ...second, actor: { ...actor, id: "sub_2", name: "ben@example.com" } },
    ];
    network.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer())),
      onGet("/api/client/servers/{server_id}/activity", () =>
        json({ data: events, next_cursor: null }),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/activity`);
    const [mia, ben] = await waitFor(() => {
      const rows = screen.getAllByRole("article");
      expect(rows).toHaveLength(2);
      return rows;
    });
    expect(pictures(mia as HTMLElement)).toEqual([PICTURE]);
    // A dense log does not repeat initials in every line …
    expect((ben as HTMLElement).querySelector("[data-slot=avatar]")).toBeNull();
    // … the details of an entry show them.
    await user.click(within(ben as HTMLElement).getByRole("button", { name: /^Details:/ }));
    const by = (await screen.findByText("By")).nextElementSibling as HTMLElement;
    expect(within(by).getByText("BE")).toHaveAttribute("aria-hidden", "true");
  });
});
