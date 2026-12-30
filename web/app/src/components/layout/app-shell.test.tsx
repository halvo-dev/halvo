// TASK-0600: the shell applies the navigation layout "mixed", the content width
// and the button style of the account.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useRef } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ButtonLabels, LABEL_DELAY_MS } from "@/components/layout/button-labels";
import type { Account } from "@/lib/api";
import { isNewNodeOrigin, resetNodeTrustMemory } from "@/lib/node-trust";
import { makeAccount, makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

afterEach(() => {
  window.localStorage.clear();
  vi.useRealTimers();
});

function serveAccount(preferences: Partial<Account["preferences"]>) {
  const base = makeAccount();
  server.use(
    onGet("/api/client/account", () =>
      json({ ...base, preferences: { ...base.preferences, ...preferences } }),
    ),
  );
}

const shell = () => document.querySelector<HTMLElement>("[data-navigation]");
const linkNames = (nav: HTMLElement) =>
  within(nav)
    .getAllByRole("link")
    .map((link) => link.textContent ?? "");

// Task: TASK-0600 AC-01
describe("navigation layout mixed", () => {
  it("shows the everyday pages in the bar and the admin groups in the sidebar", async () => {
    signIn();
    serveAccount({ navigation: "mixed" });
    renderApp("/servers");
    const bar = await screen.findByRole("navigation", { name: "Main" });
    const side = screen.getByRole("navigation", { name: "Admin area" });
    expect(shell()).toHaveAttribute("data-navigation", "mixed");
    expect(linkNames(bar)).toEqual(["Dashboard", "Servers", "Backups", "Audit log"]);
    for (const group of within(side).queryAllByRole("button", { expanded: false })) {
      fireEvent.click(group);
    }
    const inSidebar = linkNames(side);
    expect(inSidebar).toEqual(expect.arrayContaining(["Nodes", "Users", "Settings"]));
    expect(inSidebar.filter((name) => linkNames(bar).includes(name))).toEqual([]);
    // The keyboard order is the order on the screen: the sidebar, then the bar.
    expect(side.compareDocumentPosition(bar) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // One account menu, at the foot of the sidebar.
    expect(screen.getAllByRole("button", { name: /^User menu/ })).toHaveLength(1);
  });

  it("is the bar alone for a user without admin pages", async () => {
    signIn(makeUser({ root_admin: false }));
    serveAccount({ navigation: "mixed" });
    renderApp("/servers");
    const bar = await screen.findByRole("navigation", { name: "Main" });
    expect(shell()).toHaveAttribute("data-navigation", "top");
    expect(linkNames(bar)).toEqual(["Dashboard", "Servers"]);
    expect(screen.queryByRole("complementary", { name: "Sidebar" })).toBeNull();
    expect(screen.getAllByRole("button", { name: /^User menu/ })).toHaveLength(1);
  });
});

// Task: TASK-0704 AC-03
describe("a node that got another address", () => {
  afterEach(resetNodeTrustMemory);

  it("is noticed on every page of the shell, and no longer after it", async () => {
    const refused = (blockedURI: string) =>
      document.dispatchEvent(
        Object.assign(new Event("securitypolicyviolation"), {
          blockedURI,
          effectiveDirective: "connect-src",
        }),
      );
    signIn();
    const { unmount } = renderApp("/servers");
    await waitFor(() => expect(shell()).not.toBeNull());
    refused("https://fsn-1.example.net:8443/health/live");
    expect(isNewNodeOrigin("https://fsn-1.example.net:8443")).toBe(true);
    unmount();
    refused("https://fsn-2.example.net:8443/health/live");
    expect(isNewNodeOrigin("https://fsn-2.example.net:8443")).toBe(false);
  });
});

// Task: TASK-0600 AC-01
describe("content width", () => {
  it.each([
    [undefined, "max-w-[100rem]"],
    ["default", "max-w-[100rem]"],
    ["narrow", "max-w-[64rem]"],
    ["wide", "max-w-[120rem]"],
    ["full", undefined],
  ] as const)("%s limits the page to %s", async (width, limit) => {
    signIn();
    serveAccount(width === undefined ? {} : { content_width: width });
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    const limits = [...(document.querySelector('[data-shell="content"]')?.classList ?? [])].filter(
      (name) => name.startsWith("max-w-"),
    );
    expect(limits).toEqual(limit === undefined ? [] : [limit]);
  });
});

/** styles.css hides a label with `font-size: 0`; here the style stands on the button. */
function Harness() {
  const ref = useRef<HTMLDivElement>(null);
  return (
    <div ref={ref}>
      <button type="button" className="labelled-button" style={{ fontSize: 0 }}>
        <span aria-hidden="true">3</span> Add a node
      </button>
      <button
        type="button"
        className="labelled-button"
        style={{ fontSize: 0 }}
        aria-label="Remove entry 2"
      >
        Remove
      </button>
      <button type="button" className="labelled-button" style={{ fontSize: 14 }}>
        Save
      </button>
      <ButtonLabels shell={ref} />
    </div>
  );
}

// Task: TASK-0600 AC-01
describe("the label of a button that shows only its icon", () => {
  const label = () => document.querySelector("[data-button-label]");
  const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

  it("appears after a moment under the pointer and goes with Escape, a click or the pointer", async () => {
    vi.useFakeTimers();
    render(<Harness />);
    const add = screen.getByRole("button", { name: "Add a node" });
    fireEvent.pointerOver(add);
    expect(label()).toBeNull();
    await pass(LABEL_DELAY_MS);
    expect(label()).toHaveTextContent(/^Add a node$/);
    // Decoration for the eye: the button itself has the name.
    expect(label()).toHaveAttribute("aria-hidden", "true");
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(label()).toBeNull();

    const remove = screen.getByRole("button", { name: "Remove entry 2" });
    fireEvent.pointerOver(remove);
    await pass(LABEL_DELAY_MS);
    expect(label()).toHaveTextContent("Remove entry 2");
    fireEvent.click(remove);
    expect(label()).toBeNull();

    fireEvent.pointerOver(add);
    await pass(LABEL_DELAY_MS);
    fireEvent.pointerOver(document.querySelector("div") as HTMLElement);
    fireEvent.pointerLeave(add.parentElement as HTMLElement);
    await pass(LABEL_DELAY_MS);
    expect(label()).toBeNull();
  });

  it("goes with its button, even when the button leaves without an event", async () => {
    vi.useFakeTimers();
    render(<Harness />);
    const add = screen.getByRole("button", { name: "Add a node" });
    act(() => add.focus());
    fireEvent.pointerOver(add);
    await pass(LABEL_DELAY_MS);
    expect(label()).toHaveTextContent("Add a node");
    // What Firefox does with the focused button of a page that is left: no focusout.
    add.addEventListener("focusout", (event) => event.stopPropagation());
    add.remove();
    await pass(0);
    expect(label()).toBeNull();
  });

  it("goes with the page, even when its button stays", async () => {
    signIn();
    serveAccount({ button_style: "icon_button" });
    const { router } = renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    const button = document.createElement("button");
    button.className = "labelled-button";
    button.style.fontSize = "0";
    button.textContent = "Stays";
    shell()?.append(button);
    fireEvent.pointerOver(button);
    await waitFor(() => expect(label()).toHaveTextContent("Stays"));
    await act(() => router.navigate({ to: "/account/preferences" }));
    expect(button.isConnected).toBe(true);
    expect(label()).toBeNull();
  });

  it("never repeats a label that is on the page, and leaves touch alone", async () => {
    vi.useFakeTimers();
    render(<Harness />);
    fireEvent.pointerOver(screen.getByRole("button", { name: "Save" }));
    await pass(LABEL_DELAY_MS);
    expect(label()).toBeNull();
    const add = screen.getByRole("button", { name: "Add a node" });
    fireEvent(
      add,
      Object.assign(new Event("pointerover", { bubbles: true }), { pointerType: "touch" }),
    );
    await pass(LABEL_DELAY_MS);
    expect(label()).toBeNull();
  });
});
