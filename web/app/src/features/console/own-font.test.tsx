// Task: TASK-0590 AC-02. The terminal uses the account's uploaded font: from
// the panel's own API, through `FontFace`, only while the account uses it, and
// with the font of the list when it cannot be read or is slow.

import { I18nProvider } from "@lingui/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { accountQueryKey } from "@/features/account/account-queries";
import {
  CONSOLE_FONT_STACKS,
  consoleFontQueryKey,
  useAccountChangeSync,
} from "@/features/account/applied-preferences";
import { OWN_FONT_WAIT_MS, TerminalView } from "@/features/console/terminal-view";
import type { Account } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { makeAccount } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { FakeFitAddon, FakeTerminal } from "@/test/fake-terminal";
import { server } from "@/test/msw";

const OWN = /^"Halvo Own Console Font \d+", (.*)$/;

/** Fonts whose first byte is 0 cannot be read. */
class StubFontFace {
  constructor(
    readonly family: string,
    readonly source: string | ArrayBuffer,
  ) {}
  load(): Promise<this> {
    const readable = typeof this.source === "string" || new Uint8Array(this.source)[0] !== 0;
    return readable ? Promise.resolve(this) : Promise.reject(new DOMException("", "SyntaxError"));
  }
}
let onPage: StubFontFace[] = [];
/** The first byte of every own font on the page. */
const ownFonts = () =>
  onPage.flatMap(({ source }) =>
    typeof source === "string" ? [] : [new Uint8Array(source)[0] ?? -1],
  );

beforeEach(() => {
  onPage = [];
  vi.stubGlobal("FontFace", StubFontFace);
  Object.defineProperty(document, "fonts", {
    configurable: true,
    value: {
      add: (face: StubFontFace) => onPage.push(face),
      delete: (face: StubFontFace) => {
        onPage = onPage.filter((other) => other !== face);
        return true;
      },
    },
  });
});
afterEach(() => {
  // The view takes its font off the page before the page's fonts go.
  cleanup();
  Reflect.deleteProperty(document, "fonts");
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function account(preferences: Partial<Account["preferences"]> = {}): Account {
  const base = makeAccount();
  return makeAccount({
    preferences: {
      ...base.preferences,
      console_font_family: "fira_code",
      has_custom_console_font: true,
      use_custom_console_font: true,
      ...preferences,
    },
  });
}

/** Serves `bytes` (the first one tells the fonts apart) and counts the reads. */
function serveFont(answer: () => Response | Promise<Response>) {
  const reads = vi.fn(answer);
  server.use(onGet("/api/client/account/console-font", () => reads() as Promise<never>));
  return reads;
}
const file = (first: number) =>
  new Response(new Uint8Array([first, 1, 2, 3]), { headers: { "Content-Type": "font/ttf" } });

/** A font that is on its way until `arrive`. */
function slowFont() {
  let arrive = (_answer: Response) => {};
  const answer = new Promise<Response>((resolve) => {
    arrive = resolve;
  });
  serveFont(() => answer);
  return (response: Response) => arrive(response);
}

const onReady = () => undefined;
function View({ reading }: { reading: boolean }) {
  useAccountChangeSync();
  return <TerminalView label="Console output" onReady={onReady} reading={reading} />;
}

function open(stored: Account, { reading = false } = {}) {
  activateLocale("en");
  server.use(onGet("/api/client/account", () => json(stored)));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(accountQueryKey, stored);
  const ui = (now: boolean) => (
    <I18nProvider i18n={i18n}>
      <QueryClientProvider client={queryClient}>
        <View reading={now} />
      </QueryClientProvider>
    </I18nProvider>
  );
  const { rerender, unmount } = render(ui(reading));
  return { queryClient, unmount, read: (now: boolean) => rerender(ui(now)) };
}

const output = () => screen.getByRole("region", { name: "Console output" });
const shown = () => output().getAttribute("data-console-font");
const terminalFont = () => String(FakeTerminal.instances.at(-1)?.options.fontFamily);

describe("the own console font", () => {
  it("goes before the font of the list, in the terminal and in its style sheet", async () => {
    serveFont(() => file(1));
    const fit = vi.spyOn(FakeFitAddon.prototype, "fit");
    const { unmount } = open(account());
    const before = fit.mock.calls.length;
    await waitFor(() => expect(shown()).toBe("own"));
    expect(terminalFont().match(OWN)?.[1]).toBe(CONSOLE_FONT_STACKS.fira_code);
    expect(output().style.getPropertyValue("--halvo-terminal-own-font")).toBe(terminalFont());
    // xterm measured its cell again.
    expect(fit.mock.calls.length).toBe(before + 1);
    expect(ownFonts()).toEqual([1]);
    unmount();
    expect(ownFonts()).toEqual([]);
  });

  it.each([
    ["does not use it", { use_custom_console_font: false }],
    ["has none", { has_custom_console_font: false }],
  ])("is not read for an account that %s", async (_, preferences) => {
    const reads = serveFont(() => file(1));
    open(account(preferences));
    await waitFor(() => expect(shown()).toBe("fira_code"));
    expect(reads).not.toHaveBeenCalled();
  });

  it.each([
    ["the panel has none", () => problem("not_found")],
    ["the panel fails", () => problem("internal")],
    ["the connection fails", () => Response.error()],
    ["the browser cannot read it", () => file(0)],
  ])("leaves the font of the list when %s", async (_, answer) => {
    serveFont(answer);
    open(account());
    await waitFor(() => expect(shown()).toBe("fira_code"));
    expect(terminalFont()).toBe(CONSOLE_FONT_STACKS.fira_code);
    expect(ownFonts()).toEqual([]);
  });

  it("does not change the rows under a reader when it comes late", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const arrive = slowFont();
    const { queryClient, read } = open(account(), { reading: true });
    expect(shown()).toBe("system");
    await act(() => vi.advanceTimersByTimeAsync(OWN_FONT_WAIT_MS));
    vi.useRealTimers();
    await waitFor(() => expect(shown()).toBe("fira_code"));
    arrive(file(1));
    await waitFor(() => expect(queryClient.getQueryData(consoleFontQueryKey)).toBeDefined());
    await act(async () => undefined);
    expect(shown()).toBe("fira_code");
    // Back at the newest line.
    read(false);
    await waitFor(() => expect(shown()).toBe("own"));
  });

  it("follows a replacement and a removal in another tab", async () => {
    const answer = { first: 1 };
    const reads = serveFont(() => file(answer.first));
    open(account());
    await waitFor(() => expect(shown()).toBe("own"));
    const first = terminalFont();

    const otherTab = new BroadcastChannel("halvo.account");
    try {
      answer.first = 2;
      otherTab.postMessage({ type: "account-changed", from: "other-tab", font: true });
      await waitFor(() => expect(ownFonts()).toEqual([2]));
      expect(shown()).toBe("own");
      expect(terminalFont()).toMatch(OWN);
      expect(terminalFont()).not.toBe(first);
      expect(reads).toHaveBeenCalledTimes(2);

      server.use(
        onGet("/api/client/account", () =>
          json(account({ has_custom_console_font: false, use_custom_console_font: false })),
        ),
      );
      otherTab.postMessage({ type: "account-changed", from: "other-tab", font: true });
      await waitFor(() => expect(shown()).toBe("fira_code"));
      expect(ownFonts()).toEqual([]);
    } finally {
      otherTab.close();
    }
  });

  it("is not read again for another change of the account", async () => {
    const reads = serveFont(() => file(1));
    const { queryClient } = open(account());
    await waitFor(() => expect(shown()).toBe("own"));
    server.use(onGet("/api/client/account", () => json(account({ console_font_size: 20 }))));
    const otherTab = new BroadcastChannel("halvo.account");
    otherTab.postMessage({ type: "account-changed", from: "other-tab", font: false });
    otherTab.close();
    await waitFor(() =>
      expect(
        queryClient.getQueryData<Account>(accountQueryKey)?.preferences.console_font_size,
      ).toBe(20),
    );
    expect(reads).toHaveBeenCalledTimes(1);
    expect(shown()).toBe("own");
  });
});
