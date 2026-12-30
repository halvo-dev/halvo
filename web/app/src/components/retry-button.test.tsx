// TASK-0760: "Try again" of a failed load, from the press to the content. The
// pages are in features/try-again.test.tsx, a real browser in
// e2e/try-again.mock.spec.ts.
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState, useSyncExternalStore } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { LoadError } from "@/components/load-error";
import { ConnectionTrustHint } from "@/components/node-trust-hint";
import type { ConnectionState } from "@/lib/ws";
import { renderWithProviders } from "@/test/render";

/** A read whose every try the test answers itself. */
function source() {
  const open: ((answer: string | Error) => void)[] = [];
  return {
    tries: 0,
    read() {
      this.tries += 1;
      return new Promise<string>((resolve, reject) => {
        open.push((answer) => (answer instanceof Error ? reject(answer) : resolve(answer)));
      });
    },
    async answer(answer: string | Error) {
      await waitFor(() => expect(open).not.toHaveLength(0));
      await act(async () => open.shift()?.(answer));
    },
  };
}

type Source = ReturnType<typeof source>;
const refusal = () => new Error("refused");

const useSource = (from: Source, name = "source") =>
  useQuery({ queryKey: [name], queryFn: () => from.read() });

/** A page as most are: placeholder, message or content in one place. */
function Page({
  from,
  content = (text) => (
    <section>
      <h2>{text}</h2>
    </section>
  ),
}: {
  from: Source;
  content?: (text: string) => ReactNode;
}) {
  const query = useSource(from);
  if (query.isPending) return <div aria-busy="true">Placeholder</div>;
  if (query.isError) return <LoadError title="Failed" onRetry={() => query.refetch()} />;
  return content(query.data);
}

/** A second read of the page. */
function Other({ from }: { from: Source }) {
  const query = useSource(from, "other");
  return <p>{query.isError ? "Other failed" : "Other"}</p>;
}

/** Content that needs a read of its own. */
function Part({ from, text }: { from: Source; text: string }) {
  const query = useSource(from, "part");
  if (query.data === undefined) return <div aria-busy="true">Placeholder</div>;
  return <h2>{`${text} ${query.data}`}</h2>;
}

/** A form field whose options come from the read. */
function Field({ from }: { from: Source }) {
  const query = useSource(from);
  return (
    <div>
      <label htmlFor="node">Node</label>
      <select id="node" disabled={query.data === undefined}>
        <option>{query.data}</option>
      </select>
      <p>Only online nodes.</p>
      {query.isError && <LoadError compact title="Failed" onRetry={() => void query.refetch()} />}
    </div>
  );
}

/** The message stands above what was loaded before. */
function Stale({ from }: { from: Source }) {
  const query = useSource(from);
  return (
    <div>
      {query.isError && <LoadError title="Failed" onRetry={() => query.refetch()} />}
      <table>
        <tbody />
      </table>
    </div>
  );
}

/** A load outside the query client. */
function Outside({ load, by }: { load: () => Promise<boolean>; by: string }) {
  const [state, setState] = useState<"failed" | "retrying" | "loaded">("failed");
  if (state === "loaded") return <h2>Loaded</h2>;
  const run = async () => {
    if (by === "retrying") setState("retrying");
    setState((await load()) ? "loaded" : "failed");
  };
  return (
    <LoadError
      title="Failed"
      onRetry={by === "promise" ? run : () => void run()}
      retrying={state === "retrying"}
    />
  );
}

/** Tells a console what the test says about its connection. */
class Socket {
  #changed = () => {};
  constructor(public connection: ConnectionState) {}
  subscribe = (changed: () => void) => {
    this.#changed = changed;
    return () => {};
  };
  become(next: ConnectionState) {
    this.connection = next;
    this.#changed();
  }
}

function Console({ socket, onRetry }: { socket: Socket; onRetry: () => void }) {
  const connection = useSyncExternalStore(socket.subscribe, () => socket.connection);
  return (
    <section>
      <ConnectionTrustHint connection={connection} onRetry={onRetry} />
      <h2>Console</h2>
    </section>
  );
}

function Reload({ name = "source" }: { name?: string }) {
  const queryClient = useQueryClient();
  return (
    <button type="button" onClick={() => void queryClient.invalidateQueries({ queryKey: [name] })}>
      Reload
    </button>
  );
}

/** Renders `page` below an h1 and lets its first load fail. */
async function failed(from: Source, page: ReactNode) {
  const user = userEvent.setup();
  renderWithProviders(
    <main>
      <h1>Page</h1>
      {page}
    </main>,
  );
  await from.answer(refusal());
  const button = await screen.findByRole("button", { name: "Try again" });
  return { user, button };
}

async function pressed(from: Source, page: ReactNode) {
  const { user, button } = await failed(from, page);
  button.focus();
  await user.keyboard("{Enter}");
  expect(button).toHaveTextContent("Trying again…");
  return { user, button };
}

/** The focus moves two frames after the change, if at all. */
const frames = () =>
  act(async () => {
    for (let frame = 0; frame < 4; frame += 1) await new Promise(requestAnimationFrame);
  });

afterEach(() => vi.restoreAllMocks());

describe("while the next try runs", () => {
  // Task: TASK-0760 AC-01
  it("the message stays, says that it waits, ignores a second press and keeps the focus", async () => {
    const from = source();
    const { user, button } = await pressed(from, <Page from={from} />);
    expect(screen.getByRole("alert")).toHaveTextContent("Failed");
    expect(screen.queryByText("Placeholder")).toBeNull();
    expect(button).toHaveAttribute("aria-busy", "true");
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toBeEnabled();
    await user.keyboard("{Enter}");
    await user.click(button);
    expect(from.tries).toBe(2);

    await from.answer(refusal());
    await waitFor(() => expect(button).toHaveTextContent("Try again"));
    expect(button).toHaveAttribute("aria-busy", "false");
    expect(button).toHaveAttribute("aria-disabled", "false");
    expect(button).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(from.tries).toBe(3);
  });

  // Task: TASK-0760 AC-01
  it("waits only for the reads that the press started", async () => {
    const [from, other] = [source(), source()];
    const { user, button } = await failed(
      from,
      <>
        <Page from={from} />
        <Other from={other} />
        <Reload name="other" />
      </>,
    );
    await other.answer(refusal());
    await screen.findByText("Other failed");
    await user.click(screen.getByRole("button", { name: "Reload" }));
    expect(other.tries).toBe(2);
    await user.click(button);
    expect(button).toHaveTextContent("Trying again…");
    await from.answer(refusal());
    await waitFor(() => expect(button).toHaveTextContent("Try again"));
  });

  // Task: TASK-0760 AC-01
  it.each(["promise", "retrying"])("a load outside the query client tells it by %s", async (by) => {
    let answer = () => {};
    let tries = 0;
    const load = async () => {
      tries += 1;
      await new Promise<void>((resolve) => {
        answer = resolve;
      });
      return tries > 1;
    };
    const user = userEvent.setup();
    renderWithProviders(<Outside load={load} by={by} />);
    const button = screen.getByRole("button", { name: "Try again" });
    button.focus();
    await user.keyboard("{Enter}{Enter}");
    expect(tries).toBe(1);
    expect(button).toHaveTextContent("Trying again…");
    await act(async () => answer());
    await waitFor(() => expect(button).toHaveTextContent("Try again"));
    expect(button).toHaveFocus();
    await user.keyboard("{Enter}");
    await act(async () => answer());
    await waitFor(() => expect(screen.getByRole("heading", { name: "Loaded" })).toHaveFocus());
  });
});

describe("when the try succeeds", () => {
  // Task: TASK-0760 AC-01
  it("focuses the first heading of the content", async () => {
    const from = source();
    await pressed(from, <Page from={from} />);
    await from.answer("Servers");
    await waitFor(() => expect(screen.getByRole("heading", { name: "Servers" })).toHaveFocus());
  });

  // Task: TASK-0760 AC-01
  it("focuses the region itself when it has no heading, not a status line before it", async () => {
    const from = source();
    await pressed(
      from,
      <Page
        from={from}
        content={(text) => (
          <>
            <p role="status">1 entry</p>
            <ul>
              <li>{text}</li>
            </ul>
          </>
        )}
      />,
    );
    await from.answer("lobby");
    await waitFor(() => expect(screen.getByRole("list")).toHaveFocus());
  });

  // Task: TASK-0760 AC-01
  it("focuses the region of a table, not the heading of a box after it", async () => {
    const from = source();
    await pressed(
      from,
      <Page
        from={from}
        content={(text) => (
          <>
            <div aria-live="polite" />
            <div data-testid="list">
              <table>
                <tbody />
              </table>
            </div>
            <aside>
              <h2>{text}</h2>
            </aside>
          </>
        )}
      />,
    );
    await from.answer("Recent activity");
    await waitFor(() => expect(screen.getByTestId("list")).toHaveFocus());
  });

  // Task: TASK-0760 AC-01
  it("waits for the content while its next part still loads", async () => {
    const [from, next] = [source(), source()];
    await pressed(from, <Page from={from} content={(text) => <Part from={next} text={text} />} />);
    await from.answer("Two");
    expect(await screen.findByText("Placeholder")).toBeVisible();
    expect(document.body).toHaveFocus();
    await next.answer("parts");
    await waitFor(() => expect(screen.getByRole("heading", { name: "Two parts" })).toHaveFocus());
  });

  // Task: TASK-0760 AC-01
  it("goes back to the field that the message stood under", async () => {
    const from = source();
    await pressed(from, <Field from={from} />);
    await from.answer("node-1");
    await waitFor(() => expect(screen.getByLabelText("Node")).toHaveFocus());
  });

  // Task: TASK-0760 AC-01
  it("goes to what follows a message that stood above older content", async () => {
    const from = source();
    await pressed(from, <Stale from={from} />);
    await from.answer("fresh");
    await waitFor(() => expect(screen.getByRole("table")).toHaveFocus());
  });

  // Task: TASK-0760 AC-01
  it.each([
    ["scrolls to content below the sticky header", 40, true],
    ["scrolls to content below the screen", 5000, true],
    ["does not scroll for content that is in view", 200, false],
  ])("%s", async (_name, top, scrolls) => {
    const scroll = vi.fn();
    // jsdom has no layout and no scrollIntoView.
    Object.assign(Element.prototype, { scrollIntoView: scroll });
    document.documentElement.style.scrollPaddingTop = "68px";
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
      DOMRect.fromRect({ y: top, width: 100, height: 20 }),
    );
    try {
      const from = source();
      await pressed(from, <Page from={from} />);
      await from.answer("Servers");
      await waitFor(() => expect(screen.getByRole("heading", { name: "Servers" })).toHaveFocus());
      expect(scroll).toHaveBeenCalledTimes(scrolls ? 1 : 0);
    } finally {
      Reflect.deleteProperty(Element.prototype, "scrollIntoView");
      document.documentElement.style.scrollPaddingTop = "";
    }
  });

  // Task: TASK-0760 AC-01
  it("leaves the focus where the user moved it meanwhile", async () => {
    const from = source();
    const { user } = await pressed(
      from,
      <>
        <Page from={from} />
        <input aria-label="Search" />
      </>,
    );
    await user.tab();
    expect(screen.getByLabelText("Search")).toHaveFocus();
    await from.answer("Servers");
    expect(await screen.findByRole("heading", { name: "Servers" })).toBeVisible();
    await frames();
    expect(screen.getByLabelText("Search")).toHaveFocus();
  });
});

describe("a console that cannot reach its node", () => {
  const untrusted: ConnectionState = {
    kind: "closed",
    untrustedNode: { origin: "https://node-1.example.com:8443" },
  };

  /** The console after a press of "Try again", state by state. */
  function renderConsole() {
    const onRetry = vi.fn();
    const socket = new Socket(untrusted);
    renderWithProviders(<Console socket={socket} onRetry={onRetry} />);
    return { onRetry, become: (next: ConnectionState) => act(() => socket.become(next)) };
  }

  // Task: TASK-0760 AC-01
  it("keeps the hint while it connects and hands the focus over once it is open", async () => {
    const user = userEvent.setup();
    const { onRetry, become } = renderConsole();
    const button = screen.getByRole("button", { name: "Try again" });
    button.focus();
    await user.keyboard("{Enter}");
    // The socket tries twice before the browser is blamed again.
    for (const next of ["connecting", "reconnecting", "connecting"] as const) {
      become(next === "connecting" ? { kind: next } : { kind: next, inMs: 1000 });
      expect(button).toHaveTextContent("Trying again…");
      expect(button).toHaveFocus();
    }
    await user.keyboard("{Enter}");
    expect(onRetry).toHaveBeenCalledTimes(1);
    become(untrusted);
    expect(button).toHaveTextContent("Try again");
    expect(button).toHaveFocus();

    await user.keyboard("{Enter}");
    become({ kind: "connecting" });
    become({ kind: "open" });
    expect(button).not.toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("heading", { name: "Console" })).toHaveFocus());
  });

  // Task: TASK-0760 AC-01
  it.each<ConnectionState>([
    { kind: "reconnecting", inMs: 1000, nodeAnswered: true },
    { kind: "reconnecting", inMs: 1000, cause: new Error("offline") },
    { kind: "closed", closeCode: 4403 },
  ])("drops the hint when something else is wrong: %j", async (next) => {
    const user = userEvent.setup();
    const { become } = renderConsole();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    become(next);
    expect(screen.queryByRole("alert")).toBeNull();
    become({ kind: "connecting" });
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("a reload in the background", () => {
  // Task: TASK-0760 AC-02
  it("keeps the message, its button and the focus when it fails", async () => {
    const from = source();
    const { user, button } = await failed(
      from,
      <>
        <Page from={from} />
        <Reload />
      </>,
    );
    await user.click(screen.getByRole("button", { name: "Reload" }));
    button.focus();
    await waitFor(() => expect(from.tries).toBe(2));
    expect(button).toHaveTextContent("Try again");
    expect(button).toHaveFocus();
    await from.answer(refusal());
    expect(screen.getByRole("button", { name: "Try again" })).toBe(button);
    expect(button).toHaveFocus();
  });

  // Task: TASK-0760 AC-02
  it.each([
    ["without a press before", false],
    ["after a press that failed", true],
  ])("moves no focus when it succeeds, %s", async (_name, press) => {
    const from = source();
    const { user, button } = await failed(
      from,
      <>
        <Page from={from} />
        <Reload />
      </>,
    );
    if (press) {
      await user.click(button);
      await from.answer(refusal());
      await waitFor(() => expect(button).toHaveTextContent("Try again"));
    }
    await user.click(screen.getByRole("button", { name: "Reload" }));
    button.focus();
    const moved = vi.spyOn(HTMLElement.prototype, "focus");
    await from.answer("Servers");
    expect(await screen.findByRole("heading", { name: "Servers" })).toBeVisible();
    await frames();
    expect(moved).not.toHaveBeenCalled();
  });
});
