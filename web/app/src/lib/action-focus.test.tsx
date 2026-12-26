// Where the focus goes after an action: each case with the shared ConfirmDialog,
// as the pages use it, and once for a group without a dialog.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";
import { describe, expect, it } from "vitest";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { useFocusKeeper, useRemovalFocus, useRowRemovalFocus } from "@/lib/action-focus";
import { renderWithProviders } from "@/test/render";

function Remove({ name, removal, onRemove }: RowProps) {
  return (
    <span className="contents">
      <ConfirmDialog
        trigger={`Remove ${name}`}
        title={`Remove ${name}?`}
        description="It is gone at once."
        confirmLabel="Remove"
        pendingLabel="Removing…"
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          removal.removed(name);
          onRemove(name);
          return undefined;
        }}
      />
    </span>
  );
}

interface RowProps {
  name: string;
  removal: ReturnType<typeof useRemovalFocus>;
  onRemove: (name: string) => void;
}

/** A row whose menu opens the dialog: the dialog lives and dies with the row. */
function MenuRow({ name, removal, onRemove }: RowProps) {
  const [open, setOpen] = useState(false);
  const menu = useRef<HTMLButtonElement>(null);
  const finalFocus = useRowRemovalFocus(removal, menu);
  return (
    <>
      <button type="button" ref={menu} onClick={() => setOpen(true)} {...removal.control(name)}>
        Actions for {name}
      </button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        finalFocus={finalFocus}
        title={`Remove ${name}?`}
        description="It is gone at once."
        confirmLabel="Remove"
        pendingLabel="Removing…"
        onConfirm={async () => {
          removal.removed(name);
          onRemove(name);
          return undefined;
        }}
      />
    </>
  );
}

function List({
  names,
  menu = false,
  add = true,
}: {
  names: string[];
  menu?: boolean;
  add?: boolean;
}) {
  const [rows, setRows] = useState(names);
  const addRef = useRef<HTMLButtonElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const removal = useRemovalFocus(addRef, headingRef);
  const props = {
    removal,
    onRemove: (name: string) => setRows((current) => current.filter((row) => row !== name)),
  };
  return (
    <main>
      <h2 ref={headingRef} tabIndex={-1}>
        Keys
      </h2>
      {add && (
        <button type="button" ref={addRef}>
          Add
        </button>
      )}
      <ul>
        {rows.map((name) => (
          <li key={name}>
            {menu ? (
              <MenuRow name={name} {...props} />
            ) : (
              <span {...removal.control(name)} className="contents">
                <Remove name={name} {...props} />
              </span>
            )}
          </li>
        ))}
      </ul>
    </main>
  );
}

const button = (name: string) => screen.getByRole("button", { name });

async function remove(user: ReturnType<typeof userEvent.setup>, opener: string) {
  await user.click(button(opener));
  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("button", { name: "Remove" }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
}

describe("useRemovalFocus", () => {
  it.each([
    ["the row's own button", false, "Remove "],
    ["a menu in the row", true, "Actions for "],
  ])(
    "goes to the next row, then the previous one, then the add button (%s)",
    async (_, menu, prefix) => {
      const user = userEvent.setup();
      renderWithProviders(<List names={["a", "b", "c"]} menu={menu} />);
      await remove(user, `${prefix}b`);
      await waitFor(() => expect(button(`${prefix}c`)).toHaveFocus());
      await remove(user, `${prefix}c`);
      await waitFor(() => expect(button(`${prefix}a`)).toHaveFocus());
      await remove(user, `${prefix}a`);
      await waitFor(() => expect(button("Add")).toHaveFocus());
    },
  );

  it("forgets the removal once it is over: a later cancel returns to its own opener", async () => {
    const user = userEvent.setup();
    renderWithProviders(<List names={["a", "b", "c"]} />);
    await remove(user, "Remove a");
    await waitFor(() => expect(button("Remove b")).toHaveFocus());
    await user.click(button("Remove c"));
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(button("Remove c")).toHaveFocus());
  });

  it("goes to the heading when there is no add button", async () => {
    const user = userEvent.setup();
    renderWithProviders(<List names={["a"]} add={false} />);
    await remove(user, "Remove a");
    await waitFor(() => expect(screen.getByRole("heading", { name: "Keys" })).toHaveFocus());
  });

  it.each([
    ["the row's own button", false, "Remove b"],
    ["a menu in the row", true, "Actions for b"],
  ])("returns to the opener after a cancel (%s)", async (_, menu, opener) => {
    const user = userEvent.setup();
    renderWithProviders(<List names={["a", "b", "c"]} menu={menu} />);
    await user.click(button(opener));
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(button(opener)).toHaveFocus());
  });
});

/** `after`: what the action does to the dialog's own trigger. */
function Host({
  after,
  answer,
}: {
  after: "stays" | "disabled";
  answer: Promise<string | undefined>;
}) {
  const [done, setDone] = useState(false);
  return (
    <main>
      <h1>Server</h1>
      <ConfirmDialog
        trigger="Stop"
        triggerDisabled={done && after === "disabled"}
        title="Stop the server?"
        description="Players are disconnected."
        confirmLabel="Stop server"
        pendingLabel="Stopping…"
        onConfirm={async () => {
          const failure = await answer;
          if (failure === undefined) setDone(true);
          return failure;
        }}
      />
    </main>
  );
}

describe("ConfirmDialog keeps the focus on the page", () => {
  it("holds it on the confirm button while the request runs and when the error shows", async () => {
    const user = userEvent.setup();
    let refuse: (reason: string) => void = () => undefined;
    const answer = new Promise<string | undefined>((resolve) => {
      refuse = resolve;
    });
    renderWithProviders(<Host after="stays" answer={answer} />);
    await user.click(button("Stop"));
    await user.click(await screen.findByRole("button", { name: "Stop server" }));
    const pending = button("Stopping…");
    expect(pending).toHaveAttribute("aria-disabled", "true");
    expect(pending).toHaveFocus();
    refuse("The node is offline.");
    expect(await screen.findByRole("alert")).toHaveTextContent("The node is offline.");
    expect(button("Stop server")).toHaveFocus();
  });

  it.each([
    ["the trigger while it is still there", "stays", () => button("Stop")],
    [
      "the page's heading when the trigger is disabled",
      "disabled",
      () => screen.getByRole("heading"),
    ],
  ] as const)("goes to %s", async (_, after, target) => {
    const user = userEvent.setup();
    renderWithProviders(<Host after={after} answer={Promise.resolve(undefined)} />);
    await user.click(button("Stop"));
    await user.click(await screen.findByRole("button", { name: "Stop server" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    await waitFor(() => expect(target()).toHaveFocus());
  });
});

type State = "offline" | "blocked" | "between" | "running";
function Power({ state }: { state: State }) {
  const start = useRef<HTMLButtonElement>(null);
  const stop = useRef<HTMLButtonElement>(null);
  const keeper = useFocusKeeper(start, stop);
  return (
    <>
      <button type="button">Elsewhere</button>
      <div {...keeper}>
        {(state === "offline" || state === "blocked") && (
          <button type="button" ref={start} disabled={state === "blocked"}>
            Start
          </button>
        )}
        {(state === "running" || state === "blocked") && (
          <button type="button" ref={stop}>
            Stop
          </button>
        )}
      </div>
    </>
  );
}

describe("useFocusKeeper", () => {
  it.each(["running", "blocked"] as const)("hands the focus to the replacement (%s)", (state) => {
    const { rerender } = render(<Power state="offline" />);
    button("Start").focus();
    rerender(<Power state={state} />);
    expect(button("Stop")).toHaveFocus();
  });

  it("waits for a replacement that comes in a later render", () => {
    const { rerender } = render(<Power state="offline" />);
    button("Start").focus();
    rerender(<Power state="between" />);
    expect(document.body).toHaveFocus();
    rerender(<Power state="running" />);
    expect(button("Stop")).toHaveFocus();
  });

  it("never takes a focus the user moved, or one the group never had", () => {
    const { rerender } = render(<Power state="offline" />);
    rerender(<Power state="running" />);
    expect(document.body).toHaveFocus();
    button("Stop").focus();
    rerender(<Power state="between" />);
    button("Elsewhere").focus();
    rerender(<Power state="running" />);
    expect(button("Elsewhere")).toHaveFocus();
  });
});
