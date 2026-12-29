// TASK-0616 AC-05: a new password in the account form of the admin user page.
// The panel asks for sudo mode, the dialog confirms it once and the same save
// runs again with every field; a cancelled dialog, a refused password and a
// target the admin may not manage keep what was typed.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState, serveSudo } from "@/test/auth";
import { server as network } from "@/test/msw";

const USER_ID = "usr_01jd0000000000000000000002";
const NEW = "a passphrase of several words";
const target: Schemas["AdminUser"] = {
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
};

type Update = Schemas["AdminUserUpdate"];

/** The user page and the sudo dialog; `answer` decides each save. */
function serve(answer: (body: Update, attempt: number) => ReturnType<typeof problem> | undefined) {
  const saves: Update[] = [];
  signIn();
  serveAuthState(makeAuthState());
  network.use(
    onGet("/api/application/users/{user_id}", () => json(target)),
    onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
    onGet("/api/application/settings", () => json({ data: [] })),
    onGet("/api/client/account/mfa", () => json(makeMfaStatus())),
    onGet("/api/client/account/identities", () => json({ data: [] })),
    onPost("/api/client/auth/sudo", () => {
      serveSudo();
      return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
    }),
    onPatch("/api/application/users/{user_id}", async ({ params, request }) => {
      expect(params.user_id).toBe(USER_ID);
      const body = await request.json();
      saves.push(body);
      return answer(body, saves.length) ?? json({ ...target, username: body.username ?? "player" });
    }),
  );
  return saves;
}

const sudoOnce = (_: Update, attempt: number) =>
  attempt === 1 ? problem("sudo_required") : undefined;

async function openForm() {
  const app = renderApp(`/admin/users/${USER_ID}`);
  const form = await screen.findByRole("form", { name: "Account" });
  await app.user.click(within(form).getByRole("checkbox", { name: /Set a new password/ }));
  return {
    ...app,
    form,
    password: within(form).getByLabelText("New password"),
    confirm: within(form).getByLabelText("Repeat the new password"),
  };
}

const sudoDialog = () => screen.findByRole("dialog", { name: "Confirm it is you" });

describe("new password for a user (TASK-0616 AC-05)", () => {
  it("asks for sudo with the keyboard only and saves the same fields once more", async () => {
    const saves = serve(sudoOnce);
    const { user, form, password, queryClient } = await openForm();
    await user.clear(within(form).getByLabelText("Username"));
    await user.type(within(form).getByLabelText("Username"), "player2");
    password.focus();
    await user.keyboard(NEW);
    await user.tab();
    await user.keyboard(`${NEW}{Enter}`);

    const dialog = await sudoDialog();
    const own = await within(dialog).findByLabelText("Password", {
      selector: "input[type=password]",
    });
    await waitFor(() => expect(own).toHaveFocus());
    await user.keyboard("pw{Enter}");

    expect(await within(form).findByText("The account of player2 was saved.")).toBeVisible();
    expect(saves).toEqual([
      { username: "player2", password: NEW },
      { username: "player2", password: NEW },
    ]);
    // The form is empty again and the password is kept nowhere (S-13).
    expect(within(form).queryByLabelText("New password")).toBeNull();
    expect(serializedQueryCache(queryClient)).not.toContain(NEW);
    expect(JSON.stringify({ ...sessionStorage, ...localStorage })).not.toContain(NEW);
    expect(document.body.innerHTML).not.toContain(NEW);
  });

  it("saves nothing when the sudo dialog is cancelled and keeps what was typed", async () => {
    const saves = serve(sudoOnce);
    const { user, form, password, confirm } = await openForm();
    await user.type(password, NEW);
    await user.type(confirm, NEW);
    const save = within(form).getByRole("button", { name: "Save account" });
    await user.click(save);
    await sudoDialog();
    await user.keyboard("{Escape}");

    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Not saved: your identity was not confirmed.",
    );
    expect(saves).toHaveLength(1);
    expect(password).toHaveValue(NEW);
    await waitFor(() => expect(save).toHaveFocus());
  });

  // Task: TASK-0754 AC-02
  it("takes Enter again as soon as it says that nothing was saved", async () => {
    const saves = serve(() => problem("sudo_required"));
    let reads = 0;
    let answer = () => {};
    const slow = new Promise<void>((resolve) => {
      answer = resolve;
    });
    network.use(
      onGet("/api/application/users/{user_id}", async () => {
        reads += 1;
        if (reads > 1) await slow;
        return json(target);
      }),
    );
    const { user, form, password, confirm } = await openForm();
    await user.type(password, NEW);
    await user.type(confirm, `${NEW}{Enter}`);
    await sudoDialog();
    await user.keyboard("{Escape}");

    // The user is read again and the form takes no save yet: it says nothing else.
    await waitFor(() => expect(reads).toBe(2));
    expect(within(form).getByRole("button", { name: "Saving…" })).toBeVisible();
    expect(within(form).queryByRole("alert")).toBeNull();

    answer();
    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Not saved: your identity was not confirmed.",
    );
    confirm.focus();
    await user.keyboard("{Enter}");
    expect(await sudoDialog()).toBeVisible();
    expect(saves).toHaveLength(2);
  });

  it("shows the rule the panel refused the password for at the field", async () => {
    serve((_, attempt) =>
      attempt === 1
        ? problem("sudo_required")
        : problem("validation_failed", {
            errors: [{ pointer: "/password", code: "validation_failed" }],
          }),
    );
    const { user, password, confirm } = await openForm();
    await user.type(password, NEW);
    await user.type(confirm, `${NEW}{Enter}`);
    const dialog = await sudoDialog();
    await user.type(
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
      "pw{Enter}",
    );
    await waitFor(() => expect(password).toBeInvalid());
    await waitFor(() => expect(password).toHaveFocus());
    expect(password).toHaveValue(NEW);
  });

  it("tells an admin that this user has more permissions", async () => {
    serve(() => problem("target_not_dominated"));
    const { user, form, password, confirm } = await openForm();
    await user.type(password, NEW);
    await user.type(confirm, `${NEW}{Enter}`);
    expect(await within(form).findByRole("alert")).toBeVisible();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(password).toHaveValue(NEW);
  });

  it("speaks formal German", async () => {
    serve(sudoOnce);
    const { user } = renderApp(`/admin/users/${USER_ID}`, { locale: "de" });
    const form = await screen.findByRole("form", { name: "Konto" });
    await user.click(within(form).getByRole("checkbox", { name: /Neues Passwort festlegen/ }));
    await user.type(within(form).getByLabelText("Neues Passwort"), NEW);
    await user.type(within(form).getByLabelText("Neues Passwort wiederholen"), `${NEW}{Enter}`);
    await screen.findByRole("dialog", { name: "Bestätigen Sie, dass Sie es sind" });
    await user.keyboard("{Escape}");
    expect(await within(form).findByRole("alert")).toHaveTextContent(
      "Nicht gespeichert: Ihre Identität wurde nicht bestätigt.",
    );
    expect(form.textContent).not.toMatch(/\b(du|dein|deine|dir)\b/i);
  });
});
