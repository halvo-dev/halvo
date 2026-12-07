// TASK-0253 AC-02/AC-03: the rendered, grouped navigation in the app shell.
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { GROUP_STATE_KEY } from "@/components/layout/nav-model";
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

describe("grouped main navigation", () => {
  it("shows a user without admin grants Dashboard and Servers only, without group headings", async () => {
    signIn(makeUser({ root_admin: false }));
    serveServers();
    renderApp("/servers");
    const nav = await mainNav();
    expect(linkNames(nav)).toEqual(["Dashboard", "Servers"]);
    expect(within(nav).queryAllByRole("button")).toEqual([]);
  });

  it("groups the admin pages under disclosure buttons, closed except the current page's", async () => {
    signIn();
    serveServers();
    const { user, unmount } = renderApp("/servers");
    const nav = await mainNav();
    const headings = within(nav).getAllByRole("button");
    expect(headings).toHaveLength(4);
    for (const [index, name] of [
      "Servers & games",
      "Infrastructure",
      "Access",
      /^System/,
    ].entries()) {
      expect(headings[index]).toHaveAccessibleName(name);
    }
    for (const heading of headings) {
      // Base UI names the panel in aria-controls only while it is open (and in the DOM).
      expect(heading).toHaveAttribute("aria-expanded", "false");
    }
    // Closed: only the two everyday entries are links.
    expect(linkNames(nav)).toEqual(["Dashboard", "Servers"]);

    const access = within(nav).getByRole("button", { name: "Access" });
    access.focus();
    await user.keyboard("{Enter}");
    expect(access).toHaveAttribute("aria-expanded", "true");
    const list = await within(nav).findByRole("list", { name: "Access" });
    const panel = document.getElementById(access.getAttribute("aria-controls") ?? "");
    expect(panel).toContainElement(list);
    expect(linkNames(list)).toEqual([
      "Users",
      "Roles",
      "Application API keys",
      "Sign-in providers",
      "Webhooks",
    ]);
    unmount();

    // On a page of a group, that group is open and the others stay closed.
    window.localStorage.clear();
    renderApp("/admin/nodes");
    const admin = await mainNav();
    const open = within(admin)
      .getAllByRole("button", { expanded: true })
      .map((button) => button.getAttribute("data-nav-group"));
    expect(open).toEqual(["infrastructure"]);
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
    expect(within(again).getByRole("link", { name: "Roles" })).toBeInTheDocument();
    reopened.focus();
    await second.user.keyboard("{Enter}");
    await waitFor(() => expect(within(again).queryByRole("link", { name: "Roles" })).toBeNull());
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
