// Audit WEB-17 (TASK-0230): the dialog stays open while its request runs, so
// Escape or Cancel cannot hide a request that continues and its error.
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";
import { describe, expect, it } from "vitest";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { renderWithProviders } from "@/test/render";

function deferred() {
  let resolve: (value: string | undefined) => void = () => undefined;
  const promise = new Promise<string | undefined>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

describe("ConfirmDialog while pending (audit WEB-17)", () => {
  it("does not close on Escape or Cancel until the request has answered", async () => {
    const user = userEvent.setup();
    const request = deferred();
    const changes: boolean[] = [];
    renderWithProviders(
      <ConfirmDialog
        trigger="Delete"
        title="Delete the server?"
        description="This cannot be undone."
        confirmLabel="Delete server"
        pendingLabel="Deleting…"
        destructive
        onConfirm={() => request.promise}
        onOpenChange={(open) => changes.push(open)}
      />,
    );
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await user.click(await screen.findByRole("button", { name: "Delete server" }));
    expect(screen.getByRole("button", { name: "Deleting…" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );

    await user.keyboard("{Escape}");
    expect(screen.getByRole("alertdialog", { name: "Delete the server?" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("alertdialog", { name: "Delete the server?" })).toBeInTheDocument();
    expect(changes).toEqual([true]);

    request.resolve("The node is offline. Try again later.");
    expect(await screen.findByRole("alert")).toHaveTextContent("The node is offline.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(changes).toEqual([true, false]);
  });
});

function ControlledHost({ onConfirm }: { onConfirm: () => Promise<string | undefined> }) {
  const [open, setOpen] = useState(false);
  const menuButton = useRef<HTMLButtonElement>(null);
  return (
    <>
      <button type="button" ref={menuButton} onClick={() => setOpen(true)}>
        Actions
      </button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        finalFocus={menuButton}
        title="Remove ada@example.com?"
        description="They lose access at once."
        confirmLabel="Remove"
        pendingLabel="Removing…"
        destructive
        onConfirm={onConfirm}
      />
    </>
  );
}

// TASK-0298: a row menu item opens the dialog (no own trigger) and the focus
// returns to the menu button, which outlives the closed menu.
describe("ConfirmDialog in controlled mode", () => {
  it("renders no trigger, opens from outside and returns the focus to the given element", async () => {
    const user = userEvent.setup();
    renderWithProviders(<ControlledHost onConfirm={async () => undefined} />);
    expect(screen.getAllByRole("button")).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Actions" }));
    expect(
      await screen.findByRole("alertdialog", { name: "Remove ada@example.com?" }),
    ).toBeVisible();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Actions" })).toHaveFocus();
  });

  it("closes after a successful confirm and keeps the error open otherwise", async () => {
    const user = userEvent.setup();
    let answer: string | undefined = "The subuser could not be removed.";
    renderWithProviders(<ControlledHost onConfirm={async () => answer} />);
    await user.click(screen.getByRole("button", { name: "Actions" }));
    await user.click(await screen.findByRole("button", { name: "Remove" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The subuser could not be removed.");
    answer = undefined;
    await user.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });
});

// An action that is itself a cancel names its dismiss button; closing, the
// pending lock and the focus stay the same.
describe("ConfirmDialog with its own dismiss text", () => {
  it("replaces Cancel, stays open while pending and returns the focus", async () => {
    const user = userEvent.setup();
    const request = deferred();
    let confirms = 0;
    renderWithProviders(
      <ConfirmDialog
        trigger="Cancel uploads"
        title="Cancel the running uploads?"
        description="3 files are not uploaded."
        confirmLabel="Cancel uploads"
        pendingLabel="Canceling…"
        dismissLabel="Keep uploading"
        onConfirm={() => {
          confirms += 1;
          return request.promise;
        }}
      />,
    );
    const trigger = screen.getByRole("button", { name: "Cancel uploads" });
    const closed = () =>
      waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());

    await user.click(trigger);
    let dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).queryByRole("button", { name: "Cancel" })).toBeNull();
    // The first focus stays on the button that changes nothing.
    await waitFor(() =>
      expect(within(dialog).getByRole("button", { name: "Keep uploading" })).toHaveFocus(),
    );
    await user.keyboard("{Enter}");
    await closed();
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");
    await closed();
    expect(trigger).toHaveFocus();
    expect(confirms).toBe(0);

    await user.click(trigger);
    dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Cancel uploads" }));
    await user.click(within(dialog).getByRole("button", { name: "Keep uploading" }));
    await user.keyboard("{Escape}");
    expect(dialog).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Canceling…" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    request.resolve(undefined);
    await closed();
    expect(confirms).toBe(1);
  });
});
