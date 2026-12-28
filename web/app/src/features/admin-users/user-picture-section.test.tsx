// Removing the picture a user uploaded, on the admin user page (SPEC-0009 D102).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const USER_ID = "usr_01jd0000000000000000000002";

function serve(uploaded: boolean | undefined) {
  let user: Schemas["AdminUser"] = {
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
    ...(uploaded === undefined ? {} : { has_uploaded_avatar: uploaded }),
  };
  const removed: string[] = [];
  server.use(
    onGet("/api/application/users/{user_id}", () => json(user)),
    onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    onDelete("/api/application/users/{user_id}/avatar", ({ params }) => {
      removed.push(String(params.user_id));
      user = { ...user, has_uploaded_avatar: false };
      return new Response(null, { status: 204 });
    }),
  );
  return removed;
}

async function ask(user: ReturnType<typeof renderApp>["user"]) {
  const section = await screen.findByRole("region", { name: "Profile picture" });
  await user.click(within(section).getByRole("button", { name: "Remove the picture" }));
  const dialog = await screen.findByRole("alertdialog", { name: "Remove the picture of player?" });
  return { section, dialog };
}

// Task: TASK-0601 AC-01
describe("the picture of another user", () => {
  it("is removed after a question", async () => {
    signIn();
    const removed = serve(true);
    const { user } = renderApp(`/admin/users/${USER_ID}`);
    const { section, dialog } = await ask(user);
    expect(removed).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Remove the picture" }));
    expect(await within(section).findByText("The picture was removed.")).toBeVisible();
    expect(removed).toEqual([USER_ID]);
    expect(within(section).queryByRole("button")).toBeNull();
    await waitFor(() =>
      expect(within(section).getByRole("heading", { name: "Profile picture" })).toHaveFocus(),
    );
  });

  it("stays when the panel refuses, with the reason in the question", async () => {
    signIn();
    serve(true);
    server.use(
      onDelete("/api/application/users/{user_id}/avatar", () => problem("target_not_dominated")),
    );
    const { user } = renderApp(`/admin/users/${USER_ID}`);
    const { section, dialog } = await ask(user);
    await user.click(within(dialog).getByRole("button", { name: "Remove the picture" }));
    expect(await within(dialog).findByRole("alert")).not.toBeEmptyDOMElement();
    expect(section).toBeInTheDocument();
  });

  it.each([
    ["the user has none", false],
    ["the panel does not say", undefined],
  ] as const)("is not offered when %s", async (_name, uploaded) => {
    signIn();
    serve(uploaded);
    renderApp(`/admin/users/${USER_ID}`);
    await screen.findByRole("region", { name: "Overview" });
    expect(screen.queryByRole("region", { name: "Profile picture" })).toBeNull();
  });

  it("is not offered without admin.users.manage", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.users.read", scope: { all: true, node_ids: [] } },
    ]);
    serve(true);
    renderApp(`/admin/users/${USER_ID}`);
    await screen.findByText("You can view this user but not change them.");
    expect(screen.queryByRole("region", { name: "Profile picture" })).toBeNull();
  });
});
