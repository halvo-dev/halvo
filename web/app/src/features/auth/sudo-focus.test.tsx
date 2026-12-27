// Task: TASK-0689 AC-01, AC-02
// The sudo dialog opens on Cancel while the sign-in methods load. The password
// field takes the focus over, whenever the methods arrive, unless the user has
// moved it.
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { Button } from "@/components/ui/button";
import { SudoProvider, useSudo } from "@/features/auth/sudo";
import { json, onGet } from "@/mocks/http";
import { makeAuthState, makeMfaStatus, serveAuthState } from "@/test/auth";
import { server } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

function Opener() {
  const sudo = useSudo();
  return <Button onClick={() => void sudo.ensure()}>Open</Button>;
}

/** Opens the dialog; the methods arrive once `methods` settles. */
async function openDialog(methods: Promise<void> = Promise.resolve()) {
  serveAuthState(makeAuthState());
  server.use(
    onGet("/api/client/account/mfa", async () => {
      await methods;
      return json(makeMfaStatus({ recovery_codes_remaining: 8 }));
    }),
    onGet("/api/client/account/identities", () => json({ data: [] })),
  );
  renderWithProviders(
    <SudoProvider>
      <Opener />
    </SudoProvider>,
  );
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Open" }));
  const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
  return {
    user,
    cancel: within(dialog).getByRole("button", { name: "Cancel" }),
    findPassword: () =>
      within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
    recovery: () => within(dialog).getByRole("radio", { name: "Recovery code" }),
  };
}

/** Holds the next frame, in which the dialog places its first focus. */
function holdFrames() {
  const frames: FrameRequestCallback[] = [];
  vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => frames.push(callback));
  return () =>
    act(async () => {
      for (const frame of frames.splice(0)) frame(performance.now());
    });
}

it("moves to the field when the methods arrive before the dialog has placed the focus", async () => {
  const nextFrame = holdFrames();
  const { findPassword } = await openDialog();
  const password = await findPassword();
  expect(password).not.toHaveFocus();
  await nextFrame();
  await waitFor(() => expect(password).toHaveFocus());
});

it("moves from Cancel to the field when the methods arrive later", async () => {
  let arrive = () => {};
  const { cancel, findPassword } = await openDialog(
    new Promise((resolve) => {
      arrive = resolve;
    }),
  );
  await waitFor(() => expect(cancel).toHaveFocus());
  arrive();
  const password = await findPassword();
  await waitFor(() => expect(password).toHaveFocus());
});

it("leaves the focus on another method that the user has moved it to", async () => {
  holdFrames();
  const { findPassword, recovery } = await openDialog();
  const password = await findPassword();
  // Without a key or a click, as a screen reader does it.
  act(() => recovery().focus());
  expect(recovery()).toHaveFocus();
  expect(password).not.toHaveFocus();
});

it("leaves the focus where it is once the user has pressed a key", async () => {
  let arrive = () => {};
  const { user, cancel, findPassword } = await openDialog(
    new Promise((resolve) => {
      arrive = resolve;
    }),
  );
  await waitFor(() => expect(cancel).toHaveFocus());
  await user.keyboard("{Shift}");
  arrive();
  await findPassword();
  expect(cancel).toHaveFocus();
});
