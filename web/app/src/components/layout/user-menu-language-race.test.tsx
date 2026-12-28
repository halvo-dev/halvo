// Task: TASK-0676 AC-02
// The language chosen last wins, however long the catalogs and the saves take.
import { act, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Locale } from "@/lib/i18n";
import { server as sharedServer } from "@/test/msw";

function gate() {
  let open = () => {};
  const opened = new Promise<void>((resolve) => {
    open = resolve;
  });
  return { opened, open: () => open() };
}

/** What the panel stores, and the saves in the order they arrived. */
let account: Locale;
let saves: Locale[];
let stop: () => void;

beforeEach(() => {
  account = "en";
  saves = [];
  // The setup file has loaded every catalog and listens with its own server.
  sharedServer.close();
  vi.resetModules();
});

afterEach(() => {
  stop();
  vi.doUnmock("@/locales/de/messages.po");
  vi.resetModules();
  sharedServer.listen({ onUnhandledFrame: "error" });
});

/** The app with modules of its own; German loads once `catalog` opens. */
async function start({
  catalog,
  gates = [],
  failing = 0,
}: {
  catalog?: Promise<void>;
  /** What each save waits for, in order. */
  gates?: Promise<void>[];
  /** The number of the save that fails. */
  failing?: number;
}) {
  vi.doMock("@/locales/de/messages.po", async (original) => {
    await catalog;
    return original();
  });
  const [
    { server },
    { json, onGet, onPatch, problem },
    { makeAccount },
    { renderApp, signIn },
    { i18n },
  ] = await Promise.all([
    import("@/test/msw"),
    import("@/mocks/http"),
    import("@/mocks/fixtures"),
    import("@/test/app"),
    import("@/lib/i18n"),
  ]);
  server.listen({ onUnhandledFrame: "error" });
  stop = () => server.close();
  signIn();
  server.use(
    onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    onGet("/api/client/account", () => json(makeAccount({ language: account }))),
    onPatch("/api/client/account", async ({ request }) => {
      const language = (await request.json()).language ?? "en";
      saves.push(language);
      if (saves.length === failing) return problem("internal");
      await gates[saves.length - 1];
      account = language;
      return json(makeAccount({ language }));
    }),
  );
  return { ...renderApp("/servers"), i18n };
}

const openMenu = async (user: UserEvent) =>
  user.click(await screen.findByRole("button", { name: /^User menu/ }));

/** The menu stays open after a choice. */
const choose = async (user: UserEvent, name: string) =>
  user.click(await screen.findByRole("menuitemradio", { name }));

it("English, chosen while German still loads, stays", async () => {
  const catalog = gate();
  const { user, i18n } = await start({ catalog: catalog.opened });
  await openMenu(user);
  await choose(user, "Deutsch");
  await waitFor(() => expect(saves).toEqual(["de"]));
  expect(i18n.locale).toBe("en");
  await choose(user, "English");
  await act(async () => {
    catalog.open();
    await import("@/locales/de/messages.po");
  });
  await waitFor(() => expect(saves).toEqual(["de", "en"]));
  expect(i18n.locale).toBe("en");
  expect(account).toBe("en");
});

it("a slow save does not bring back the language chosen before", async () => {
  const [first, second] = [gate(), gate()];
  const { user, i18n, queryClient } = await start({ gates: [first.opened, second.opened] });
  const stored = () => queryClient.getQueryData<{ language: string }>(["account"])?.language;
  await openMenu(user);
  await choose(user, "Deutsch");
  await waitFor(() => expect(i18n.locale).toBe("de"));
  await waitFor(() => expect(saves).toEqual(["de"]));
  await choose(user, "English");
  expect(i18n.locale).toBe("en");
  first.open();
  // The second save starts once the answer to the first is dealt with.
  await waitFor(() => expect(saves).toEqual(["de", "en"]));
  expect(stored()).toBe("en");
  second.open();
  await waitFor(() => expect(account).toBe("en"));
  expect(i18n.locale).toBe("en");
});

it("shows what the account holds when only the last of two switches fails", async () => {
  const save = gate();
  const { user, i18n } = await start({ gates: [save.opened], failing: 2 });
  await openMenu(user);
  await choose(user, "Deutsch");
  await waitFor(() => expect(saves).toEqual(["de"]));
  await choose(user, "English");
  save.open();
  await waitFor(() => expect(saves).toEqual(["de", "en"]));
  expect(account).toBe("de");
  await waitFor(() => expect(i18n.locale).toBe("de"));
});
