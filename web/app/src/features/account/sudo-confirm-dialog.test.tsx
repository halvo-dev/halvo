// TASK-0125 (review L3): SudoConfirmDialog hides itself while the sudo dialog
// asks; that hidden close must not move focus to the dialog's trigger, which
// lies behind the sudo modal, while the password is typed. jsdom runs no exit
// animation, so the browser's late close (the race of updates.mock.spec.ts)
// is not reproduced here: this pins the behaviour around it (focus stays in
// the sudo dialog, one retry, final focus on the trigger after the real close).
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { Button } from "@/components/ui/button";
import { SudoConfirmDialog } from "@/features/account/account-ui";
import { SudoProvider } from "@/features/auth/sudo";
import { api, unwrap } from "@/lib/api";
import { json, onDelete, onGet, onPost, problem } from "@/mocks/http";
import { makeAuthState, serveAuthState, serveSudo } from "@/test/auth";
import { deferred } from "@/test/deferred";
import { server } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

function Harness({ onDone }: { onDone: () => void }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button onClick={() => setOpen(true)}>Delete the key</Button>
      <SudoConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title="Delete the key?"
        description="The key stops working at once."
        confirmLabel="Delete"
        pendingLabel="Deleting…"
        onConfirm={async () => {
          await unwrap(
            api.DELETE("/api/client/account/api-keys/{key_id}", {
              params: { path: { key_id: "key_01jd0000000000000000000001" } },
            }),
          );
          onDone();
        }}
      />
    </>
  );
}

describe("SudoConfirmDialog with a sudo retry", () => {
  it("keeps focus in the sudo dialog while it is hidden, then confirms once", async () => {
    serveAuthState(makeAuthState());
    let deletes = 0;
    server.use(
      onGet("/api/client/account/mfa", () =>
        json({
          factors: [],
          passkeys: 0,
          recovery_codes_remaining: 0,
          required: false,
          email_verified: false,
        }),
      ),
      onGet("/api/client/account/identities", () => json({ data: [] })),
      onPost("/api/client/auth/sudo", () => {
        serveSudo();
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
      onDelete("/api/client/account/api-keys/{key_id}", () => {
        deletes += 1;
        return deletes === 1 ? problem("sudo_required") : new Response(null, { status: 204 });
      }),
    );
    let done = 0;
    renderWithProviders(
      <SudoProvider>
        <Harness onDone={() => (done += 1)} />
      </SudoProvider>,
    );
    const user = userEvent.setup();
    const trigger = screen.getByRole("button", { name: "Delete the key" });
    await user.click(trigger);
    const confirm = await screen.findByRole("alertdialog", { name: "Delete the key?" });
    await user.click(within(confirm).getByRole("button", { name: "Delete" }));
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    const password = await within(sudo).findByLabelText("Password", {
      selector: "input[type=password]",
    });
    // The user is typing when the hidden confirmation dialog's exit animation
    // ends; that close must not pull focus to the trigger behind the sudo modal.
    password.focus();
    await user.keyboard("correct horse");
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(document.activeElement).toBe(password);
    await user.keyboard(" battery staple{Enter}");
    await waitFor(() => expect(done).toBe(1));
    expect(deletes).toBe(2);
    // The real close after the retry returns focus to the trigger.
    await waitFor(() => expect(trigger).toHaveFocus());
  });
});

function CancelHarness({
  request,
  dismissLabel,
}: {
  request: Promise<void>;
  dismissLabel?: string;
}) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button onClick={() => setOpen(true)}>Cancel transfer</Button>
      <SudoConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title="Cancel the transfer?"
        description="The server stays stopped."
        confirmLabel="Cancel transfer"
        pendingLabel="Canceling…"
        {...(dismissLabel !== undefined ? { dismissLabel } : {})}
        onConfirm={() => request}
      />
    </>
  );
}

describe("SudoConfirmDialog dismiss text", () => {
  it.each([
    { dismissLabel: undefined, name: "Cancel" },
    { dismissLabel: "Keep running", name: "Keep running" },
  ])("$name closes, waits while pending and returns the focus", async ({ dismissLabel, name }) => {
    serveAuthState(makeAuthState());
    let finish: () => void = () => undefined;
    const request = new Promise<void>((resolve) => {
      finish = resolve;
    });
    renderWithProviders(
      <SudoProvider>
        <CancelHarness
          request={request}
          {...(dismissLabel !== undefined ? { dismissLabel } : {})}
        />
      </SudoProvider>,
    );
    const user = userEvent.setup();
    const trigger = screen.getByRole("button", { name: "Cancel transfer" });
    const closed = () =>
      waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());

    await user.click(trigger);
    let dialog = await screen.findByRole("alertdialog");
    expect(
      within(dialog)
        .getAllByRole("button")
        .map((button) => button.textContent),
    ).toEqual([name, "Cancel transfer"]);
    await waitFor(() => expect(within(dialog).getByRole("button", { name })).toHaveFocus());
    await user.keyboard("{Enter}");
    await closed();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");
    await closed();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel transfer" }));
    await user.click(within(dialog).getByRole("button", { name }));
    await user.keyboard("{Escape}");
    expect(dialog).toBeInTheDocument();
    finish();
    await closed();
  });
});

/** Reads its text again before it says why nothing was sent. */
function StaleHarness({ send, read }: { send: () => void; read: Promise<void> }) {
  const [reading, setReading] = useState(false);
  return (
    <SudoConfirmDialog
      open
      onOpenChange={() => undefined}
      title="Send the text?"
      description="The panel sends exactly this text."
      confirmLabel="Send"
      pendingLabel="Sending…"
      confirmDisabled={reading}
      onConfirm={async () => {
        send();
        setReading(true);
        await read;
        setReading(false);
        throw new Error("stale");
      }}
    />
  );
}

describe("SudoConfirmDialog whose confirmation turns off while it waits", () => {
  // Task: TASK-0758 AC-01
  it("keeps the focus on the button, so Enter works again after the failure", async () => {
    serveAuthState(makeAuthState());
    const read = deferred();
    let sent = 0;
    renderWithProviders(
      <SudoProvider>
        <StaleHarness send={() => (sent += 1)} read={read.promise} />
      </SudoProvider>,
    );
    const user = userEvent.setup();
    const dialog = await screen.findByRole("alertdialog");
    const button = within(dialog).getByRole("button", { name: "Send" });
    button.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(button).toHaveTextContent("Sending…"));
    // jsdom leaves the focus on a disabled button, a browser does not.
    expect(button).toBeEnabled();
    expect(button).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Enter}");
    expect(sent).toBe(1);

    read.resolve();
    await within(dialog).findByRole("alert");
    expect(button).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(sent).toBe(2);
  });
});
