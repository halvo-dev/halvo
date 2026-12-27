// TASK-0253 AC-02/AC-03: the rendered, grouped navigation in the app shell.
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { GROUP_STATE_KEY } from "@/components/layout/nav-model";
import { activateLocale } from "@/lib/i18n";
import { makeUser } from "@/mocks/fixtures";
import { json, onGet } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

afterEach(() => window.localStorage.clear());

function serveServers() {
  server.use(onGet("/api/client/servers", () => json({ data: [], next_cursor: null })));
}

async function mainNav() {
  await screen.findByRole("link", { name: /^Servers$/ });
  return screen.getByRole("navigation", { name: "Main" });
}

const linkNames = (nav: HTMLElement) =>
  within(nav)
    .queryAllByRole("link")
    .map((link) => link.textContent?.trim());

describe("sidebar", () => {
  it("shows a user without the settings permission only the account block at the foot", async () => {
    signIn(makeUser({ root_admin: false, username: "anna.berg" }));
    serveServers();
    renderApp("/servers");
    const nav = await mainNav();
    expect(within(nav).queryByRole("link", { name: "Settings" })).toBeNull();
    const sidebar = screen.getByRole("complementary", { name: "Sidebar" });
    const account = within(sidebar).getByRole("button", { name: /^User menu/ });
    // The name contains what is shown (WCAG 2.5.3); the initials are decoration.
    await waitFor(() => expect(account).toHaveAccessibleName("User menu anna.berg User"));
    expect(account).toHaveTextContent("AB");
  });

  it("hides and comes back with the button in the header, remembered per browser", async () => {
    signIn();
    serveServers();
    const { user, unmount } = renderApp("/servers");
    await mainNav();
    const toggle = screen.getByRole("button", { name: "Sidebar" });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(toggle).toHaveFocus();
    expect(screen.queryByRole("navigation", { name: "Main" })).toBeNull();
    unmount();

    const second = renderApp("/servers");
    const again = await screen.findByRole("button", { name: "Sidebar" });
    expect(again).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("navigation", { name: "Main" })).toBeNull();
    await second.user.click(again);
    expect(screen.getByRole("navigation", { name: "Main" })).toBeInTheDocument();
  });

  it("names the area of the page in the header as plain text", async () => {
    signIn();
    serveServers();
    const { router } = renderApp("/servers");
    await mainNav();
    const context = () => document.querySelector("[data-shell=context]");
    expect(context()).toHaveTextContent("Servers");
    expect(context()?.tagName).toBe("P");
    await act(() => router.navigate({ to: "/account/security" }));
    await waitFor(() => expect(context()).toHaveTextContent("Account"));
  });
});

describe("grouped main navigation", () => {
  it("shows a user without admin grants Dashboard and Servers only, without group headings", async () => {
    signIn(makeUser({ root_admin: false }));
    serveServers();
    renderApp("/servers");
    const nav = await mainNav();
    expect(linkNames(nav)).toEqual(["Dashboard", "Servers"]);
    expect(within(nav).queryAllByRole("button")).toEqual([]);
  });

  // listNodes and the node reads ask for admin.nodes.read; a role limited to one node has it there.
  it.each([
    ["on every node", { all: true, node_ids: [] }],
    ["on a single node", { all: false, node_ids: ["node_01jd0000000000000000000001"] }],
  ])("shows Nodes to a role that may only see nodes, %s", async (_name, scope) => {
    signIn(makeUser({ root_admin: false }), [{ permission: "admin.nodes.read", scope }]);
    serveServers();
    renderApp("/servers");
    const nav = await mainNav();
    expect(await within(nav).findByRole("link", { name: "Nodes" })).toHaveAttribute(
      "href",
      "/admin/nodes",
    );
  });

  it("groups the admin pages under disclosure buttons; Access and System start folded", async () => {
    signIn();
    serveServers();
    const { user, unmount } = renderApp("/servers");
    const nav = await mainNav();
    const headings = within(nav).getAllByRole("button");
    expect(headings).toHaveLength(4);
    for (const [index, name] of ["Infrastructure", "Management", "Access", /^System/].entries()) {
      expect(headings[index]).toHaveAccessibleName(name);
    }
    expect(headings.map((heading) => heading.getAttribute("aria-expanded"))).toEqual([
      "true",
      "true",
      "false",
      "false",
    ]);
    // Settings sits at the foot, after the folded groups.
    expect(linkNames(nav)).toEqual([
      "Dashboard",
      "Servers",
      "Backups",
      "Audit log",
      "Nodes",
      "Databases",
      "Mounts",
      "All servers",
      "Users",
      "Roles",
      "Eggs",
      "Transfers",
      "Settings",
    ]);

    const access = within(nav).getByRole("button", { name: "Access" });
    access.focus();
    await user.keyboard("{Enter}");
    expect(access).toHaveAttribute("aria-expanded", "true");
    const list = await within(nav).findByRole("list", { name: "Access" });
    const panel = document.getElementById(access.getAttribute("aria-controls") ?? "");
    expect(panel).toContainElement(list);
    expect(linkNames(list)).toEqual(["Application API keys", "Sign-in providers", "Webhooks"]);
    unmount();

    // On a page of a folded group, that group is open and the other stays folded.
    window.localStorage.clear();
    renderApp("/admin/webhooks");
    const admin = await mainNav();
    const open = within(admin)
      .getAllByRole("button", { expanded: true })
      .map((button) => button.getAttribute("data-nav-group"));
    expect(open).toEqual(["infrastructure", "management", "access"]);
  });

  it("stores what the user opens and closes and keeps it on the next load", async () => {
    signIn();
    serveServers();
    const { user, unmount } = renderApp("/servers");
    const nav = await mainNav();
    const access = within(nav).getByRole("button", { name: "Access" });
    access.focus();
    await user.keyboard("{Enter}");
    expect(JSON.parse(window.localStorage.getItem(GROUP_STATE_KEY) ?? "{}")).toEqual({
      access: true,
    });
    unmount();

    const second = renderApp("/servers");
    const again = await mainNav();
    const reopened = within(again).getByRole("button", { name: "Access" });
    expect(reopened).toHaveAttribute("aria-expanded", "true");
    expect(within(again).getByRole("link", { name: "Webhooks" })).toBeInTheDocument();
    reopened.focus();
    await second.user.keyboard("{Enter}");
    await waitFor(() => expect(within(again).queryByRole("link", { name: "Webhooks" })).toBeNull());
    expect(JSON.parse(window.localStorage.getItem(GROUP_STATE_KEY) ?? "{}")).toEqual({
      access: false,
    });
  });

  it("opens the group of the current page, even when it was closed", async () => {
    window.localStorage.setItem(GROUP_STATE_KEY, JSON.stringify({ infrastructure: false }));
    signIn();
    serveServers();
    const { router } = renderApp("/servers");
    const nav = await mainNav();
    const infrastructure = within(nav).getByRole("button", { name: "Infrastructure" });
    expect(infrastructure).toHaveAttribute("aria-expanded", "false");
    await act(() => router.navigate({ to: "/admin/nodes" }));
    await waitFor(() => expect(infrastructure).toHaveAttribute("aria-expanded", "true"));
    expect(within(nav).getByRole("link", { name: "Nodes" })).toHaveAttribute(
      "aria-current",
      "page",
    );
  });
});

// Task: TASK-0602 AC-02
it("the drawer is swiped away to the side it came from", async () => {
  signIn(makeUser());
  serveServers();
  const { user } = renderApp("/servers");
  await user.click(await screen.findByRole("button", { name: "Open navigation" }));
  const drawer = await screen.findByRole("dialog", { name: "Navigation" });
  expect(drawer).toHaveAttribute("data-swipe-direction", "left");
  await act(() => activateLocale("ar"));
  expect(drawer).toHaveAttribute("data-swipe-direction", "right");
  await act(() => activateLocale("en"));
});
