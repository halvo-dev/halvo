// TASK-0180 (SPEC-0009 D25; P-AUTH-09): the stored display preferences take
// effect: the navigation layout in the app shell and the console font, size
// and scrollback in the open terminal. Unknown or out-of-range values never
// throw; they fall back to the default or are clamped to the contract range.
import { QueryClient } from "@tanstack/react-query";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { visibleEntryCount } from "@/components/layout/app-shell";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import {
  CONSOLE_FONT_STACKS,
  clampToRange,
  consoleSettingsOf,
  DEFAULT_CONSOLE_SETTINGS,
  loadShell,
  navigationLayoutOf,
  PREFERENCE_LIMITS,
  rememberedLayout,
  shellPreferencesOf,
  startPageAfterSignIn,
} from "@/features/account/applied-preferences";
import { loadConsoleFont } from "@/features/console/console-fonts";
import type { Account, Schemas } from "@/lib/api";
import { formatBytes, getUnitSystem } from "@/lib/format";
import { sessionQueryOptions } from "@/lib/session";
import {
  consoleSessionFrames,
  makeAccount,
  makeConsoleToken,
  makeServer,
  makeSession,
  makeUser,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FakeTerminal } from "@/test/fake-terminal";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

type Preferences = Schemas["AccountPreferences"];

const SERVER_ID = "srv_01jd0000000000000000000001";

function account(preferences: Partial<Preferences>): Account {
  const base = makeAccount();
  return makeAccount({ preferences: { ...base.preferences, ...preferences } });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("preference mapping", () => {
  it("maps the navigation layout and falls back to the sidebar", () => {
    expect(navigationLayoutOf({ navigation: "top" })).toBe("top");
    expect(navigationLayoutOf({ navigation: "sidebar" })).toBe("sidebar");
    expect(navigationLayoutOf({ navigation: "mixed" })).toBe("mixed");
    for (const value of ["MIXED", "TOP", "", 1, null, undefined, {}]) {
      expect(navigationLayoutOf({ navigation: value })).toBe("sidebar");
    }
    expect(navigationLayoutOf(undefined)).toBe("sidebar");
    expect(navigationLayoutOf(null)).toBe("sidebar");
    expect(navigationLayoutOf("top")).toBe("sidebar");
  });

  // Task: TASK-0600 AC-01
  it("maps content width and button style, each with its own default", () => {
    expect(
      shellPreferencesOf({ navigation: "top", content_width: "full", button_style: "icon_button" }),
    ).toEqual({ navigation: "top", contentWidth: "full", buttonStyle: "icon_button" });
    const defaults = { navigation: "sidebar", contentWidth: "default", buttonStyle: "icon" };
    for (const value of [
      undefined,
      null,
      "broken",
      {},
      { content_width: "80rem", button_style: "__proto__" },
      { content_width: 5, button_style: null },
    ]) {
      expect(shellPreferencesOf(value)).toEqual(defaults);
    }
  });

  it("maps every font option to its fixed stack and an unknown name to the system font", () => {
    for (const family of [
      "system",
      "jetbrains_mono",
      "fira_code",
      "source_code_pro",
      "ibm_plex_mono",
    ] as const) {
      expect(consoleSettingsOf({ console_font_family: family }).fontFamily).toBe(family);
      expect(CONSOLE_FONT_STACKS[family]).toMatch(/monospace$/);
    }
    // Free text never becomes a font stack, not even a quoted CSS payload.
    for (const value of [
      "Comic Sans MS",
      'x"; } body { display: none',
      "jetbrains mono",
      "__proto__",
      "toString",
      42,
    ]) {
      expect(consoleSettingsOf({ console_font_family: value }).fontFamily).toBe("system");
    }
  });

  it("clamps the font size and the scrollback to the contract ranges", () => {
    const { console_font_size: size, console_scrollback: lines } = PREFERENCE_LIMITS;
    expect(clampToRange(9, size, 14)).toBe(10);
    expect(clampToRange(99, size, 14)).toBe(24);
    expect(clampToRange(16.4, size, 14)).toBe(16);
    expect(clampToRange(-5, size, 14)).toBe(10);
    expect(clampToRange(10, size, 14)).toBe(10);
    expect(clampToRange(24, size, 14)).toBe(24);
    expect(clampToRange(1, lines, 5000)).toBe(500);
    expect(clampToRange(1_000_000, lines, 5000)).toBe(100_000);
    expect(clampToRange(12_345, lines, 5000)).toBe(12_345);
  });

  it("uses the default for a value that is not a finite number", () => {
    for (const value of [Number.NaN, Number.POSITIVE_INFINITY, "16", null, undefined, true, {}]) {
      expect(clampToRange(value, PREFERENCE_LIMITS.console_font_size, 14)).toBe(14);
    }
    expect(consoleSettingsOf(undefined)).toEqual(DEFAULT_CONSOLE_SETTINGS);
    expect(consoleSettingsOf({})).toEqual(DEFAULT_CONSOLE_SETTINGS);
    expect(consoleSettingsOf("broken")).toEqual(DEFAULT_CONSOLE_SETTINGS);
    expect(
      consoleSettingsOf({
        console_font_family: "fira_code",
        console_font_size: 300,
        console_scrollback: "lots",
      }),
    ).toEqual({ fontFamily: "fira_code", fontSize: 24, scrollback: 5000, ownFont: false });
  });

  // Task: TASK-0590 AC-02
  it("uses the own font only when it is chosen and there", () => {
    const own = (use: unknown, has: unknown) =>
      consoleSettingsOf({ use_custom_console_font: use, has_custom_console_font: has }).ownFont;
    expect(own(true, true)).toBe(true);
    expect(own(true, false)).toBe(false);
    expect(own(false, true)).toBe(false);
    expect(own("true", 1)).toBe(false);
  });
});

describe("top bar overflow", () => {
  it("shows every entry that fits and moves the rest behind More", () => {
    expect(visibleEntryCount([100, 100, 100], 308, 80, 4)).toBe(3);
    expect(visibleEntryCount([100, 100, 100], 307, 80, 4)).toBe(2);
    // 80 (More) + 4 + 100 + 4 + 100 = 288.
    expect(visibleEntryCount([100, 100, 100], 288, 80, 4)).toBe(2);
    expect(visibleEntryCount([100, 100, 100], 287, 80, 4)).toBe(1);
    expect(visibleEntryCount([100, 100, 100], 50, 80, 4)).toBe(0);
    expect(visibleEntryCount([0, 0, 0], 1, 0, 4)).toBe(0);
    expect(visibleEntryCount([], 0, 80, 4)).toBe(0);
    // Not laid out (display: none below md, or jsdom): nothing moves.
    expect(visibleEntryCount([100, 100, 100], 0, 80, 4)).toBe(3);
  });
});

describe("navigation layout", () => {
  function linksOf(nav: HTMLElement): string[] {
    return within(nav)
      .getAllByRole("link")
      .map((link) => link.textContent ?? "");
  }

  it("keeps the sidebar by default and for an unknown stored value", async () => {
    signIn();
    server.use(
      onGet("/api/client/account", () =>
        json(account({ navigation: "diagonal" as Preferences["navigation"] })),
      ),
    );
    renderApp("/servers");
    const nav = await screen.findByRole("navigation", { name: "Main" });
    await waitFor(() =>
      expect(document.querySelector("[data-navigation]")).toHaveAttribute(
        "data-navigation",
        "sidebar",
      ),
    );
    expect(linksOf(nav)).toContain("Servers");
  });

  it("renders the same entries in the top bar and switches without a reload after saving", async () => {
    signIn();
    let stored = account({ navigation: "sidebar" });
    server.use(
      onGet("/api/client/account", () => json(stored)),
      onPatch("/api/client/account", async ({ request }) => {
        const body = await request.json();
        stored = { ...stored, preferences: { ...stored.preferences, ...body.preferences } };
        return json(stored);
      }),
    );
    const { user, router } = renderApp("/account/preferences");
    const display = await screen.findByRole("region", { name: "Display" });
    const sidebar = screen.getByRole("navigation", { name: "Main" });
    // TASK-0253: the groups start closed; open them to read every entry.
    for (const group of within(sidebar).queryAllByRole("button", { expanded: false })) {
      fireEvent.click(group);
    }
    const sidebarLinks = linksOf(sidebar);
    expect(sidebarLinks.length).toBeGreaterThan(10);
    const shell = document.querySelector("[data-navigation]");
    expect(shell).toHaveAttribute("data-navigation", "sidebar");
    const navigations: string[] = [];
    const unsubscribe = router.subscribe("onBeforeLoad", (event) => {
      navigations.push(event.toLocation.href);
    });

    await user.click(within(display).getByRole("radio", { name: "Bar at the top" }));
    await user.click(
      within(screen.getByRole("region", { name: "Unsaved changes" })).getByRole("button", {
        name: "Save",
      }),
    );
    await waitFor(() => expect(shell).toHaveAttribute("data-navigation", "top"));
    unsubscribe();
    // Same shell element: no reload, no navigation.
    expect(document.querySelector("[data-navigation]")).toBe(shell);
    expect(navigations).toEqual([]);
    const nav = screen.getByRole("navigation", { name: "Main" });
    // Every entry fits into the (unmeasured) bar; below `md` the drawer from the
    // header takes over (TASK-0253), so the bar holds each entry once.
    expect(linksOf(nav)).toEqual(sidebarLinks);
    expect(within(nav).queryByRole("button", { name: "More" })).toBeNull();
    // The measuring copy is hidden from assistive technology and not focusable.
    const copy = nav.querySelector("div[aria-hidden='true']");
    expect(copy).toHaveAttribute("inert");
    expect(copy?.querySelector("a, button")).toBeNull();
  });
});

describe("navigation layout on a full load", () => {
  const HINT_KEY = "halvo.navigation.usr_01jd0000000000000000000001";

  /** Every value `data-navigation` takes, from the first render on. */
  function recordLayouts(): string[] {
    const layouts: string[] = [];
    const observer = new MutationObserver(() => {
      const value = document.querySelector("[data-navigation]")?.getAttribute("data-navigation");
      if (value != null && value !== layouts.at(-1)) layouts.push(value);
    });
    observer.observe(document.body, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["data-navigation"],
    });
    return layouts;
  }

  it("renders the account's layout on the first paint and remembers it for this browser", async () => {
    signIn();
    server.use(onGet("/api/client/account", () => json(account({ navigation: "top" }))));
    const layouts = recordLayouts();
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    await waitFor(() => expect(window.localStorage.getItem(HINT_KEY)).toBe("top"));
    expect(layouts).toEqual(["top"]);
  });

  // Task: TASK-0600 AC-02
  it("renders the account's width and button style on the first paint and remembers them", async () => {
    signIn();
    server.use(
      onGet("/api/client/account", () =>
        json(account({ content_width: "wide", button_style: "icon_button" })),
      ),
    );
    const seen: string[] = [];
    const observer = new MutationObserver(() => {
      const shell = document.querySelector<HTMLElement>("[data-navigation]");
      const value = shell && `${shell.dataset.contentWidth} ${shell.dataset.buttonStyle}`;
      if (value !== null && value !== seen.at(-1)) seen.push(value);
    });
    observer.observe(document.body, { subtree: true, childList: true, attributes: true });
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    await waitFor(() =>
      expect(window.localStorage.getItem("halvo.button-style.usr_01jd0000000000000000000001")).toBe(
        "icon_button",
      ),
    );
    observer.disconnect();
    expect(seen).toEqual(["wide icon_button"]);
    expect(window.localStorage.getItem("halvo.content-width.usr_01jd0000000000000000000001")).toBe(
      "wide",
    );
  });

  // Task: TASK-0600 AC-02
  it("uses the remembered width and button style when the account does not answer in time", async () => {
    signIn();
    window.localStorage.setItem("halvo.content-width.usr_01jd0000000000000000000001", "full");
    window.localStorage.setItem("halvo.button-style.usr_01jd0000000000000000000001", "icon_button");
    server.use(onGet("/api/client/account", () => new Promise<never>(() => {})));
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    const shell = document.querySelector("[data-navigation]");
    expect(shell).toHaveAttribute("data-content-width", "full");
    expect(shell).toHaveAttribute("data-button-style", "icon_button");
  });

  // Task: TASK-0600 AC-02
  it("forgets a remembered value once the account is back at the default", async () => {
    signIn();
    window.localStorage.setItem("halvo.content-width.usr_01jd0000000000000000000001", "full");
    window.localStorage.setItem("halvo.button-style.usr_01jd0000000000000000000001", "icon_button");
    server.use(onGet("/api/client/account", () => json(account({}))));
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    await waitFor(() =>
      expect(Object.keys(window.localStorage).filter((key) => key.startsWith("halvo."))).toEqual(
        [],
      ),
    );
  });

  // Task: TASK-0600 AC-02
  it("remembers nothing from the account of another user", async () => {
    const user = signIn(makeUser({ id: "usr_01jd0000000000000000000002" }));
    server.use(
      onGet("/api/client/account", () =>
        json(account({ navigation: "top", content_width: "wide", button_style: "icon_button" })),
      ),
    );
    window.localStorage.setItem(`halvo.content-width.${user.id}`, "narrow");
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    expect(document.querySelector("[data-navigation]")).toHaveAttribute("data-navigation", "top");
    expect(Object.keys(window.localStorage).filter((key) => key.startsWith("halvo."))).toEqual([
      `halvo.content-width.${user.id}`,
    ]);
    expect(window.localStorage.getItem(`halvo.content-width.${user.id}`)).toBe("narrow");
  });

  // Task: TASK-0600 AC-02
  it("waits for a role holder's rights before it splits the navigation", async () => {
    const user = signIn(makeUser({ root_admin: false }));
    server.use(
      onGet("/api/client/account", () =>
        json({ ...account({ navigation: "mixed" }), root_admin: false }),
      ),
      onGet("/api/client/account/admin-grants", () =>
        json({
          root: false,
          grants: [{ permission: "admin.nodes.read", scope: { all: true, node_ids: [] } }],
          auth_version: 1,
        }),
      ),
    );
    const layouts = recordLayouts();
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Admin area" });
    await waitFor(() =>
      expect(window.localStorage.getItem(`halvo.navigation.${user.id}`)).toBe("mixed"),
    );
    expect(layouts).toEqual(["mixed"]);
  });

  it("uses the remembered layout when the account does not answer in time", async () => {
    signIn();
    window.localStorage.setItem(HINT_KEY, "top");
    server.use(onGet("/api/client/account", () => new Promise<never>(() => {})));
    const layouts = recordLayouts();
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    expect(layouts).toEqual(["top"]);
  });

  it("ignores an unusable remembered value and a failed account read", async () => {
    signIn();
    window.localStorage.setItem(HINT_KEY, "diagonal");
    server.use(onGet("/api/client/account", () => problem("internal")));
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    expect(document.querySelector("[data-navigation]")).toHaveAttribute(
      "data-navigation",
      "sidebar",
    );
  });

  it("never throws when the browser storage is blocked", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    expect(rememberedLayout("usr_01jd0000000000000000000001")).toBeUndefined();
    expect(rememberedLayout(undefined)).toBeUndefined();
  });
});

// Task: TASK-0600 AC-02
describe("waiting for the shell", () => {
  const LIMIT = 1500;
  afterEach(() => vi.useRealTimers());

  /** Whether `wait` is over after `ms`. */
  async function overAfter(wait: Promise<unknown>, ms: number): Promise<boolean> {
    const state = { over: false };
    void wait.then(() => {
      state.over = true;
    });
    await vi.advanceTimersByTimeAsync(ms);
    return state.over;
  }

  function client() {
    vi.useFakeTimers();
    const queryClient = new QueryClient();
    const user = makeUser({ root_admin: false });
    queryClient.setQueryData(sessionQueryOptions.queryKey, makeSession(user));
    return queryClient;
  }

  it("waits once for rights that hang, not at every navigation", async () => {
    const never = vi.fn(() => new Promise<never>(() => {}));
    server.use(onGet("/api/client/account/admin-grants", never));
    const queryClient = client();
    queryClient.setQueryData(accountQueryOptions.queryKey, account({ navigation: "mixed" }));
    const first = loadShell(queryClient);
    expect(await overAfter(first, LIMIT - 1)).toBe(false);
    expect(await overAfter(first, 1)).toBe(true);
    expect(await overAfter(loadShell(queryClient), 0)).toBe(true);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(await overAfter(loadShell(queryClient), 0)).toBe(true);
    queryClient.clear();
  });

  it("shares one limit between the start page and the shell, for each sign-in", async () => {
    server.use(onGet("/api/client/account", () => new Promise<never>(() => {})));
    const queryClient = client();
    const start = startPageAfterSignIn(queryClient);
    expect(await overAfter(start, LIMIT - 1)).toBe(false);
    expect(await overAfter(start, 1)).toBe(true);
    expect(await start).toBe("/servers");
    expect(await overAfter(loadShell(queryClient), 0)).toBe(true);
    // A sign-in clears the cache; its first page may wait again.
    queryClient.clear();
    const next = loadShell(queryClient);
    expect(await overAfter(next, LIMIT - 1)).toBe(false);
    expect(await overAfter(next, 1)).toBe(true);
    queryClient.clear();
  });
});

// SPEC-0014 D40: an account without admin.settings.read follows the
// instance's app.units through preferences.instance_units; its own choice wins.
describe("units on a full load", () => {
  const member = makeUser({ root_admin: false, username: "member" });

  function memberAccount(preferences: Partial<Preferences>): Account {
    return { ...account(preferences), root_admin: false, username: "member" };
  }

  it("uses the instance's app.units when the account has no choice", async () => {
    signIn(member);
    server.use(
      onGet("/api/client/account", () =>
        json(memberAccount({ units: null, instance_units: "decimal" })),
      ),
    );
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    await waitFor(() => expect(getUnitSystem()).toBe("decimal"));
    expect(formatBytes(1_000_000, "en")).toBe("1 MB");
  });

  it("uses the account's choice over the instance's app.units", async () => {
    signIn(member);
    server.use(
      onGet("/api/client/account", () =>
        json(memberAccount({ units: "binary", instance_units: "decimal" })),
      ),
    );
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    await waitFor(() => expect(getUnitSystem()).toBe("binary"));
    expect(formatBytes(1_048_576, "en")).toBe("1 MiB");
  });

  it("stays binary when the panel sends no instance units", async () => {
    signIn(member);
    server.use(onGet("/api/client/account", () => json(memberAccount({ units: null }))));
    renderApp("/servers");
    await screen.findByRole("navigation", { name: "Main" });
    expect(getUnitSystem()).toBe("binary");
  });
});

describe("console preferences", () => {
  async function openConsole(preferences: Partial<Preferences>) {
    signIn();
    server.use(
      onGet("/api/client/account", () => json(account(preferences))),
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer({ runtime_state: "running" })),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
    );
    const app = renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const ws = FakeWebSocket.latest();
    act(() => {
      ws.open();
      ws.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        perms: ["console.command"],
      });
      for (const frame of consoleSessionFrames.slice(1)) ws.receive(frame);
    });
    return { ...app, ws };
  }

  function terminal(): FakeTerminal {
    const instance = FakeTerminal.instances.at(-1);
    if (instance === undefined) throw new Error("no terminal");
    return instance;
  }

  it("opens the terminal with the stored font, size and scrollback", async () => {
    await openConsole({
      console_font_family: "ibm_plex_mono",
      console_font_size: 18,
      console_scrollback: 20_000,
    });
    const output = screen.getByRole("region", { name: "Console output" });
    await waitFor(() => expect(output).toHaveAttribute("data-console-font", "ibm_plex_mono"));
    expect(terminal().options.fontFamily).toBe(CONSOLE_FONT_STACKS.ibm_plex_mono);
    expect(terminal().options.fontSize).toBe(18);
    expect(terminal().options.scrollback).toBe(20_000);
    expect(output.style.getPropertyValue("--halvo-terminal-font-size")).toBe("18px");
  });

  it("clamps out-of-range stored values and ignores an unknown font", async () => {
    await openConsole({
      console_font_family: "papyrus" as Preferences["console_font_family"],
      console_font_size: 72,
      console_scrollback: 10,
    });
    const output = screen.getByRole("region", { name: "Console output" });
    expect(output).toHaveAttribute("data-console-font", "system");
    expect(terminal().options.fontFamily).toBe(CONSOLE_FONT_STACKS.system);
    expect(terminal().options.fontSize).toBe(24);
    expect(terminal().options.scrollback).toBe(500);
  });

  it("applies a saved change live, without a new terminal or connection", async () => {
    const { queryClient, ws } = await openConsole({});
    const first = terminal();
    expect(first.options.fontSize).toBe(14);
    act(() => ws.receive({ type: "output", lines: ["before the change"] }));

    act(() => {
      queryClient.setQueryData(
        accountQueryKey,
        account({
          console_font_family: "jetbrains_mono",
          console_font_size: 20,
          console_scrollback: 50_000,
        }),
      );
    });
    const output = screen.getByRole("region", { name: "Console output" });
    await waitFor(() => expect(output).toHaveAttribute("data-console-font", "jetbrains_mono"));
    expect(first.options.fontFamily).toBe(CONSOLE_FONT_STACKS.jetbrains_mono);
    expect(first.options.fontSize).toBe(20);
    expect(first.options.scrollback).toBe(50_000);
    expect(output.style.getPropertyValue("--halvo-terminal-font-size")).toBe("20px");

    expect(FakeTerminal.instances).toEqual([first]);
    expect(first.disposed).toBe(false);
    expect(FakeWebSocket.instances).toEqual([ws]);
    expect(ws.closedByClient).toBeUndefined();
    expect(ws.readyState).toBe(FakeWebSocket.OPEN);
    expect(first.text).toContain("before the change");
  });
});

describe("console preferences from another tab", () => {
  it("applies a change another tab saved, without a new terminal or connection", async () => {
    signIn();
    let stored = account({});
    server.use(
      onGet("/api/client/account", () => json(stored)),
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer({ runtime_state: "running" })),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
    );
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
    const ws = FakeWebSocket.latest();
    act(() => ws.open());
    const first = FakeTerminal.instances.at(-1);
    expect(first?.options.fontSize).toBe(14);

    // Another tab saved new preferences and announces it (only a marker, no data).
    stored = account({ console_font_family: "fira_code", console_font_size: 12 });
    const otherTab = new BroadcastChannel("halvo.account");
    otherTab.postMessage({ type: "account-changed", from: "other-tab" });
    otherTab.close();

    const output = screen.getByRole("region", { name: "Console output" });
    await waitFor(() => expect(output).toHaveAttribute("data-console-font", "fira_code"));
    expect(first?.options.fontSize).toBe(12);
    expect(FakeTerminal.instances).toEqual([first]);
    expect(FakeWebSocket.instances).toEqual([ws]);
  });

  it("announces a saved preference to the other tabs", async () => {
    signIn();
    let stored = account({});
    server.use(
      onGet("/api/client/account", () => json(stored)),
      onPatch("/api/client/account", async ({ request }) => {
        const body = await request.json();
        stored = { ...stored, preferences: { ...stored.preferences, ...body.preferences } };
        return json(stored);
      }),
    );
    const otherTab = new BroadcastChannel("halvo.account");
    const heard: unknown[] = [];
    otherTab.onmessage = (event) => heard.push(event.data);
    try {
      const { user } = renderApp("/account/preferences");
      const display = await screen.findByRole("region", { name: "Display" });
      await user.click(within(display).getByRole("radio", { name: "Bar at the top" }));
      await user.click(
        within(screen.getByRole("region", { name: "Unsaved changes" })).getByRole("button", {
          name: "Save",
        }),
      );
      await waitFor(() => expect(heard).toHaveLength(1));
      expect(heard[0]).toMatchObject({ type: "account-changed" });
    } finally {
      otherTab.close();
    }
  });
});

describe("bundled console fonts", () => {
  it("registers the latin and latin-ext faces of one family and waits for the latin ones", async () => {
    const created: { family: string; source: string; descriptors: FontFaceDescriptors }[] = [];
    const loaded: string[] = [];
    const added: unknown[] = [];
    class StubFontFace {
      constructor(
        readonly family: string,
        readonly source: string,
        readonly descriptors: FontFaceDescriptors,
      ) {
        created.push({ family, source, descriptors });
      }
      load() {
        loaded.push(`${this.descriptors.weight} ${this.descriptors.unicodeRange?.slice(0, 11)}`);
        return Promise.resolve(this);
      }
    }
    vi.stubGlobal("FontFace", StubFontFace);
    const fonts = { add: (face: unknown) => added.push(face), delete: () => true };
    Object.defineProperty(document, "fonts", { value: fonts, configurable: true });
    try {
      await loadConsoleFont("fira_code");
      await loadConsoleFont("fira_code");
    } finally {
      Reflect.deleteProperty(document, "fonts");
    }

    expect(created).toHaveLength(4);
    expect(added).toHaveLength(4);
    for (const face of created) {
      expect(face.family).toBe("Fira Code");
      // A bundled file of this origin, never an external host or a data: URL.
      expect(face.source).toMatch(
        /^url\("\/[^":]*fira-code-latin(-ext)?-(400|700)-normal\.woff2[^":]*"\) format\("woff2"\)$/,
      );
      expect(face.descriptors.display).toBe("swap");
    }
    expect(created.map((face) => face.descriptors.weight).sort()).toEqual([
      "400",
      "400",
      "700",
      "700",
    ]);
    // Only the latin faces are loaded up front; latin-ext follows on demand.
    expect(loaded.sort()).toEqual(["400 U+0000-00FF", "700 U+0000-00FF"]);
  });

  it("resolves without the Font Loading API and for the system font", async () => {
    vi.stubGlobal("FontFace", undefined);
    await expect(loadConsoleFont("source_code_pro")).resolves.toBeUndefined();
    await expect(loadConsoleFont("system")).resolves.toBeUndefined();
  });
});
